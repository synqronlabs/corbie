# Events, notification streams, and webhooks

Each listener publishes a v1 event model with three kinds:

| Subject suffix | Kind | Published when |
| --- | --- | --- |
| `tenant.<tenant_id>.listener.<listener_id>.events.accepted` | `accepted` | A Submission or MTA listener accepts a message and its routing script resolves, even if the terminal is `DROP`. Published per accepted recipient context; a recipient suppressed at acceptance (on either listener type, including a mixed-message MTA policy reject) gets **no** `accepted` event and no raw-email link. On Submission listeners `raw_email` is empty; on MTA it is populated. |
| `tenant.<tenant_id>.listener.<listener_id>.events.attempt` | `attempt` | A delivery channel starts (`attempted`) and finishes (`delivered`, `deferred`, `failed`, `expired`; SMTP also `suppressed`) an attempt. `channel` is `smtp` or `s3`. |
| `tenant.<tenant_id>.listener.<listener_id>.events.fault` | `fault` | An MTA listener's routing script faults. The message is deferred with `451` so no `accepted` event exists. Sampled at most once per script revision per minute per replica; `suppressed_faults` counts omitted faults. |

Payloads carry **no event-type field**. Identify an event by the stream subject, the webhook header `X-Corbie-Event` (`accepted`, `attempt`, `fault`), the SDK wrapper (`event.kind` / `NotificationKind`), or for attempts by `channel`. Ignore event types you don't recognize.

## Two ways to receive events

| | Client Notification Stream | Webhook subscription |
| --- | --- | --- |
| Direction | Your worker connects over `wss://` and pulls; explicit ack | Corbie POSTs to your public HTTPS endpoint; `2xx` acks |
| Auth | Listener credential (`username` + `secret`) | HMAC signature (or stored credential header) |
| Network | Works behind NAT/firewalls/laptops | Needs public HTTPS endpoint; no private/loopback/link-local/metadata targets, no redirects |
| Durability | Durable consumer `notify-<listener_id>`, 24-hour retention; redelivered until acked | 24-hour stream retention with retries; paused after repeated failures |
| Scaling | Workers sharing a credential share the consumer as a load-balanced work queue | Your ingress; each subscription has its own independent position, receives every event |
| Prerequisites | Listener notifications enabled | Active webhook endpoint + subscription (notifications need not be enabled) |

Choose the stream for backend workers and apps behind NAT; choose webhook subscriptions for HTTP-only tools or simple push receivers. Both are at-least-once and can deliver out of order or duplicate. Process idempotently (dedupe by event/task ID) and acknowledge only after durable processing.

`accepted` and `attempt` events also exist for outbound submission listeners, so you can track delivery attempts and SMTP diagnostics for sent mail.

## Client Notification Stream

### Enable and connect

```sh
curl -sS -X PUT "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/notifications" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"enabled": true}'
# response: { "enabled": true, "subject": "tenant...events.>", "consumer": "notify-<listener_id>" }
```

Enabling provisions a durable pull consumer and returns the subject/consumer; don't construct them manually. `GET .../notifications` reads the setting. Disabling stops publishing but retains the consumer, so re-enabling does not replay events a client already handled. Use a listener credential on the same listener: on a submission listener the same credential used for SMTP also reads the stream; on an MTA listener mint a credential specifically for stream consumption. Multiple workers connecting with the same listener credential share the durable consumer as a work queue.

### Consume with the SDKs

```ts
// TypeScript (@corbie-js/mail/notify)
import { NotificationClient } from "@corbie-js/mail/notify";

const client = await NotificationClient.connect({
  url: process.env.CORBIE_NOTIFICATIONS_URL!,
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
  listener: process.env.CORBIE_LISTENER_ID!,
});

// Returning acknowledges the event; throwing leaves it queued for redelivery.
await client.consume(async (event) => {
  if (event.kind === "accepted") {
    if (event.accepted.rawEmail) {
      // download and parse raw .eml
    }
  } else if (event.kind === "attempt") {
    console.log(event.attempt.channel, event.attempt.status, event.attempt.smtpCode);
  }
});
```

