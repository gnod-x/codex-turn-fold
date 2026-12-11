package fold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

var modelOutputTypes = map[string]bool{
	"reasoning":        true,
	"function_call":    true,
	"custom_tool_call": true,
	"web_search_call":  true,
	"local_shell_call": true,
	"computer_call":    true,
	"mcp_call":         true,
}

type Result struct {
	Body          []byte
	OriginalTurns int
	Epochs        int
	KeptTurns     int
}

type inputItem struct {
	raw     json.RawMessage
	obj     map[string]json.RawMessage
	kind    string
	isModel bool
}

type turnUnit struct {
	items []inputItem
}

// Request returns ok=false for every pass-through case. The
// caller then returns a nil Body, preserving the original payload completely.
func Request(body []byte, cfg Config) (Result, bool) {
	if !cfg.Enabled || len(body) == 0 || ValidateConfig(cfg) != nil {
		return Result{}, false
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return Result{}, false
	}
	// Server-side conversations do not carry a complete local history. Changing
	// their partial input cannot reliably enforce a total turn limit.
	for _, key := range []string{"previous_response_id", "conversation"} {
		if value := bytes.TrimSpace(top[key]); len(value) != 0 && !bytes.Equal(value, []byte("null")) && !bytes.Equal(value, []byte(`""`)) {
			return Result{}, false
		}
	}
	inputRaw, exists := top["input"]
	if !exists {
		return Result{}, false
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(inputRaw, &raws); err != nil {
		return Result{}, false
	}
	if len(raws) == 0 {
		return Result{}, false
	}
	items := make([]inputItem, len(raws))
	firstModel := -1
	for i, raw := range raws {
		item := classifyInputItem(raw)
		items[i] = item
		if firstModel < 0 && item.isModel {
			firstModel = i
		}
	}
	if firstModel < 0 {
		return Result{}, false
	}

	units := make([]turnUnit, 0, len(raws)-firstModel)
	for i := firstModel; i < len(items); {
		unit := turnUnit{}
		for i < len(items) && items[i].isModel {
			unit.items = append(unit.items, items[i])
			i++
		}
		for i < len(items) && !items[i].isModel {
			unit.items = append(unit.items, items[i])
			i++
		}
		units = append(units, unit)
	}
	modelBlocks := len(units)
	if modelBlocks < cfg.TriggerTurns {
		return Result{}, false
	}
	minTail := cfg.TriggerTurns - cfg.ChunkTurns
	numEpochs := (modelBlocks - minTail) / cfg.ChunkTurns
	if numEpochs < 1 {
		return Result{}, false
	}
	foldedUnits := numEpochs * cfg.ChunkTurns

	foldedCallIDs := make(map[string]bool)
	for _, unit := range units[:foldedUnits] {
		for _, item := range unit.items {
			if item.kind == "function_call" || item.kind == "custom_tool_call" {
				if id := stringField(item.obj, "call_id"); id != "" {
					foldedCallIDs[id] = true
				}
			}
		}
	}
	tailCallIDs := make(map[string]bool)
	for _, unit := range units[foldedUnits:] {
		for _, item := range unit.items {
			if item.kind == "function_call" || item.kind == "custom_tool_call" {
				if id := stringField(item.obj, "call_id"); id != "" {
					tailCallIDs[id] = true
				}
			}
		}
	}

	outItems := make([]json.RawMessage, 0, firstModel+modelBlocks-foldedUnits+numEpochs)
	for i := 0; i < firstModel; i++ {
		outItems = append(outItems, append(json.RawMessage(nil), items[i].raw...))
	}
	for epoch := 0; epoch < numEpochs; epoch++ {
		start := epoch * cfg.ChunkTurns
		end := start + cfg.ChunkTurns
		for _, unit := range units[start:end] {
			for _, item := range unit.items {
				if item.kind == "additional_tools" {
					outItems = append(outItems, append(json.RawMessage(nil), item.raw...))
				}
			}
		}
		text := formatEpoch(units[start:end], epoch+1, start+1, end, cfg)
		archive, err := marshalJSONNoEscape(map[string]any{
			"type":    "message",
			"role":    "user",
			"content": []any{map[string]string{"type": "input_text", "text": text}},
		})
		if err != nil {
			return Result{}, false
		}
		outItems = append(outItems, archive)
		for _, unit := range units[start:end] {
			for _, item := range unit.items {
				if hoistAfterArchive(item) {
					outItems = append(outItems, append(json.RawMessage(nil), item.raw...))
				}
			}
		}
	}
	for _, unit := range units[foldedUnits:] {
		for _, item := range unit.items {
			if isOrphanOutput(item, foldedCallIDs, tailCallIDs) {
				message, err := orphanOutputMessage(item, cfg)
				if err != nil {
					return Result{}, false
				}
				outItems = append(outItems, message)
			} else {
				outItems = append(outItems, append(json.RawMessage(nil), item.raw...))
			}
		}
	}

	encodedInput, err := marshalJSONNoEscape(outItems)
	if err != nil {
		return Result{}, false
	}
	top["input"] = encodedInput
	encoded, err := marshalJSONNoEscape(top)
	if err != nil {
		return Result{}, false
	}
	return Result{Body: encoded, OriginalTurns: modelBlocks, Epochs: numEpochs, KeptTurns: modelBlocks - foldedUnits}, true
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func classifyInputItem(raw json.RawMessage) inputItem {
	item := inputItem{raw: append(json.RawMessage(nil), raw...)}
	if err := json.Unmarshal(raw, &item.obj); err != nil || item.obj == nil {
		return item
	}
	item.kind = stringField(item.obj, "type")
	isMessage := item.kind == "message" || (item.kind == "" && stringField(item.obj, "role") != "")
	item.isModel = (isMessage && strings.EqualFold(stringField(item.obj, "role"), "assistant")) || modelOutputTypes[item.kind]
	return item
}

func hoistAfterArchive(item inputItem) bool {
	if item.kind == "message" || item.kind == "" {
		role := stringField(item.obj, "role")
		return strings.EqualFold(role, "developer") || strings.EqualFold(role, "system")
	}
	if item.kind != "agent_message" {
		return false
	}
	hasValue := func(raw json.RawMessage) bool {
		value := bytes.TrimSpace(raw)
		return len(value) != 0 && !bytes.Equal(value, []byte("null")) &&
			!bytes.Equal(value, []byte(`""`)) && !bytes.Equal(value, []byte("[]")) &&
			!bytes.Equal(value, []byte("{}"))
	}
	if hasValue(item.obj["encrypted_content"]) {
		return true
	}
	var content []json.RawMessage
	if json.Unmarshal(item.obj["content"], &content) == nil {
		for _, raw := range content {
			var part map[string]json.RawMessage
			if json.Unmarshal(raw, &part) != nil {
				continue
			}
			if stringField(part, "type") == "encrypted_content" || hasValue(part["encrypted_content"]) {
				return true
			}
		}
	}
	return false
}

func formatEpoch(units []turnUnit, epochNum, startTurn, endTurn int, cfg Config) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<folded_session_history epoch=\"%d\" turns=\"%d-%d\">\n", epochNum, startTurn, endTurn)
	fmt.Fprintf(&b, "[Deterministic archive of earlier turns %d-%d of this session. Completed tool calls and results are preserved below for continuity; do not re-execute completed steps unless needed. Recent turns follow natively below.]\n", startTurn, endTurn)
	for i, unit := range units {
		fmt.Fprintf(&b, "--- Turn %d ---\n", startTurn+i)
		for _, item := range unit.items {
			formatItem(&b, item, cfg)
		}
	}
	b.WriteString("</folded_session_history>")
	return b.String()
}

