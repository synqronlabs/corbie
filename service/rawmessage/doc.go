// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package rawmessage serves authorized raw .eml messages from the SPOOL object
// store over HTTP.
//
// It is an internal service: endpoints are GET /messages/{task_id}.eml,
// GET /healthz, and GET /readyz, and public TLS and routing are expected at the
// ingress or proxy layer. Clients send the short-lived JWT from
// raw_email.access_token as Authorization: Bearer <token>; query-string tokens
// are never accepted.
//
// # Verification
//
// The service verifies HS256 JWTs against raw_message.signing.keys by kid and
// checks issuer, audience, exp, nbf, iat, task id, subject, tenant id, listener
// id, and the spool key: it must be a spool key, <tenant_id>/<yyyy-mm-dd>/<message_id>,
// of the token's own workspace. Before sending a byte it checks the stored
// object's size and SHA-256 against the token's claims. The object's chunks are
// checked against its digest as they stream; a stream that turns out corrupt, or
// fails after bytes were sent, aborts the connection, so a client never sees a
// clean truncated message.
//
// # Responses and errors
//
// Successful responses set Content-Type message/rfc822, a task-named
// Content-Disposition attachment, Cache-Control private, no-store, and
// X-Content-Type-Options nosniff. Missing, malformed, expired, or invalid tokens
// return 401; a valid token that does not authorize the path, or names a spool
// key that is not one or belongs to another workspace, returns 403; an
// authorized but missing message returns 404; a stored message whose size or
// hash differs from the token's returns 409; a spool that cannot be read now
// returns 503; unsupported methods return 405. Responses carry Content-Length
// and no byte ranges, and never include tokens or spool keys.
package rawmessage
