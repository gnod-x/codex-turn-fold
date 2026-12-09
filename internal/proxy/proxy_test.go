package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gnod-x/codex-turn-fold/internal/fold"
	"github.com/gnod-x/codex-turn-fold/internal/testutil"
)

func testProxy(t *testing.T, upstream http.HandlerFunc, change func(*Config), logger *slog.Logger) (*httptest.Server, *Handler) {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	cfg := DefaultConfig()
	cfg.Upstream = server.URL + "/api/v1"
	if change != nil {
		change(&cfg)
	}
	h, err := New(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.CloseIdleConnections)
	proxy := httptest.NewServer(h)
	t.Cleanup(proxy.Close)
	return proxy, h
}

func TestRoutingFoldingAndTransparentPassThrough(t *testing.T) {
	type captured struct {
		path, query string
		body        []byte
		header      http.Header
		length      int64
	}
	requests := make(chan captured, 1)
	p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- captured{r.URL.EscapedPath(), r.URL.RawQuery, body, r.Header.Clone(), r.ContentLength}
		w.Header().Set("X-Request-Id", "synthetic-request")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, nil, nil)
	for _, tc := range []struct {
		name, method, path, wantPath string
		body                         []byte
		fold                         bool
	}{
		{"folded", "POST", "/v1/responses", "/api/v1/responses", testutil.SyntheticBody(85, "fixture"), true},
		{"bare endpoint", "POST", "/responses", "/api/v1/responses", testutil.SyntheticBody(80, "fixture"), true},
		{"below threshold", "POST", "/v1/responses", "/api/v1/responses", testutil.SyntheticBody(79, "fixture"), false},
		{"malformed JSON", "POST", "/v1/responses", "/api/v1/responses", []byte(`{"input":`), false},
		{"compact", "POST", "/v1/responses/compact", "/api/v1/responses/compact", testutil.SyntheticBody(85, "fixture"), false},
		{"chat", "POST", "/v1/chat/completions", "/api/v1/chat/completions", []byte(" {\"messages\": []} \n"), false},
		{"models", "GET", "/v1/models", "/api/v1/models", nil, false},
		{"escaped path", "GET", "/v1/files/synthetic%2Fid", "/api/v1/files/synthetic%2Fid", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := http.NewRequest(tc.method, p.URL+tc.path+"?fixture=a%2Bb", bytes.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer synthetic-client-key")
			r.Header.Set("OpenAI-Beta", "responses=fixture")
			r.Header.Set("Digest", "synthetic-digest")
			resp, err := p.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			responseBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted || resp.Header.Get("X-Request-Id") != "synthetic-request" || string(responseBody) != `{"ok":true}` {
				t.Fatal("response status, headers or body changed")
			}
			got := <-requests
			wantBody := tc.body
			if tc.fold {
				result, ok := fold.Request(tc.body, fold.DefaultConfig())
				if !ok {
					t.Fatal("fixture did not fold")
				}
				wantBody = result.Body
			}
			if got.path != tc.wantPath || got.query != "fixture=a%2Bb" || !bytes.Equal(got.body, wantBody) {
				t.Errorf("outbound routing or body mismatch: path=%s query=%s", got.path, got.query)
			}
			if got.header.Get("Authorization") != "Bearer synthetic-client-key" || got.header.Get("OpenAI-Beta") != "responses=fixture" || got.length != int64(len(wantBody)) {
				t.Fatal("outbound authentication, protocol headers or Content-Length changed")
			}
			if (got.header.Get("Digest") == "") != tc.fold {
				t.Fatal("integrity header must only be removed when the body changes")
			}
		})
	}
}

func TestModelFilteringAndStatefulHistoryPassThrough(t *testing.T) {
	requests := make(chan []byte, 1)
	p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- body
	}, nil, nil)
	for _, change := range []map[string]any{
		{"model": "codex-auto-review"},
		{"model": "another-model"},
		{"previous_response_id": "synthetic-previous-id"},
		{"conversation": map[string]any{"id": "synthetic-conversation"}},
	} {
		var body map[string]any
		_ = json.Unmarshal(testutil.SyntheticBody(85, "fixture"), &body)
		for key, value := range change {
			body[key] = value
		}
		raw, _ := json.Marshal(body)
		resp, err := p.Client().Post(p.URL+"/v1/responses", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := <-requests; !bytes.Equal(got, raw) {
			t.Fatalf("excluded or stateful request was changed: %v", change)
		}
	}
}

