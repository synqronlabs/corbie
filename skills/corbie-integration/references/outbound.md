# Outbound email from an application

A **submission listener** (`listener_type: "submission"`) accepts mail from your app, authenticates a listener credential, checks the Sending Domain Policy, runs the listener's routing script once per message, signs, and queues per-recipient delivery tasks. It returns a durable `message_ref` only after acceptance.

Your app talks to the submission listener with a **listener credential** (`username` + `secret`), not a workspace API token. Creating the listener, granting domains, and minting the credential use a workspace API token on the Control Plane API.

## One-time setup

1. **Register the sending domain** and publish the four records returned in `required_customer_records` (three CNAMEs under `bounces` and `s1`/`s2._domainkey`, plus one `_dmarc` TXT). Disable HTTP proxying on the CNAMEs. The domain transitions to `verified` after DNS checks pass.

   ```sh
   curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/domains" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"domain_name":"acme.com","dmarc_report_address":"dmarc@acme.com"}'
   ```

2. **Create a submission listener** (use separate transactional and marketing listeners):

   ```sh
   curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"display_name":"app-transactional","listener_type":"submission","stream_type":"transactional"}'
   ```

3. **Grant the domain to the listener** with `PUT /v1/tenants/{slug}/listeners/{listener_id}/sending-domain-policy`. The body is the complete list of grants; a new listener has none and refuses outbound mail until granted:

   ```sh
   curl -sS -X PUT "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/sending-domain-policy" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"grants":[{"domain_id":"'"$DOMAIN_ID"'"}]}'
   ```

   Grants are per exact domain: a grant on `acme.com` does not cover `alerts.acme.com`. Pending domains may be pre-granted; sending starts once verified. Submission caches domain status and policy for up to 2 minutes and re-checks DNS every 5 minutes.

4. **Mint a listener credential** and store the one-time secret immediately:

   ```sh
   curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/credentials" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN"
   # response: { "id": "...", "username": "crb_tx_...", "secret": "..." }
   ```

   Rotate by creating a replacement, deploying it, then deleting the old credential. Credentials are cached briefly; fix a bad credential instead of retrying, since repeated auth failures can lock out the source IP.

5. **Get the submission endpoint** from the dashboard/onboarding (`CORBIE_SMTP_HOST`, `CORBIE_SMTP_PORT`). Connections require mandatory `STARTTLS` and SASL `AUTH PLAIN`/`LOGIN`.

## Send with the SDKs

Official mail SDKs negotiate `STARTTLS`, authenticate, serialize messages, and return `messageRef`. Use one of:

### TypeScript — `@corbie-js/mail`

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
    .from("Acme Billing <receipts@acme.com>")
    .to("alex@example.net")
    .subject("Your receipt for Order #9042")
    .header("X-Environment", "production")
    .messageId("<order-9042-receipt@acme.com>")
    .text("Thank you for your order.")
    .html("<p>Thank you for your order.</p>"),
);
console.log("accepted as", result.messageRef);
await client.close();
```

### Python — `corbie`

```python
import os
from corbie import Client, Message

client = Client(
    host=os.environ["CORBIE_SMTP_HOST"],
    username=os.environ["CORBIE_KEY_PREFIX"],
    secret=os.environ["CORBIE_KEY_SECRET"],
)
try:
    result = client.send(
        Message()
        .from_("Acme Billing <receipts@acme.com>")
        .to("alex@example.net")
        .subject("Your receipt for Order #9042")
        .header("X-Environment", "production")
        .message_id("<order-9042-receipt@acme.com>")
        .text("Thank you for your order.")
        .html("<p>Thank you for your order.</p>")
    )
    print("accepted as", result.message_ref)
finally:
    client.close()
```

### Go — `github.com/synqronlabs/corbie-go/v2/mail` (Go 1.27+)

```go
client, err := mail.New(
    mail.WithAddress(os.Getenv("CORBIE_SMTP_HOST"), mail.DefaultAddressPort),
    mail.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
)
if err != nil {
    return err
}
defer client.Close()

result, err := client.Send(ctx, mail.NewMessage().
    From("Acme Billing <receipts@acme.com>").
    To("alex@example.net").
    Subject("Your receipt for Order #9042").
    MessageID("<order-9042-receipt@acme.com>").
    Text("Thank you for your order.").
    HTML("<p>Thank you for your order.</p>"))
