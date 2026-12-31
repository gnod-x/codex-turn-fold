package fold

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	defaultTriggerTurns       = 80
	defaultChunkTurns         = 65
	defaultMaxOldOutputBytes  = 16384
	defaultMaxOldCallBytes    = 16384
	defaultMaxOldMessageBytes = 65536
)

type Config struct {
	Enabled              bool     `yaml:"enabled"`
	Models               []string `yaml:"models"`
	SkipModels           []string `yaml:"skip_models"`
	TriggerTurns         int      `yaml:"trigger_turns"`
	TriggerBytes         int      `yaml:"trigger_bytes"`
	ChunkTurns           int      `yaml:"chunk_turns"`
	MaxOldOutputBytes    int      `yaml:"max_old_output_bytes"`
	MaxOldCallBytes      int      `yaml:"max_old_call_bytes"`
	MaxOldMessageBytes   int      `yaml:"max_old_message_bytes"`
	KeepReasoningSummary bool     `yaml:"keep_reasoning_summary"`
}

func DefaultConfig() Config {
	return Config{
		Enabled:            true,
		Models:             []string{"gpt-6.1-sol"},
		SkipModels:         []string{"codex-auto-review"},
		TriggerTurns:       defaultTriggerTurns,
		ChunkTurns:         defaultChunkTurns,
		MaxOldOutputBytes:  defaultMaxOldOutputBytes,
		MaxOldCallBytes:    defaultMaxOldCallBytes,
		MaxOldMessageBytes: defaultMaxOldMessageBytes,
	}
}

func ParseConfig(raw []byte) (Config, error) {
	cfg := DefaultConfig()
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return cfg, fmt.Errorf("invalid codex-turn-fold config: %w", err)
		}
	}
	if err := ValidateConfig(cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func ValidateConfig(cfg Config) error {
	if cfg.TriggerBytes < 0 {
		return fmt.Errorf("trigger_bytes must not be negative")
	}
	if cfg.TriggerTurns < 2 {
		return fmt.Errorf("trigger_turns must be >= 2")
	}
	if cfg.ChunkTurns < 1 {
		return fmt.Errorf("chunk_turns must be >= 1")
	}
	if cfg.ChunkTurns >= cfg.TriggerTurns {
		return fmt.Errorf("chunk_turns must be < trigger_turns")
	}
	if cfg.MaxOldOutputBytes < 0 || cfg.MaxOldCallBytes < 0 || cfg.MaxOldMessageBytes < 0 {
		return fmt.Errorf("byte caps must not be negative")
	}
	return nil
}

func (cfg Config) ModelAllowed(model, requested string) bool {
	for _, skip := range cfg.SkipModels {
		skip = strings.TrimSpace(skip)
		if skip != "" && (strings.EqualFold(skip, model) || strings.EqualFold(skip, requested)) {
			return false
		}
	}
	if len(cfg.Models) == 0 {
		return true
	}
	for _, allowed := range cfg.Models {
		allowed = strings.TrimSpace(allowed)
		if allowed != "" && (strings.EqualFold(allowed, model) || strings.EqualFold(allowed, requested)) {
			return true
		}
	}
	return false
}
