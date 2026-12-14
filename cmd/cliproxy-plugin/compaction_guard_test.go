//go:build cgo

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const handoffFixture = "Goal: restore the synthetic project and preserve its settings. " +
	"Completed: the import and migration succeeded, and the temporary service stopped. " +
	"Test evidence: the offline integration suite verified the new records. " +
	"Remaining: check that the next client can resume from the last marker."

func guardLine(data any) []byte {
	body, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}
	return append(append([]byte("data: "), body...), '\n', '\n')
}

func messageFixture(text string) map[string]any {
	return map[string]any{"type": "message", "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": text}}}
}

func completeFixture(items ...any) []byte {
	return guardLine(map[string]any{"type": "response.completed",
		"response": map[string]any{"id": "resp_test", "status": "completed", "output": items}})
}

func TestCompactSplitEveryByte(t *testing.T) {
	text := "目标、完成、验证、下一步\n" + handoffFixture
	stream := []byte("event: response.output_text.delta\r\n")
	stream = append(stream, guardLine(map[string]any{"type": "response.output_text.delta", "delta": text})...)
	stream = append(stream, []byte("event: response.completed\n")...)
	stream = append(stream, completeFixture(messageFixture(text))...)
	var state compactStream
	var result []byte
	for _, c := range stream {
		out := state.consume(context.Background(), []byte{c})
		if !out.DropChunk {
			result = append(result, out.Body...)
		}
		if state.finished {
			break
		}
	}
	if !bytes.Contains(result, []byte("resp_test")) || !bytes.Contains(result, []byte("下一步")) {
		t.Fatalf("fragmented UTF-8 did not survive: %s", result)
	}
}

func TestCompactAggregatedFramesAndLateFailures(t *testing.T) {
	text := handoffFixture + strings.Repeat("验证", 2000)
	var input bytes.Buffer
	for _, c := range text {
		input.Write(guardLine(map[string]any{"type": "response.output_text.delta", "delta": string(c), "padding": strings.Repeat("p", 240)}))
	}
	if input.Len() <= 1<<20 {
		t.Fatal("test needs more than 1 MiB")
	}
	for _, tc := range []struct {
		terminal []byte
		want     string
	}{
		{completeFixture(messageFixture(text)), "response.output_item.done"},
		{completeFixture(messageFixture(text + "!")), "delta_mismatch"},
		{completeFixture(messageFixture(text), messageFixture("\u200b")), "short_or_empty"},
		{[]byte("data: [DONE]\n\n"), "early_done"},
		{[]byte("data: {\"type\":\"response.failed\"}\n\n"), "upstream_failed"},
		{[]byte("data: {\"type\":\"response.incomplete\"}\n\n"), "upstream_incomplete"},
		{[]byte("data: {\"type\":\"error\",\"message\":\"private-error\"}\n\n"), "upstream_error"},
	} {
		var state compactStream
		if out := state.consume(context.Background(), input.Bytes()); !out.DropChunk || len(out.Body) != 0 {
			t.Fatal("partial handoff released before terminal event")
		}
		out := state.consume(context.Background(), tc.terminal)
		if !bytes.Contains(out.Body, []byte(tc.want)) || bytes.Contains(out.Body, []byte("private-error")) {
			t.Fatalf("wrong result for %s", tc.want)
		}
		if tc.want != "response.output_item.done" && bytes.Contains(out.Body, []byte("验证")) {
			t.Fatal("rejected body leaked")
		}
	}
}

func TestCompactBoundedTextAndLine(t *testing.T) {
	ctx := context.Background()
	var state compactStream
	if !state.consume(ctx, bytes.Repeat([]byte("a"), maxGuardBytes)).DropChunk ||
		!bytes.Contains(state.consume(ctx, []byte("a")).Body, []byte("line_limit")) {
		t.Fatal("split oversized line accepted")
	}
	state = compactStream{}
	event := guardLine(map[string]any{"type": "response.output_text.delta", "delta": strings.Repeat("b", maxHandoffBytes/2)})
	for range 2 {
		if !state.consume(ctx, event).DropChunk {
			t.Fatal("in-bound delta rejected")
		}
	}
	if !bytes.Contains(state.consume(ctx, event).Body, []byte("text_limit")) {
		t.Fatal("cumulative text limit missing")
	}
}

