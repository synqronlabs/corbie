// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package httpguard validates callback URLs and dials untrusted destinations
// only after resolving and rejecting non-public addresses. This prevents
// server-side request forgery, including redirect-based escape paths; callers
// must retain the no-redirect client behavior and must not perform a separate
// unguarded DNS lookup followed by a dial. The package owns no NATS subjects or
// durable state. DNS, TLS, and network errors are returned to the operation
// boundary for its retry decision.
package httpguard
