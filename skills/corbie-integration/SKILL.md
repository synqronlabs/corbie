---
name: corbie-integration
description: Integrate Corbie (corbie.sh) email infrastructure into an application. Use whenever the user wants to send outbound email through a Corbie submission listener, receive or route inbound mail through an MTA listener, write/simulate/publish Lua 5.4 routing scripts, make routing-time decisions with corbie.http, or consume accepted/attempt/fault delivery events via the Client Notification Stream or webhook subscriptions. Also use for Corbie listener credentials, workspace API tokens and scopes, sending domain policies, inbound routes, raw_email JWTs, delivery diagnostics, and the Corbie TypeScript/Python/Go/Java mail and admin SDKs.
license: AGPL-3.0-only
metadata:
  version: "0.7.1" # x-release-please-version
---

# Corbie application integration

Corbie is programmable SMTP infrastructure: outbound mail enters a **submission listener**, inbound mail enters an **MTA listener**, each listener runs a Lua 5.4 routing script during `DATA`, and each listener publishes **accepted**, **attempt**, and **fault** events. Configuration lives in the workspace Control Plane API.

Identify which surface the user needs, then read the matching reference. Don't dump every Corbie feature into a small request.

## Pick the surface first

| User's goal | Corbie surface | Read |
| --- | --- | --- |
| Send email from an app | Submission listener + listener credential + sending domain policy | [references/outbound.md](references/outbound.md) |
| Receive inbound mail in an app, or relay/archive/forward it | MTA listener + inbound route + routing script + notification stream or webhook | [references/inbound.md](references/inbound.md) |
| Write or change a routing script, call `corbie.http`, simulate/publish | Lua 5.4 routing scripts | [references/routing-scripts.md](references/routing-scripts.md), [references/lua-recipes.md](references/lua-recipes.md) |
| React to accepted mail and delivery attempts | Client Notification Stream or webhook subscriptions | [references/events.md](references/events.md) |
| Provision domains, listeners, credentials, webhooks, sets, suppressions | Control Plane API with a workspace API token | [references/control-plane.md](references/control-plane.md) |

Two credential planes, never interchangeable:

- **Workspace API token** (starts with `cbt_`, sent as `Authorization: Bearer <token>`) authorizes the Control Plane API and admin SDKs: domains, listeners, credentials, scripts, webhooks, sets, suppressions, analytics.
- **Listener credential** (`username` + `secret`, secret shown once) authorizes SMTP submission and HTTP submission on that listener, that listener's Client Notification Stream, and listener-scoped feedback. It grants no control-plane access.

Use the installation values shown in the workspace dashboard or onboarding; the Corbie docs render them as `@@CONTROL_PLANE_BASE_URL@@`, `@@SMTP_SUBMISSION_HOST@@`, `@@NOTIFICATIONS_URL@@`, and similar placeholders. Never invent hostnames, workspace slugs, UUIDs, or secrets; read them from environment variables in code.

## Smallest working integrations

### Send outbound

TypeScript example; Python, Go, and Java examples are in [outbound.md](references/outbound.md).

```ts
import { Client, Message } from "@corbie-js/mail";

const client = new Client({
  host: process.env.CORBIE_SMTP_HOST!,
  port: Number(process.env.CORBIE_SMTP_PORT ?? 587),
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
});

const result = await client.send(
  new Message()
    .from("Acme <receipts@acme.com>")
    .to("alex@example.net")
    .subject("Your receipt")
    .messageId("<receipt-9042@acme.com>") // stable across retries
    .text("Thanks for your order."),
);
console.log("accepted as", result.messageRef);
await client.close();
```

The listener credential binds to one submission listener, and both the envelope sender domain and every `From:` mailbox domain must be verified and granted to that listener before the script runs.

### Accept inbound mail for your app

Lua on an MTA listener:

```lua
function handle(mail, corbie)
  -- drop accepts with 250 and still runs staged effects; reject/defer discard them
  return corbie.drop{ reason = "processed from the notification stream" }
end
```

An MTA listener with no published script—or with the script deleted—accepts and drops every message. Publish the script before pointing `MX` at Corbie. Then enable notifications or add a webhook subscription and process `accepted` events; inbound `accepted` events carry a signed `raw_email` link to download the full `.eml`.

### Consume events

TypeScript example; other SDKs are in [events.md](references/events.md).

```ts
import { NotificationClient } from "@corbie-js/mail/notify";

const notifications = await NotificationClient.connect({
  url: process.env.CORBIE_NOTIFICATIONS_URL!,
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
  listener: process.env.CORBIE_LISTENER_ID!,
});

await notifications.consume(async (event) => {
  if (event.kind === "accepted") {
    // Returning acknowledges; throwing leaves the event queued for redelivery.
  } else if (event.kind === "attempt") {
    console.log(event.attempt.channel, event.attempt.status, event.attempt.smtpCode);
  }
});
```

