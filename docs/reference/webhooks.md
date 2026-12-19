---
title: Stream Payloads & Request Signing Reference
description: JSON schemas for Client Notification Stream events, the routing decision, and the signed headers on routing-script corbie.http requests and webhook subscription deliveries.
sidebar:
  order: 3
---

Corbie publishes a v1 event model on each listener's [Client Notification Stream](../concepts/webhooks-and-events/client-notification-stream.md), which can also be delivered to [webhook subscriptions](../concepts/webhooks-and-events/client-notification-stream.md#receiving-events-on-a-webhook), and signs every `corbie.http` request and notification webhook delivery made to one of your webhook endpoints, except deliveries to an endpoint with a stored credential, which carry that credential instead of a signature.

## `corbie.http` request headers

Every request a routing script makes with `corbie.http` includes:

| Header | Description |
| --- | --- |
| `X-Corbie-Webhook-ID` | A unique UUID for this request. |
| `X-Corbie-Timestamp` | Unix epoch seconds (`int64`) when the signature was generated. |
| `X-Corbie-Signature-Kid` | Key identifier (`kid`) of the endpoint signing secret used. |
| `X-Corbie-Signature` | `sha256=<hex-hmac>` computed over `<timestamp>\n<request id>\n<METHOD>\n<host>\n<path_and_query>\n<sha256_hex(body)>`. |
| `X-Corbie-Listener` | UUID of the listener whose script made the call. Not signed. |
| `X-Corbie-Revision` | UUID of the script revision that made the call. Not signed. |

The signature covers only the six components listed for `X-Corbie-Signature`. `X-Corbie-Listener` and `X-Corbie-Revision` are unsigned context: use them for logging and routing, not for authorization.

Plus any `content-type`, `accept`, `accept-language`, `idempotency-key`, or `x-*` header the script set. See [Webhook Endpoints & Signatures](../concepts/webhooks-and-events/webhooks.md) for verification code.

## Notification webhook request headers

