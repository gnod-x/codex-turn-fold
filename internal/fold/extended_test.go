package fold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func pairFixture(kind, id string, output bool) map[string]any {
	if output {
		if kind == "tool_search_call" {
			kind = "tool_search_output"
		} else {
			kind += "_output"
		}
		return map[string]any{"type": kind, "call_id": id, "output": "result-" + id}
	}
	return map[string]any{"type": kind, "call_id": id, "action": map[string]any{"commands": []any{"fixture-command"}}}
}

func assertCompleteNativePairs(t *testing.T, body []byte) {
	t.Helper()
	var payload struct{ Input []json.RawMessage }
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	calls, outputs := map[string]int{}, map[string]int{}
	for _, raw := range payload.Input {
		item := classifyInputItem(raw)
		if _, output, ok := pairKind(item.kind); ok {
			id := pairingID(item)
			if output {
				outputs[id]++
			} else {
				calls[id]++
			}
		}
	}
	for id := range calls {
		if outputs[id] == 0 {
			t.Fatal("native call missing output")
		}
	}
	for id := range outputs {
		if calls[id] == 0 {
			t.Fatal("native output missing call")
		}
	}
}

func TestExtendedPairsPreserveBothSidesAcrossAllBoundaries(t *testing.T) {
	kinds := []string{"tool_search_call", "local_shell_call", "shell_call", "apply_patch_call", "computer_call", "future_tool_call"}
	for _, kind := range kinds {
		for _, scenario := range []string{"same_epoch", "tail", "epoch", "directive", "reverse", "missing_call", "missing_output", "prefix"} {
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				var payload map[string]any
				_ = json.Unmarshal(syntheticBody(145, "pairs"), &payload)
				items := payload["input"].([]any)
				var rebuilt []any
				if scenario == "prefix" {
					rebuilt = append(rebuilt, pairFixture(kind, "pair", true))
				}
				for i, item := range items {
					// syntheticBody alternates model and user messages.
					if i == 1 && scenario != "missing_call" {
						rebuilt = append(rebuilt, pairFixture(kind, "pair", false))
					}
					if i == 2 && scenario == "directive" {
						rebuilt = append(rebuilt, map[string]any{"role": "developer", "content": "native directive"})
					}
					outputIndex := 2
					if scenario == "tail" {
						outputIndex = 280
					} else if scenario == "epoch" {
						outputIndex = 160
					}
					if i == outputIndex && scenario != "missing_output" && scenario != "prefix" {
						rebuilt = append(rebuilt, pairFixture(kind, "pair", true))
					}
					rebuilt = append(rebuilt, item)
				}
				if scenario == "reverse" {
					// A malformed ordering must not leave a protocol orphan.
					rebuilt[1], rebuilt[3] = rebuilt[3], rebuilt[1]
				}
				payload["input"] = rebuilt
				raw, _ := json.Marshal(payload)
				result, ok := Request(raw, DefaultConfig())
				if !ok {
					t.Fatal("not folded")
				}
				assertCompleteNativePairs(t, result.Body)
				if scenario == "missing_call" || scenario == "missing_output" {
					if !bytes.Contains(result.Body, []byte("Unpaired tool history")) {
						t.Fatal("unmatched evidence lost")
					}
				} else if !bytes.Contains(result.Body, []byte("pair")) || !bytes.Contains(result.Body, []byte("result-pair")) {
					t.Fatal("pair evidence lost")
				}
				again, _ := Request(raw, DefaultConfig())
				if !bytes.Equal(result.Body, again.Body) {
					t.Fatal("pair protection is nondeterministic")
				}
			})
		}
	}
}

func TestExtendedPairsWithOverlappingCallsAndNativeInstruction(t *testing.T) {
	items := []any{pairFixture("shell_call", "a", false), map[string]any{"role": "user", "content": "one"},
		pairFixture("apply_patch_call", "b", false), map[string]any{"role": "developer", "content": "keep position"},
		pairFixture("shell_call", "a", true), pairFixture("apply_patch_call", "b", true)}
	for i := 0; i < 85; i++ {
		items = append(items, map[string]any{"role": "assistant", "content": fmt.Sprint(i)}, map[string]any{"role": "user", "content": "next"})
	}
	raw, _ := json.Marshal(map[string]any{"input": items})
	result, ok := Request(raw, DefaultConfig())
	if !ok {
		t.Fatal("not folded")
	}
	assertCompleteNativePairs(t, result.Body)
	text := string(result.Body)
	if strings.Index(text, "keep position") < strings.Index(text, `"call_id":"b"`) {
		t.Fatal("native instruction reordered")
	}
}