if err != nil {
    return err
}
log.Printf("accepted as %s", result.MessageRef)
```

### Java — `sh.corbie:mail` (5.x, Java 17+)

```java
SmtpConfig config = SmtpConfig.builder()
        .host(System.getenv("CORBIE_SMTP_HOST"))
        .port(Integer.parseInt(System.getenv().getOrDefault("CORBIE_SMTP_PORT", "587")))
        .startTls()
        .credentials(System.getenv("CORBIE_KEY_PREFIX"), System.getenv("CORBIE_KEY_SECRET"))
        .build();

Mail mail = MailBuilder.create()
        .from("Acme Billing <receipts@acme.com>")
        .to("alex@example.net")
        .subject("Your receipt for Order #9042")
        .messageId("<order-9042-receipt@acme.com>")
        .textBody("Thank you for your order.")
        .htmlBody("<p>Thank you for your order.</p>")
        .build();

try (SmtpClient client = SmtpClient.connect(config)) {
    SendResult result = client.send(mail);
    System.out.println("accepted as " + result.messageRef());
}
```

Set both text and HTML bodies when you have both: the SDK sends `multipart/alternative`, which is better for deliverability than HTML-only mail. The full examples in the Corbie examples repository also cover templates, attachments with `cid:` images, pre-serialized raw messages, `DELIVERBY`, spam/ham training, MIME parsing, and unsubscribe.

## Submission behavior your app should know

- **Sender authorization before the script:** both the non-empty `MAIL FROM` domain and every mailbox in every visible `From:` header must match verified, granted domains. Null `MAIL FROM:<>` is accepted (the `From:` header must then name exactly one granted domain). A routing script cannot authorize or rewrite `From`, `Sender`, or `Return-Path`.
- **Recipient limit:** up to 100 deduplicated recipients per transaction across `RCPT TO`, `Bcc:`, and `corbie.recipients:add`.
- **Bcc stripping:** literal `Bcc:` headers are merged into the envelope and removed from the canonical stored headers. When there is no `To:` or `Cc:`, an empty `Bcc:` remains.
- **Message repair and trust stripping:** Corbie fixes missing `Date`/`Message-ID`/`Sender` and duplicate single-occurrence headers, strips client-supplied `DKIM-Signature`, `ARC-*`, `Authentication-Results`, `Received-SPF`, `Return-Path`, and spam/virus verdict headers, then stamps `X-Corbie-ID` and signs with the verified domain's DKIM key (RSA-2048, active selector). It also rewrites the envelope return path to `b+<token>@bounces.<domain>` for bounce correlation and SPF alignment; the `accepted` event reports it as `envelope.return_path`, while `envelope.mail_from` keeps the client's `MAIL FROM`.
- **Limits:** default `SIZE` is 25 MiB; at most 3 `Received:` headers total (2 existing before Corbie adds its own); submission rejects client-supplied DSN parameters.
- **Routing:** without a published script, the message is delivered through your workspace's leased pools for the listener's stream, or a shared pool if none. Publish a script to tag headers, add policy Bcc recipients, reject/drop, or pick dedicated/smarthost delivery (see [routing-scripts.md](routing-scripts.md)).

## Delivery deadlines and transport guarantees

Set these per send when the workload needs them:

- **`DELIVERBY`** (RFC 2852, minimum 300 seconds): stops retrying stale codes/OTP mail. Corbie caps retries at the deadline, enforces it locally even when the destination MX does not advertise `DELIVERBY`, and marks the task `expired` at the deadline. Through a smarthost/relay, the relay must advertise `DELIVERBY` or the task fails rather than silently losing the deadline.

```ts
await client.send(message, { deliveryBy: { seconds: 300, mode: "R" } });
```

```python
from corbie import DeliveryBy, DeliveryByMode

client.send(
    Message()
    .from_("noreply@acme.com")
    .to("customer@example.com")
    .subject("Time-sensitive")
    .deliver_by(DeliveryBy(300, DeliveryByMode.RETURN))
    .text("Time-sensitive notice.")
)
```

```go
msg := mail.NewMessage().
    From("noreply@acme.com").
    To("customer@example.com").
    Subject("Time-sensitive").
    Text("Please deliver promptly.").
    DeliveryBy(mail.DeliveryBy{Within: 5 * time.Minute, Mode: mail.DeliveryReturn})