func formatItem(b *strings.Builder, item inputItem, cfg Config) {
	if hoistAfterArchive(item) {
		return
	}
	obj := item.obj
	kind := item.kind
	if kind == "" && stringField(obj, "role") != "" {
		kind = "message"
	}
	switch kind {
	case "additional_tools":
		return // raw item is hoisted before the archive message
	case "reasoning":
		if !cfg.KeepReasoningSummary {
			return
		}
		if summary := extractTextRaw(obj["summary"], "[image omitted]"); summary != "" {
			b.WriteString("REASONING_SUMMARY: ")
			b.WriteString(truncateUTF8(summary, cfg.MaxOldMessageBytes))
			b.WriteByte('\n')
		}
	case "message":
		role := strings.ToLower(stringField(obj, "role"))
		text := extractTextRaw(obj["content"], "[image omitted]")
		switch role {
		case "assistant":
			if strings.TrimFunc(text, func(r rune) bool {
				return unicode.IsSpace(r) || r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\ufeff'
			}) == "" {
				return
			}
			b.WriteString("ASSISTANT: ")
			b.WriteString(truncateUTF8(text, cfg.MaxOldMessageBytes))
			b.WriteByte('\n')
		case "user":
			b.WriteString("USER: ")
			b.WriteString(truncateUTF8(text, cfg.MaxOldMessageBytes))
			b.WriteByte('\n')
		}
	case "custom_tool_call":
		fmt.Fprintf(b, "TOOL_CALL %s (call_id=%s):\n%s\n", callName(obj), stringField(obj, "call_id"), truncateUTF8(rawValueText(obj["input"]), cfg.MaxOldCallBytes))
	case "function_call":
		fmt.Fprintf(b, "TOOL_CALL %s (call_id=%s):\n%s\n", callName(obj), stringField(obj, "call_id"), truncateUTF8(archivedCallArguments(obj), cfg.MaxOldCallBytes))
	case "function_call_output", "custom_tool_call_output":
		fmt.Fprintf(b, "TOOL_OUTPUT (call_id=%s):\n%s\n", stringField(obj, "call_id"), truncateUTF8(extractTextRaw(obj["output"], "[image/binary omitted]"), cfg.MaxOldOutputBytes))
	case "web_search_call", "local_shell_call", "computer_call", "mcp_call":
		fmt.Fprintf(b, "%s: %s\n", item.kind, truncateUTF8(summaryText(obj), cfg.MaxOldCallBytes))
	case "agent_message":
		text := extractTextRaw(obj["content"], "[image omitted]")
		if text == "" {
			text = extractTextRaw(obj["text"], "[image omitted]")
		}
		fmt.Fprintf(b, "AGENT_MESSAGE (%s -> %s):\n%s\n", stringField(obj, "author"), stringField(obj, "recipient"), truncateUTF8(text, cfg.MaxOldMessageBytes))
	default:
		if item.kind == "" && item.obj == nil {
			return
		}
		fmt.Fprintf(b, "[ITEM type=%s]: %s\n", item.kind, truncateUTF8(compactJSON(item.raw), cfg.MaxOldMessageBytes))
	}
}