## Corbie rules worth knowing before coding

- **Sender authorization happens before the routing script.** On submission, Corbie checks `MAIL FROM` and every visible `From:` mailbox against verified domains in the listener's Sending Domain Policy. A script cannot widen that or edit `From`, `Sender`, or `Return-Path`. New submission listeners start with an empty policy and refuse all mail until a domain is granted.
- **MTA scripts are called once per accepted recipient** with that recipient in `mail.envelope.rcpt`; `mail.envelope.rcpt_to` and `mail.message.recipient_count` contain every accepted recipient of the message routed to the same listener (and same workspace). Recipients routed to other listeners or workspaces in the same SMTP transaction are omitted. Submission scripts run once per message with all accepted recipients in `mail.envelope.rcpt_to`. Each call has fresh globals and no filesystem, clock, randomness, or network except `corbie.http`. Scripts are pinned to the `corbie/mail/v1` fact schema when saved.
- **Every effect is declared and side-effect-free until the script resolves.** Scripts name workspace integrations only through refs listed in a leading `local deps = { ... }` manifest. Secrets stay on the Corbie integration (webhook endpoint, storage integration, relay, template); never put them in Lua source. An undeclared ref faults, and a published script prevents its declared resources from being deactivated or deleted (`409`) until a new script stops declaring them.
- **Scripts stage at most one terminal effect.** Terminal calls (`corbie.drop`, `corbie.reject`, `corbie.defer`, `corbie.deliver:*`, `corbie.relay:smtp`, `corbie.reply`) only stage an intent and return nil; they do not stop execution. A second terminal call faults and **discards every staged intent, including the first terminal**—it does not "last terminal wins". Always `return` a terminal immediately (`return corbie.reject{...}`) so later code can't stage another. On an MTA listener a fault, timeout, memory error, invalid effect, or second terminal defers the message (`451`) so the sender retries and publishes a sampled `fault` event; on a submission listener the listener-type default applies (deliver through the workspace's leased pools for the listener's stream, or a shared pool if none) and the `accepted` event reports the fault. Script faults count toward quarantine: 20 faults in 5 minutes quarantines that revision (fallback applies) until the window passes or a fixed revision is published. A spent shared inbound transaction budget (`routing_budget_exhausted`) and infrastructure failures do not count toward quarantine.
- **`reject` and `defer` discard staged side effects; `drop` keeps them.** So `archive` then `drop` works for ingest-only flows. On a mixed-recipient MTA message, rejecting one recipient suppresses that recipient while the others proceed and the sender still gets `250` (no bounce); if every recipient rejects, the SMTP transaction is refused with the first rejection. A `defer` from any recipient defers the whole message before any staged effect runs. `corbie.http` already ran during the script, so a sender retry calls your endpoint again—make it idempotent. On an MTA listener, staging **no** terminal (or having no script/deleting the script) accepts and drops the mail.
- **`corbie.http` is synchronous, bounded, and signed.** It calls one of your workspace's public HTTPS webhook endpoints; `method` defaults to **`POST`** (allowed: `GET`, `POST`, `PUT`, `PATCH`, `DELETE`). `timeout_ms` defaults to 100 with a maximum of 800: a literal value above 800 is a validation error at save, publish, and simulation, runtime values are capped at 800 and by the remaining invocation/transaction budget, and the timeout actually applied is recorded as `timeout_ms` in `http_calls`. At most 2 calls per script run. The result always has `duration_ms`; if an HTTP response arrived (including non-2xx/`5xx`) it has `status`, `headers`, `body` (max 64 KiB), and `json` when parseable, with `headers` limited to lowercase `content-type`, `retry-after`, and `x-*`. If no response arrived (timeout, transport failure, or local refusal), it has only `duration_ms` and `error`; `error` is never an exception and has stable values such as `timeout`, `transport error`, `endpoint is unavailable`, `circuit open`, `endpoint concurrency limit reached`, `invocation budget exhausted`, or a method/header validation message. Invalid method/header values are `r.error`; call-setup errors—undeclared endpoint, >2 calls, >32 KiB total request bodies, non-positive timeout, or malformed headers/query tables—fault the script. Identical calls across multiple recipients of one message reuse the first result for the transaction, including failures and caller refusals (marked `cached`; only an exhausted-invocation-budget refusal is not cached), so include `mail.envelope.rcpt` when decisions must differ per recipient. A circuit breaker opens for 30 s after 5 transport/`5xx` failures and endpoint calls are capped at 8 concurrent. Prefer `defer` as the inbound failure branch; a timeout or `5xx` shouldn't silently lose mail. The endpoint's URL is fixed; only method/query/body/allowlisted headers are script-controlled. Calling an endpoint with a stored credential sends that credential instead of a Corbie signature and omits `X-Corbie-*` headers.
- **Events are at-least-once, unordered, and untyped in the payload.** The subject (`...events.accepted`, `...events.attempt`, `...events.fault`), webhook header `X-Corbie-Event`, or SDK wrapper tells you the kind; an `attempt`'s `channel` is `smtp` or `s3`. Acknowledge only after durable processing and deduplicate using event/task IDs. Ignore unknown event types; a `["*"]` subscription may receive types added later. Retention is 24 hours. With multiple workers sharing one listener credential, the durable consumer load-balances events—it is not a broadcast; use separate listeners or webhook subscriptions when every consumer needs every event.
- **Raw email access is a single-message, 25-hour bearer JWT.** Verify the downloaded bytes against `raw_email.size_bytes` and `raw_email.sha256_hex` before parsing; the first-party mail SDKs do this for you. `raw_email` is populated on MTA `accepted` events and empty on Submission events—check its fields, not its presence. `X-Corbie-Listener` and `X-Corbie-Revision` are unsigned context, never authorization.
- **Outbound retries need a deterministic `Message-ID`.** Supplying the same stable `Message-ID` on retries within 24 hours collapses duplicate task publication per recipient and returns the same `message_ref`. Never reuse a `Message-ID` for different content or recipients—Corbie dedupes by key, not body. Without a client `Message-ID` there is no dedup. Treat `4xx` as retryable with backoff and jitter, `5xx` as permanent, and record the `message_ref` returned after `250` only after `DATA`/`BDAT LAST` (a `250` after `RCPT TO` is not message acceptance).
- **`listener_type` and `stream_type` are immutable.** Use separate listeners for transactional and marketing traffic so campaigns never delay password resets. `system` stream is reserved for platform traffic.
- **Propagation and caches are not instant.** Script publishes/rollbacks and endpoint/signing changes reach listeners within about 30 seconds; submission's credential cache is about 1 minute and listener cache about 5 minutes, so allow a few minutes for credential changes; domain status/policy changes are cached by submission for up to 2 minutes and DNS is rechecked every 5 minutes; inbound route acceptance starts within a few minutes after DNS verification; recipient-set membership refreshes about every 30 seconds; webhook subscription changes are picked up on a 15-second refresh. Avoid telling users to "retry immediately" after a config change.
- **Workspace boundaries are security boundaries.** Never share a workspace token across workspaces, ask the user to weaken scopes, or print secrets, tokens, or message content in logs. A token/principal from another workspace gets `404` as if the workspace did not exist; never try to work around that.

