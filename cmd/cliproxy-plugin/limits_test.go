//go:build cgo

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestRequestAdmissionAndCompletion(t *testing.T) {
	cfg := testConfig()
	cfg.MaxLargeInFlight, cfg.MaxRequestBytes = 1, 2*1024*1024
	p := &codexTurnFoldPlugin{
		cfg: cfg, slots: &largeSlots{ids: make(map[string]bool)},
		guard: &compactGuard{}, compactionGuardPrefix: "checkpoint:",
	}
	ctx := context.Background()
	large := []byte(`{"input":"` + strings.Repeat("a", 1024*1024) + `"}`)
	call := func(id string, body []byte) pluginapi.RequestInterceptResponse {
		r, _ := p.InterceptRequestBeforeAuth(ctx, pluginapi.RequestInterceptRequest{RequestID: id, Model: "gpt-6.1-sol", Body: body})
		return r
	}
	if call("a", large).Terminate {
		t.Fatal("first request rejected")
	}
	if r := call("b", large); !r.Terminate || r.StatusCode != 503 {
		t.Fatal("concurrent large request admitted")
	}
	if call("small", []byte(`{"input":"ok"}`)).Terminate {
		t.Fatal("ordinary request blocked")
	}
	_ = p.HandleRequestComplete(ctx, pluginapi.RequestCompletion{RequestID: "a", Outcome: pluginapi.RequestCompletionCanceled})
	if call("b", large).Terminate {
		t.Fatal("canceled request did not release capacity")
	}
	if r := call("oversized", make([]byte, 3*1024*1024)); !r.Terminate || r.StatusCode != 413 {
		t.Fatal("oversized request admitted")
	}
	request := []byte(`{"input":[{"role":"user","content":"checkpoint:"}]}`)
	if !call("", request).Terminate {
		t.Fatal("untracked compaction must be rejected before upstream")
	}
	for i := 0; i < 8; i++ {
		if call(fmt.Sprint(i), request).Terminate {
			t.Fatal("guard slot prematurely rejected")
		}
	}
	if !call("overflow", request).Terminate {
		t.Fatal("guard capacity exceeded")
	}
	_ = p.HandleRequestComplete(ctx, pluginapi.RequestCompletion{RequestID: "0"})
	if call("reused", request).Terminate {
		t.Fatal("guard slot leaked")
	}
}

func TestProcessedHistoryLimitAfterFolding(t *testing.T) {
	cfg := testConfig()
	cfg.MaxProcessedRequestBytes = 16000
	p := &codexTurnFoldPlugin{
		cfg: cfg, slots: &largeSlots{ids: make(map[string]bool)},
		guard: &compactGuard{}, compactionGuardPrefix: "checkpoint:",
	}
	ctx := context.Background()
	native := []byte(`{"input":"` + strings.Repeat("x", 17000) + `"}`)
	if r, _ := p.InterceptRequestBeforeAuth(ctx, pluginapi.RequestInterceptRequest{RequestID: "gpt-6.1-sol", Model: "gpt-6.1-sol", Body: native}); !r.Terminate || r.StatusCode != 413 {
		t.Fatal("unfolded large history admitted for folded model")
	}
	if r, _ := p.InterceptRequestBeforeAuth(ctx, pluginapi.RequestInterceptRequest{RequestID: "codex-auto-review", Model: "codex-auto-review", Body: native}); r.Terminate || r.Body != nil {
		t.Fatal("skipped model must bypass processed history limit")
	}
	if r, _ := p.InterceptRequestBeforeAuth(ctx, pluginapi.RequestInterceptRequest{Model: "gpt-6.1-sol", Body: syntheticBody(80, "fixture")}); r.Terminate || len(r.Body) == 0 {
		t.Fatal("foldable history should fit the processed cap")
	}
}

func TestLocalRejectionReleasesReservationsImmediately(t *testing.T) {
	cfg := testConfig()
	cfg.MaxLargeInFlight = 1
	cfg.MaxProcessedRequestBytes = 1024
	p := &codexTurnFoldPlugin{
		cfg: cfg, slots: &largeSlots{ids: make(map[string]bool)},
		guard: &compactGuard{}, compactionGuardPrefix: "checkpoint:",
	}
	request := []byte(`{"input":[{"role":"user","content":"checkpoint:"}],"padding":"` + strings.Repeat("x", 1024*1024) + `"}`)
	for _, id := range []string{"first", "next"} {
		r, err := p.InterceptRequestBeforeAuth(context.Background(), pluginapi.RequestInterceptRequest{RequestID: id, Model: "gpt-6.1-sol", Body: request})
		if err != nil || r.StatusCode != 413 {
			t.Fatal("processed-size rejection leaked capacity to the next request")
		}
		if len(p.slots.ids) != 0 || len(p.guard.streams) != 0 {
			t.Fatal("locally rejected request retained admission or guard state")
		}
	}
}

func TestDefaultAllowsMultipleLongSessionLifetimes(t *testing.T) {
	p := &codexTurnFoldPlugin{cfg: testConfig()}
	request := []byte(`{"input":"` + strings.Repeat("x", 1024*1024) + `"}`)
	// No completion callback between requests: the first session can still be
	// thinking or streaming while other clients make their next request.
	for i := 0; i < 4; i++ {
		r, err := p.InterceptRequestBeforeAuth(context.Background(), pluginapi.RequestInterceptRequest{RequestID: fmt.Sprint(i), Body: request})
		if err != nil || r.Terminate {
			t.Fatal("one long session blocked another session")
		}
	}
}

func TestOptInResourceSettings(t *testing.T) {
	for _, bad := range []string{"memory_limit_mib: 4097", "memory_limit_mib: -1", "max_large_in_flight: -1", "max_request_bytes: -1", "max_processed_request_bytes: -1"} {
		if _, err := buildPlugin([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	plugin, err := buildPlugin([]byte("max_large_in_flight: 1"))
	if err != nil {
		t.Fatal(err)
	}
	caps := plugin.Capabilities
	if caps.RequestLifecyclePlugin == nil || caps.ResponseInterceptor != nil || caps.StreamChunkInterceptor != nil {
		t.Fatal("capacity tracking needs completion callbacks only")
	}
}
