// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package luabox

import (
	"context"
	"errors"
	"testing"
)

// newTestEngine returns an engine over the built guest. A missing artifact
// skips loudly (run make luabox-wasm); a stale artifact fails.
func newTestEngine(tb testing.TB) *Engine {
	tb.Helper()
	engine, err := NewEngine(context.Background())
	if errors.Is(err, ErrGuestUnavailable) {
		tb.Skip("SKIPPING sandbox tests: guest artifact missing; run make luabox-wasm")
	}
	if err != nil {
		tb.Fatalf("NewEngine: %v", err)
	}
	tb.Cleanup(func() { _ = engine.Close(context.Background()) })
	return engine
}
