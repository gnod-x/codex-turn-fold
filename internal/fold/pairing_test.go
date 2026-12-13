package fold

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func makePairItem(kind, id string, output bool) json.RawMessage {
	if output {
		outputKind := kind + "_output"
		if kind == "tool_search_call" {
			outputKind = "tool_search_output"
		}
		raw, _ := json.Marshal(map[string]any{
			"type": outputKind, "call_id": id, "output": "result-" + id,
		})
		return raw
	}
	raw, _ := json.Marshal(map[string]any{
		"type": kind, "call_id": id,
		"action": map[string]any{"commands": []string{"fixture-command"}},
	})
	return raw
}

func insertAt(t *testing.T, input *[]json.RawMessage, index int, values ...json.RawMessage) {
	t.Helper()
	original := *input
	if index < 0 || index > len(original) {
		t.Fatalf("invalid insertion index %d for %d items", index, len(original))
	}
	out := make([]json.RawMessage, 0, len(original)+len(values))
	out = append(out, original[:index]...)
	out = append(out, values...)
	out = append(out, original[index:]...)
	*input = out
}

func pairOutputItems(t *testing.T, body []byte) []json.RawMessage {
	t.Helper()
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Input
}

func TestExtendedToolPairRemainsNativeAcrossEpochBoundary(t *testing.T) {
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(syntheticBody(145, "epoch-pair"), &payload); err != nil {
		t.Fatal(err)
	}
	call := makePairItem("shell_call", "epoch-pair", false)
	output := makePairItem("shell_call", "epoch-pair", true)
	insertAt(t, &payload.Input, 2, call)
	insertAt(t, &payload.Input, 2+2*70, output)
	body, _ := json.Marshal(map[string]any{"input": payload.Input})

	result, ok := Request(body, DefaultConfig())
	if !ok {
		t.Fatal("expected folded history")
	}
	items := pairOutputItems(t, result.Body)
	callIndex, outputIndex := -1, -1
	for i, raw := range items {
		if bytes.Equal(raw, call) {
			callIndex = i
		}
		if bytes.Equal(raw, output) {
			outputIndex = i
		}
	}
	if callIndex < 0 || outputIndex <= callIndex {
		t.Fatal("complete call/result pair was not retained in native order")
	}
}

func TestExtendedToolPairRemainsNativeAcrossInstructionBoundary(t *testing.T) {
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(syntheticBody(85, "directive-pair"), &payload); err != nil {
		t.Fatal(err)
	}
	call := makePairItem("apply_patch_call", "directive-pair", false)
	output := makePairItem("apply_patch_call", "directive-pair", true)
	developer, _ := json.Marshal(map[string]any{"type": "message", "role": "developer", "content": "fixture directive"})
	insertAt(t, &payload.Input, 2, call)
	insertAt(t, &payload.Input, 2+2*40, developer)
	insertAt(t, &payload.Input, 2+2*75, output)
	body, _ := json.Marshal(map[string]any{"input": payload.Input})

	result, ok := Request(body, DefaultConfig())
	if !ok {
		t.Fatal("expected folded history")
	}
	items := pairOutputItems(t, result.Body)
	callIndex, outputIndex, directiveIndex := -1, -1, -1
	for i, raw := range items {
		if bytes.Equal(raw, call) {
			callIndex = i
		}
		if bytes.Equal(raw, output) {
			outputIndex = i
		}
		if strings.Contains(string(raw), "fixture directive") {
			directiveIndex = i
		}
	}
	if callIndex < 0 || outputIndex <= callIndex || directiveIndex <= callIndex || directiveIndex >= outputIndex {
		t.Fatal("native instruction or paired call/result changed relative order")
	}
}

func TestSupportedToolFamiliesPairAcrossArchiveEpochs(t *testing.T) {
	kinds := []string{
		"function_call",
		"custom_tool_call",
		"tool_search_call",
		"local_shell_call",
		"shell_call",
		"apply_patch_call",
		"computer_call",
		"future_tool_call",
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			var payload struct {
				Input []json.RawMessage `json:"input"`
			}
			if err := json.Unmarshal(syntheticBody(145, "family-pair"), &payload); err != nil {
				t.Fatal(err)
			}
			id := "pair-" + kind
			call := makePairItem(kind, id, false)
			output := makePairItem(kind, id, true)
			insertAt(t, &payload.Input, 2, call)
			insertAt(t, &payload.Input, 2+2*70, output)
			if kind == "function_call" || kind == "custom_tool_call" {
				payload.Input = append(payload.Input,
					makePairItem("shell_call", "extended-mode", false),
					makePairItem("shell_call", "extended-mode", true))
			}
			body, _ := json.Marshal(map[string]any{"input": payload.Input})

			result, ok := Request(body, DefaultConfig())
			if !ok {
				t.Fatal("expected folded history")
			}
			items := pairOutputItems(t, result.Body)
			callIndex, outputIndex := -1, -1
			for i, raw := range items {
				if bytes.Equal(raw, call) {
					callIndex = i
				}
				if bytes.Equal(raw, output) {
					outputIndex = i
				}
			}
			if callIndex < 0 || outputIndex <= callIndex {
				t.Fatal("call/result pair was not retained in native order")
			}
		})
	}
}