func TestGuardOnlyAppliesToSelectedRequests(t *testing.T) {
	for _, bad := range []string{"false", "[]", "'   '", strings.Repeat("x", 4097)} {
		if _, err := buildPlugin([]byte("compaction_guard_prefix: " + bad)); err == nil {
			t.Fatal("invalid marker accepted")
		}
	}
	const config = "models: [fixture]\ncompaction_guard_prefix: 'checkpoint:'\n"
	const request = `{"input":[{"role":"user","content":[{"type":"input_text","text":"checkpoint: write a summary"}]}]}`
	for _, tc := range []struct {
		name, settings, model, alias, body string
		want                               bool
	}{
		{"default", "", "gpt-6.1-sol", "", request, false},
		{"disabled", config + "enabled: false\n", "fixture", "", request, false},
		{"other model", config, "other", "", request, false},
		{"excluded alias", config, "fixture", "codex-auto-review", request, false},
		{"old marker", config, "fixture", "", `{"input":[{"role":"user","content":"checkpoint:"},{"role":"user","content":"go on"}]}`, false},
		{"quoted marker", config, "fixture", "", `{"input":[{"role":"user","content":"explain checkpoint:"}]}`, false},
		{"multipart", config, "fixture", "", request, true},
		{"alias", config, "other", "fixture", `{"input":[{"role":"user","content":"  checkpoint: summarize"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin, err := buildPlugin([]byte(tc.settings))
			if err != nil {
				t.Fatal(err)
			}
			p := plugin.Capabilities.RequestInterceptor.(*codexTurnFoldPlugin)
			req := pluginapi.RequestInterceptRequest{RequestID: "case", Model: tc.model, RequestedModel: tc.alias, Body: []byte(tc.body)}
			resp, err := p.InterceptRequestBeforeAuth(t.Context(), req)
			if err != nil || resp.Terminate || len(resp.Body) != 0 {
				t.Fatal("unexpected short request mutation")
			}
			// A non-streaming bad handoff must be replaced only for a matching request.
			result, err := p.InterceptResponse(t.Context(), pluginapi.ResponseInterceptRequest{RequestID: "case", Body: []byte("{}")})
			if err != nil || bytes.Contains(result.Body, []byte("invalid_compaction_summary")) != tc.want {
				t.Fatalf("unexpected result %s", result.Body)
			}
		})
	}
}

func TestGuardCapacityAndCancellation(t *testing.T) {
	now := time.Now()
	p := &codexTurnFoldPlugin{guard: &compactGuard{now: func() time.Time { return now }}, cfg: testConfig(), compactionGuardPrefix: "compact"}
	start := func(id string) bool {
		resp, err := p.InterceptRequestBeforeAuth(t.Context(), pluginapi.RequestInterceptRequest{
			RequestID: id, Model: "gpt-6.1-sol", Stream: true, Body: []byte(`{"input":[{"role":"user","content":"compact"}]}`),
		})
		if err != nil || (resp.Terminate && resp.StatusCode != 503) {
			t.Fatal("unexpected admission result")
		}
		return !resp.Terminate
	}
	for i := range maxGuardStreams {
		if !start(fmt.Sprint(i)) {
			t.Fatal("early rejection")
		}
	}
	if start("") || start("extra") || !start("0") {
		t.Fatal("invalid capacity accounting")
	}
	if err := p.HandleRequestComplete(t.Context(), pluginapi.RequestCompletion{RequestID: "0", Stream: true}); err != nil {
		t.Fatal(err)
	}
	if !start("extra") {
		t.Fatal("cancellation did not release capacity")
	}
	now = now.Add(maxGuardAge + time.Second)
	if !start("later") || len(p.guard.streams) != 1 {
		t.Fatal("stale reservation not reclaimed")
	}
}

func TestGuardConcurrentStreams(t *testing.T) {
	ctx := t.Context()
	p := &codexTurnFoldPlugin{guard: &compactGuard{}}
	for i := range maxGuardStreams {
		id := fmt.Sprint(i)
		if !p.guard.reserve(id) {
			t.Fatal("unexpected rejection")
		}
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			text := handoffFixture + id
			send := func(body []byte) pluginapi.StreamChunkInterceptResponse {
				r, err := p.InterceptStreamChunk(ctx, pluginapi.StreamChunkInterceptRequest{RequestID: id, Body: body})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			if !send(guardLine(map[string]string{"type": "response.output_text.delta", "delta": text})).DropChunk {
				t.Fatal("premature release")
			}
			last := send(completeFixture(messageFixture(text)))
			if !bytes.Contains(last.Body, []byte(text)) || !send([]byte("data: [DONE]")).DropChunk {
				t.Fatal("missing or repeated message")
			}
			if err := p.HandleRequestComplete(ctx, pluginapi.RequestCompletion{RequestID: id, Stream: true}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
