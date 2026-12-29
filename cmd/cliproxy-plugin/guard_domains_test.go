//go:build cgo

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const guardDomain = "api.example.test"
const guardRoute = "https://" + guardDomain + "/v1"
const statusSentence = "The compaction is complete, and the next session can now begin."

func TestCompactionGuardDomainConfiguration(t *testing.T) {
	const field = "compaction_guard_domains"
	for _, invalid := range []string{
		"null", "example.test", "['']", "[null]", "[123]", "[true]", "[{}]",
		"['https://example.test']", "['*.example.test']", "['example.test:8443']", "['example.test/path']",
	} {
		if _, err := parseConfig([]byte(field + ": " + invalid)); err == nil {
			t.Errorf("invalid domain list accepted: %s", invalid)
		}
	}
	if _, err := parseConfig([]byte("<<: {" + field + ": [123]}")); err == nil {
		t.Error("invalid merged domain list accepted")
	}
	normalized, err := parseConfig([]byte(field + ": [' EXAMPLE.test. ', api.example.test]"))
	if err != nil || strings.Join(normalized.CompactionGuardDomains, ",") != "example.test,api.example.test" {
		t.Fatal("guard domain normalization failed")
	}
	empty, err := parseConfig([]byte(field + ": []"))
	if err != nil || empty.CompactionGuardDomains == nil || len(empty.CompactionGuardDomains) != 0 {
		t.Fatal("explicit empty list must disable protection")
	}
	omitted, err := parseConfig(nil)
	if err != nil || omitted.CompactionGuardDomains != nil {
		t.Fatal("omitted list must be nil")
	}
	for _, spec := range pluginMetadata().ConfigFields {
		if spec.Name == field && spec.Type == pluginapi.ConfigFieldTypeArray && spec.Description != "" {
			return
		}
	}
	t.Fatal("guard domain configuration missing from metadata")
}

