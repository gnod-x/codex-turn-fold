// Package testutil provides synthetic histories without real conversation data.
package testutil

import "encoding/json"

func SyntheticBody(turns int, prefix string) []byte {
	input := make([]map[string]any, 0, turns*2+2)
	input = append(input, map[string]any{"type": "message", "role": "developer", "content": "preamble"})
	for i := 0; i < turns; i++ {
		input = append(input, map[string]any{
			"type": "message", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": prefix + " assistant " + string(rune('A'+i%26))}},
		})
		input = append(input, map[string]any{"type": "message", "role": "user", "content": "user turn"})
	}
	body, _ := json.Marshal(map[string]any{
		"model": "gpt-6.1-sol", "instructions": "preserve raw",
		"reasoning": map[string]any{"effort": "max"}, "input": input, "stream": false,
	})
	return body
}
