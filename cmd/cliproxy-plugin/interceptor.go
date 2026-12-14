//go:build cgo

package main

import (
	"context"
	"fmt"

	"github.com/gnod-x/codex-turn-fold/internal/fold"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type codexTurnFoldPlugin struct {
	cfg                   fold.Config
	compactionGuardPrefix string
	guard                 *compactGuard
}

var _ pluginapi.RequestInterceptor = (*codexTurnFoldPlugin)(nil)

func (p *codexTurnFoldPlugin) Identifier() string { return pluginName }

func (p *codexTurnFoldPlugin) InterceptRequestBeforeAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	if !p.cfg.Enabled || !p.cfg.ModelAllowed(req.Model, req.RequestedModel) {
		return pluginapi.RequestInterceptResponse{}, nil
	}
	if p.guard != nil && fold.LastUserHasPrefix(req.Body, p.compactionGuardPrefix) && !p.guard.reserve(req.RequestID) {
		logGuard(ctx, "capacity", 0, 0)
		return rejectCompactionGuardCapacity(), nil
	}
	result, ok := fold.Request(req.Body, p.cfg)
	if !ok {
		return pluginapi.RequestInterceptResponse{}, nil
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
	}, nil
}

// Folding is deliberately before-auth only. PII's after-auth interceptor must
// see the synthesized user archive regardless of plugin load order.
func (p *codexTurnFoldPlugin) InterceptRequestAfterAuth(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	return pluginapi.RequestInterceptResponse{}, nil
}
