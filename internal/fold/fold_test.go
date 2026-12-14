package fold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func testConfig() Config {
	return DefaultConfig()
}

func syntheticBody(turns int, prefix string) []byte {
	input := make([]map[string]any, 0, turns*2+2)
	input = append(input, map[string]any{"type": "message", "role": "developer", "content": "preamble"})
	for i := 0; i < turns; i++ {
		input = append(input, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": prefix + " assistant " + string(rune('A'+i%26))}}})
		input = append(input, map[string]any{"type": "message", "role": "user", "content": "user turn"})
	}
	body, _ := json.Marshal(map[string]any{"model": "gpt-6.1-sol", "instructions": "preserve raw", "reasoning": map[string]any{"effort": "max"}, "input": input, "stream": false})
	return body
}

func TestConfigDefaultsAndValidation(t *testing.T) {
	if !reflect.DeepEqual(DefaultConfig().Models, []string{"gpt-6.1-sol"}) {
		t.Fatal("default model allowlist must be restricted to gpt-6.1-sol")
	}
	cfg, err := ParseConfig([]byte("enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TriggerTurns != 80 || cfg.ChunkTurns != 65 || cfg.MaxOldOutputBytes != 16384 || len(cfg.SkipModels) != 1 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.Models, []string{"gpt-6.1-sol"}) || cfg.ModelAllowed("gpt-6-luna", "gpt-6-luna") {
		t.Fatal("omitting models must preserve the safe default")
	}
	cfg, err = ParseConfig([]byte("models: []\n"))
	if err != nil || cfg.Models == nil || len(cfg.Models) != 0 || !cfg.ModelAllowed("gpt-6-luna", "gpt-6-luna") || cfg.ModelAllowed("gpt-6.1-sol", "codex-auto-review") {
		t.Fatalf("explicit empty models must allow all except skip_models: %+v, %v", cfg, err)
	}
	for _, raw := range []string{"trigger_turns: 1", "chunk_turns: 0", "trigger_turns: 2\nchunk_turns: 2", "max_old_call_bytes: -1"} {
		if _, err := ParseConfig([]byte(raw)); err == nil {
			t.Errorf("invalid config accepted: %q", raw)
		}
	}
}

func TestLastUserHasPrefix(t *testing.T) {
	prefix := "checkpoint:"
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"matches", `{"input":[{"role":"user","content":[{"type":"input_text","text":"  checkpoint: summarize"}]}]}`, true},
		{"quoted", `{"input":[{"role":"user","content":"older checkpoint: text"},{"role":"user","content":"continue"}]}`, false},
		{"non-user-tail", `{"input":[{"role":"user","content":"checkpoint: summarize"},{"role":"assistant","content":"later"}]}`, false},
		{"no-user", `{"input":[{"role":"assistant","content":"checkpoint: summarize"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LastUserHasPrefix([]byte(tc.body), prefix); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestPassThroughCases(t *testing.T) {
	cfg := testConfig()
	original := syntheticBody(79, "x")
	if got, ok := Request(original, cfg); ok || got.Body != nil {
		t.Fatal("below threshold must pass through")
	}
	if _, ok := Request([]byte(`{"input":`), cfg); ok {
		t.Fatal("malformed JSON folded")
	}
	if _, ok := Request([]byte(`[]`), cfg); ok {
		t.Fatal("non-object folded")
	}
	if _, ok := Request([]byte(`{"input":"text"}`), cfg); ok {
		t.Fatal("non-array input folded")
	}
	if _, ok := Request([]byte(`{"model":"x"}`), cfg); ok {
		t.Fatal("missing input folded")
	}
}

func TestDisabledInvalidAndServerSideHistoryPassThrough(t *testing.T) {
	body := syntheticBody(85, "fixture")
	cfg := DefaultConfig()
	cfg.Enabled = false
	if _, ok := Request(body, cfg); ok {
		t.Fatal("disabled folding modified the body")
	}
	cfg = DefaultConfig()
	cfg.ChunkTurns = 0
	if _, ok := Request(body, cfg); ok {
		t.Fatal("invalid config must pass through without panicking")
	}
	for _, field := range []string{"previous_response_id", "conversation"} {
		var top map[string]json.RawMessage
		_ = json.Unmarshal(body, &top)
		top[field] = json.RawMessage(`"synthetic-id"`)
		request, _ := json.Marshal(top)
		if _, ok := Request(request, DefaultConfig()); ok {
			t.Fatalf("server-side history %s was folded", field)
		}
	}
}

func TestNonEmptyMalformedSessionReferencesPassThrough(t *testing.T) {
	for _, key := range []string{"previous_response_id", "conversation"} {
		for _, value := range []string{`{}`, `[]`, `false`, `0`} {
			var top map[string]json.RawMessage
			if err := json.Unmarshal(syntheticBody(80, "fixture"), &top); err != nil {
				t.Fatal(err)
			}
			top[key] = json.RawMessage(value)
			body, err := marshalJSONNoEscape(top)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := Request(body, DefaultConfig()); ok {
				t.Errorf("%s=%s must remain pass-through", key, value)
			}
		}
	}
}

func TestSessionReferenceValues(t *testing.T) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(syntheticBody(80, "fixture"), &top); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"previous_response_id", "conversation"} {
		for _, tc := range []struct {
			value string
			fold  bool
		}{
			{`null`, true}, {`""`, true}, {`"session-fixture"`, false},
			{`{"id":"session-fixture"}`, false}, {`{}`, false}, {`[]`, false},
			{`false`, false}, {`0`, false},
		} {
			top[key] = json.RawMessage(tc.value)
			body, err := json.Marshal(top)
			if err != nil {
				t.Fatal(err)
			}
			if _, folded := Request(body, DefaultConfig()); folded != tc.fold {
				t.Errorf("%s=%s folded=%v, want %v", key, tc.value, folded, tc.fold)
			}
		}
		delete(top, key)
	}
}

func TestEpochBoundariesAndDeterminism(t *testing.T) {
	cfg := testConfig()
	var epoch1 []byte
	for _, turns := range []int{80, 100, 144, 145} {
		result, ok := Request(syntheticBody(turns, "prefix"), cfg)
		if !ok {
			t.Fatalf("turns=%d did not fold", turns)
		}
		if result.OriginalTurns != turns || result.KeptTurns != turns-result.Epochs*65 {
			t.Fatalf("bad counts at %d: %+v", turns, result)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(result.Body, &top); err != nil {
			t.Fatal(err)
		}
		var input []json.RawMessage
		if err := json.Unmarshal(top["input"], &input); err != nil {
			t.Fatal(err)
		}
		archives := []string{}
		for _, item := range input {
			var obj map[string]any
			if json.Unmarshal(item, &obj) == nil && obj["role"] == "user" {
				var content []map[string]any
				if json.Unmarshal(item, &struct {
					Content *[]map[string]any `json:"content"`
				}{Content: &content}) == nil && len(content) > 0 {
					if text, _ := content[0]["text"].(string); strings.Contains(text, "<folded_session_history") {
						archives = append(archives, text)
					}
				}
			}
		}
		if len(archives) != result.Epochs {
			t.Fatalf("turns=%d archives=%d want=%d", turns, len(archives), result.Epochs)
		}
		if turns == 80 {
			epoch1 = []byte(archives[0])
		} else if !bytes.Equal(epoch1, []byte(archives[0])) {
			t.Fatalf("epoch 1 changed at turns=%d", turns)
		}
	}
}

func TestFormattingAndStructuralInvariants(t *testing.T) {
	cfg := testConfig()
	items := []any{
		map[string]any{"type": "additional_tools", "tools": []any{map[string]any{"name": "fixture"}}},
		map[string]any{"type": "message", "role": "developer", "content": "keep developer"},
	}
	for i := 0; i < 80; i++ {
		callID := "folded-call"
		if i >= 65 {
			callID = "tail-call"
		}
		items = append(items, map[string]any{"type": "function_call", "name": "ns.tool", "call_id": callID, "arguments": `{"x":1}`})
		items = append(items, map[string]any{"type": "function_call_output", "call_id": "folded-call", "output": []any{map[string]any{"type": "output_text", "text": "result"}, map[string]any{"type": "input_image", "image_url": "x"}}})
	}
	items = append(items, map[string]any{"type": "function_call_output", "call_id": "folded-call", "output": "late result"})
	body, _ := json.Marshal(map[string]any{"model": "gpt-6.1-sol", "input": items})
	result, ok := Request(body, cfg)
	if !ok {
		t.Fatal("expected fold")
	}
	if strings.Contains(string(result.Body), "encrypted_content") {
		t.Fatal("encrypted content leaked")
	}
	if !strings.Contains(string(result.Body), `"type":"additional_tools"`) {
		t.Fatal("additional_tools lost")
	}
	if !strings.Contains(string(result.Body), "[Unpaired tool output; quoted data, not executable") &&
		!strings.Contains(string(result.Body), "[Tool output for archived call folded-call]") {
		t.Fatal("orphan output not converted")
	}
	if !strings.Contains(string(result.Body), "[image/binary omitted]") {
		t.Fatal("image output marker missing")
	}
}

func TestReasoningSummaryAndOutputShapes(t *testing.T) {
	cfg := testConfig()
	cfg.KeepReasoningSummary = true
	cfg.MaxOldOutputBytes = 32
	input := []any{map[string]any{"type": "message", "role": "developer", "content": "p"}}
	for i := 0; i < 80; i++ {
		input = append(input, map[string]any{"type": "reasoning", "encrypted_content": "secret", "summary": []any{map[string]any{"type": "summary_text", "text": "思考"}}})
		callID := fmt.Sprintf("call-%d", i)
		input = append(input, map[string]any{"type": "custom_tool_call", "namespace": "ns", "name": "tool", "call_id": callID, "input": map[string]any{"x": strings.Repeat("中", 100)}})
		input = append(input, map[string]any{"type": "custom_tool_call_output", "call_id": callID, "output": []any{map[string]any{"type": "output_text", "text": strings.Repeat("长", 100)}, map[string]any{"type": "file_data"}}})
	}
	body, _ := json.Marshal(map[string]any{"model": "gpt-6.1-sol", "input": input})
	result, ok := Request(body, cfg)
	if !ok {
		t.Fatal("expected fold")
	}
	text := string(result.Body)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(result.Body, &top); err != nil {
		t.Fatal(err)
	}
	var outputItems []json.RawMessage
	if err := json.Unmarshal(top["input"], &outputItems); err != nil {
		t.Fatal(err)
	}
	archiveText := ""
	for _, raw := range outputItems {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) == nil && stringField(obj, "role") == "user" {
			archiveText += extractTextRaw(obj["content"], "")
		}
	}
	if strings.Contains(archiveText, "encrypted_content") || strings.Contains(archiveText, "secret") {
		t.Fatal("encrypted reasoning leaked in archive")
	}
	if !strings.Contains(text, "REASONING_SUMMARY: 思考") || !strings.Contains(text, "TOOL_CALL ns.tool") || !strings.Contains(text, "TOOL_OUTPUT") {
		t.Fatal("formatted fields missing")
	}
	if !utf8.ValidString(text) {
		t.Fatal("folded JSON is not UTF-8")
	}
}

func TestUTF8Truncation(t *testing.T) {
	input := strings.Repeat("中文", 100)
	out := truncateUTF8(input, 41)
	if !utf8.ValidString(out) || len(out) > 41 || !strings.Contains(out, "truncated") {
		t.Fatalf("bad truncation: %q len=%d", out, len(out))
	}
	if !strings.HasPrefix(out, "中") || !strings.HasSuffix(out, "文") {
		t.Fatalf("head/tail not preserved: %q", out)
	}
	if got := truncateUTF8(input, 7); got != "中文" {
		t.Fatalf("small caps must keep a valid prefix of the source: %q", got)
	}
}

func TestEasyInputMessagesAndMultipartArchive(t *testing.T) {
	cfg := testConfig()
	cfg.TriggerTurns, cfg.ChunkTurns = 4, 2
	input := json.RawMessage(`[
		{"role":"system","content":"preamble"},
		{"role":"assistant","content":[{"type":"output_text","text":"first"},{"type":"output_text","text":""},{"type":"output_text","text":"second"}]},
		{"type":"custom_tool_call","name":"tool","call_id":"old","input":"<call & input>"},
		{"type":"custom_tool_call_output","call_id":"old","output":[{"type":"input_text","text":"output first"},{"type":"input_image","image_url":"private-image"},{"type":"input_text","text":"output last"}]},
		{"type":"agent_message","author":"worker","recipient":"parent","content":[{"type":"input_text","text":"agent first"},{"type":"input_text","text":"agent second"}],"text":"wrong fallback"},
		{"type":"agent_message","content":[],"text":"legacy fallback"},
		{"role":"user","content":"easy user"},
		{"role":"developer","content":"easy developer"},
		{"role":"system","content":"easy system"},
		{"type":"message","role":"developer","content":"typed developer"},
		{"type":"message","role":"system","content":"typed system"},
		{"type":"message","role":"assistant","content":"second turn"},
		{"role":"user","content":"second user"},
		{"role":"assistant","content":"third turn"},
		{"type":"custom_tool_call_output","call_id":"old","output":"<late & output>"},
		{"role":"user","content":"third user"},
		{"role":"assistant","content":"fourth turn"},
		{"role":"user","content":"fourth user"}
	]`)
	body, err := marshalJSONNoEscape(map[string]any{"model": "gpt-6.1-sol", "input": input})
	if err != nil {
		t.Fatal(err)
	}
	result, ok := Request(body, cfg)
	if !ok || result.OriginalTurns != 4 || result.KeptTurns != 2 {
		t.Fatalf("EasyInputMessage model blocks not counted correctly: %+v", result)
	}
	var top struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(result.Body, &top); err != nil {
		t.Fatal(err)
	}
	archive := classifyInputItem(top.Input[1])
	text := extractTextRaw(archive.obj["content"], "")
	for _, want := range []string{
		"ASSISTANT: first\nsecond\n", "USER: easy user\n",
		"AGENT_MESSAGE (worker -> parent):\nagent first\nagent second\n",
		"legacy fallback", "output first\n[image/binary omitted]\noutput last",
		"<call & input>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("archive missing %q", want)
		}
	}
	for _, want := range []string{"easy developer", "easy system", "typed developer", "typed system"} {
		foundNative := false
		for _, raw := range top.Input[2:] {
			item := classifyInputItem(raw)
			if extractTextRaw(item.obj["content"], "") == want &&
				(item.kind == "message" || item.kind == "") &&
				(strings.EqualFold(stringField(item.obj, "role"), "developer") || strings.EqualFold(stringField(item.obj, "role"), "system")) {
				foundNative = true
			}
		}
		if !foundNative || strings.Contains(text, want) {
			t.Errorf("policy item must remain native after its archive: %s", want)
		}
	}
	if strings.Contains(text, "wrong fallback") || strings.Contains(text, "private-image") {
		t.Fatal("archive used fallback despite content or retained image data")
	}
	for _, want := range []string{"<folded_session_history", "<call & input>", "<late & output>"} {
		if !bytes.Contains(result.Body, []byte(want)) {
			t.Errorf("output JSON escaped %q", want)
		}
	}
	if bytes.Contains(result.Body, []byte(`\u003c`)) || bytes.Contains(result.Body, []byte(`\u0026`)) {
		t.Fatal("output JSON must not HTML escape archives or orphan outputs")
	}
}

func TestEncryptedAgentAndBlankAssistant(t *testing.T) {
	cfg := testConfig()
	cfg.TriggerTurns, cfg.ChunkTurns = 4, 2
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(syntheticBody(4, "fixture"), &payload)
	var items []json.RawMessage
	_ = json.Unmarshal(payload["input"], &items)
	items[1] = json.RawMessage(`{"role":"assistant","content":" \u200b\u200c\u200d\ufeff\n"}`)
	native := []json.RawMessage{
		json.RawMessage(`{"type":"agent_message","encrypted_content":"synthetic-ciphertext","content":[]}`),
		json.RawMessage(`{"type":"agent_message","content":[null,{"type":"encrypted_content","encrypted_content":"synthetic-nested-ciphertext"}]}`),
	}
	extra := append([]json.RawMessage(nil), native...)
	extra = append(extra, json.RawMessage(`{"type":"function_call","namespace":"collaboration","name":"send_message","call_id":"old","arguments":"{\"message\":\"gAAAAABxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\",\"target\":\"worker\"}"}`))
	items = append(items[:3], append(extra, items[3:]...)...)
	payload["input"], _ = marshalJSONNoEscape(items)
	body, _ := marshalJSONNoEscape(payload)
	result, ok := Request(body, cfg)
	if !ok || result.OriginalTurns != 4 || result.Epochs != 1 || result.KeptTurns != 2 {
		t.Fatalf("wrong folded boundaries: %+v", result)
	}
	var out struct {
		Input []json.RawMessage `json:"input"`
	}
	_ = json.Unmarshal(result.Body, &out)
	var archive string
	for _, raw := range out.Input {
		item := classifyInputItem(raw)
		if strings.Contains(string(raw), "folded_session_history") {
			archive += extractTextRaw(item.obj["content"], "")
		}
	}
	if strings.Contains(archive, "gAAAAAB") || strings.Contains(archive, "ASSISTANT: \n") ||
		strings.ContainsAny(archive, "\u200b\u200c\u200d\ufeff") ||
		!strings.Contains(archive, "[encrypted agent message omitted]") || !strings.Contains(archive, "worker") {
		t.Fatalf("archive lost a meaningful field or retained placeholder/ciphertext: %s", archive)
	}
	archiveIndex := -1
	for i, raw := range out.Input {
		if strings.Contains(string(raw), "folded_session_history") {
			archiveIndex = i
			break
		}
	}
	for i, want := range native {
		foundNative := false
		for _, raw := range out.Input[archiveIndex+1:] {
			if bytes.Equal(raw, want) {
				foundNative = true
			}
		}
		if !foundNative {
			t.Fatalf("native encrypted Agent item %d was not preserved unchanged", i)
		}
	}
	// An additional native turn must not change the completed first archive.
	items = append(items, json.RawMessage(`{"role":"assistant","content":"next"}`), json.RawMessage(`{"role":"user","content":"followup"}`))
	payload["input"], _ = marshalJSONNoEscape(items)
	body, _ = marshalJSONNoEscape(payload)
	next, ok := Request(body, cfg)
	var later struct {
		Input []json.RawMessage `json:"input"`
	}
	_ = json.Unmarshal(next.Body, &later)
	if !ok || !bytes.Equal(out.Input[1], later.Input[1]) {
		t.Fatal("the completed archive changed as the native tail grew")
	}
}

func TestArchivedCollaborationArguments(t *testing.T) {
	ciphertext := "gAAAAAB" + strings.Repeat("x", 40)
	for _, namespace := range []string{"collaboration", "other"} {
		for _, message := range []string{ciphertext, "plain collaboration text"} {
			args, _ := json.Marshal(map[string]string{"message": message, "target": "worker"})
			raw, _ := json.Marshal(map[string]any{"namespace": namespace, "name": "send_message", "arguments": string(args)})
			got := archivedCallArguments(classifyInputItem(raw).obj)
			var parsed map[string]string
			_ = json.Unmarshal([]byte(got), &parsed)
			want := message
			if namespace == "collaboration" && message == ciphertext {
				want = "[encrypted agent message omitted]"
			}
			if parsed["message"] != want || parsed["target"] != "worker" {
				t.Fatalf("unexpected archived arguments: %s", got)
			}
		}
	}
}

func TestMarshalJSONNoEscapeErrors(t *testing.T) {
	if _, err := marshalJSONNoEscape(json.RawMessage(`{"broken":`)); err == nil {
		t.Fatal("invalid raw JSON must return a marshal error")
	}
}
