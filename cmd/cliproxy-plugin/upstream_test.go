//go:build cgo

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestDomainConfiguration(t *testing.T) {
	for _, invalid := range []string{
		"null", "[]oops", "example.test", "['']", "[null]", "[*.example.test]",
		"['https://example.test']", "['bad..example']", "['*']", "['example.test:8443']",
		"['example.test/path']", "['.example.test']", "['bad-.example.test']",
	} {
		if _, err := parseConfig([]byte("upstream_domains: " + invalid)); err == nil {
			t.Errorf("invalid domain list accepted: %s", invalid)
		}
	}
	cfg, err := parseConfig([]byte("upstream_domains: [' EXAMPLE.test. ', other.test]"))
	if err != nil || strings.Join(cfg.UpstreamDomains, ",") != "example.test,other.test" {
		t.Fatal("normalization or multiple domains")
	}
	empty, err := parseConfig([]byte("upstream_domains: []"))
	if err != nil || empty.UpstreamDomains == nil || len(empty.UpstreamDomains) != 0 {
		t.Fatal("an explicit empty list must disable folding")
	}
}

func routeFixture(t *testing.T) (*codexTurnFoldPlugin, pluginapi.RequestInterceptRequest) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.yaml", []byte(`api-keys:
  codex:
    - base-url: https://EXAMPLE.test:443/v1
      keys: [{api-key: fixture-one}, {api-key: fixture-two}]
    - base-url: https://api.example.test/v1
      keys: [{api-key: fixture-one}]
    - base-url: https://other.test/v1
      keys: [{api-key: fixture-three}]
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig([]byte("upstream_domains: [example.test]\ntrigger_turns: 75\nchunk_turns: 60"))
	if err != nil {
		t.Fatal(err)
	}
	return &codexTurnFoldPlugin{cfg: cfg, routes: &upstreamRoutes{}, guard: &compactGuard{}, compactionGuardPrefix: "checkpoint:"}, pluginapi.RequestInterceptRequest{
		RequestID: "retry", Model: "gpt-6.1-sol", RequestedModel: "gpt-6.1-sol",
		Headers: http.Header{"Host": {"example.test"}, "X-Forwarded-Host": {"example.test"}},
		Metadata: map[string]any{
			"selected_auth_id": strings.Join([]string{"codex", "apikey", "fixture"}, ":"),
		},
	}
}

func TestSelectedRoutePerAttempt(t *testing.T) {
	p, req := routeFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		base, key string
		match     bool
	}{
		{"https://EXAMPLE.test:443/v1", "fixture-one", true},
		{"https://other.test/v1", "fixture-three", false},
		{"https://api.example.test/v1", "fixture-one", false},
		{"https://EXAMPLE.test:443/v1", "fixture-two", true},
		{"https://EXAMPLE.test:443/v1", "unknown", false},
	} {
		req.Metadata["selected_auth_index"] = codexIndex(tc.base, tc.key, "")
		for _, n := range []int{74, 75, 100, 135} {
			req.Body = syntheticBody(n, "fixture")
			before, err := p.InterceptRequestBeforeAuth(ctx, req)
			if err != nil || before.Body != nil || before.Terminate {
				t.Fatal("modified before selection")
			}
			after, err := p.InterceptRequestAfterAuth(ctx, req)
			want := tc.match && n >= 75
			if err != nil || after.Terminate || (after.Body != nil) != want {
				t.Fatalf("base=%s turns=%d fold=%v", tc.base, n, want)
			}
		}
	}
	req.Metadata["selected_auth_index"] = codexIndex("https://EXAMPLE.test:443/v1", "fixture-two", "")
	for _, m := range []string{"codex-auto-review", "other"} {
		req.RequestedModel = m
		if m == "other" {
			req.Model = m
		}
		if r, _ := p.InterceptRequestAfterAuth(ctx, req); r.Body != nil {
			t.Fatal("model gate bypassed", m)
		}
	}
	req.Model, req.RequestedModel = "gpt-6.1-sol", "gpt-6.1-sol"
	req.Metadata = map[string]any{"base_url": "https://example.test"}
	if r, _ := p.InterceptRequestAfterAuth(ctx, req); r.Body != nil {
		t.Fatal("untrusted or missing metadata opted in")
	}
}