```

Java exposes envelope parameters (`Envelope.builder()...deliveryBy(...)` / `.requireTls(true)`) on `sendRaw`.

- **`REQUIRETLS`** (RFC 8689): after `STARTTLS`, require verified TLS on the outbound MX hop. If the remote MX lacks `STARTTLS` or TLS negotiation fails, the task fails terminally with `reason: "require_tls_unsupported"` instead of falling back to cleartext.

```ts
await client.send(message, { requireTls: true });
```

- **`CHUNKING` (`BDAT`) / `BINARYMIME` / `PIPELINING` / `SMTPUTF8` / `8BITMIME`:** the first-party SDKs negotiate `CHUNKING`/`BDAT` automatically when advertised; `BINARYMIME` requires `BDAT`, and is SMTP-only. `SMTPUTF8` and `8BITMIME` are derived from the message and enforced on outbound delivery. DSN parameters are accepted on inbound/outbound delivery and preserved across inbound relay/forward, but rejected on submission.

## HTTPS submission compatibility path

Environments that can make HTTP requests but cannot speak SMTP (workflows, webhooks, serverless functions) can submit the same raw message over HTTPS. The first-party mail SDKs support this transport too, so you keep message building and typed refusal handling. Prefer SMTP/SDKs when the environment can speak it: HTTPS is the compatibility path and supports a subset (for example, `BINARYMIME` is SMTP-only).

```ts
import { HttpClient, Message } from "@corbie-js/mail";

const client = new HttpClient({
  baseUrl: process.env.CORBIE_HTTPS_SUBMISSION_BASE!,
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
});
const result = await client.send(
  new Message()
    .from("Acme Billing <receipts@acme.com>")
    .to("alex@example.net")
    .subject("Your receipt")
    .text("Thank you for your order."),
);
console.log("queued as", result.messageRef);
await client.close();
```

Other SDKs: Python's `Client` accepts `base_url` (and exposes an explicit `HTTPClient`; also in `corbie.aio`), Go uses `mail.NewHTTP(mail.WithBaseURL(...), mail.WithCredentials(...))` (or `mail.New` with `mail.WithBaseURL`), and Java uses `HttpMailClient.builder().baseUrl(...).credentials(...).build()`. The SDKs serialize a built message for you; HTTPS submission is raw-message only and returns no per-recipient detail. A refusal surfaces as an HTTP submission error (`HTTPError` in TypeScript and Python, `*mail.HTTPError` in Go, `HttpSubmissionException` in Java) carrying status, problem code, `Retry-After`, and the wrapped SMTP reply; none of the SDKs retry automatically.

For a raw HTTP request, the endpoint takes the message directly:

```sh
curl "$SUBMISSION_HTTPS_BASE/v1/messages?from=receipts@acme.com&to=alex@example.net" \
  --user "$CORBIE_KEY_PREFIX:$CORBIE_KEY_SECRET" \
  -H "Content-Type: message/rfc822" \
  --data-binary @message.eml