func TestExtendedPairsLeavePendingNativeToolCallsUnchanged(t *testing.T) {
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(syntheticBody(85, "pending"), &payload); err != nil {
		t.Fatal(err)
	}
	call, _ := json.Marshal(pairFixture("shell_call", "completed", false))
	output, _ := json.Marshal(pairFixture("shell_call", "completed", true))
	payload.Input[1], payload.Input[2] = call, output
	pending := []json.RawMessage{
		json.RawMessage(`{"type":"function_call","name":"fixture","call_id":"pending-function","arguments":"{}"}`),
		json.RawMessage(`{"type":"shell_call","call_id":"pending-shell","action":{"commands":["printf fixture"]}}`),
	}
	payload.Input = append(payload.Input, pending...)
	body, _ := json.Marshal(payload)
	result, ok := Request(body, DefaultConfig())
	var folded struct{ Input []json.RawMessage }
	if !ok || json.Unmarshal(result.Body, &folded) != nil || len(folded.Input) < len(pending) {
		t.Fatal("expected folded history")
	}
	for i, raw := range folded.Input[len(folded.Input)-len(pending):] {
		if !bytes.Equal(raw, pending[i]) {
			t.Fatalf("folding changed a pending tool call in the native tail: got=%s want=%s",
				raw, pending[i])
		}
	}
}

func TestExtendedPairIDsAreScopedToToolFamily(t *testing.T) {
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(syntheticBody(85, "family-id"), &payload); err != nil {
		t.Fatal(err)
	}
	payload.Input[1] = json.RawMessage(`{"type":"function_call","name":"fixture","call_id":"shared","arguments":"{}"}`)
	payload.Input = append(payload.Input,
		json.RawMessage(`{"type":"custom_tool_call_output","call_id":"shared","output":"wrong-family"}`),
		json.RawMessage(`{"type":"shell_call","call_id":"valid-shell","action":{"commands":["printf fixture"]}}`),
		json.RawMessage(`{"type":"shell_call_output","call_id":"valid-shell","output":"done"}`),
	)
	body, _ := json.Marshal(map[string]any{"input": payload.Input})
	result, ok := Request(body, DefaultConfig())
	if !ok {
		t.Fatal("expected folded history")
	}
	if bytes.Contains(result.Body, []byte(`"type":"function_call"`)) ||
		bytes.Contains(result.Body, []byte(`"type":"custom_tool_call_output"`)) {
		t.Fatal("cross-family ID collision must not create a native executable pair")
	}
	if !bytes.Contains(result.Body, []byte("TOOL_CALL fixture (call_id=shared)")) {
		t.Fatal("cross-family call must be archived as quoted text")
	}
}

func TestLocalShellOfficialOutputIDAndModelBlockCounting(t *testing.T) {
	call := classifyInputItem(json.RawMessage(`{"type":"local_shell_call","call_id":"local","action":{"command":["true"]}}`))
	output := classifyInputItem(json.RawMessage(`{"type":"local_shell_call_output","id":"local","output":"done"}`))
	if pairingID(call) != pairingID(output) {
		t.Fatal("official local shell output identity not paired")
	}
	for _, kind := range []string{"shell_call", "apply_patch_call", "tool_search_call", "future_call"} {
		raw, _ := json.Marshal(pairFixture(kind, "id", false))
		if !classifyInputItem(raw).isModel {
			t.Fatal("new call not counted as model output")
		}
		raw, _ = json.Marshal(pairFixture(kind, "id", true))
		if classifyInputItem(raw).isModel {
			t.Fatal("tool result counted as model output")
		}
	}
}

func TestOneWayToolsNeverEnterPairProtection(t *testing.T) {
	for _, kind := range []string{"web_search_call", "mcp_call", "file_search_call", "code_interpreter_call", "image_generation_call"} {
		for _, withID := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/id=%t", kind, withID), func(t *testing.T) {
				obj := map[string]any{"type": kind, "id": "server-item", "status": "completed"}
				if withID {
					obj["call_id"] = "same-id"
				}
				raw, _ := json.Marshal(obj)
				item := classifyInputItem(raw)
				if _, _, paired := pairKind(kind); paired || pairingID(item) != "" || hasExtendedPairs([]inputItem{item}) {
					t.Fatal("server call interpreted as a pair")
				}
				// An actual pair turns protection on. Include a server item in
				// the archive and another in the native tail with the same ID.
				var payload struct {
					Input []any `json:"input"`
				}
				if err := json.Unmarshal(syntheticBody(85, "server"), &payload); err != nil {
					t.Fatal(err)
				}
				payload.Input[2] = obj
				payload.Input = append(payload.Input, pairFixture("shell_call", "same-id", false),
					pairFixture("shell_call", "same-id", true), obj)
				body, _ := json.Marshal(payload)
				result, ok := Request(body, DefaultConfig())
				if !ok || !bytes.Contains(result.Body, []byte(kind+": ")) ||
					bytes.Contains(result.Body, []byte("TOOL_CALL "+kind)) ||
					bytes.Contains(result.Body, []byte("Unpaired tool history")) {
					t.Fatal("server item was lost or rewritten as a client call")
				}
				var folded struct{ Input []json.RawMessage }
				if err := json.Unmarshal(result.Body, &folded); err != nil || !bytes.Equal(folded.Input[len(folded.Input)-1], raw) {
					t.Fatal("native server item changed")
				}
			})
		}
	}
}

