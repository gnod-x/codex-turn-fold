package proxy

import (
	"strings"
	"testing"
	"time"
)

func TestConfigDefaultsOverridesAndValidation(t *testing.T) {
	cfg, err := ParseConfig([]byte("upstream: https://example.invalid/api/v1\nfold:\n  models: []\n  trigger_turns: 4\n  chunk_turns: 2\nread_timeout: 3m\n"))
	if err != nil || cfg.Validate() != nil {
		t.Fatalf("valid partial config rejected: %v", err)
	}
	if cfg.Listen != "127.0.0.1:8186" || cfg.ReadTimeout != 3*time.Minute || !cfg.Fold.Enabled || cfg.Fold.MaxOldCallBytes != 16384 || !cfg.Fold.ModelAllowed("other-model", "other-model") {
		t.Fatalf("defaults or explicit empty allowlist lost: %+v", cfg)
	}
	for _, raw := range []string{
		"upstreem: https://example.invalid/v1",
		"upstream: x\nupstream: y",
		"fold:\n  trigger_turnz: 4",
		"max_in_flight: private-test-value",
		"---\nupstream: x\n---\nupstream: y",
	} {
		_, err := ParseConfig([]byte(raw))
		if err == nil || strings.Contains(err.Error(), "private-test-value") {
			t.Fatalf("invalid config accepted or echoed: %q (%v)", raw, err)
		}
	}
	for _, upstream := range []string{"", "ftp://example.invalid", "https://user:private-test-value@example.invalid/v1", "https://example.invalid/v1?token=private-test-value", "https://example.invalid/v1#fragment"} {
		cfg := DefaultConfig()
		cfg.Upstream = upstream
		err := cfg.Validate()
		if err == nil || strings.Contains(err.Error(), "private-test-value") {
			t.Fatalf("invalid upstream accepted or echoed: %q (%v)", upstream, err)
		}
	}
	for _, listen := range []string{"0.0.0.0:8186", "[::]:8186", ":8186", "example.invalid:8186"} {
		cfg := DefaultConfig()
		cfg.Upstream, cfg.Listen = "https://example.invalid/v1", listen
		if cfg.Validate() == nil {
			t.Fatalf("non-loopback listener accepted without authentication: %s", listen)
		}
		cfg.ClientKeyEnv = "LOCAL_TEST_KEY"
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}
