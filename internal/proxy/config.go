package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gnod-x/codex-turn-fold/internal/fold"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen                string        `yaml:"listen"`
	Upstream              string        `yaml:"upstream"`
	UpstreamKeyEnv        string        `yaml:"upstream_key_env"`
	ClientKeyEnv          string        `yaml:"client_key_env"`
	MaxBodyBytes          int64         `yaml:"max_body_bytes"`
	MaxInFlight           int           `yaml:"max_in_flight"`
	ReadTimeout           time.Duration `yaml:"read_timeout"`
	ResponseHeaderTimeout time.Duration `yaml:"response_header_timeout"`
	ShutdownTimeout       time.Duration `yaml:"shutdown_timeout"`
	Fold                  fold.Config   `yaml:"fold"`
}

func DefaultConfig() Config {
	return Config{
		Listen:                "127.0.0.1:8186",
		MaxBodyBytes:          32 << 20,
		MaxInFlight:           4,
		ReadTimeout:           2 * time.Minute,
		ResponseHeaderTimeout: 2 * time.Minute,
		ShutdownTimeout:       15 * time.Second,
		Fold:                  fold.DefaultConfig(),
	}
}

func ParseConfig(raw []byte) (Config, error) {
	cfg := DefaultConfig()
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		// YAML errors can quote arbitrary values. Keep credentials out of logs
		// even when a user accidentally puts a literal secret in the wrong field.
		return cfg, errors.New("invalid YAML configuration: check field names, types and duplicate keys")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return cfg, errors.New("configuration must contain exactly one YAML document")
	}
	return cfg, nil // CLI flags may supply or override required fields.
}

func (cfg Config) Validate() error {
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return errors.New("listen must be a host:port address")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("listen port must be between 1 and 65535")
	}
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	if !loopback && cfg.ClientKeyEnv == "" {
		return errors.New("a non-loopback listener requires client_key_env")
	}
	if _, err := parseUpstream(cfg.Upstream); err != nil {
		return err
	}
	if cfg.MaxBodyBytes < 1 || cfg.MaxBodyBytes > 1<<30 {
		return errors.New("max_body_bytes must be between 1 and 1073741824")
	}
	if cfg.MaxInFlight < 1 || cfg.MaxInFlight > 1024 {
		return errors.New("max_in_flight must be between 1 and 1024")
	}
	if cfg.ReadTimeout <= 0 || cfg.ResponseHeaderTimeout <= 0 || cfg.ShutdownTimeout <= 0 {
		return errors.New("read_timeout, response_header_timeout and shutdown_timeout must be positive durations")
	}
	if err := fold.ValidateConfig(cfg.Fold); err != nil {
		return fmt.Errorf("fold: %w", err)
	}
	return nil
}

func parseUpstream(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" {
		return nil, errors.New("upstream must be an absolute http or https API base URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("upstream must not contain credentials, a query or a fragment; use upstream_key_env for authentication")
	}
	return u, nil
}