```python
# Python (corbie.notify)
import os
from corbie.notify import NotificationClient, NotificationKind

with NotificationClient.connect(
    url=os.environ["CORBIE_NOTIFICATIONS_URL"],
    username=os.environ["CORBIE_KEY_PREFIX"],
    secret=os.environ["CORBIE_KEY_SECRET"],
    listener=os.environ["CORBIE_LISTENER_ID"],
) as client:
    for delivery in client.events():
        event = delivery.event
        if event.kind is NotificationKind.ACCEPTED:
            handle_accepted(event.accepted)
        else:
            handle_attempt(event.attempt)
        delivery.ack()  # ack after the work is durable
```

```go
// Go (corbie-go/v2/mail/notify)
client, err := notify.New(
    notify.WithURL(os.Getenv("CORBIE_NOTIFICATIONS_URL")),
    notify.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
    notify.WithListener(listenerID),
)
if err != nil {
    return err
}
defer client.Close()

err = client.Consume(ctx, func(ctx context.Context, event notify.Event) error {
    switch {
    case event.Accepted != nil:
        // process event.Accepted; returning nil acknowledges
    case event.Attempt != nil:
        log.Printf("attempt %s: %s", event.Attempt.TaskID, event.Attempt.Status)
    }
    return nil
})
```

```java
// Java (sh.corbie:mail)
try (NotificationClient client = NotificationClient.connect(NotificationClientOptions.builder()
        .url(System.getenv("CORBIE_NOTIFICATIONS_URL"))
        .username(System.getenv("CORBIE_KEY_PREFIX"))
        .secret(System.getenv("CORBIE_KEY_SECRET"))
        .listener(listenerId)
        .build())) {
    // consume() blocks until a handler returns STOP, the client closes, or the thread is interrupted.
    client.consume(new NotificationCallbacks() {
        @Override
        public HandlerResult onAccepted(AcceptedMessage message) {
            // process message; return CONTINUE to acknowledge
            return HandlerResult.CONTINUE;
        }

        @Override
        public HandlerResult onAttempt(AttemptEvent event) {
            return HandlerResult.CONTINUE;
        }
    });
}
```

Acknowledgement semantics: an event is redelivered until acknowledged. In TypeScript returning from `consume` acknowledges and throwing leaves it queued; in Python call `delivery.ack()` after processing; in Go return from the callback (an error leaves it queued); in Java return `HandlerResult.CONTINUE` after processing. Keep handlers idempotent and ack only after the side effect is committed.

## Webhook subscriptions

### Register an endpoint and subscribe

Create a webhook endpoint (URL + signing secret) with `POST /v1/tenants/{slug}/webhook-endpoints`; the `signing_secret` is returned only once. Needs `webhook_endpoints.write` + `credentials.write`.

```sh
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/webhook-endpoints" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"webhook_ref":"notify-app","display_name":"App notifications","target_url":"https://app.example.com/corbie/events"}'
```

Subscribe the listener to an endpoint (active endpoint in the same workspace, not already subscribed):

```sh
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/webhook-subscriptions" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"webhook_endpoint_id":"'"$WEBHOOK_ENDPOINT_ID"'","event_types":["*"]}'
```

The admin SDKs wrap this too: TypeScript `ws.webhookSubscriptions(listenerId).create({ webhookEndpointId, eventTypes: [webhookEventType.accepted, webhookEventType.attempt] })`, Go `ws.WebhookSubscriptions.Create(ctx, listenerID, admin.CreateWebhookSubscriptionRequest{...})`, and Java `listener.webhookSubscriptions().create(CreateWebhookSubscriptionRequest.builder()...build())` (also `ws.webhookSubscriptions()`).

