//go:build cgo

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const routeWarningLine = "warn codex-turn-fold route lookup missed selected codex auth; check gateway config path or host compatibility\n"

func captureRouteLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	writer, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	var output bytes.Buffer
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})
	return &output
}

func TestRouteLookupMissWarningDeduplicatesPerConfigState(t *testing.T) {
	p, req := routeFixture(t)
	p.cfg.CompactionGuardDomains = []string{"guard.example.com"}
	req.Body = syntheticBody(80, "synthetic-private-body")
	req.Metadata["selected_auth_id"] = "codex:apikey:synthetic-private-id"
	req.Metadata["selected_auth_index"] = "synthetic-private-index"
	req.Metadata["upstream_url"] = "https://example.test/v1"
	req.Metadata["upstream_host"] = "example.test"
	logs := captureRouteLogs(t)
	checkMiss := func(count int) {
		t.Helper()
		for i := range 8 {
			req.Metadata["selected_auth_index"] = fmt.Sprintf("synthetic-private-index-%d", i)
			result, err := p.InterceptRequestAfterAuth(t.Context(), req)
			if err != nil || result.Terminate || result.Body != nil {
				t.Fatal("unresolved route must preserve the original request")
			}
		}
		// Exact equality also rejects leaked IDs, indices, YAML or request fields.
		if logs.String() != strings.Repeat(routeWarningLine, count) {
			t.Fatalf("unexpected route warning count or content; want %d fixed warnings", count)
		}
	}
	checkMiss(1)
	if err := os.Remove("config.yaml"); err != nil {
		t.Fatal(err)
	}
	checkMiss(2)
	for i, data := range []string{
		"api-keys: [",
		"api-keys: {codex: [{base-url: 'https://api.example.com/v1', keys: [{api-key: synthetic-private-key}]}]}",
		strings.Repeat(" ", (2<<20)+1),
	} {
		if err := os.WriteFile("replacement.yaml", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename("replacement.yaml", "config.yaml"); err != nil {
			t.Fatal(err)
		}
		checkMiss(3 + i)
	}
	if err := os.Remove("config.yaml"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("config.yaml", 0700); err != nil {
		t.Fatal(err)
	}
	checkMiss(6)
}

func TestRouteLookupMissWarningScopeAndUntrustedMetadata(t *testing.T) {
	p, req := routeFixture(t)
	logs := captureRouteLogs(t)
	for _, tc := range []struct {
		name, id, index string
		fold, guard     []string
		wantWarning     bool
	}{
		{"known excluded destination", "codex:apikey:fixture", codexIndex("https://other.test/v1", "fixture-three", ""), []string{"example.test"}, nil, false},
		{"OAuth", "codex:oauth:fixture", "unknown", []string{"example.test"}, nil, false},
		{"other provider", "other:apikey:fixture", "unknown", []string{"example.test"}, nil, false},
		{"unverified metadata only", "", "", []string{"example.test"}, nil, false},
		{"features disabled", "codex:apikey:fixture", "unknown", []string{}, []string{}, false},
		{"guard only", "codex:apikey:fixture", "unknown", []string{}, []string{"api.example.com"}, true},
		{"missing index", "codex:apikey:fixture", "", []string{"example.test"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.routes = &upstreamRoutes{}
			p.cfg.UpstreamDomains, p.cfg.CompactionGuardDomains = tc.fold, tc.guard
			req.Metadata = map[string]any{
				"selected_auth_id": tc.id, "selected_auth_index": tc.index,
				"base_url": "https://example.test/v1", "upstream_url": "https://example.test/v1", "upstream_host": "example.test",
			}
			logs.Reset()
			for range 3 {
				result, err := p.InterceptRequestAfterAuth(t.Context(), req)
				if err != nil || result.Body != nil || result.Terminate {
					t.Fatal("unmatched or unverified destination opted in")
				}
			}
			want := ""
			if tc.wantWarning {
				want = routeWarningLine
			}
			if logs.String() != want {
				t.Fatal("unexpected route warning scope or contents")
			}
		})
	}
}

func TestRouteLookupMissWarningConcurrentAndUnreadable(t *testing.T) {
	p, req := routeFixture(t)
	p.guard = nil
	if err := os.Chmod("config.yaml", 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod("config.yaml", 0600) })
	if os.Geteuid() == 0 {
		// A directory gives privileged test runners the same unavailable route.
		if err := os.Remove("config.yaml"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir("config.yaml", 0700); err != nil {
			t.Fatal(err)
		}
	}
	req.Metadata["selected_auth_index"] = codexIndex("https://EXAMPLE.test:443/v1", "fixture-one", "")
	logs := captureRouteLogs(t)
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			result, err := p.InterceptRequestAfterAuth(t.Context(), req)
			if err != nil || result.Body != nil || result.Terminate {
				t.Error("unavailable config must skip folding")
			}
		})
	}
	group.Wait()
	if logs.String() != routeWarningLine {
		t.Fatal("concurrent misses must emit exactly one fixed warning")
	}
}

func TestRouteLookupMissWarningSurvivesPluginReconfigure(t *testing.T) {
	t.Chdir(t.TempDir())
	logs := captureRouteLogs(t)
	t.Cleanup(CodexTurnFoldPluginShutdown)
	var previous *upstreamRoutes
	for _, method := range []string{pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure} {
		raw, err := json.Marshal(abiLifecycleRequest{ConfigYAML: []byte("upstream_domains: [api.example.com]"), SchemaVersion: 6})
		if err != nil {
			t.Fatal(err)
		}
		out, err := handleABIMethod(t.Context(), method, raw)
		var envelope abiEnvelope
		if err != nil || json.Unmarshal(out, &envelope) != nil || !envelope.OK {
			t.Fatal("plugin configuration failed")
		}
		codexTurnFoldABIState.RLock()
		p := codexTurnFoldABIState.plugin
		codexTurnFoldABIState.RUnlock()
		if previous != nil && p.routes != previous {
			t.Fatal("reconfigure lost route warning deduplication state")
		}
		previous = p.routes
		_, err = p.InterceptRequestAfterAuth(t.Context(), pluginapi.RequestInterceptRequest{
			Model: "gpt-6.1-sol", Metadata: map[string]any{"selected_auth_id": "codex:apikey:fixture", "selected_auth_index": "unknown"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if logs.String() != routeWarningLine {
		t.Fatal("unchanged missing config must not warn again on plugin reload")
	}
}