func TestGuardOnlyDomainPreservesHistoryAndValidatesSummaries(t *testing.T) {
	p, req := routeFixture(t)
	p.cfg.CompactionGuardDomains = []string{guardDomain}
	p.cfg.MaxRequestBytes = 16 << 20
	p.cfg.MaxProcessedRequestBytes = 6 << 20
	p.cfg.MaxLargeInFlight = 1
	p.slots = &largeSlots{ids: make(map[string]bool)}
	req.Metadata["selected_auth_index"] = codexIndex(guardRoute, "fixture-one", "")

	long := bytes.ReplaceAll(syntheticBody(90, "fixture"), []byte("user turn"), []byte("checkpoint: summarize"))
	oversized := append([]byte(nil), long[:len(long)-1]...)
	oversized = fmt.Appendf(oversized, `,"padding":"%s"}`, strings.Repeat("x", 6<<20))
	if len(oversized) <= p.cfg.MaxProcessedRequestBytes || len(oversized) > p.cfg.MaxRequestBytes || len(statusSentence) != 63 {
		t.Fatal("invalid size or status sentence fixture")
	}

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"long history", long},
		{"above processed size limit", oversized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req.Body = tc.body
			for _, summary := range []struct {
				name, text string
				reject     bool
			}{
				{"status sentence", statusSentence, true},
				{"valid handoff", handoffFixture, false},
			} {
				t.Run(summary.name, func(t *testing.T) {
					ctx := t.Context()
					before, err := p.InterceptRequestBeforeAuth(ctx, req)
					if err != nil || before.Terminate || before.Body != nil || p.guard.lookup(req.RequestID) != nil {
						t.Fatal("guard-only request changed before route selection")
					}
					after, err := p.InterceptRequestAfterAuth(ctx, req)
					if err != nil || after.Terminate || after.Body != nil || len(after.ClearHeaders) != 0 || p.guard.lookup(req.RequestID) == nil {
						t.Fatal("guard-only request must preserve history and reserve protection")
					}

					body, err := json.Marshal(map[string]any{"status": "completed", "output": []any{messageFixture(summary.text)}})
					if err != nil {
						t.Fatal(err)
					}
					response, err := p.InterceptResponse(ctx, pluginapi.ResponseInterceptRequest{RequestID: req.RequestID, Body: body})
					if err != nil || bytes.Contains(response.Body, []byte("invalid_compaction_summary")) != summary.reject ||
						(!summary.reject && response.Body != nil) {
						t.Fatal("unexpected JSON validation result")
					}
					delta, err := p.InterceptStreamChunk(ctx, pluginapi.StreamChunkInterceptRequest{RequestID: req.RequestID,
						Body: guardLine(map[string]string{"type": "response.output_text.delta", "delta": summary.text})})
					if err != nil || !delta.DropChunk || len(delta.Body) != 0 {
						t.Fatal("SSE text was sent before validation")
					}
					terminal, err := p.InterceptStreamChunk(ctx, pluginapi.StreamChunkInterceptRequest{RequestID: req.RequestID,
						ChunkIndex: 1, Body: completeFixture(messageFixture(summary.text))})
					if err != nil || bytes.Contains(terminal.Body, []byte("invalid_compaction_summary")) != summary.reject ||
						bytes.Contains(terminal.Body, []byte("response.output_item.done")) == summary.reject {
						t.Fatal("unexpected SSE validation result")
					}
					if err := p.HandleRequestComplete(ctx, pluginapi.RequestCompletion{RequestID: req.RequestID, Stream: true}); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}

	req.Body = long
	req.Metadata["selected_auth_index"] = codexIndex("https://EXAMPLE.test:443/v1", "fixture-one", "")
	if after, err := p.InterceptRequestAfterAuth(t.Context(), req); err != nil || after.Terminate || after.Body == nil || p.guard.lookup(req.RequestID) != nil {
		t.Fatal("folding route must fold independently of the guard list")
	}
	req.Metadata["selected_auth_index"] = codexIndex(guardRoute, "fixture-one", "")
	req.Body = make([]byte, (16<<20)+1)
	if before, err := p.InterceptRequestBeforeAuth(t.Context(), req); err != nil || before.StatusCode != 413 {
		t.Fatal("guard-only route bypassed the raw size cap")
	}
	req.Body = oversized
	for i := range maxGuardStreams {
		if !p.guard.reserve(fmt.Sprint(i)) {
			t.Fatal("guard reservation failed before capacity was reached")
		}
	}
	if before, err := p.InterceptRequestBeforeAuth(t.Context(), req); err != nil || before.Terminate {
		t.Fatal("before-auth guard-only admission failed")
	}
	if _, ok := p.slots.ids[req.RequestID]; !ok {
		t.Fatal("guard-only route bypassed large request accounting")
	}
	if after, err := p.InterceptRequestAfterAuth(t.Context(), req); err != nil || after.StatusCode != 503 ||
		!bytes.Contains(after.ResponseBody, []byte("compaction_guard_capacity")) || len(p.slots.ids) != 0 {
		t.Fatal("guard capacity rejection retained the large request slot")
	}
}

func TestCompactionGuardDomainReloadAndRetry(t *testing.T) {
	_, req := routeFixture(t)
	defer CodexTurnFoldPluginShutdown()
	guardIndex := codexIndex(guardRoute, "fixture-one", "")
	foldIndex := codexIndex("https://EXAMPLE.test:443/v1", "fixture-one", "")
	req.Body = []byte(`{"input":[{"role":"user","content":"checkpoint: summarize"}]}`)
	configure := func(method, domains string) *codexTurnFoldPlugin {
		t.Helper()
		raw, err := json.Marshal(abiLifecycleRequest{
			ConfigYAML: []byte("compaction_guard_prefix: 'checkpoint:'\n" + domains), SchemaVersion: 6,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := handleABIMethod(t.Context(), method, raw); err != nil {
			t.Fatal(err)
		}
		return codexTurnFoldABIState.plugin
	}
	before := func(p *codexTurnFoldPlugin, want bool) {
		t.Helper()
		if r, err := p.InterceptRequestBeforeAuth(t.Context(), req); err != nil || r.Terminate ||
			(p.guard.lookup(req.RequestID) != nil) != want {
			t.Fatal("unexpected before-auth reservation")
		}
	}
	after := func(p *codexTurnFoldPlugin, index string, want bool) {
		t.Helper()
		req.Metadata["selected_auth_index"] = index
		if r, err := p.InterceptRequestAfterAuth(t.Context(), req); err != nil || r.Terminate ||
			(p.guard.lookup(req.RequestID) != nil) != want {
			t.Fatal("unexpected after-auth reservation")
		}
	}

	p := configure(pluginabi.MethodPluginRegister, "compaction_guard_domains: ["+guardDomain+"]\n")
	before(p, false)
	after(p, guardIndex, true)
	after(p, foldIndex, false)
	response, err := p.InterceptResponse(t.Context(), pluginapi.ResponseInterceptRequest{RequestID: req.RequestID, Body: []byte("{}")})
	if err != nil || response.Body != nil {
		t.Fatal("retry to unprotected route still validates JSON")
	}
	sse, err := p.InterceptStreamChunk(t.Context(), pluginapi.StreamChunkInterceptRequest{RequestID: req.RequestID, Body: []byte("data: {}\n\n")})
	if err != nil || sse.DropChunk || sse.Body != nil {
		t.Fatal("retry to unprotected route still validates SSE")
	}
	after(p, guardIndex, true)

	p = configure(pluginabi.MethodPluginReconfigure, "upstream_domains: [example.test]\ncompaction_guard_domains: []\n")
	if p.guard.lookup(req.RequestID) == nil {
		t.Fatal("hot reload dropped an in-flight reservation")
	}
	req.RequestID = "new"
	before(p, false)
	after(p, guardIndex, false)
	after(p, foldIndex, false)

	p = configure(pluginabi.MethodPluginReconfigure, "upstream_domains: [example.test]\n")
	before(p, false)
	after(p, guardIndex, false)
	after(p, foldIndex, true)
	after(p, "", false)

	p = configure(pluginabi.MethodPluginReconfigure, "")
	before(p, true)
	after(p, "", true)
}