`event_types` is required: one or more of `accepted`, `attempt`, `fault`, or exactly `["*"]` for all types including future ones (do not combine `*` with names). Change with `PUT .../webhook-subscriptions/{subscription_id} {"event_types":[...]}` (SDK `replace`); stop with `DELETE` (SDK `delete`; pending events dropped). A listener can have several subscriptions (one per endpoint, quota `max_webhook_subscriptions_per_listener`, 10 by default; one subscription per endpoint per listener). Each subscription has its own consumer cloning the stream from creation time, so it doesn't steal events from workers or other subscriptions. The delivery service re-reads subscription/event-type changes on a 15-second refresh (endpoint signing material/credential changes are cached for 30 seconds). Scopes: `webhook_subscriptions.read/write/delete`; an automation token needs no listener scopes for subscriptions. Events publish while notifications are enabled or at least one subscription exists.

### Delivery request and retry behavior

Each event is an HTTPS `POST` with the event JSON as body and `Content-Type: application/json`:

| Header | Meaning |
| --- | --- |
| `X-Corbie-Event` | `accepted`, `attempt`, or `fault` today. Not signed. |
| `X-Corbie-Listener` | Listener UUID. Not signed. |
| `X-Corbie-Webhook-ID` | Event ID, the same on every retry; sent even when a stored credential is used. Use it to deduplicate. (It is covered by the signature only when the request is signed.) |
| `X-Corbie-Timestamp`, `X-Corbie-Signature-Kid`, `X-Corbie-Signature` | Signature headers, computed like `corbie.http` (below). Absent when the endpoint has a stored credential; the stored credential header is sent instead, while `X-Corbie-Event`, `X-Corbie-Listener`, and `X-Corbie-Webhook-ID` remain. |

- Any `2xx` acknowledges. Non-`2xx`, redirects, timeout after 15 s, or connection failure is retried after 10 s, 30 s, 2 min, 10 min, 30 min, then hourly, or after `Retry-After` (max 1 hour). Retries stop when the event leaves the 24-hour stream retention.
- After 5 consecutive failures Corbie pauses new events for that subscription for 30 seconds to 5 minutes until a success.
- Events may arrive out of order and more than once; dedupe by `X-Corbie-Webhook-ID` / `task_id` and make handlers idempotent.
- The endpoint cannot be deactivated or deleted while a subscription or published routing script uses it (`409`). When a published script declares the endpoint, remove it from `deps` and publish first.

### Stored third-party credential

An endpoint can carry a write-only credential (for example `Authorization: Bearer <key>` or `X-API-Key`) set with `PUT .../webhook-endpoints/{id}/credential {"header":"Authorization","value":"Bearer ..."}` (default header `Authorization`; `X-*` allowed; `X-Corbie-*` refused). While set, both `corbie.http` calls and subscription deliveries carry that header and are not signed:

- For **`corbie.http`**, the request carries only the script's allowlisted headers plus the stored credential—no `X-Corbie-*` headers (no listener/revision IDs or signature).
- For **subscription deliveries**, the request still carries `X-Corbie-Event`, `X-Corbie-Listener`, and `X-Corbie-Webhook-ID`; only `X-Corbie-Timestamp`, `X-Corbie-Signature-Kid`, and `X-Corbie-Signature` are absent. Those remaining headers are **not signed** in this mode: the delivery is authenticated by the stored credential over TLS, not by a Corbie signature. Validate the credential yourself; if you need cryptographic proof of origin and integrity, use signing instead of a stored credential.

To decode a credential-mode delivery you authenticated separately, use the SDK decode helpers: `decodeEvent` from `@corbie-js/mail/webhook` or `@corbie-js/mail/notify`, `decode_event` from `corbie.webhook` or `corbie.notify`, `notify.DecodeEvent` or `webhook.DecodeEvent` in Go, or `WebhookVerifier.decodeEvent` in Java.

`DELETE .../credential` restores signing. Changes reach delivery/listeners within about 30 s. Only point a credentialed endpoint at a service you trust with the data your script sends.

## Signature verification

Unless the endpoint has a stored credential, requests are signed with HMAC-SHA256 using the endpoint's 256-bit signing secret as literal key bytes (do not base64-decode it). The canonical string is six components joined by `\n`:

```text
<X-Corbie-Timestamp>\n<X-Corbie-Webhook-ID>\n<UPPERCASE-METHOD>\n<lowercase-host[:port]>\n<escaped-path[?raw-query]>\n<lowercase-hex-SHA256-of-raw-body>
```

`X-Corbie-Signature` is `sha256=<hex digest>`. Verify against the exact raw body and the public URL the request was sent to (rebuild host/path behind a proxy), check the timestamp is within an acceptable window (SDKs default ±5 minutes), and compare in constant time. `X-Corbie-Listener` and `X-Corbie-Revision` are outside the signature—use them for logging/routing, never for authorization.

The first-party mail SDKs implement verification, including body-size limits, timestamp window, constant-time comparison, and per-key secrets for rotation. For notification webhook deliveries they can verify and decode in one step: `verifier.verifyEvent(request)` (TypeScript, also `verifyNotification`), `verifier.verify_event(request)` (Python), `verifier.VerifyEvent(r)` (Go), and `verifier.verifyEvent(method, requestUri, headers, rawBody)` (Java), returning a typed event (`accepted` / `attempt` / `fault`). The raw verification calls below also work for `corbie.http` requests and custom receivers:

```ts
// TypeScript (@corbie-js/mail/webhook)
import { Verifier, WebhookError } from "@corbie-js/mail/webhook";

const verifier = new Verifier({ secret: process.env.CORBIE_ENDPOINT_SECRET! });

// In a Fetch API handler (Hono shown in Corbie docs):
try {
  await verifier.verify(request); // raw Fetch API Request
} catch (error) {
  return new Response(null, { status: error instanceof WebhookError ? error.status : 500 });
}
const payload = await request.json();
```

```python
# Python (corbie.webhook)
import os
from corbie.errors import InvalidSignatureError, WebhookError
from corbie.webhook import Verifier, WebhookRequest

verifier = Verifier(secret=os.environ["CORBIE_ENDPOINT_SECRET"])

# In a Flask handler:
try:
    verifier.verify(WebhookRequest.create(
        method=request.method,
        url=request.url,
        headers=dict(request.headers),
        body=request.get_data(),
    ))
except InvalidSignatureError:
    return "", 401
except WebhookError:
    return "", 400
```

```go
// Go (corbie-go/v2/mail/webhook)
verifier, err := webhook.NewVerifier(webhook.WithSecret(os.Getenv("CORBIE_ENDPOINT_SECRET")))
if err != nil {
    log.Fatal(err)
}

// In an http.HandlerFunc:
if err := verifier.Verify(r); err != nil {
    status := http.StatusBadRequest
    switch {
    case errors.Is(err, webhook.ErrInvalidSignature):
        status = http.StatusUnauthorized
    case errors.Is(err, webhook.ErrBodyTooLarge):
        status = http.StatusRequestEntityTooLarge
    }
    http.Error(w, "invalid request", status)
    return
}
// Verify leaves r.Body readable.
```

```java
// Java (sh.corbie:mail)
WebhookVerifier verifier = WebhookVerifier.builder()
        .secret(System.getenv("CORBIE_ENDPOINT_SECRET"))
        .build();

// In a handler with method, public request URI, headers, and exact raw body:
try {
    verifier.verify(method, requestUri, headers, rawBody);
} catch (InvalidSignatureException e) {
    // answer 401 Unauthorized
}
```

Rotate an endpoint's signing secret with `POST /v1/tenants/{slug}/webhook-endpoints/{id}/rotate-secret`; the new secret is shown once. During cutover configure the verifier with both secrets keyed by `X-Corbie-Signature-Kid` (`keys` in TypeScript/Python, `WithKey` in Go, `.key(kid, secret)` in Java), then remove the old one.

## Payload schemas

### `accepted`