func TestLocalAuthenticationAndUpstreamCredentialIsolation(t *testing.T) {
	t.Setenv("FOLD_TEST_UPSTREAM_KEY", "synthetic-upstream-key")
	t.Setenv("FOLD_TEST_LOCAL_KEY", "synthetic-local-key")
	for _, fixedUpstreamKey := range []bool{false, true} {
		t.Run(fmt.Sprint(fixedUpstreamKey), func(t *testing.T) {
			requests := make(chan http.Header, 1)
			p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Header.Clone()
			}, func(cfg *Config) {
				cfg.ClientKeyEnv = "FOLD_TEST_LOCAL_KEY"
				if fixedUpstreamKey {
					cfg.UpstreamKeyEnv = "FOLD_TEST_UPSTREAM_KEY"
				}
			}, nil)
			for _, token := range []string{"", "Bearer wrong-key", "Bearer synthetic-local-key"} {
				r, _ := http.NewRequest("GET", p.URL+"/v1/models", nil)
				r.Header.Set("Authorization", token)
				r.Header.Set("Proxy-Authorization", "synthetic-proxy-key")
				r.Header.Set("Forwarded", "for=spoofed")
				resp, err := p.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if token != "Bearer synthetic-local-key" {
					if resp.StatusCode != http.StatusUnauthorized {
						t.Fatal("invalid local key accepted")
					}
					continue
				}
				got := <-requests
				want := ""
				if fixedUpstreamKey {
					want = "Bearer synthetic-upstream-key"
				}
				if got.Get("Authorization") != want || got.Get("Proxy-Authorization") != "" || got.Get("Forwarded") != "" {
					t.Fatal("local or proxy credentials leaked upstream")
				}
			}
		})
	}
}

func TestBoundedInputUnsupportedTransportAndHealth(t *testing.T) {
	var calls atomic.Int32
	p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }, func(cfg *Config) {
		cfg.MaxBodyBytes = 16
	}, nil)
	for _, tc := range []struct {
		method, path, body, header, value string
		status                            int
		chunked                           bool
	}{
		{method: "GET", path: "/healthz", status: 200},
		{method: "HEAD", path: "/healthz", status: 200},
		{method: "GET", path: "/admin", status: 404},
		{method: "POST", path: "/v1/responses", body: strings.Repeat("x", 17), status: 413},
		{method: "POST", path: "/v1/responses", body: strings.Repeat("x", 17), status: 413, chunked: true},
		{method: "POST", path: "/v1/responses", header: "Content-Encoding", value: "gzip", status: 415},
		{method: "GET", path: "/v1/responses", header: "Upgrade", value: "websocket", status: 501},
	} {
		r, _ := http.NewRequest(tc.method, p.URL+tc.path, strings.NewReader(tc.body))
		if tc.header != "" {
			r.Header.Set(tc.header, tc.value)
		}
		if tc.chunked {
			r.ContentLength = -1
		}
		resp, err := p.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, resp.StatusCode, tc.status)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("rejected or local health requests reached upstream")
	}
}

func TestSSEFlushesBeforeCompletionAndDisconnectCancelsUpstream(t *testing.T) {
	firstFrameRead := make(chan struct{})
	upstreamCancelled := make(chan struct{})
	release := make(chan struct{})
	p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n")
		case <-r.Context().Done():
			close(upstreamCancelled)
		}
	}, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		r, _ := http.NewRequestWithContext(ctx, "POST", p.URL+"/v1/responses", bytes.NewReader(testutil.SyntheticBody(80, "fixture")))
		resp, err := p.Client().Do(r)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		if line == "event: response.created\n" {
			close(firstFrameRead)
		}
		<-ctx.Done()
	}()
	select {
	case <-firstFrameRead:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("first SSE frame was buffered until completion")
	}
	cancel()
	select {
	case <-upstreamCancelled:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("downstream disconnect did not cancel the upstream request")
	}
}

func TestSSECompletionAndUpstreamErrorsRemainTransparent(t *testing.T) {
	const stream = "event: response.output_text.delta\ndata: {\"delta\":\"fixture\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"
	p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("error") == "1" {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"synthetic limit"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Trailer", "X-Fixture-Result")
		fmt.Fprint(w, stream)
		w.Header().Set("X-Fixture-Result", "complete")
	}, nil, nil)
	resp, err := p.Client().Post(p.URL+"/v1/responses", "application/json", bytes.NewReader(testutil.SyntheticBody(80, "fixture")))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != stream || resp.Trailer.Get("X-Fixture-Result") != "complete" {
		t.Fatal("SSE terminal event or response trailers changed")
	}
	resp, err = p.Client().Get(p.URL + "/v1/models?error=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "60" || string(body) != `{"error":{"message":"synthetic limit"}}` {
		t.Fatal("upstream error was masked")
	}
}

func TestConcurrencyLimitAndSanitizedFailure(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, _ := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}, func(cfg *Config) { cfg.MaxInFlight = 1 }, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := p.Client().Get(p.URL + "/v1/models")
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("first request did not reach upstream")
	}
	resp, err := p.Client().Get(p.URL + "/v1/models")
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	resp.Body.Close()
	close(release)
	<-done
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "1" {
		t.Fatal("concurrency overload did not return a bounded error")
	}
	var logs bytes.Buffer
	cfg := DefaultConfig()
	cfg.Upstream = "http://127.0.0.1:1/v1"
	h, err := New(cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer h.CloseIdleConnections()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/models?private=synthetic-private-value", nil))
	if w.Code != 502 || strings.Contains(w.Body.String()+logs.String(), "synthetic-private-value") {
		t.Fatal("transport error not sanitized")
	}
}
