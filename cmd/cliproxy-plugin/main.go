//go:build cgo

package main

import (
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const pluginName = "codex-turn-fold"

var pluginVersion = "0.2.5"
var pluginRepository = "gnod-x/codex-turn-fold"

func buildPlugin(configYAML []byte) (pluginapi.Plugin, error) {
	settings, err := parseConfig(configYAML)
	if err != nil {
		return pluginapi.Plugin{}, err
	}
	prefix := settings.Prefix.Value
	if settings.Prefix.Kind != 0 && (settings.Prefix.ShortTag() != "!!str" ||
		len(prefix) > 4096 || (prefix != "" && strings.TrimSpace(prefix) == "")) {
		return pluginapi.Plugin{}, fmt.Errorf("compaction_guard_prefix must be an empty string or a non-blank string up to 4096 bytes")
	}
	p := &codexTurnFoldPlugin{cfg: settings, routes: &upstreamRoutes{}, compactionGuardPrefix: prefix}
	caps := pluginapi.Capabilities{RequestInterceptor: p}
	if p.cfg.Enabled && settings.MaxLargeInFlight > 0 {
		p.slots = &largeSlots{ids: make(map[string]bool)}
		caps.RequestLifecyclePlugin = p
	}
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
			{Name: "trigger_turns", Type: pluginapi.ConfigFieldTypeInteger, Default: 80, Description: "Model-block threshold for normal chunk folding; must be at least 2."},
			{Name: "trigger_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 0, Description: "Optional raw request byte threshold to fold sub-chunks before trigger_turns; zero disables byte-triggered folding."},
			{Name: "chunk_turns", Type: pluginapi.ConfigFieldTypeInteger, Default: 65, Description: "Frozen model-block count per normal archive epoch; at least 1 and less than trigger_turns. Byte-triggered sub-epochs use a derived step."},
			{Name: "max_old_output_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 16384, Description: "UTF-8 head and tail byte cap for archived tool output; zero is unlimited."},
			{Name: "max_old_call_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 16384, Description: "UTF-8 head and tail byte cap for archived tool call input or arguments; zero is unlimited."},
			{Name: "max_old_message_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 65536, Description: "UTF-8 head and tail byte cap for archived user, assistant, developer, or agent text; zero is unlimited."},
			{Name: "keep_reasoning_summary", Type: pluginapi.ConfigFieldTypeBoolean, Default: false, Description: "Keep plain reasoning summary text in archives while always dropping encrypted_content."},
			{Name: "upstream_domains", Type: pluginapi.ConfigFieldTypeArray, Description: "Exact destination hostnames for folding. Omit for all hosts. An empty list disables folding."},
			{Name: "compaction_guard_domains", Type: pluginapi.ConfigFieldTypeArray, Description: "Exact destination hostnames for summary protection. Omit to inherit upstream_domains. An empty list disables summary protection."},
			{Name: "max_request_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 0, Description: "Raw request byte cap before selection. Zero disables it."},
			{Name: "max_processed_request_bytes", Type: pluginapi.ConfigFieldTypeInteger, Default: 0, Description: "Byte cap for matching requests after folding. Zero disables it."},
			{Name: "max_large_in_flight", Type: pluginapi.ConfigFieldTypeInteger, Default: 0, Description: "Concurrent requests of at least 1 MiB. Zero disables this limit."},
			{Name: "memory_limit_mib", Type: pluginapi.ConfigFieldTypeInteger, Default: 0, Description: "Soft Go memory limit in MiB. Zero inherits the runtime setting."},
			{Name: "compaction_guard_prefix", Type: pluginapi.ConfigFieldTypeString, Default: "", Description: "Check summaries when the last user message begins with this prefix. Empty disables the guard."},
		},
	}
}