func archivedCallArguments(obj map[string]json.RawMessage) string {
	text := rawValueText(obj["arguments"])
	if stringField(obj, "namespace") != "collaboration" && !strings.HasPrefix(stringField(obj, "name"), "collaboration.") {
		return text
	}
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &args) != nil || args == nil {
		return text
	}
	message := stringField(args, "message")
	if !strings.HasPrefix(message, "gAAAAAB") || len(message) < 40 {
		return text
	}
	args["message"] = json.RawMessage(`"[encrypted agent message omitted]"`)
	encoded, err := marshalJSONNoEscape(args)
	if err != nil {
		return text
	}
	return string(encoded)
}

func summaryText(obj map[string]json.RawMessage) string {
	var parts []string
	for _, key := range []string{"action", "name", "query", "url", "command", "arguments", "input"} {
		if raw, ok := obj[key]; ok {
			value := rawValueText(raw)
			if value != "" {
				parts = append(parts, key+"="+value)
			}
		}
	}
	if len(parts) == 0 {
		return compactJSON(marshalObjectWithoutEncrypted(obj))
	}
	return strings.Join(parts, " ")
}

func marshalObjectWithoutEncrypted(obj map[string]json.RawMessage) json.RawMessage {
	copyObj := make(map[string]json.RawMessage, len(obj))
	for key, value := range obj {
		if key != "encrypted_content" {
			copyObj[key] = value
		}
	}
	raw, err := marshalJSONNoEscape(copyObj)
	if err != nil {
		return nil
	}
	return raw
}

