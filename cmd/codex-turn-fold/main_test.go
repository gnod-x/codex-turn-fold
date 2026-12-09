package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestVersionHelpAndOfflineCheck(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-version"}, "codex-turn-fold"},
		{[]string{"-help"}, "upstream"},
		{[]string{"-upstream", "https://example.invalid/v1", "-check"}, "configuration valid"},
	} {
		var output bytes.Buffer
		if err := run(context.Background(), tc.args, &output, &output); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), tc.want) {
			t.Fatalf("unexpected CLI output: %s", output.String())
		}
	}
	var output bytes.Buffer
	for _, args := range [][]string{
		{"-upstream", "https://private-test-value@example.invalid/v1", "-check"},
		{"-upstream", "https://example.invalid/v1", "-listen", "0.0.0.0:8186", "-check"},
		{"unexpected-argument"},
	} {
		if err := run(context.Background(), args, &output, &output); err == nil || strings.Contains(err.Error(), "private-test-value") {
			t.Fatalf("invalid CLI configuration accepted or echoed: %v", err)
		}
	}
}
