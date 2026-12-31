//go:build cgo

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	// Bound one unfinished SSE line, not the sum of all event envelopes.
	maxGuardBytes   = 1 << 20
	maxHandoffBytes = 256 << 10
	maxGuardStreams = 8
	maxGuardAge     = time.Hour
)

type compactStream struct {
	mu                      sync.Mutex
	buffer                  []byte
	started                 time.Time
	finished                bool
	header                  bool
	wire                    int64
	finalSize               int
	delta, done, part, item textDigest
	invalid                 string
}

// The authoritative text is in response.completed. Compare every observed
// representation without retaining the individual events or their plaintext.
type textDigest struct {
	h    hash.Hash
	size int
}

func (d *textDigest) write(text string) bool {
	if len(text) > maxHandoffBytes-d.size {
		return false
	}
	if d.h == nil {
		d.h = sha256.New()
	}
	d.size += len(text)
	d.h.Write([]byte(text))
	return true
}

func (d *textDigest) matches(size int, sum [sha256.Size]byte) bool {
	return d.h == nil || (d.size == size && bytes.Equal(d.h.Sum(nil), sum[:]))
}

// Only compaction streams are buffered. Ordinary SSE keeps its first-token
// latency and byte-for-byte content. Maps never retain request bodies.
type compactGuard struct {
	mu      sync.Mutex
	streams map[string]*compactStream
	now     func() time.Time
}

var (
	_ pluginapi.ResponseInterceptor    = (*codexTurnFoldPlugin)(nil)
	_ pluginapi.StreamChunkInterceptor = (*codexTurnFoldPlugin)(nil)
	_ pluginapi.RequestLifecyclePlugin = (*codexTurnFoldPlugin)(nil)
)

func rejectCompactionGuardCapacity() pluginapi.RequestInterceptResponse {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]string{
			"type":    "compaction_guard_capacity",
			"code":    "compaction_guard_capacity",
			"message": "Local compaction guard is at capacity; original history is unchanged.",
		},
	})
	return pluginapi.RequestInterceptResponse{
		Terminate:       true,
		StatusCode:      http.StatusServiceUnavailable,
		ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
		ResponseBody:    body,
	}
}

// Reserve at the same stage as folding.
// Reserve JSON and SSE requests alike, without retaining a copy of the input.
func (g *compactGuard) reserve(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == "" {
		return false
	}
	if g.streams == nil {
		g.streams = make(map[string]*compactStream)
	}
	now := g.timeNow()
	g.reclaimExpired(now)
	if g.streams[id] != nil {
		return true
	}
	if len(g.streams) >= maxGuardStreams {
		return false
	}
	g.streams[id] = &compactStream{started: now}
	return true
}

// The map lock protects membership only. Parsing one stream never holds up
// another stream or a host callback for an unrelated request.
func (g *compactGuard) lookup(id string) *compactStream {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.streams[id]
}

func (g *compactGuard) timeNow() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// Called with mu held. Completion (including cancellation) is the normal
// cleanup path; only a full tracker invokes this defensive one-hour fallback.
func (g *compactGuard) reclaimExpired(now time.Time) {
	if len(g.streams) < maxGuardStreams {
		return
	}
	for id, state := range g.streams {
		if now.Sub(state.started) > maxGuardAge {
			delete(g.streams, id)
		}
	}
}

