// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package feedbackreport parses MIME DSN and ARF reports into normalized
// delivery recipients, feedback signals, and correlation tokens. It only
// extracts evidence: callers must verify feedback tokens against their stored
// tenant/listener/task ownership before applying suppressions. The parser owns
// no NATS subjects or durable state; malformed reports return contextual errors
// so consumers can distinguish poison input from retryable storage failures.
package feedbackreport
