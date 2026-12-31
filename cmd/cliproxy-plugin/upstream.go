//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

func normalizeDomain(raw string) string {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if len(host) > 253 {
		return ""
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return ""
			}
		}
	}
	return host
}

// CPA v8.1.4 excludes inline API keys from host.auth.get_runtime. Match its
// selected_auth_index against the mounted v8 configuration. Never use the
// inbound Host, forwarded headers, request body or session affinity as a route.
type upstreamRoutes struct {
	mu        sync.Mutex
	file      os.FileInfo
	hosts     map[string]string
	warned    bool
	warnState routeConfigState
}

// Warning state contains file metadata and a fixed failure category only.
// Never retain configuration contents, credentials or missed auth indices.
type routeConfigState struct {
	file  os.FileInfo
	issue string
}

func (s routeConfigState) same(other routeConfigState) bool {
	if s.issue != other.issue {
		return false
	}
	if s.file == nil || other.file == nil {
		return s.file == nil && other.file == nil
	}
	return sameConfig(s.file, other.file)
}

// Only these fields affect Auth.indexSeed for native Codex groups. The group
// connection pool is inherited field by field (config.expandV8Groups).
type routePool struct {
	Enabled *bool   `yaml:"enabled"`
	Timeout *string `yaml:"idle-conn-timeout"`
	MaxIdle *int    `yaml:"max-idle-conns-per-host"`
}

func poolSeed(group, key *routePool) string {
	if group == nil && key == nil {
		return ""
	}
	var enabled, timeout, maxIdle string
	for _, pool := range []*routePool{group, key} {
		if pool == nil {
			continue
		}
		if pool.Enabled != nil {
			enabled = strconv.FormatBool(*pool.Enabled)
		}
		if pool.Timeout != nil {
			timeout = strings.TrimSpace(*pool.Timeout)
		}
		if pool.MaxIdle != nil {
			maxIdle = strconv.Itoa(*pool.MaxIdle)
		}
	}
	return "\x00pool:" + enabled + "\x00" + timeout + "\x00" + maxIdle
}

// Mirrors sdk/cliproxy/auth/types.go in the pinned gateway. Only the opaque
// runtime index and hostname survive parsing. Never log seeds or YAML errors.
func codexIndex(baseURL, key, pool string) string {
	h := sha256.New()
	io.WriteString(h, "codex-api-key:")
	io.WriteString(h, baseURL)
	io.WriteString(h, "+")
	io.WriteString(h, key)
	io.WriteString(h, pool)
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func parseRoutes(data []byte) map[string]string {
	var gateway struct {
		APIKeys struct {
			Codex []struct {
				BaseURL string     `yaml:"base-url"`
				Pool    *routePool `yaml:"connection-pool"`
				Keys    []struct {
					Value string     `yaml:"api-key"`
					Pool  *routePool `yaml:"connection-pool"`
				} `yaml:"keys"`
			} `yaml:"codex"`
		} `yaml:"api-keys"`
	}
	if yaml.Unmarshal(data, &gateway) != nil {
		return nil
	}
	result := make(map[string]string)
	for _, group := range gateway.APIKeys.Codex {
		base := strings.TrimSpace(group.BaseURL)
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			continue
		}
		host := normalizeDomain(u.Hostname())
		if host == "" {
			continue
		}
		for _, key := range group.Keys {
			value := strings.TrimSpace(key.Value)
			if value == "" {
				continue
			}
			index := codexIndex(base, value, poolSeed(group.Pool, key.Pool))
			if prev, exists := result[index]; exists && prev != host {
				result[index] = "" // Ambiguous routes must never opt in.
				continue
			}
			result[index] = host
		}
	}
	return result
}

func sameConfig(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) &&
		a.ModTime() == b.ModTime() && a.Size() == b.Size() && a.Mode() == b.Mode()
}

func (r *upstreamRoutes) lookup(index string) string {
	host, _ := r.lookupWithWarning(index, false)
	return host
}

func (r *upstreamRoutes) lookupWithWarning(index string, warnMiss bool) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	host, state := r.lookupLocked(index)
	warn := warnMiss && host == "" && (!r.warned || !r.warnState.same(state))
	if warn {
		r.warned, r.warnState = true, state
	}
	return host, warn
}

func (r *upstreamRoutes) lookupLocked(index string) (string, routeConfigState) {
	// Use the host working directory. The request cannot choose a path.
	const name = "config.yaml"
	const maxConfigBytes = 2 << 20
	info, err := os.Stat(name)
	state := routeConfigState{file: info}
	if err != nil {
		state.issue = "stat"
		return "", state
	}
	if !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		state.issue = "file"
		return "", state
	}
	if !sameConfig(r.file, info) {
		f, err := os.Open(name)
		if err != nil {
			state.issue = "open"
			return "", state
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
		defer clear(data)
		if err != nil || int64(len(data)) != info.Size() {
			state.issue = "read"
			return "", state
		}
		end, err := f.Stat()
		if err != nil || !sameConfig(info, end) {
			state.issue = "changed"
			return "", state
		}
		hosts := parseRoutes(data)
		if hosts == nil {
			state.issue = "parse"
			return "", state
		}
		r.hosts, r.file = hosts, info
	}
	return r.hosts[index], state
}

// Only native Codex auth selections can resolve a destination. The caller
// emits the fixed warning outside the route lock, without request fields.
func (r *upstreamRoutes) selectedHost(metadata map[string]any) (string, bool) {
	id, _ := metadata["selected_auth_id"].(string)
	if !strings.HasPrefix(id, "codex:apikey:") {
		return "", false
	}
	index, _ := metadata["selected_auth_index"].(string)
	return r.lookupWithWarning(index, true)
}

func (r *upstreamRoutes) matches(domains []string, metadata map[string]any) bool {
	id, _ := metadata["selected_auth_id"].(string)
	index, _ := metadata["selected_auth_index"].(string)
	if len(domains) == 0 || !strings.HasPrefix(id, "codex:apikey:") || index == "" {
		return false
	}
	host := r.lookup(index)
	return host != "" && slices.Contains(domains, host)
}
