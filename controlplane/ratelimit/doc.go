// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package ratelimit is the control plane's rate-limit resource: the MTA rate-limit overrides at
// global, tenant, and listener scope, and the control-plane operation rate limits with their
// per-tenant overrides. It owns the precedence rules: an override may narrow what it inherits and
// never widens it. The limiter that enforces a policy lives in ratelimit/ at the module root, not
// here (core/ARCHITECTURE.md, "Control plane").
package ratelimit