func TestRouteReloadAndPoolInheritance(t *testing.T) {
	p, req := routeFixture(t)
	host := "https://example.test/v1"
	for i := range 2 {
		key := fmt.Sprintf("synthetic-%d", i)
		data := fmt.Sprintf(`api-keys:
  codex:
    - base-url: %s
      connection-pool: {enabled: true, idle-conn-timeout: 33s}
      keys:
        - api-key: %s
          connection-pool: {max-idle-conns-per-host: 5}
`, host, key)
		if err := os.WriteFile("new.yaml", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename("new.yaml", "config.yaml"); err != nil {
			t.Fatal(err)
		}
		if p.routes.matches(p.cfg.UpstreamDomains, req.Metadata) {
			t.Fatal("stale index after rotation")
		}
		req.Metadata["selected_auth_index"] = codexIndex(host, key, "\x00pool:true\x0033s\x005")
		if !p.routes.matches(p.cfg.UpstreamDomains, req.Metadata) {
			t.Fatal("route missing after reload")
		}
	}
	if err := os.WriteFile("config.yaml", []byte("broken: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if p.routes.matches(p.cfg.UpstreamDomains, req.Metadata) {
		t.Fatal("invalid config reused prior index")
	}
}

func TestRouteCompactionFallbackAndLimits(t *testing.T) {
	p, req := routeFixture(t)
	ctx := context.Background()
	req.Body = []byte(`{"input":[{"role":"user","content":"checkpoint:"}]}`)
	on := codexIndex("https://EXAMPLE.test:443/v1", "fixture-one", "")
	off := codexIndex("https://other.test/v1", "fixture-three", "")
	if r, _ := p.InterceptRequestBeforeAuth(ctx, req); r.Terminate || len(p.guard.streams) != 0 {
		t.Fatal("reserved before selection")
	}
	for _, idx := range []string{on, off, on, ""} {
		req.Metadata["selected_auth_index"] = idx
		if r, _ := p.InterceptRequestAfterAuth(ctx, req); r.Terminate {
			t.Fatal("unexpected rejection")
		}
		response, _ := p.InterceptResponse(ctx, pluginapi.ResponseInterceptRequest{
			RequestID: req.RequestID, OriginalRequest: req.Body, Body: []byte(`{"status":"completed","output":[]}`),
		})
		if bytes.Contains(response.Body, []byte("invalid_compaction_summary")) != (idx == on) {
			t.Fatal("wrong non-stream guard after retry")
		}
		_, _ = p.InterceptStreamChunk(ctx, pluginapi.StreamChunkInterceptRequest{
			RequestID: req.RequestID, ChunkIndex: -1, OriginalRequest: req.Body,
		})
		if (p.guard.streams[req.RequestID] != nil) != (idx == on) {
			t.Fatal("wrong stream guard after retry")
		}
	}
	p.cfg.MaxProcessedRequestBytes = len(req.Body) - 1
	req.Metadata["selected_auth_index"] = on
	if r, _ := p.InterceptRequestAfterAuth(ctx, req); !r.Terminate || r.StatusCode != 413 || len(p.guard.streams) != 0 {
		t.Fatal("processed size limit or guard cleanup was skipped for folded domain")
	}
	for _, idx := range []string{off, ""} {
		req.Metadata["selected_auth_index"] = idx
		if r, _ := p.InterceptRequestAfterAuth(ctx, req); r.Terminate || r.Body != nil || len(p.guard.streams) != 0 {
			t.Fatalf("unfolded domain %q must bypass processed size limit", idx)
		}
	}
	p.cfg.MaxRequestBytes = len(req.Body) - 1
	if r, _ := p.InterceptRequestBeforeAuth(ctx, req); !r.Terminate || r.StatusCode != 413 {
		t.Fatal("original request limit was skipped")
	}
}
