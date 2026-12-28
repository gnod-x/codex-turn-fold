//go:build cgo

package main

import (
	"fmt"
	"strings"

	"github.com/gnod-x/codex-turn-fold/internal/fold"
	"gopkg.in/yaml.v3"
)

type pluginConfig struct {
	fold.Config              `yaml:",inline"`
	Prefix                   yaml.Node `yaml:"compaction_guard_prefix"`
	UpstreamDomains          []string  `yaml:"upstream_domains"`
	MaxLargeInFlight         int       `yaml:"max_large_in_flight"`
	MaxRequestBytes          int       `yaml:"max_request_bytes"`
	MaxProcessedRequestBytes int       `yaml:"max_processed_request_bytes"`
	MemoryLimitMiB           int       `yaml:"memory_limit_mib"`
}

func parseConfig(raw []byte) (pluginConfig, error) {
	cfg := pluginConfig{Config: fold.DefaultConfig()}
	if len(strings.TrimSpace(string(raw))) > 0 {
		var doc yaml.Node
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return cfg, fmt.Errorf("invalid codex-turn-fold YAML")
		}
		if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
			fields := doc.Content[0].Content
			for i := 0; i < len(fields); i += 2 {
				if fields[i].Value != "upstream_domains" {
					continue
				}
				if fields[i+1].Kind != yaml.SequenceNode {
					return cfg, fmt.Errorf("upstream_domains must be an array of hostnames, use [] to disable")
				}
				for _, item := range fields[i+1].Content {
					if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
						return cfg, fmt.Errorf("each upstream domain must be a string")
					}
				}
			}
		}
		if err := doc.Decode(&cfg); err != nil {
			return cfg, fmt.Errorf("invalid codex-turn-fold YAML")
		}
	}
	if err := validateConfig(cfg); err != nil {
		return cfg, err
	}
	for i, value := range cfg.UpstreamDomains {
		host := normalizeDomain(value)
		if host == "" {
			return cfg, fmt.Errorf("upstream_domains[%d] must be an exact hostname without scheme, port, path or wildcard", i)
		}
		cfg.UpstreamDomains[i] = host
	}
	return cfg, nil
}

func validateConfig(cfg pluginConfig) error {
	if err := fold.ValidateConfig(cfg.Config); err != nil {
		return err
	}
	if cfg.MaxLargeInFlight < 0 || cfg.MaxRequestBytes < 0 || cfg.MaxProcessedRequestBytes < 0 {
		return fmt.Errorf("request limits must not be negative")
	}
	if cfg.MemoryLimitMiB < 0 || cfg.MemoryLimitMiB > 4096 {
		return fmt.Errorf("memory_limit_mib must be between 0 and 4096")
	}
	return nil
}