Each event a [webhook subscription](../concepts/webhooks-and-events/client-notification-stream.md#receiving-events-on-a-webhook) delivers is a `POST` whose body is the event payload below, with:

| Header | Description |
| --- | --- |
| `Content-Type` | `application/json`. |
| `X-Corbie-Event` | The event type: `accepted`, `attempt`, or `fault` today. Ignore types you do not recognise. Not signed. |
| `X-Corbie-Listener` | UUID of the listener the event belongs to. Not signed. |
| `X-Corbie-Webhook-ID` | The event's ID, the same on every retry. Covered by the signature; in credential mode it is sent unsigned (authenticated by the stored credential over TLS). |
| `X-Corbie-Timestamp`, `X-Corbie-Signature-Kid`, `X-Corbie-Signature` | As for `corbie.http`, computed over the same six components. Absent when the endpoint has a stored credential, which is sent instead. |

When the endpoint has a stored credential, `X-Corbie-Timestamp`, `X-Corbie-Signature-Kid`, and `X-Corbie-Signature` are omitted and the credential header is sent instead. `X-Corbie-Event`, `X-Corbie-Listener`, and `X-Corbie-Webhook-ID` are still sent so a receiver can identify and deduplicate deliveries, but they are **not signed**: the delivery is authenticated by the stored credential over TLS. This differs deliberately from `corbie.http`, which omits every `X-Corbie-` header in credential mode because it calls a third-party API; subscriptions keep these headers because duplicate retry detection matters more for event deliveries. A receiver that needs cryptographic proof of origin and integrity should use signing instead of a stored credential.

## 1. Acceptance payload (`accepted`)

Published to `tenant.<tenant_id>.listener.<listener_id>.events.accepted`:

| Field | Type | Description |
| --- | --- | --- |
| `task_id` | `string` | Unique task UUID (`correlation_id` for downstream side-effect attempts). |
| `tenant_id` | `string` | Workspace UUID. |
| `listener_id` | `string` | Listener UUID that accepted the message. |
| `message_ref` | `string` | Corbie message reference. On a submission listener it equals the `message_ref=` in the submission reply. One message fanned out to several recipients shares one `message_ref` across several `task_id` values. |
| `attempt` | `uint64` | Always `1`. |
| `accepted_at_utc` | `int64` | Unix timestamp (seconds) when the listener accepted the message. |
| `occurred_at_utc` | `int64` | Unix timestamp (seconds) when this payload was emitted. |
| `routing_decision` | `object` | What the listener's routing script did; see below. |
| `verdicts` | `object?` | [Rspamd](https://rspamd.com/) scan results (`action`, `score`, `required_score`, `is_spam`, `has_malware`, `malware_names`, `is_skipped`, `error`). |
| `envelope` | `object` | `{ mail_from: string, return_path?: string, rcpt_to: string[] }`, the SMTP envelope as the listener accepted it. `mail_from` is the client's `MAIL FROM` (empty for a null reverse path). `return_path` is the reverse path Corbie delivers with when it rewrote it: on a Submission listener, the per-delivery bounce address `b+<token>@bounces.<domain>` ([bounces and complaints](../concepts/deliverability/bounces-and-complaints.md)). It is omitted when no rewrite applies: always on MTA listeners, and on Submission listeners for a null reverse path (`MAIL FROM:<>`) or a dropped message. |
| `message` | `object` | Parsed RFC 5322 summary (`subject`, `from`, `to`, `cc`, `message_id`, `date`). |
| `headers` | `object[]` | Sorted array of `{ name: string, value: string }` decoded message headers, including the MTA-prepended `Authentication-Results` on inbound mail. |
| `raw_email` | `object` | `{ url, token_type, access_token, expires_at_utc, size_bytes, sha256_hex, content_type }` (populated on MTA listeners; empty on Submission listeners). |

### `routing_decision`

| Field | Type | Description |
| --- | --- | --- |
| `terminal_action` | `string` | The resolved terminal, such as `TERMINAL_ACTION_TYPE_RELAY` or `TERMINAL_ACTION_TYPE_DROP`. |
| `used_listener_default` | `bool` | `true` when the listener-type default applied: no published script, no terminal staged, or a submission script fault. (An MTA script fault defers the message and publishes a [`fault` event](#3-routing-script-fault-payload-fault) instead.) |
| `script_revision_id` | `string?` | UUID of the script revision that ran. |
| `script_revision` | `int?` | Its revision number. |
| `intents` | `object[]` | Executed side effects: `{ kind, header?, value?, address?, ref?, pool?, key?, template? }`, where `kind` is `header.set`, `header.append`, `header.remove`, `recipients.add`, `archive.s3`, or `forward.smtp`. |
| `skipped` | `object[]?` | Side effects that failed an execution-time check: `{ intent, reason }`. |
| `log` | `string[]` | The script's `corbie.log` lines (up to 8 of 256 bytes, line breaks escaped). |
| `fault` | `object?` | `{ reason, message, line? }` when the script faulted. `reason` is `runtime_error`, `deadline_exceeded`, `memory_exhausted`, `invalid_effect`, `routing_budget_exhausted`, or `quarantined`. |
| `http_calls` | `object[]?` | One entry per `corbie.http` call: `{ endpoint, status, duration_ms, timeout_ms, request_bytes, response_bytes, error?, cached? }`. `timeout_ms` is the timeout actually applied after the 800 ms maximum and the remaining transaction budget. `cached` is `true` when an identical call for another recipient of the same message reused the earlier result, so it was not called again. Bodies are never recorded. |

## 2. Egress attempt payloads (`attempt`)

Published to `tenant.<tenant_id>.listener.<listener_id>.events.attempt` for both delivery channels (`smtp` and `s3`).

### `channel: "smtp"`

| Field | Type | Description |
| --- | --- | --- |
| `channel` | `string` | Always `"smtp"`. |
| `task_id` | `string` | Outbound SMTP task UUID. |
| `tenant_id` | `string` | Workspace UUID. |
| `listener_id` | `string` | Originating listener UUID. |
| `message_ref` | `string` | The message's `message_ref`, so an attempt groups with the rest of its fan-out without resolving the accepted event. |
| `correlation_id` | `string?` | Accepted message `task_id` when spawned by an inbound effect (`corbie.forward:smtp`, `corbie.relay:smtp`, `corbie.reply`). |
| `status` | `string` | `"attempted"`, `"delivered"`, `"deferred"`, `"failed"`, `"expired"`, or `"suppressed"`. |
| `attempt` | `uint64` | 1-based attempt counter for this task. |
| `accepted_at_utc` | `int64` | Unix timestamp (seconds) when the message was accepted. |
| `occurred_at_utc` | `int64` | Unix timestamp (seconds) when the attempt finished. |
| `source_ip` | `string?` | Egress source IP address used for the connection. |
| `destination_domain` | `string?` | Recipient domain being delivered to. |
| `remote_host` | `string?` | Remote MX or smarthost hostname contacted. |
| `smtp_code` | `int?` | 3-digit SMTP reply code (for example `250`, `421`, `550`). |
| `enhanced_status_code` | `string?` | RFC 2034 enhanced status code (for example `"2.0.0"`, `"4.7.0"`, `"5.1.1"`). |
| `reason` | `string?` | Normalized delivery reason (`delivered`, `smtp_transient`, `smtp_permanent`, `destination_throttled`, `require_tls_unsupported`, `extension_smtputf8`, `extension_8bitmime`, `dns_failure`, `no_mx_records`, `tls_failure`, `timeout`, etc.). |
| `remote_response` | `string?` | Truncated (up to 512 bytes) remote SMTP server response line. |
| `next_retry_at_utc` | `int64?` | Scheduled Unix timestamp (seconds) for the next retry when `status == "deferred"`. |

### `channel: "s3"`

| Field | Type | Description |
| --- | --- | --- |
| `channel` | `string` | Always `"s3"`. |
| `task_id` | `string` | S3 egress task UUID. |
| `tenant_id` | `string` | Workspace UUID. |
| `listener_id` | `string` | Originating MTA listener UUID. |
| `message_ref` | `string` | The message's `message_ref`, so an attempt groups with the rest of its fan-out without resolving the accepted event. |
| `correlation_id` | `string?` | Accepted message `task_id`. |
| `status` | `string` | `"attempted"`, `"delivered"`, `"deferred"`, `"failed"`, or `"expired"`. |
| `attempt` | `uint64` | 1-based attempt counter. |
| `accepted_at_utc` | `int64` | Unix timestamp (seconds) when the message was accepted. |
| `occurred_at_utc` | `int64` | Unix timestamp (seconds) when the upload attempt finished. |
| `storage_ref` | `string?` | Workspace storage integration reference. |
| `bucket_name` | `string?` | Target S3 bucket name. |
| `object_key` | `string?` | Rendered `.eml` object key. |
| `endpoint_host` | `string?` | S3 endpoint hostname. |
| `status_code` | `int?` | HTTP status code returned by the object store. |
| `error_code` | `string?` | S3 error code when an upload fails. |
| `message` | `string?` | Truncated diagnostic message. |
| `next_retry_at_utc` | `int64?` | Next retry timestamp when `status == "deferred"`. |

## 3. Routing-script fault payload (`fault`)

Published to `tenant.<tenant_id>.listener.<listener_id>.events.fault` when an MTA listener's routing script faults. The fault defers the message with `451 4.3.0`, so the sender retries and no `accepted` event exists. Fault events are sampled: at most one per script revision per minute from each Corbie replica.

| Field | Type | Description |
| --- | --- | --- |
| `tenant_id`, `listener_id` | `string` | The listener whose script faulted. |
| `message_ref` | `string` | The deferred transaction's reference (the `support_ref` the sender saw). |
| `occurred_at_utc` | `int64` | When the fault happened. |
| `script_revision_id`, `script_revision` | `string`, `int32` | The published revision that faulted. |
| `mail_from`, `recipient` | `string` | The envelope sender and the recipient whose script faulted. |
| `smtp_response` | `string` | The response the sender received, for example `451 4.3.0 temporarily unable to accept this message; try again later`. |
| `fault` | `object` | `{ reason, message, line? }`, with the same reasons as `routing_decision.fault`. |
| `log` | `string[]` | The script's `corbie.log` lines before the fault. |
| `http_calls` | `object[]?` | The script's `corbie.http` calls, as in `routing_decision.http_calls`. |
| `suppressed_faults` | `uint64` | Faults of the same revision this replica did not report since its previous `fault` event. |

## Identifying an event

Payloads carry no event-type field. On the stream, the subject says what an event is (`events.accepted`, `events.attempt`, or `events.fault`); on a webhook delivery, the `X-Corbie-Event` header does. An attempt's `channel` says which worker produced it (`smtp` or `s3`).