```json
{
  "task_id": "01958f45-1200-7a10-9c00-abcdef123456",
  "tenant_id": "01958f00-1111-7000-8000-abcdef012345",
  "listener_id": "01958f12-4b00-7e00-8a00-556677889900",
  "message_ref": "01958f45-11f0-7a10-9c00-abcdef654321",
  "attempt": 1,
  "accepted_at_utc": 1792080100,
  "occurred_at_utc": 1792080101,
  "routing_decision": {
    "terminal_action": "TERMINAL_ACTION_TYPE_RELAY",
    "used_listener_default": false,
    "script_revision_id": "01958f20-0001-7000-8000-111122223333",
    "script_revision": 7,
    "intents": [{ "kind": "archive.s3", "ref": "inbound-archive", "key": "support/2026/10/msg.eml" }],
    "log": ["score 0.4 from sender.org"]
  },
  "verdicts": { "action": "no action", "score": 0.4, "required_score": 6.0, "is_spam": false, "has_malware": false, "malware_names": [], "is_skipped": false, "error": "" },
  "envelope": { "mail_from": "customer@sender.org", "rcpt_to": ["support@acme.com"] },
  "message": { "subject": "Question about invoice #2049", "from": ["Pat Taylor <customer@sender.org>"], "to": ["Acme Support <support@acme.com>"], "message_id": "<9f8a7b6c@sender.org>", "date": "Thu, 15 Oct 2026 16:01:40 +0000" },
  "headers": [{ "name": "Authentication-Results", "value": "..." }, { "name": "Subject", "value": "Question about invoice #2049" }],
  "raw_email": { "url": "https://.../messages/01958f45-1200-7a10-9c00-abcdef123456.eml", "token_type": "Bearer", "access_token": "<JWT>", "expires_at_utc": 1792170101, "size_bytes": 48290, "sha256_hex": "3036...", "content_type": "multipart/mixed" }
}
```

| Field | Notes |
| --- | --- |
| `task_id` | Unique task UUID; equals `correlation_id` on downstream side-effect attempts. A message fanned out to several recipients shares `message_ref` across several `task_id` values. |
| `message_ref` | Corbie message reference; matches `message_ref=` in the submission reply. |
| `attempt` | Always 1 on accepted. |
| `routing_decision.terminal_action` | Resolved terminal, e.g. `TERMINAL_ACTION_TYPE_RELAY`, `..._DROP`. |
| `routing_decision.used_listener_default` | True when no script, no terminal, or a submission script faulted. |
| `routing_decision.script_revision_id` / `.script_revision` | UUID / number of revision that ran. |
| `routing_decision.intents` | Executed side effects: `{kind, header?, value?, address?, ref?, pool?, key?, template?}`, kind in `header.set`, `header.append`, `header.remove`, `recipients.add`, `archive.s3`, `forward.smtp`. |
| `routing_decision.skipped` | Side effects failing runtime checks: `{intent, reason}`. Suppressed recipients do not produce accepted events at all. |
| `routing_decision.log` | Up to 8 `corbie.log` lines (line breaks escaped, 256 bytes each). |
| `routing_decision.fault` | `{reason, message, line?}` when script faulted. Reasons: `runtime_error`, `deadline_exceeded`, `memory_exhausted`, `invalid_effect`, `routing_budget_exhausted`, `quarantined`. |
| `routing_decision.http_calls` | One per `corbie.http` call: `{endpoint, status, duration_ms, timeout_ms, request_bytes, response_bytes, error?, cached?}`. `timeout_ms` is the timeout actually applied after the 800 ms maximum and remaining transaction budget. Bodies are never recorded. |
| `envelope` | The SMTP envelope as accepted: `mail_from` is the client's `MAIL FROM` (empty for a null reverse path); `rcpt_to` the recipients. `return_path?` is the rewritten reverse path delivery uses, on Submission listeners the bounce address `b+<token>@bounces.<domain>`; omitted when no rewrite applies (always on MTA listeners). Read the bounce address from `return_path`, never `mail_from`. |
| `verdicts` | Rspamd scan results (MTA). |
| `headers` | Sorted array of all decoded headers; MTA messages include Corbie's `Authentication-Results`. |
| `raw_email` | Populated on MTA listeners with a signed single-message JWT; empty on Submission listeners (test fields, not presence). |

