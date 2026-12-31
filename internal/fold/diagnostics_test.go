package fold

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPreserveMultiLanguageAndBatchDiagnostics(t *testing.T) {
	for _, line := range []string{
		"FAILED fixture", "ERROR fixture", "FAILURES fixture", "AssertionError: fixture", "Traceback fixture", "panic: fixture",
		"2 failed", "3 passed", "exit_code: 1", "exit status 1", "Process exited", "Chunk ID: fixture", "Session ID: fixture",
		"session_id=fixture", "Output: fixture", "  E   fixture", "  > fixture",
		"error[E0308]: mismatched types", "thread 'main' panicked at src/main.rs:12:9",
		"src/main.ts(8,2): error TS2322: type mismatch", "SyntaxError: unexpected token", "TypeError: invalid value",
		"ReferenceError: missing variable", "RangeError: invalid length", "fatal: unable to continue", "Caused by: unavailable resource",
		`{"ok": false, "tool": "fixture"}`, `{"status":"failed"}`, `{"status": "error"}`, `{"status": "timeout"}`,
		`{"status" : "idle_timeout"}`, `{"status":"declined"}`,
	} {
		t.Run(line, func(t *testing.T) {
			text := strings.Repeat("普通输出\n", 300) + line + "\n" + strings.Repeat("more output\n", 300)
			got := preserveDiagnostics(text, 512)
			if !strings.Contains(got, line) || !strings.Contains(got, "[diagnostics retained from omitted history]") || len(got) > 512 || !utf8.ValidString(got) {
				t.Fatalf("diagnostic missing or byte cap violated: %q", got)
			}
		})
	}
}