func handoffIssue(text string) string {
	if len(text) > maxHandoffBytes {
		return "text_limit"
	}
	if i := strings.Index(text, "assist with your own analysis:"); i >= 0 {
		text = text[i+len("assist with your own analysis:"):]
	}
	visible := 0
	for _, r := range text {
		if !unicode.IsSpace(r) && !unicode.Is(unicode.Cf, r) {
			visible++
		}
	}
	if visible < 160 {
		return "short_or_empty"
	}
	lower := strings.ToLower(text)
	words, letters := make(map[string]bool), make(map[rune]bool)
	for _, word := range strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		words[word] = true
		for _, r := range word {
			letters[r] = true
			if len(letters) >= 45 {
				break
			}
		}
		if len(words) >= 24 || len(letters) >= 45 {
			break
		}
	}
	if len(words) < 24 && len(letters) < 45 {
		return "repetitive"
	}
	matched, coreMatched := 0, 0
	for i, group := range [][]string{
		{"goal", "objective", "目标", "任务"},
		{"completed", "progress", "完成", "状态", "state"},
		{"remaining", "next", "todo", "剩余", "下一步", "待办"},
		{"test", "validation", "验证", "evidence", "结果", "verif", "check", "finding", "conclusion", "decision", "audit", "核对", "核查", "核验", "结论", "发现", "审查"},
	} {
		hit := false
		for _, word := range group {
			if strings.Contains(lower, word) {
				hit = true
				break
			}
		}
		if hit {
			matched++
			if i < 3 {
				coreMatched++
			}
		}
	}
	if matched == 4 || (coreMatched == 3 && visible >= 600) {
		return ""
	}
	return "missing_section"
}