### `attempt`

SMTP channel (`channel: "smtp"`): `task_id`, `tenant_id`, `listener_id`, `message_ref`, `correlation_id?` (accepted `task_id` for inbound effects), `status` (`attempted`, `delivered`, `deferred`, `failed`, `expired`, `suppressed`), `attempt` (1-based), `accepted_at_utc`, `occurred_at_utc`, `source_ip?`, `destination_domain?`, `remote_host?`, `smtp_code?`, `enhanced_status_code?`, `reason?`, `remote_response?` (<= 512 bytes), `next_retry_at_utc?`.

Normalized `reason` values include `delivered`, `smtp_transient`, `smtp_permanent`, `destination_throttled`, `require_tls_unsupported`, `extension_smtputf8`, `extension_8bitmime`, `dns_failure`, `no_mx_records`, `tls_failure`, `timeout`.

S3 channel (`channel: "s3"`): `task_id`, `tenant_id`, `listener_id`, `message_ref`, `correlation_id?`, `status` (`attempted`, `delivered`, `deferred`, `failed`, `expired`), `attempt`, `accepted_at_utc`, `occurred_at_utc`, `storage_ref?`, `bucket_name?`, `object_key?`, `endpoint_host?`, `status_code?`, `error_code?`, `message?`, `next_retry_at_utc?`.

Correlation: for outbound submission messages, `attempt.task_id` directly matches the `accepted.task_id`. For inbound side effects (`archive.s3`, `forward.smtp`, `relay.smtp`, `reply`), each attempt's `correlation_id` equals the inbound `accepted.task_id`. Use `message_ref` to group fan-out attempts.

### `fault`

Published when an MTA listener's routing script faults; the message was deferred with `451` and has no `accepted` event. Fields: `tenant_id`, `listener_id`, `message_ref`, `occurred_at_utc`, `script_revision_id`, `script_revision`, `mail_from`, `recipient`, `smtp_response`, `fault` (`{reason, message, line?}`), `log`, `http_calls?`, `suppressed_faults`.

## Raw email access

MTA `accepted` events carry `raw_email`:

```json
{
  "url": "<raw-email-base>/messages/<task_id>.eml",
  "token_type": "Bearer",
  "access_token": "<single-message HS256 JWT>",
  "expires_at_utc": 1792170101,
  "size_bytes": 48290,
  "sha256_hex": "303676b0417dfa12ed5435f5b881277a45e887a6ab8b5ad38296fafc53a080f2",
  "content_type": "multipart/mixed"
}
```

The token is bound to `(tenant_id, listener_id, task_id, spool_key, size_bytes, sha256_hex)` and the raw-message service verifies the requested path matches the token's task ID, so it cannot read another message. It lives 25 hours by default (the minimum; the operator can raise it), longer than the 24-hour stream retention so backlog workers can catch up. Download with `Authorization: Bearer <access_token>` (query-string tokens are rejected) and verify `size_bytes` and `sha256_hex` before parsing (the mail SDKs handle this in one call):

```ts
import { fetchAndParseRawEmail } from "@corbie-js/mail/mime";
const email = await fetchAndParseRawEmail(event.accepted.rawEmail);
```

```python
from corbie.mime import fetch_and_parse_raw_email
email = fetch_and_parse_raw_email(event.accepted.raw_email)
```

```go
email, err := mime.FetchAndParseRawEmail(ctx, event.Accepted.RawEmail, nil)
```

```java
ParsedEmail parsed = message.parse(); // AcceptedMessage from inbound accepted event
```

On MTA listeners the downloaded `.eml` and the `headers[]` array include Corbie's prepended `Authentication-Results` (authserv-id equals the installation's `smtp_mta.domain`); only that authserv-id is authoritative. Any `Authentication-Results` earlier in the message came from a prior hop.
