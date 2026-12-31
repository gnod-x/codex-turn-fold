//go:build cgo

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/gnod-x/codex-turn-fold/internal/fold"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type codexTurnFoldPlugin struct {
	cfg                   pluginConfig
	routes                *upstreamRoutes
	slots                 *largeSlots
	compactionGuardPrefix string
	guard                 *compactGuard
}

var _ pluginapi.RequestInterceptor = (*codexTurnFoldPlugin)(nil)

func (p *codexTurnFoldPlugin) Identifier() string { return pluginName }

func rejectRequest(status int, code string) pluginapi.RequestInterceptResponse {
	return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: status,
		ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
		ResponseBody:    []byte(fmt.Sprintf(`{"error":{"type":"%s","code":"%s","message":"Request rejected locally before upstream execution; original history is unchanged."}}`, code, code))}
}

// The host calls completion after the last response chunk. Reconfiguration
// keeps the same set so outstanding requests count towards a new limit.
type largeSlots struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (s *largeSlots) acquire(id string, limit int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || (!s.ids[id] && len(s.ids) >= limit) {
		return false
	}
	s.ids[id] = true
	return true
}

func (s *largeSlots) release(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.ids, id)
	s.mu.Unlock()
}

func (p *codexTurnFoldPlugin) InterceptRequestBeforeAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	cfg := p.cfg
	if !cfg.Enabled {
		return pluginapi.RequestInterceptResponse{}, nil
	}
	if cfg.MaxRequestBytes > 0 && len(req.Body) > cfg.MaxRequestBytes {
		return rejectRequest(http.StatusRequestEntityTooLarge, "request_size_limit"), nil
	}
	if cfg.MaxLargeInFlight > 0 && len(req.Body) >= 1<<20 && !p.slots.acquire(req.RequestID, cfg.MaxLargeInFlight) {
		return rejectRequest(http.StatusServiceUnavailable, "large_request_capacity"), nil
	}
	if cfg.UpstreamDomains != nil || !cfg.ModelAllowed(req.Model, req.RequestedModel) {
		return pluginapi.RequestInterceptResponse{}, nil
	}
	return p.process(ctx, req, true, cfg.CompactionGuardDomains == nil), nil
}

func (p *codexTurnFoldPlugin) InterceptRequestAfterAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	cfg := p.cfg
	if !cfg.Enabled || (cfg.UpstreamDomains == nil && cfg.CompactionGuardDomains == nil) {
		return pluginapi.RequestInterceptResponse{}, nil
	}
	// A retry may select a different destination with the same request ID.
	p.clearGuard(req.RequestID)
	if !cfg.ModelAllowed(req.Model, req.RequestedModel) {
		return pluginapi.RequestInterceptResponse{}, nil
	}
	var host string
	if len(cfg.UpstreamDomains) > 0 || len(cfg.CompactionGuardDomains) > 0 {
		var warn bool
		host, warn = p.routes.selectedHost(req.Metadata)
		if warn {
			pluginLog(ctx, logLevelWarn, "codex-turn-fold route lookup missed selected codex auth; check gateway config path or host compatibility", nil)
		}
	}
	shouldFold := host != "" && slices.Contains(cfg.UpstreamDomains, host)
	guardDomains := cfg.CompactionGuardDomains
	if guardDomains == nil {
		guardDomains = cfg.UpstreamDomains
	}
	shouldGuard := host != "" && slices.Contains(guardDomains, host)
	return p.process(ctx, req, shouldFold, shouldGuard), nil
}

func (p *codexTurnFoldPlugin) clearGuard(id string) {
	if p.guard == nil {
		return
	}
	p.guard.mu.Lock()
	delete(p.guard.streams, id)
	p.guard.mu.Unlock()
}

func (p *codexTurnFoldPlugin) process(ctx context.Context, req pluginapi.RequestInterceptRequest, shouldFold, shouldGuard bool) pluginapi.RequestInterceptResponse {
	if shouldGuard && p.guard != nil && fold.LastUserHasPrefix(req.Body, p.compactionGuardPrefix) && !p.guard.reserve(req.RequestID) {
		p.slots.release(req.RequestID)
		logGuard(ctx, "capacity", 0, 0)
		return rejectCompactionGuardCapacity()
	}
	if !shouldFold {
		return pluginapi.RequestInterceptResponse{}
	}
	result, ok := fold.Request(req.Body, p.cfg.Config)
	size := len(req.Body)
	if ok {
		size = len(result.Body)
	}
	if limit := p.cfg.MaxProcessedRequestBytes; limit > 0 && size > limit {
		p.clearGuard(req.RequestID)
		p.slots.release(req.RequestID)
		return rejectRequest(http.StatusRequestEntityTooLarge, "processed_history_size_limit")
	}
	if !ok {
		return pluginapi.RequestInterceptResponse{}
	}
	pluginLog(ctx, logLevelInfo, fmt.Sprintf("codex-turn-fold folded input: turns=%d epochs=%d kept=%d bytes=%d->%d", result.OriginalTurns, result.Epochs, result.KeptTurns, len(req.Body), len(result.Body)), map[string]any{
		"model":      req.Model,
		"orig_turns": result.OriginalTurns,
		"epochs":     result.Epochs,
		"kept_turns": result.KeptTurns,
		"orig_bytes": len(req.Body),
		"new_bytes":  len(result.Body),
	})
	return pluginapi.RequestInterceptResponse{
		Body:         result.Body,
		ClearHeaders: []string{"Content-MD5", "Digest", "Content-Digest", "Repr-Digest"},
	}
}
