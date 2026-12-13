// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package webhook is the control plane's webhook endpoint resource: the destinations a workspace's
// routing scripts call, their signing secrets, and the third-party credential a call may carry
// instead of Corbie's signature (core/ARCHITECTURE.md, "Control plane"). It points an endpoint at
// the signing material the routing call path already verifies and does not deliver webhooks itself.
// Signing secrets and credential values live in OpenBao; Postgres holds only their references.
package webhook