## Edge cases that commonly break integrations

- **Multiple terminals / non-returning terminals:** `corbie.drop`, `corbie.reject`, `corbie.defer`, `corbie.deliver:*`, `corbie.relay:smtp`, and `corbie.reply` stage terminal effects; they don't stop execution. Calling two (including one inside a helper that then falls through) faults the script, discards all staged effects, and applies the fault fallback. Use `return corbie.reject{...}` on every branch and have helpers return the terminal rather than staging it.
- **`drop` vs `reject` vs `defer`:** `drop` is `250` accepted, nothing delivered, **staged effects run**; `reject` is permanent refusal and discards staged effects; `defer` is temporary `4xx` and discards staged effects. Don't use `drop` to express a policy rejection, and don't use `reject` for a dependency outage.
- **Headers a DKIM signature covers:** on inbound mail, an edit to a header covered by a passing DKIM signature (even one the signature declared absent) is skipped and reported, not applied. `mail.auth.dkim:covers(name)` tells you in advance. Protected headers (`From`, `Sender`, `Return-Path`, `Message-ID`, `Received`, MIME/transport/scanner headers, Bcc, etc.) are a save-time error for header edits. `corbie.header:append` is also refused for singleton headers (`Subject`, `To`, `Date`, `Message-ID`, etc.); use `set`.
- **Listener-specific facts are nil, not empty:** on a submission listener `mail.auth`, `mail.verdicts`, `mail.route`, and `mail.envelope.rcpt` are absent, so indexing them faults a shared script. On a submission listener `mail.listener.type` is `"submission"`; branch before reading MTA-only facts. `corbie.addr` helpers return nil for unparsable addresses.
- **Missing vs truncated body data:** `mail.body:*` requires body access to be enabled first. Publishing or simulating a script that references `mail.body` while access is off is refused (`422 validation_failed`), and turning access off while the live script references `mail.body` is refused (`409 script_body_access_in_use`); drafts can still be saved. With access off the helpers return `nil` (they don't fault), and `mail.body:attachments()` returns a single `nil` rather than `(items, truncated, count)`. With access on but no text/plain or text/html part, `mail.body:text(n)` returns a single `nil`; otherwise it returns **two values**: `text, truncated` (`n` must be an integer `1..65536`). `text`'s `truncated` is true when `n` cut it, the 64 KiB plain/extracted-text limit or 256 KiB HTML read limit was hit, or the MIME walk was incomplete. For `attachments()`, `truncated` is true when the count passed 32 or the walk hit the 64-part/depth-8 limit or malformed structure (a long text/HTML part does not set it). For `links()`, `truncated` is true on cap overflow (64 URLs, 32 hosts, 16 mismatched), a text/HTML part cut for links, or an incomplete walk; links longer than 2048 bytes are omitted from lists and counts **without** setting `truncated`, so don't treat an apparently complete result as proof no long URLs exist. Treat `truncated = true` as unknown, not clean. Attachment contents are never available, only metadata.
- **Resource drift after publish:** a declared resource can't be deactivated/deleted while the script declares it (`409`), except recipient-set members can be removed (the script sees an empty set). A non-terminal effect that still fails a runtime check is skipped/reported while the terminal executes. A dedicated pool that is leased but not usable defers mail with a temporary failure rather than falling back to shared.
- **Webhook subscription lifecycle:** `event_types` must be one or more of `accepted|attempt|fault` or exactly `["*"]` (not combined with names); the endpoint can't be changed on an existing subscription (create a new one); a subscription only receives events from creation onward; per subscription the position is independent, so it doesn't consume events from workers. On deliveries to an endpoint with a stored credential, `X-Corbie-Timestamp`/`Signature-Kid`/`Signature` are absent; `X-Corbie-Event`, `X-Corbie-Listener`, and `X-Corbie-Webhook-ID` are still sent but are **not signed**—the stored credential over TLS authenticates the delivery (unlike `corbie.http`, which sends no `X-Corbie-*` headers in credential mode). Use signing instead if you need proof of origin and integrity. A `3xx` is a failed delivery, not followed. Subscription changes are read by the delivery service on a 15-second refresh; endpoint signing material/credential changes are cached for 30 seconds.
- **Event delivery is at-least-once with out-of-order risk:** attempts can arrive before/after `accepted` is processed, and `deferred` can be followed by later attempts. Don't assume one event per message or ordering; reconcile on `task_id`/`message_ref` and dedupe. A `2xx` webhook response acks; retries continue until 24h retention expires, so late duplicates are possible. A recipient suppressed when a message is accepted gets **no** `accepted` event (on either listener type, including a mixed-message MTA policy reject suppressed while siblings proceed); suppressed/rejected recipients are recorded as inbound routing outcomes and ledger events. Accepted events do exist when the terminal is `DROP`. `used_listener_default` is true when the listener-type default applied (no published script, no terminal staged, or a submission fault), and false for an explicit terminal such as `corbie.drop`.
- **Outbound partial failure and lockouts:** a temporary `429`/`503` can occur after some recipients were queued; retry the same request with the same deterministic `Message-ID`. Repeated auth failures can lock out the source IP, and `250` on `RCPT TO` is not acceptance. Null `MAIL FROM:<>` is accepted only when `From:` names exactly one granted verified domain; a grant covers one exact domain, not subdomains.
- **`delivered` is a handoff, not inbox placement.** An attempt with `status: "suppressed"` means a queued task was stopped before Corbie opened a connection (for example suppression applied before a later attempt, or an outbound hold); a recipient suppressed at acceptance gets no task and no attempt. A workspace outbound hold answers `451 4.7.1` and queues nothing, so clients should retry.

## Workflow for a change

1. Establish workspace slug, installation base URLs, listener type/id/stream, language or SDK, and the desired routing outcome. If the workspace isn't set up yet, start from [references/control-plane.md](references/control-plane.md) and the relevant setup section of outbound/inbound.
2. For a routing script, write the complete script with `deps` and an explicit terminal, save a draft, enable body access first if the script uses `mail.body`, simulate each branch with fixtures and `http_stubs` (simulation never sends mail or calls endpoints), inspect `publishable`/`diagnostics` and the simulated terminal/intents, then publish. Allow up to 30 seconds for propagation.
3. Verify behavior in the application: outbound returns a `messageRef`; inbound events arrive with `raw_email` intact; webhook signatures verify; retries and duplicates are handled idempotently.
4. Report what was simulated or run and what could not be verified against the live workspace.
