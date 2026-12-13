// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package ratelimit implements token, concurrency, and pending reservations
// with in-memory and Valkey-backed limiters. It owns ephemeral limiter state,
// not tenant policy or durable business state; callers choose bucket keys and
// must include the correct tenant, destination, or resource scope so unrelated
// tenants never share a limit accidentally. Reservations may expire after
// process failure, and pending reservations should be committed only after the
// protected durable side effect succeeds or released when it fails. Retrying a
// denied reservation is safe after RetryAfter; backend errors are returned to
// the caller and must not be treated as an allow decision.
package ratelimit
