//go:build cgo

package main

import (
	"fmt"
	"strings"

	"github.com/gnod-x/codex-turn-fold/internal/fold"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const pluginName = "codex-turn-fold"

var pluginVersion = "0.2.3"
var pluginRepository = "gnod-x/codex-turn-fold"

func buildPlugin(configYAML []byte) (pluginapi.Plugin, error) {
	var settings struct {
		fold.Config `yaml:",inline"`
		Prefix      yaml.Node `yaml:"compaction_guard_prefix"`
	}
	settings.Config = fold.DefaultConfig()
	if err := yaml.Unmarshal(configYAML, &settings); err != nil {
		return pluginapi.Plugin{}, fmt.Errorf("invalid codex-turn-fold YAML")
	}
	if err := fold.ValidateConfig(settings.Config); err != nil {
		return pluginapi.Plugin{}, err
	}
	prefix := settings.Prefix.Value
	if settings.Prefix.Kind != 0 && (settings.Prefix.ShortTag() != "!!str" ||
		len(prefix) > 4096 || (prefix != "" && strings.TrimSpace(prefix) == "")) {
		return pluginapi.Plugin{}, fmt.Errorf("compaction_guard_prefix must be an empty string or a non-blank string up to 4096 bytes")
	}
	p := &codexTurnFoldPlugin{cfg: settings.Config, compactionGuardPrefix: prefix}
	caps := pluginapi.Capabilities{RequestInterceptor: p}
	if p.cfg.Enabled && prefix != "" {
		p.guard = &compactGuard{}
		caps.ResponseInterceptor = p
		caps.StreamChunkInterceptor = p
		caps.RequestLifecyclePlugin = p
	}
	return pluginapi.Plugin{
		Metadata:     pluginMetadata(),
		Capabilities: caps,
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
			{Name: "compaction_guard_prefix", Type: pluginapi.ConfigFieldTypeString, Default: "", Description: "Check summaries when the last user message begins with this prefix. Empty disables the guard."},
		},
	}
}