func callName(obj map[string]json.RawMessage) string {
	name := stringField(obj, "name")
	ns := stringField(obj, "namespace")
	if ns != "" && name != "" {
		return ns + "." + name
	}
	return name
}

func isOrphanOutput(item inputItem, folded, tail map[string]bool) bool {
	if item.kind != "function_call_output" && item.kind != "custom_tool_call_output" {
		return false
	}
	id := stringField(item.obj, "call_id")
	return id != "" && folded[id] && !tail[id]
}

func orphanOutputMessage(item inputItem, cfg Config) (json.RawMessage, error) {
	id := stringField(item.obj, "call_id")
	text := fmt.Sprintf("[Tool output for archived call %s]\n%s", id, truncateUTF8(extractTextRaw(item.obj["output"], "[image/binary omitted]"), cfg.MaxOldOutputBytes))
	return marshalJSONNoEscape(map[string]any{
		"type":    "message",
		"role":    "user",
		"content": []any{map[string]string{"type": "input_text", "text": text}},
	})
}

func stringField(obj map[string]json.RawMessage, key string) string {
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	return ""
}

func rawValueText(raw json.RawMessage) string {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	return compactJSON(raw)
}

func extractTextRaw(raw json.RawMessage, imageMarker string) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) == nil {
		var texts []string
		for _, part := range parts {
			var obj map[string]json.RawMessage
			if json.Unmarshal(part, &obj) != nil {
				continue
			}
			kind := stringField(obj, "type")
			if kind == "input_image" || kind == "image" || kind == "file_data" || kind == "input_file" {
				if imageMarker != "" {
					texts = append(texts, imageMarker)
				}
				continue
			}
			for _, key := range []string{"text", "output_text", "input_text", "content"} {
				if candidate, ok := obj[key]; ok {
					text := extractTextRaw(candidate, imageMarker)
					if text != "" {
						texts = append(texts, text)
					}
					break
				}
			}
		}
		return strings.Join(texts, "\n")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		if kind := stringField(obj, "type"); kind == "input_image" || kind == "image" || kind == "file_data" || kind == "input_file" {
			return imageMarker
		}
		for _, key := range []string{"text", "output_text", "input_text", "content"} {
			if candidate, ok := obj[key]; ok {
				if text := extractTextRaw(candidate, imageMarker); text != "" {
					return text
				}
			}
		}
	}
	return ""
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) == nil {
		return buf.String()
	}
	return string(raw)
}

// truncateUTF8 keeps a deterministic 60/40 byte head/tail split. All cut
// points are moved to UTF-8 rune boundaries, so the resulting JSON string is
// always valid UTF-8 even when the source is Chinese or other multibyte text.
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	removed := len(s) - maxBytes
	marker := fmt.Sprintf("\n...[truncated %d bytes]...\n", removed)
	if len(marker) >= maxBytes {
		return safePrefix(s, maxBytes)
	}
	available := maxBytes - len(marker)
	headWant := available * 3 / 5
	tailWant := available - headWant
	head := safePrefix(s, headWant)
	tail := safeSuffix(s, tailWant)
	actualRemoved := len(s) - len(head) - len(tail)
	marker = fmt.Sprintf("\n...[truncated %d bytes]...\n", actualRemoved)
	if len(head)+len(marker)+len(tail) > maxBytes {
		marker = safePrefix(marker, maxBytes-len(head)-len(tail))
	}
	return head + marker + tail
}

func safePrefix(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func safeSuffix(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