```

- `from` is the envelope sender and is required; use empty `from=` for a null sender. Repeat `to` per envelope recipient. `Bcc:` headers are merged and stripped as over SMTP.
- Body bytes may be CRLF or bare LF; Corbie stores CRLF. Base64-encode binary attachments as MIME libraries do.
- **SMTP-only envelope extensions are unsupported:** `DELIVERBY`, `REQUIRETLS`, and DSN parameters have no effect on raw HTTPS (unknown query parameters are ignored); the SDKs reject these options on the HTTPS transport instead of silently dropping them.
- The request becomes one SMTP session and obeys the same validation, limits, routing, and signing rules. The upload must finish within 10 minutes.
- `202` means durably queued: `{"message_ref":"..."}`. Error statuses: `400` (`invalid_envelope`, `incomplete_body`), `401` (auth), `403` (`not_permitted`), `413` (`message_too_large`), `415` (`unsupported_media_type`), `422` (`rejected`), `429` (`rate_limited`, retry after `Retry-After`), `503` (`temporarily_refused`, `submission_unavailable`, retry after `Retry-After`). A temporary failure can follow partial publication for multi-recipient messages; use a deterministic `Message-ID`.

## Reply codes and retry policy

| Reply after `DATA`/`BDAT LAST` | Meaning | Client behavior |
| --- | --- | --- |
| `250 2.0.0 accepted; message_ref=<uuid>` | Corbie durably queued the message (or a retry matched dedup). | Record `message_ref`; do not resubmit. |
| `4xx` (`421`, `451`, `454`, ...) | Temporary condition: rate/guardrail, reputation throttle, auth lockout, transient dependency, `corbie.defer` in script. For multi-recipient sends a temporary failure can follow **partial publication** (some recipients already queued). | Keep queued and retry with exponential backoff + jitter, reusing the same deterministic `Message-ID` so queued recipients dedupe. (HTTPS submissions return `429`/`503` for these cases.) |
| `5xx` | Permanent rejection: unauthorized/unverified sender, format error, size, `corbie.reject` in script. | Do not retry without fixing the message, sender, or policy. |

A `250` after `RCPT TO` only accepts that recipient command, not the message.

A temporary `429`/`503` (over HTTPS) or `4xx` (over SMTP) can occur **after partial publication** of a multi-recipient message: some recipients' tasks may already be queued before a later publication fails. Retry the same logical send with the same deterministic `Message-ID` so already-published recipients collapse onto their dedupe keys instead of receiving duplicates.

## Idempotent retries and `Message-ID` deduplication

Network drops can happen after Corbie queues tasks but before your app sees `250`. To make retries safe, generate a deterministic RFC 5322 `Message-ID` per logical send (for example `<order-9042-receipt@acme.com>`) and reuse it on every retry of that send.

Within a 24-hour deduplication window, Corbie keys deduplication on workspace + listener + `Message-ID` + recipient. Retries return the same logical `message_ref`; multi-recipient sends create one task per recipient and collapse only already-published recipients. Corbie copies your original header to `X-Corbie-Original-Message-ID` and stamps `X-Corbie-ID`; a single-recipient message keeps your `Message-ID` as transport `Message-ID`, while multi-recipient messages get generated per-recipient `Message-ID`s.

Deduplication is best-effort at the submission boundary, not end-to-end across external MXes. It only works when the client supplies a deterministic `Message-ID`, and Corbie compares keys rather than bodies: never reuse a `Message-ID` for different content or a modified recipient list.

## Suppressions and delivery outcomes

- Corbie checks suppressions before accepting (a recipient suppressed at acceptance gets no queued task and no usage units) and again before every delivery attempt. Workspace suppressions apply only to your workspace; global suppressions (spam complaints, cross-workspace escalations) apply everywhere.
- Suppression matching uses provider-canonical mailboxes (for example Gmail dots/`+tag`/`googlemail.com` collapse; Yahoo `-tag`; iCloud/Proton aliases; most others case-only). Management uses `/v1/tenants/{slug}/suppressions` (scopes `tenant.read`/`tenant.write`); list filters `q` and `reason`. System-managed suppressions cannot be modified through the workspace API.
- Hard bounces and one-click unsubscribes create workspace suppressions; ARF complaints create global suppressions. Marketing streams automatically add Corbie's one-click `List-Unsubscribe` headers; if the submitted message already has `List-Unsubscribe` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`, Corbie keeps the header in the delivered mail, records its signed token, and best-effort POSTs to your URL on unsubscribe.
- Outbound retries: `4xx`, DNS transient, connect timeout, `destination_throttled` -> `deferred`, retried with jittered exponential backoff until 24 hours after acceptance or the `DELIVERBY` deadline. `5xx`, no MX, or missing required extension (`extension_smtputf8`, `extension_8bitmime`, `require_tls_unsupported`) -> terminal `failed`. Deadline passed -> `expired`. Suppressed -> `suppressed`.
- Delivery outcomes and per-attempt SMTP diagnostics arrive on the listener's event stream or webhook subscriptions (see [events.md](events.md)) and in the mail analytics API (`/v1/tenants/{slug}/mail-analytics/*`, scope `audit.read`). `delivered` means the receiving server accepted responsibility, not inbox placement.
- The mail SDKs also expose feedback endpoints: unauthenticated `feedback.unsubscribe(token)` and listener-credential-authenticated spam/ham training (`learnSpam`/`learnHam`) scoped to the listening workspace. See the Corbie docs for full examples.

## Useful endpoints at a glance

All under `/v1/tenants/{slug}` with a workspace API token unless noted:

| Action | Method and path | Scope |
| --- | --- | --- |
| Create domain | `POST /domains` | `domains.write` |
| List domains | `GET /domains` | `domains.read` |
| Create submission listener | `POST /listeners` | `listeners.write` |
| Replace sending-domain policy | `PUT /listeners/{id}/sending-domain-policy` | `listeners.write` + `domains.write` |
| Create listener credential | `POST /listeners/{id}/credentials` | `listener_credentials.write` |
| Enable notification stream | `PUT /listeners/{id}/notifications` | `listeners.write` |

See [control-plane.md](control-plane.md) for request bodies, scopes, and more resources.