// Both item.done and the terminal output use the same concatenation rules.
// Do not insert a newline between parts that was never in the delta stream.
func assistantText(raw []byte) (text string, message bool, issue string) {
	var item struct {
		Type, Role, Status string
		Content            json.RawMessage
	}
	if json.Unmarshal(raw, &item) != nil {
		return "", false, "malformed_item"
	}
	if item.Type == "reasoning" {
		return "", false, ""
	}
	if item.Type != "message" || item.Role != "assistant" || (item.Status != "" && item.Status != "completed") {
		return "", false, "unexpected_item"
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(item.Content, &parts) != nil || len(parts) == 0 {
		return "", false, "malformed_content"
	}
	var b strings.Builder
	for _, part := range parts {
		if part.Type != "output_text" {
			return "", false, "unexpected_part"
		}
		if b.Len()+len(part.Text) > maxHandoffBytes {
			return "", false, "text_limit"
		}
		b.WriteString(part.Text)
	}
	return b.String(), true, ""
}

type handoff struct {
	text      string
	lastItem  json.RawMessage
	lastIndex int
}

func checkResponse(body []byte) (handoff, string) {
	var response struct {
		Status string
		Error  json.RawMessage
		Output []json.RawMessage
	}
	var result handoff
	if !utf8.Valid(body) || json.Unmarshal(body, &response) != nil {
		return result, "malformed_response"
	}
	if response.Status != "completed" || (len(response.Error) != 0 && !bytes.Equal(response.Error, []byte("null"))) {
		return result, "upstream_not_completed"
	}
	var b strings.Builder
	var lastText string
	for index, raw := range response.Output {
		text, message, issue := assistantText(raw)
		if issue != "" {
			return result, issue
		}
		if message {
			if b.Len()+len(text) > maxHandoffBytes {
				return result, "text_limit"
			}
			result.lastItem, result.lastIndex, lastText = raw, index, text
			b.WriteString(text)
		}
	}
	result.text = b.String()
	// Codex commits the last assistant message. Earlier status messages must
	// not be able to make a trailing blank or status-only handoff look valid.
	return result, handoffIssue(lastText)
}

func logGuard(ctx context.Context, reason string, wire int64, size int) {
	level := logLevelWarn
	if reason == "accepted" {
		level = logLevelInfo
	}
	pluginLog(ctx, level, fmt.Sprintf("codex-turn-fold compaction reason=%s wire_bytes=%d text_bytes=%d", reason, wire, size), nil)
}

func (p *codexTurnFoldPlugin) InterceptResponse(ctx context.Context, req pluginapi.ResponseInterceptRequest) (pluginapi.ResponseInterceptResponse, error) {
	if p.guard.lookup(req.RequestID) == nil {
		return pluginapi.ResponseInterceptResponse{}, nil
	}
	h, issue := checkResponse(req.Body)
	if issue == "" {
		logGuard(ctx, "accepted", int64(len(req.Body)), len(h.text))
		return pluginapi.ResponseInterceptResponse{}, nil
	}
	logGuard(ctx, issue, int64(len(req.Body)), len(h.text))
	body := []byte(fmt.Sprintf(
		`{"error":{"type":"invalid_compaction_summary","code":"invalid_compaction_summary","message":"Compaction rejected (%s). Original history retained."},"status":"failed","output":[]}`, issue))
	return pluginapi.ResponseInterceptResponse{Body: body, ClearHeaders: guardHeaders()}, nil
}

func guardFailure(reason string) []byte {
	// Reasons are internal constants. Never forward upstream error strings.
	return []byte(fmt.Sprintf("event: error\ndata: {\"type\":\"error\",\"code\":\"invalid_compaction_summary\",\"message\":\"Compaction rejected (%s). Original history retained.\"}\n\n", reason))
}

func (s *compactStream) finish(ctx context.Context, reason string, body []byte) pluginapi.StreamChunkInterceptResponse {
	if reason != "" {
		body = guardFailure(reason)
	} else {
		reason = "accepted"
	}
	logGuard(ctx, reason, s.wire, max(s.delta.size, s.finalSize))
	s.finished = true
	s.buffer = nil
	return pluginapi.StreamChunkInterceptResponse{Body: body}
}

// Codex collects assistant messages from output_item.done. A bare
// response.completed can commit an empty checkpoint even with valid output.
// Emit the verified final message and keep the original terminal response,
// including its usage and ID. No intermediate text reaches the client.
func (s *compactStream) terminal(data, response, tail []byte) ([]byte, string) {
	if s.invalid != "" {
		return nil, s.invalid
	}
	if !validTerminalTail(tail) {
		return nil, "trailing_data"
	}
	h, issue := checkResponse(response)
	s.finalSize = len(h.text)
	if issue != "" {
		return nil, issue
	}
	sum := sha256.Sum256([]byte(h.text))
	for _, check := range []struct {
		digest *textDigest
		reason string
	}{
		{&s.delta, "delta_mismatch"}, {&s.done, "done_mismatch"},
		{&s.part, "part_mismatch"}, {&s.item, "item_mismatch"},
	} {
		if !check.digest.matches(len(h.text), sum) {
			return nil, check.reason
		}
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":%d,\"item\":", h.lastIndex)
	out.Write(h.lastItem)
	out.WriteString("}\n\nevent: response.completed\ndata: ")
	out.Write(data)
	out.WriteString("\n\n")
	return out.Bytes(), ""
}

type guardEvent struct {
	Type                 string
	Response, Item, Part json.RawMessage
	Delta, Text          string
}

func (s *compactStream) record(event guardEvent) string {
	switch event.Type {
	case "response.output_text.delta":
		if !s.delta.write(event.Delta) {
			return "text_limit"
		}
	case "response.output_text.done":
		if !s.done.write(event.Text) {
			return "text_limit"
		}
	case "response.content_part.done":
		var part struct{ Type, Text string }
		if json.Unmarshal(event.Part, &part) != nil || part.Type != "output_text" {
			return "unexpected_part"
		}
		if !s.part.write(part.Text) {
			return "text_limit"
		}
	case "response.output_item.done":
		text, message, issue := assistantText(event.Item)
		if issue != "" {
			return issue
		}
		if message && !s.item.write(text) {
			return "text_limit"
		}
	}
	return ""
}

func (s *compactStream) consume(ctx context.Context, chunk []byte) pluginapi.StreamChunkInterceptResponse {
	s.wire += int64(len(chunk))
	for len(chunk) > 0 {
		line, tail, complete := bytes.Cut(chunk, []byte{'\n'})
		if s.header {
			// A split event/comment line may continue here, or a native
			// executor may already be sending the next data line.
			s.header = false
			if !bytes.HasPrefix(line, []byte("data:")) && !bytes.HasPrefix(line, []byte("{")) && !bytes.HasPrefix(line, []byte("event:")) {
				s.header = !complete
				chunk = tail
				continue
			}
		}
		if len(line) > maxGuardBytes-len(s.buffer) {
			return s.finish(ctx, "line_limit", nil)
		}
		if len(s.buffer) > 0 {
			s.buffer = append(s.buffer, line...)
			line = s.buffer
		}
		if !complete {
			// The native executor omits newlines. Other executors can split
			// frames across callbacks, even in the middle of a UTF-8 rune.
			trimmed := bytes.TrimSpace(line)
			data := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
			if bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte(":")) {
				s.buffer = nil
				s.header = true
				break
			}
			if !bytes.Equal(data, []byte("[DONE]")) && (!bytes.HasSuffix(data, []byte("}")) || !json.Valid(data)) {
				if len(s.buffer) == 0 {
					s.buffer = bytes.Clone(line)
				}
				break
			}
		}
		s.buffer = nil
		chunk = tail
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == ':' || bytes.HasPrefix(line, []byte("event:")) {
			continue
		}
		data := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if bytes.Equal(data, []byte("[DONE]")) {
			return s.finish(ctx, "early_done", nil)
		}
		var event guardEvent
		if !utf8.Valid(data) || json.Unmarshal(data, &event) != nil || event.Type == "" {
			s.invalid = "malformed_event"
			continue
		}
		switch event.Type {
		case "response.failed":
			return s.finish(ctx, "upstream_failed", nil)
		case "response.incomplete":
			return s.finish(ctx, "upstream_incomplete", nil)
		case "error":
			return s.finish(ctx, "upstream_error", nil)
		case "response.completed":
			body, reason := s.terminal(data, event.Response, tail)
			return s.finish(ctx, reason, body)
		default:
			if s.invalid == "" {
				s.invalid = s.record(event)
				if s.invalid == "text_limit" {
					return s.finish(ctx, s.invalid, nil)
				}
			}
		}
	}
	return pluginapi.StreamChunkInterceptResponse{DropChunk: true}
}

