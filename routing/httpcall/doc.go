// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package httpcall performs routing-script HTTP calls (corbie.http) to
// tenant-registered endpoints, the existing tenant-scoped webhook_endpoints
// resources. The URL is always the endpoint's: a script chooses only the
// method, an allowlisted set of request headers, query parameters (percent
// encoded here), and the body.
//
// A request is signed with the endpoint's whsec_/whk_ material using the
// webhook signing scheme, unless the endpoint holds a third-party credential:
// then it carries that header (set after the script's, so a script cannot
// replace it) and no signature or X-Corbie- headers. Every request is
// dialed through internal/httpguard (non-public and
// blocked ranges refused, resolved then pinned), sent with mandatory TLS
// verification, and never redirected. Responses are bounded to 64 KiB of body
// and an allowlisted set of headers. A per-endpoint circuit breaker and
// concurrency cap keep one tenant's dead or slow endpoint from consuming the
// SMTP DATA window. Transport failures are values (HTTPResponse.Err), never
// errors, so the script chooses the failure behaviour.
package httpcall