func TestExtendedPairsRequireIdentity(t *testing.T) {
	for _, raw := range []string{
		`{"type":"shell_call","id":"different-field"}`,
		`{"type":"tool_search_call","call_id":null}`,
		`{"type":"tool_search_output","call_id":"","id":"server-only"}`,
		`{"type":"computer_call","call_id":" "}`,
		`{"type":"future_call_output","call_id":42}`,
		`{"type":"function_call","call_id":"legacy"}`,
		`{"type":"custom_tool_call_output","call_id":"legacy"}`,
	} {
		if hasExtendedPairs([]inputItem{classifyInputItem(json.RawMessage(raw))}) {
			t.Errorf("unexpected activation for %s", raw)
		}
	}
	for _, raw := range []string{
		`{"type":"tool_search_output","call_id":"client"}`,
		`{"type":"local_shell_call_output","id":"local"}`,
		`{"type":"future_call","call_id":"new"}`,
	} {
		if !hasExtendedPairs([]inputItem{classifyInputItem(json.RawMessage(raw))}) {
			t.Errorf("missing protection for %s", raw)
		}
	}
}

func TestExtendedOutputArchives(t *testing.T) {
	cfg := DefaultConfig()
	local := classifyInputItem(json.RawMessage(`{"type":"local_shell_call_output","id":"shell-id","output":"done","encrypted_content":"omit-this"}`))
	search := classifyInputItem(json.RawMessage(`{"type":"tool_search_output","call_id":"search-id","tools":[{"name":"fixture-tool"}],"encrypted_content":"omit-this"}`))
	units := []turnUnit{{number: 1, items: []inputItem{
		classifyInputItem(json.RawMessage(`{"type":"local_shell_call","call_id":"shell-id"}`)), local,
		classifyInputItem(json.RawMessage(`{"type":"tool_search_call","call_id":"search-id"}`)), search,
	}}}
	protectCallPairs(nil, units, 1, cfg.ChunkTurns)
	archive := formatEpoch(units, 1, 1, 1, cfg)
	for _, want := range []string{"TOOL_OUTPUT local_shell_call_output (call_id=shell-id):\ndone",
		"TOOL_OUTPUT tool_search_output (call_id=search-id)", `"tools":[{"name":"fixture-tool"}]`} {
		if !strings.Contains(archive, want) {
			t.Fatalf("missing archived output: %s", want)
		}
	}
	if strings.Contains(archive, "omit-this") {
		t.Fatal("ciphertext included in fallback")
	}
	for _, tc := range []struct {
		item        inputItem
		id, content string
	}{{local, "shell-id", "done"}, {search, "search-id", "fixture-tool"}} {
		message, err := orphanOutputMessage(tc.item, cfg)
		if err != nil || !bytes.Contains(message, []byte("call_id="+tc.id+"]")) ||
			!bytes.Contains(message, []byte(tc.content)) || bytes.Contains(message, []byte("omit-this")) {
			t.Fatal("incorrect orphan output message")
		}
	}
	local.obj["call_id"] = json.RawMessage(`"preferred"`)
	if displayCallID(local) != "preferred" {
		t.Fatal("explicit call_id must take priority")
	}
	cfg.MaxOldOutputBytes = 128
	search.obj["tools"], _ = json.Marshal([]string{"fixture-tool", strings.Repeat("x", 1024)})
	for _, empty := range []string{`null`, `""`, `" "`, `[]`, `{}`} {
		search.obj["output"] = json.RawMessage(empty)
		var b strings.Builder
		formatItem(&b, search, cfg)
		_, payload, _ := strings.Cut(b.String(), "\n")
		if len(strings.TrimSuffix(payload, "\n")) > cfg.MaxOldOutputBytes ||
			!strings.Contains(payload, "truncated") || strings.Contains(payload, "omit-this") {
			t.Fatalf("fallback output limit or encryption handling failed for %s", empty)
		}
	}
}

func TestNestedOutputOmitsEncryptedFields(t *testing.T) {
	for _, field := range []string{"tools", "output"} {
		obj := map[string]json.RawMessage{
			field: json.RawMessage(`[{"id":9007199254740993,"content":{"encrypted_content":"omit-me","text":"visible"}}]`),
		}
		text := extendedOutputText(obj)
		if strings.Contains(text, "omit-me") || !strings.Contains(text, "visible") || !strings.Contains(text, "9007199254740993") {
			t.Fatalf("unexpected %s archive: %s", field, text)
		}
	}
}