func (p *codexTurnFoldPlugin) InterceptStreamChunk(ctx context.Context, req pluginapi.StreamChunkInterceptRequest) (pluginapi.StreamChunkInterceptResponse, error) {
	state := p.guard.lookup(req.RequestID)
	if state == nil {
		return pluginapi.StreamChunkInterceptResponse{}, nil
	}
	if req.ChunkIndex == pluginapi.StreamChunkHeaderInitIndex {
		return pluginapi.StreamChunkInterceptResponse{ClearHeaders: guardHeaders()}, nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.finished {
		return pluginapi.StreamChunkInterceptResponse{DropChunk: true}, nil
	}
	return state.consume(ctx, req.Body), nil
}

func guardHeaders() []string {
	return []string{"Content-Length", "Content-MD5", "Digest", "Content-Digest", "Repr-Digest"}
}

func validTerminalTail(tail []byte) bool {
	for _, line := range bytes.Split(tail, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) && bytes.Equal(bytes.TrimSpace(line[5:]), []byte("[DONE]")) {
			continue
		}
		return false
	}
	return true
}

func (p *codexTurnFoldPlugin) HandleRequestComplete(ctx context.Context, req pluginapi.RequestCompletion) error {
	p.slots.release(req.RequestID)
	g := p.guard
	if g == nil {
		return nil
	}
	g.mu.Lock()
	state := g.streams[req.RequestID]
	delete(g.streams, req.RequestID)
	g.mu.Unlock()
	if state != nil && req.Stream {
		state.mu.Lock()
		defer state.mu.Unlock()
		if !state.finished {
			logGuard(ctx, "missing_terminal", state.wire, state.delta.size)
		}
	}
	return nil
}
