// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package archive consumes S3EgressTask work from the S3_EGRESS JetStream
// stream's s3.egress subject, resolves storage settings under the task's tenant,
// and uploads the stored message, read from the SPOOL object store, to object
// storage. Transient API/network
// failures and limiter pressure use delayed NAKs; invalid, expired, and
// terminal tasks are acknowledged. A conditional PutObject prevents overwrites:
// a retry that finds the task's unique object key already present is treated as
// delivered, so routing must include task.id and must not reuse keys for
// different messages. The task tenant and storage_ref are always queried
// together; failure to resolve an active tenant-owned integration is terminal,
// never a reason to try another tenant's credentials.
//
// A workspace under an access hold has its archive tasks deferred, because the
// hold stops members and the workspace's mail from being used. An outbound hold
// does not stop archiving: the message was already accepted and stored, and
// keeping it is what the delivery design promises while only sending is
// paused.
//
// # Task contract and delivery flow
//
// The wire contract is api/corbie/egress/v1.S3EgressTask. Each task carries
// metadata (task, tenant, listener, accepted_at, routing decision),
// a payload (spool key, size, and digest), the original envelope, the header
// block that completes the stored message, and a destination of
// storage_ref plus object_key. Object keys must be valid UTF-8, at most 1024
// bytes, bucket-relative, use / separators, end in .eml, and contain no empty,
// "." or ".." segments or control characters. The worker unmarshals the task,
// derives the attempt count, validates fields, key, payload limit, and deadline,
// copies the header block and the stored message to a scratch file, checking the
// object's size and digest (a missing or corrupt message fails the task; a spool
// it cannot read now defers it), loads the active (tenant_id, storage_ref) row, reads
// credentials and bucket config from Vault, reserves per-bucket capacity, emits
// an attempted status, streams the scratch copy with PutObject, removes it, then acks or
// delayed-naks. Malformed protobuf is acked without delivery; invalid, expired,
// or unsafe tasks are acked after best-effort status and ledger emission so a
// poison message cannot block the consumer.
//
// # Storage resolution and object writes
//
// The task carries only an opaque storage_ref; credentials and bucket settings
// never travel through JetStream. The worker requires an active matching
// Postgres row and reads access_key, secret_key, bucket_name, region, optional
// endpoint_url, and optional force_path_style from Vault under
// secret/tenants/<tenant_id>/integrations/s3/<storage_ref>. An empty endpoint
// uses the AWS endpoint for the region; a custom absolute HTTP(S) endpoint
// supports S3-compatible systems such as MinIO, with optional path-style
// addressing. Missing, inactive, or invalid integrations are terminal and are
// acked rather than retried. Uploads set Content-Type message/rfc822, the
// declared size as content length, If-None-Match: * to prevent replacement, and
// task/tenant/listener/acceptance metadata. The AWS SDK internal retryer is
// disabled so JetStream is the single retry scheduler. PreconditionFailed and
// ConditionalRequestConflict count as delivered because an object already
// occupies the key; existing content is never compared, so routing must generate
// a unique key per intended message.
//
// # Retry and limits
//
// JetStream delayed NAKs schedule retries with jittered backoff from
// s3_egress.retry.*, a one-second minimum, and a cap at the task's remaining
// 24-hour lifetime. HTTP 429/5xx, timeouts, cancellation, network errors, and
// retryable S3 codes such as SlowDown are delayed-nacked; per-bucket rate or
// concurrency pressure is delayed-nacked; all other S3 responses are terminal
// and acked. Each process maintains a token bucket and semaphore keyed by
// endpoint host plus bucket, so per-bucket limits are process-local and multiple
// replicas multiply the effective aggregate capacity.
//
// # Status and ledger events
//
// The worker publishes a best-effort attempt event on the listener's client
// notification stream when the listener has notifications enabled; publish
// failures never affect object delivery or retries. The same outcomes are published as best-effort MailEvent ledger facts with
// delivery channel MAIL_DELIVERY_CHANNEL_S3 and do not change the
// acknowledgement decision.
package archive
