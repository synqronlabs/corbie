// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package routingtest provides routing-script evaluators for service tests:
// Default applies the listener-type default without a sandbox, and Script
// compiles a real Lua script and evaluates it in the production sandbox.
package routingtest

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	"corbie.sh/routing/runtime"
)

// TenantSlug is the slug test routers report for every tenant.
const TenantSlug = "test-tenant"

// Default behaves like a listener without a published script.
type Default struct{}

// Evaluate implements the services' script router.
func (Default) Evaluate(_ context.Context, _ runtime.Listener, input runtime.Input) (*policy.Outcome, error) {
	return &policy.Outcome{Terminal: policy.DefaultTerminal(input.Facts.ListenerType), DefaultApplied: true}, nil
}

// TenantSlug implements the services' script router.
func (Default) TenantSlug(context.Context, uuid.UUID) (string, error) { return TenantSlug, nil }

// Router evaluates one compiled script for every listener.
type Router struct {
	evaluator *policy.Evaluator
	revision  policy.Revision
	// Err, when set, is returned by Evaluate as an infrastructure fault.
	Err error
	// Last is the most recent outcome.
	Last *policy.Outcome
}

// Script compiles source for listenerType. poolIDs maps declared pool refs to
// pool IDs. The test skips when the sandbox guest is not built and fails when
// the script does not validate.
func Script(tb testing.TB, listenerType, source string, poolIDs map[string]string) *Router {
	tb.Helper()
	engine, err := luabox.NewEngine(context.Background())
	if errors.Is(err, luabox.ErrGuestUnavailable) {
		tb.Skip("SKIPPING routing script test: guest artifact missing; run make luabox-wasm")
	}
	if err != nil {
		tb.Fatalf("luabox.NewEngine: %v", err)
	}
	tb.Cleanup(func() { _ = engine.Close(context.Background()) })
	report, err := policy.Validate(context.Background(), engine, source, listenerType, nil)
	if err != nil {
		tb.Fatalf("mailpolicy.Validate: %v", err)
	}
	if !report.Valid() {
		tb.Fatalf("script does not validate: %+v", report.Diagnostics)
	}
	report.Dependencies.PoolIDs = poolIDs
	return &Router{
		evaluator: policy.NewEvaluator(engine),
		revision:  policy.Revision{ID: uuid.New(), Number: 1, Bytecode: report.Bytecode, Dependencies: report.Dependencies},
	}
}

// Evaluate implements the services' script router.
func (r *Router) Evaluate(ctx context.Context, listener runtime.Listener, input runtime.Input) (*policy.Outcome, error) {
	if r.Err != nil {
		return nil, r.Err
	}
	revision := r.revision
	revision.ListenerID = listener.ID
	outcome, err := r.evaluator.Evaluate(ctx, revision, policy.Input{Facts: input.Facts, Sets: input.Sets, Deadline: input.Deadline})
	r.Last = outcome
	return outcome, err
}

// TenantSlug implements the services' script router.
func (r *Router) TenantSlug(context.Context, uuid.UUID) (string, error) { return TenantSlug, nil }
