//go:build cgo

package main

import (
	"github.com/gnod-x/codex-turn-fold/internal/fold"
	"github.com/gnod-x/codex-turn-fold/internal/testutil"
)

func testConfig() pluginConfig { return pluginConfig{Config: fold.DefaultConfig()} }

func syntheticBody(turns int, prefix string) []byte {
	return testutil.SyntheticBody(turns, prefix)
}
