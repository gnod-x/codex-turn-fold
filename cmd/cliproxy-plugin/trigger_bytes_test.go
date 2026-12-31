//go:build cgo

package main

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/gnod-x/codex-turn-fold/internal/fold"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestTriggerBytesMetadataAndValidation(t *testing.T) {
	found := false
	for _, field := range pluginMetadata().ConfigFields {
		if field.Name == "trigger_bytes" {
			if found || field.Type != pluginapi.ConfigFieldTypeInteger || field.Default != 0 ||
				field.Description != "Optional raw request byte threshold to fold sub-chunks before trigger_turns; zero disables byte-triggered folding." {
				t.Fatalf("invalid byte trigger metadata: %+v", field)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("trigger_bytes missing from plugin metadata")
	}
	if _, err := buildPlugin([]byte("trigger_bytes: -1")); err == nil || err.Error() != "trigger_bytes must not be negative" {
		t.Fatalf("negative byte threshold accepted: %v", err)
	}
}

func TestPluginTriggerBytesUsesSharedEngineBeforeTurnThreshold(t *testing.T) {
	for _, threshold := range []int{0, 1, len(syntheticBody(35, "fixture")) + 1} {
		t.Run(fmt.Sprint(threshold), func(t *testing.T) {
			plugin, err := buildPlugin(fmt.Appendf(nil, "trigger_bytes: %d\n", threshold))
			if err != nil {
				t.Fatal(err)
			}
			p := plugin.Capabilities.RequestInterceptor.(*codexTurnFoldPlugin)
			for _, turns := range []int{29, 30, 35, 45, 80} {
				body := syntheticBody(turns, "fixture")
				want, folded := fold.Request(body, p.cfg.Config)
				got, err := p.InterceptRequestBeforeAuth(t.Context(), pluginapi.RequestInterceptRequest{
					Model: "gpt-6.1-sol", Body: body,
				})
				if err != nil || got.Terminate || !bytes.Equal(got.Body, want.Body) || (got.Body != nil) != folded {
					t.Fatalf("shared engine mismatch at %d turns", turns)
				}
				if threshold == 1 && folded != (turns >= 30) {
					t.Fatalf("byte-triggered plugin fold missing at %d turns", turns)
				}
			}
		})
	}
}
