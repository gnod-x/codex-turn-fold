//go:build cgo

package main

import (
	"github.com/gnod-x/codex-turn-fold/internal/fold"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const pluginName = "codex-turn-fold"

var pluginVersion = "0.2.0"
var pluginRepository = "gnod-x/codex-turn-fold"

func buildPlugin(configYAML []byte) (pluginapi.Plugin, error) {
	cfg, err := fold.ParseConfig(configYAML)
	if err != nil {
		return pluginapi.Plugin{}, err
	}
	p := &codexTurnFoldPlugin{cfg: cfg}
	return pluginapi.Plugin{
		Metadata:     pluginMetadata(),
		Capabilities: pluginapi.Capabilities{RequestInterceptor: p},
	}, nil
}

func pluginMetadata() pluginapi.Metadata {
	return pluginapi.Metadata{
		Name:    pluginName,
		Version: pluginVersion,
		Author:  "gnod-x",
		// Keep the source identifier available to the CLIProxyAPI plugin host.
		GitHubRepository: pluginRepository,
		ConfigFields: []pluginapi.ConfigField{
			{Name: "models", Type: pluginapi.ConfigFieldTypeArray, Default: []string{"gpt-6.1-sol"}, Description: "Case-insensitive allowlist matched against Model or RequestedModel; empty allows every model except skip_models."},
			{Name: "skip_models", Type: pluginapi.ConfigFieldTypeArray, Default: []string{"codex-auto-review"}, Description: "Case-insensitive model names that never fold."},
			{Name: "trigger_turns", Type: pluginapi.ConfigFieldTypeInteger, Default: 80, Description: "Minimum model-block count before folding starts; must be at least 2."},
			{Name: "chunk_turns", Type: pluginapi.ConfigFieldTypeInteger, Default: 65, Description: "Frozen model-block count per archive epoch; at least 1 and less than trigger_turns."},
			{Name: "max_old_output_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 16384, Description: "UTF-8 head and tail byte cap for archived tool output; zero is unlimited."},
			{Name: "max_old_call_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 16384, Description: "UTF-8 head and tail byte cap for archived tool call input or arguments; zero is unlimited."},
			{Name: "max_old_message_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 65536, Description: "UTF-8 head and tail byte cap for archived user, assistant, developer, or agent text; zero is unlimited."},
			{Name: "keep_reasoning_summary", Type: pluginapi.ConfigFieldTypeBoolean, Default: false, Description: "Keep plain reasoning summary text in archives while always dropping encrypted_content."},
		},
	}
}