func TestPendingToolCallRemainsNativeInTail(t *testing.T) {
	body := syntheticBody(80, "pending")
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	pending, _ := json.Marshal(map[string]any{
		"type": "shell_call", "call_id": "pending-tail",
		"action": map[string]any{"commands": []string{"true"}},
	})
	payload.Input = append(payload.Input, pending)
	body, _ = json.Marshal(map[string]any{"input": payload.Input})
	result, ok := Request(body, DefaultConfig())
	if !ok {
		t.Fatal("expected folded history")
	}
	items := pairOutputItems(t, result.Body)
	if !bytes.Equal(items[len(items)-1], pending) {
		t.Fatal("pending tail call was rewritten")
	}
}

func TestUnpairedCollaborationCiphertextIsRedactedWithExtendedTools(t *testing.T) {
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(syntheticBody(85, "cipher-pair"), &payload); err != nil {
		t.Fatal(err)
	}
	ciphertext := "gAAAAAB" + strings.Repeat("x", 48)
	arguments, _ := json.Marshal(map[string]string{"message": ciphertext, "target": "worker"})
	collaboration, _ := json.Marshal(map[string]any{
		"type": "function_call", "namespace": "collaboration", "name": "send_message",
		"call_id": "shared-id", "arguments": string(arguments),
	})
	wrongFamilyOutput, _ := json.Marshal(map[string]any{
		"type": "custom_tool_call_output", "call_id": "shared-id", "output": "not its result",
	})
	shellCall := makePairItem("shell_call", "valid-shell", false)
	shellOutput := makePairItem("shell_call", "valid-shell", true)
	insertAt(t, &payload.Input, 2, collaboration, shellCall, shellOutput)
	insertAt(t, &payload.Input, 2+2*75, wrongFamilyOutput)
	body, _ := json.Marshal(map[string]any{"input": payload.Input})

	result, ok := Request(body, DefaultConfig())
	if !ok {
		t.Fatal("expected folded history")
	}
	encoded := string(result.Body)
	if strings.Contains(encoded, ciphertext) {
		t.Fatal("unpaired collaboration ciphertext leaked into the archive")
	}
	if !strings.Contains(encoded, "[encrypted agent message omitted]") {
		t.Fatal("collaboration ciphertext omission marker missing")
	}
	if bytes.Contains(result.Body, []byte(`"type":"function_call"`)) ||
		bytes.Contains(result.Body, []byte(`"type":"custom_tool_call_output"`)) {
		t.Fatal("a reused ID across tool families formed a native pair")
	}
	if !strings.Contains(encoded, "Unpaired tool output") {
		t.Fatal("unpaired cross-family history was not quoted as data")
	}
}

func TestDuplicateOldToolIDsAreQuotedWhileNativeTailRemainsUnchanged(t *testing.T) {
	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(syntheticBody(85, "duplicate-id"), &payload); err != nil {
		t.Fatal(err)
	}
	first := makePairItem("shell_call", "reused-id", false)
	second := makePairItem("shell_call", "reused-id", false)
	resultItem := makePairItem("shell_call", "reused-id", true)
	insertAt(t, &payload.Input, 2, first, second, resultItem)
	pending := makePairItem("shell_call", "pending-tail", false)
	payload.Input = append(payload.Input, pending)
	body, _ := json.Marshal(map[string]any{"input": payload.Input})

	result, ok := Request(body, DefaultConfig())
	if !ok {
		t.Fatal("expected folded history")
	}
	items := pairOutputItems(t, result.Body)
	for _, raw := range items {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		if stringField(item, "type") == "shell_call" && stringField(item, "call_id") == "reused-id" {
			t.Fatal("ambiguous old call ID was preserved as an executable native item")
		}
	}
	if !bytes.Equal(items[len(items)-1], pending) {
		t.Fatal("pending native-tail call was modified")
	}
	if !strings.Contains(string(result.Body), "Unpaired tool history") {
		t.Fatal("ambiguous old tool history was dropped")
	}
}
