package fold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func fatToolBody(turns int) []byte {
	input := []any{map[string]any{"role": "developer", "content": "synthetic preamble"}}
	for i := range turns {
		id := fmt.Sprintf("tool-%d", i)
		input = append(input,
			map[string]any{"type": "function_call", "name": "fixture", "call_id": id, "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": id, "output": strings.Repeat("synthetic tool output\n", 128)},
			map[string]any{"role": "user", "content": "continue"})
	}
	body, _ := marshalJSONNoEscape(map[string]any{"model": "gpt-6.1-sol", "input": input})
	return body
}

func byteArchiveItems(t *testing.T, body []byte) []json.RawMessage {
	t.Helper()
	var archives []json.RawMessage
	for _, raw := range pairOutputItems(t, body) {
		item := classifyInputItem(raw)
		if strings.HasPrefix(extractTextRaw(item.obj["content"], ""), "<folded_session_history") {
			archives = append(archives, raw)
		}
	}
	return archives
}

func TestTriggerBytesConfig(t *testing.T) {
	for _, raw := range []string{"", "trigger_bytes: 0", "trigger_bytes: 65536"} {
		cfg, err := ParseConfig([]byte(raw))
		if err != nil || (raw != "trigger_bytes: 65536" && cfg.TriggerBytes != 0) ||
			(raw == "trigger_bytes: 65536" && cfg.TriggerBytes != 65536) {
			t.Fatalf("unexpected byte trigger config: %+v, %v", cfg, err)
		}
	}
	cfg := DefaultConfig()
	cfg.TriggerBytes = -1
	if err := ValidateConfig(cfg); err == nil || err.Error() != "trigger_bytes must not be negative" {
		t.Fatalf("negative threshold validation: %v", err)
	}
	if _, err := ParseConfig([]byte("trigger_bytes: -1")); err == nil {
		t.Fatal("negative byte threshold parsed successfully")
	}
	if result, ok := Request(fatToolBody(30), cfg); ok || result.Body != nil {
		t.Fatal("invalid byte threshold must pass through")
	}
}

func TestTriggerBytesFrozenEpochsAndNativeTail(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TriggerBytes = len(fatToolBody(30))
	var first json.RawMessage
	for _, turns := range []int{30, 31, 35, 44, 45, 59, 60, 79} {
		t.Run(fmt.Sprint(turns), func(t *testing.T) {
			body := fatToolBody(turns)
			result, ok := Request(body, cfg)
			epochs := (turns - 15) / 15
			if !ok || result.OriginalTurns != turns || result.Epochs != epochs || result.KeptTurns != turns-epochs*15 {
				t.Fatalf("unexpected byte-triggered boundaries: %+v", result)
			}
			archives := byteArchiveItems(t, result.Body)
			if len(archives) != epochs {
				t.Fatalf("got %d archives, want %d", len(archives), epochs)
			}
			for epoch, raw := range archives {
				item := classifyInputItem(raw)
				text := extractTextRaw(item.obj["content"], "")
				want := fmt.Sprintf(`<folded_session_history epoch="%d" turns="%d-%d">`, epoch+1, epoch*15+1, (epoch+1)*15)
				if !strings.HasPrefix(text, want) {
					t.Fatalf("incorrect epoch header: want %s", want)
				}
			}
			if first == nil {
				first = bytes.Clone(archives[0])
			} else if !bytes.Equal(first, archives[0]) {
				t.Fatal("epoch 1 JSON bytes changed as the native tail grew")
			}
			original, output := pairOutputItems(t, body), pairOutputItems(t, result.Body)
			// Each synthetic unit contains a call, its output, and a user message.
			tail := original[1+epochs*15*3:]
			if len(output) != 1+epochs+len(tail) {
				t.Fatal("unexpected native tail size")
			}
			for i, want := range tail {
				if !bytes.Equal(want, output[1+epochs+i]) {
					t.Fatalf("native tail item %d changed", i)
				}
			}
		})
	}
}

