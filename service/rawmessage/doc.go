// Package rawmessage serves authorized raw .eml spool files over HTTP.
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
// id, spool-key safety, claimed size, and claimed SHA-256. The spool key is
// treated as a relative path under message_spool.root_path; absolute paths, path
// traversal, backslashes, missing files, directories, and size or hash
// mismatches are rejected.
//
// # Responses and errors
//
// Successful responses set Content-Type message/rfc822, a task-named
// Content-Disposition attachment, Cache-Control private, no-store, and
// X-Content-Type-Options nosniff. Missing, malformed, expired, or invalid tokens
// return 401; a valid token that does not authorize the path or carries an
// unsafe spool key returns 403; an authorized but missing file returns 404; an
// authorized file that fails size or hash integrity returns 409; unsupported
// methods return 405. Responses never include tokens or absolute filesystem
// paths.
package rawmessage
