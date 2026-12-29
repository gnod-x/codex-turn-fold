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
	CompactionGuardDomains   []string  `yaml:"compaction_guard_domains"`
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
		// Keep the node types so YAML cannot coerce numbers to strings or
		// interpret null as an omitted list, including in merged mappings.
		var domainNodes struct {
			Upstream yaml.Node `yaml:"upstream_domains"`
			Guard    yaml.Node `yaml:"compaction_guard_domains"`
		}
		if err := doc.Decode(&domainNodes); err != nil {
			return cfg, fmt.Errorf("invalid codex-turn-fold YAML")
		}
		if err := validateDomainNode("upstream_domains", domainNodes.Upstream); err != nil {
			return cfg, err
		}
		if err := validateDomainNode("compaction_guard_domains", domainNodes.Guard); err != nil {
			return cfg, err
		}
		if err := doc.Decode(&cfg); err != nil {
			return cfg, fmt.Errorf("invalid codex-turn-fold YAML")
		}
	}
	if err := validateConfig(cfg); err != nil {
		return cfg, err
	}
	if err := normalizeDomains("upstream_domains", cfg.UpstreamDomains); err != nil {
		return cfg, err
	}
	if err := normalizeDomains("compaction_guard_domains", cfg.CompactionGuardDomains); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func validateDomainNode(name string, node yaml.Node) error {
	if node.Kind == 0 {
		return nil
	}
	if node.Kind != yaml.SequenceNode || node.ShortTag() != "!!seq" {
		return fmt.Errorf("%s must be an array of hostnames, use [] to disable", name)
	}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
			return fmt.Errorf("each %s entry must be a string", name)
		}
	}
	return nil
}

func normalizeDomains(name string, domains []string) error {
	for i, value := range domains {
		host := normalizeDomain(value)
		if host == "" {
			return fmt.Errorf("%s[%d] must be an exact hostname without scheme, port, path or wildcard", name, i)
		}
		domains[i] = host
	}
	return nil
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