func TestTriggerBytesStepGrid(t *testing.T) {
	for _, tc := range []struct{ chunk, step int }{
		{1, 1}, {2, 1}, {3, 1}, {4, 1}, {8, 2}, {59, 14}, {60, 15}, {65, 15}, {79, 15},
	} {
		t.Run(fmt.Sprint(tc.chunk), func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.ChunkTurns, cfg.TriggerBytes = tc.chunk, 1
			if result, ok := Request(syntheticBody(2*tc.step-1, "grid"), cfg); ok || result.Body != nil {
				t.Fatal("folded without a complete step and safe native tail")
			}
			result, ok := Request(syntheticBody(2*tc.step, "grid"), cfg)
			if !ok || result.Epochs != 1 || result.KeptTurns != tc.step {
				t.Fatalf("wrong step for chunk %d: %+v", tc.chunk, result)
			}
			archives := byteArchiveItems(t, result.Body)
			item := classifyInputItem(archives[0])
			if !strings.HasPrefix(extractTextRaw(item.obj["content"], ""),
				fmt.Sprintf(`<folded_session_history epoch="1" turns="1-%d">`, tc.step)) {
				t.Fatal("sub-epoch did not use the deterministic step")
			}
		})
	}
}

func TestTriggerBytesPassThroughAndTurnPriority(t *testing.T) {
	body := fatToolBody(30)
	for _, threshold := range []int{0, len(body) + 1} {
		cfg := DefaultConfig()
		cfg.TriggerBytes = threshold
		if result, ok := Request(body, cfg); ok || result.Body != nil {
			t.Fatal("disabled or unreached byte threshold must pass through")
		}
	}
	cfg := DefaultConfig()
	cfg.TriggerBytes = len(body) + 1
	if _, ok := Request(append(bytes.Clone(body), ' '), cfg); !ok {
		t.Fatal("byte threshold must include raw JSON whitespace")
	}
	for _, threshold := range []int{1, len(fatToolBody(80)) + 1} {
		cfg := DefaultConfig()
		cfg.TriggerBytes = threshold
		for _, turns := range []int{80, 144, 145} {
			body := fatToolBody(turns)
			result, ok := Request(body, cfg)
			legacy, legacyOK := Request(body, DefaultConfig())
			if !ok || !legacyOK || !bytes.Equal(result.Body, legacy.Body) || result.Epochs != legacy.Epochs || result.KeptTurns != legacy.KeptTurns {
				t.Fatalf("turn trigger must retain its original chunk size at %d blocks", turns)
			}
		}
	}
}

func TestTriggerBytesNativePairsAcrossStepBoundaries(t *testing.T) {
	for _, kind := range []string{"function_call", "custom_tool_call", "shell_call", "local_shell_call", "tool_search_call", "apply_patch_call", "computer_call", "future_tool_call"} {
		for _, turns := range []int{30, 45} {
			t.Run(fmt.Sprintf("%s/%d", kind, turns), func(t *testing.T) {
				items := pairOutputItems(t, syntheticBody(turns, "pair-grid"))
				call := makePairItem(kind, "cross-step", false)
				output := makePairItem(kind, "cross-step", true)
				// The call joins model block 15; its output is in block 16.
				insertAt(t, &items, 30, call)
				insertAt(t, &items, 34, output)
				body, err := marshalJSONNoEscape(map[string]any{"input": items})
				if err != nil {
					t.Fatal(err)
				}
				cfg := DefaultConfig()
				cfg.TriggerBytes = len(body)
				result, ok := Request(body, cfg)
				if !ok || result.OriginalTurns != turns || result.Epochs != (turns-15)/15 {
					t.Fatalf("unexpected pair boundaries: %+v", result)
				}
				callIndex, outputIndex := -1, -1
				for i, raw := range pairOutputItems(t, result.Body) {
					if bytes.Equal(raw, call) {
						callIndex = i
					}
					if bytes.Equal(raw, output) {
						outputIndex = i
					}
				}
				if callIndex < 0 || outputIndex <= callIndex {
					t.Fatal("native tool pair was split across sub-epochs or the native tail")
				}
			})
		}
	}
}
