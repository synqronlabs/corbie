---
title: Outbound Submission
description: Authenticate with a Submission Listener over STARTTLS and send outbound email from your application.
sidebar:
  order: 2
---

A Corbie **Submission Listener** (`listener_type: "submission"`) accepts outbound email from your applications, validates sender authorization, runs your outbound routing script, and queues durable delivery tasks to send individual emails.

## Connection & authentication requirements

Every connection to a submission listener enforces strict security boundaries:

1. **TLS is mandatory (`STARTTLS`):** TLS 1.2 or higher is required before authentication or mail commands are accepted. Plaintext `AUTH` is never advertised or permitted.
2. **SASL `AUTH PLAIN` or `AUTH LOGIN`:** Authenticate using a listener credential:
   - **Username:** The credential's `username`
   - **Password:** The credential's `secret`
   - If your SASL client supplies an authorization identity (`authzid` in `AUTH PLAIN`), it must be empty or match the `username`.
3. **The credential** automatically binds the SMTP session to its owning workspace and submission listener.

## Validation & Canonicalization

Before returning `250 2.0.0 accepted; message_ref=<uuid>` at the end of `DATA` or `BDAT LAST`, Corbie repairs common RFC 5322 formatting quirks, validates the message, and canonicalizes headers:

| Check | Rule |
| --- | --- |
| **Sending Domain Policy** | Both the non-empty `MAIL FROM` domain and every mailbox in the visible `From:` header must be covered by a verified domain in the listener's [Sending Domain Policy](../domains/sending-policies.md). A null `MAIL FROM:<>` is accepted ([RFC 6409](https://www.rfc-editor.org/rfc/rfc6409.html#section-3.2)) when the `From:` header names exactly one such domain. |
| **Header Fixups & Validation** | Repairs common RFC 5322 issues (trace-header ordering, missing `Date`/`Message-ID`/`Sender`, empty or duplicate single-occurrence headers) and requires valid `From:` and `Date:` fields plus valid MIME structure. |
| **Trust Header Stripping** | Strips client-supplied transport trust headers (`DKIM-Signature`, `ARC-*`, `Authentication-Results`, `Received-SPF`, `Return-Path`, and spam/virus verdict headers) before signing. |
| **Correlation Headers** | Stamps `X-Corbie-ID` and a canonical `Message-ID`. When your client supplies a `Message-ID`, Corbie copies it to `X-Corbie-Original-Message-ID` on every submission and uses it for best-effort deduplication. A single-recipient message keeps your `Message-ID` as its transport `Message-ID`; a multi-recipient message gets a generated `Message-ID` per recipient. |
| **Recipient Limit** | Up to **100** deduplicated recipients per transaction across `RCPT TO`, `Bcc`, and `corbie.recipients:add` in the routing script. |
| **Loop Prevention** | At most **3** `Received:` headers total (meaning at most **2** existing `Received:` headers before Corbie adds its own). |
| **Size Limit** | Up to the advertised `SIZE` limit (default **25 MiB**). |
| **Automatic `Bcc` Stripping** | Any literal `Bcc:` header in the submitted message is merged into the recipient envelope, and its addresses are removed from the stored RFC 5322 headers during canonicalization so recipients never see blind-copied addresses. When the message has no `To:` or `Cc:` header, an empty `Bcc:` header remains. |

## Sending an email

The first-party mail SDKs handle `STARTTLS`, `AUTH`, message serialization, and per-recipient results. Use whichever language your application is written in.

```ts title="TypeScript (@corbie-js/mail)"
import { Client, Message } from "@corbie-js/mail";

const client = new Client({
  host: "@@SMTP_SUBMISSION_HOST@@",
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
});

const result = await client.send(
  new Message()
    .from("Acme Security <security@acme.com>")
    .to("alex@example.net")
    .subject("New sign-in detected")
    .header("X-Environment", "production")
    .text("We noticed a new sign-in to your Acme account."),
);

console.log("Accepted:", result.messageRef);
await client.close();
```

```python title="Python (corbie)"
import os

from corbie import Client, Message

client = Client(
    host="@@SMTP_SUBMISSION_HOST@@",
    username=os.environ["CORBIE_KEY_PREFIX"],
    secret=os.environ["CORBIE_KEY_SECRET"],
)
try:
    result = client.send(
        Message()
        .from_("Acme Security <security@acme.com>")
        .to("alex@example.net")
        .subject("New sign-in detected")
        .header("X-Environment", "production")
        .text("We noticed a new sign-in to your Acme account.")
    )
    print("Accepted:", result.message_ref)
finally:
    client.close()
```

```go title="Go (corbie-go/mail)"
client, err := mail.New(
    mail.WithAddress("@@SMTP_SUBMISSION_HOST@@", mail.DefaultAddressPort),
    mail.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
)
if err != nil {
    return err
}
defer client.Close()

result, err := client.Send(ctx, mail.NewMessage().
    From("Acme Security <security@acme.com>").
    To("alex@example.net").
    Subject("New sign-in detected").
    Header("X-Environment", "production").
    Text("We noticed a new sign-in to your Acme account."))
if err != nil {
    return err
}
log.Printf("accepted as %s", result.MessageRef)
```

```java title="Java (sh.corbie:mail)"
SmtpConfig config = SmtpConfig.builder()
        .host("@@SMTP_SUBMISSION_HOST@@")
        .port(@@SMTP_SUBMISSION_PORT@@)
        .startTls()
        .credentials(System.getenv("CORBIE_KEY_PREFIX"), System.getenv("CORBIE_KEY_SECRET"))
        .build();

Mail mail = MailBuilder.create()
        .from("Acme Security <security@acme.com>")
        .to("alex@example.net")
        .subject("New sign-in detected")
        .header("X-Environment", "production")
        .textBody("We noticed a new sign-in to your Acme account.")
        .build();

try (SmtpClient client = SmtpClient.connect(config)) {
    SendResult result = client.send(mail);
    System.out.println("accepted=" + result.success() + " " + result.message());
}
```

## Submitting over HTTPS

Environments that can make HTTP requests but cannot speak SMTP, such as n8n, Zapier, or a serverless function, can submit the same message over HTTPS. The first-party mail SDKs support this transport too, so you keep message building and typed refusal handling. Prefer SMTP when your environment can speak it: HTTPS submission is the compatibility path and supports a subset of what SMTP does.

```ts title="TypeScript (@corbie-js/mail)"
import { HttpClient, Message } from "@corbie-js/mail";

const client = new HttpClient({
  baseUrl: "https://@@SMTP_SUBMISSION_HOST@@",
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

console.log("Queued:", result.messageRef);
await client.close();
```

```python title="Python (corbie)"
import os

from corbie import Client, Message

with Client(
    base_url="https://@@SMTP_SUBMISSION_HOST@@",
    username=os.environ["CORBIE_KEY_PREFIX"],
    secret=os.environ["CORBIE_KEY_SECRET"],
) as client:
    result = client.send(
        Message()
        .from_("Acme Billing <receipts@acme.com>")
        .to("alex@example.net")
        .subject("Your receipt")
        .text("Thank you for your order.")
    )
    print("Queued:", result.message_ref)
```

```go title="Go (corbie-go/mail)"
client, err := mail.NewHTTP(
    mail.WithBaseURL("https://@@SMTP_SUBMISSION_HOST@@"),
    mail.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
)
if err != nil {
    return err
}
defer client.Close()

result, err := client.Send(ctx, mail.NewMessage().
    From("Acme Billing <receipts@acme.com>").
    To("alex@example.net").
    Subject("Your receipt").
    Text("Thank you for your order."))
if err != nil {
    return err
}
log.Printf("queued as %s", result.MessageRef)
```

```java title="Java (sh.corbie:mail)"
Mail mail = MailBuilder.create()
        .from("Acme Billing <receipts@acme.com>")
        .to("alex@example.net")
        .subject("Your receipt")
        .textBody("Thank you for your order.")
        .build();

try (HttpMailClient client = HttpMailClient.builder()
        .baseUrl("https://@@SMTP_SUBMISSION_HOST@@")
        .credentials(System.getenv("CORBIE_KEY_PREFIX"), System.getenv("CORBIE_KEY_SECRET"))
        .build()) {
    SendResult result = client.send(mail);
    System.out.println("queued as " + result.messageRef());
}
```

TypeScript's `Client` accepts `baseUrl`, Python's `Client` accepts `base_url`, Go's `mail.New` selects HTTPS when given `mail.WithBaseURL`, and Python exposes an explicit `HTTPClient` (plus `corbie.aio` counterparts).

For a raw HTTP request, the endpoint takes the message directly:

```bash
curl "https://@@SMTP_SUBMISSION_HOST@@/v1/messages?from=receipts@acme.com&to=alex@example.net" \
  --user "$CORBIE_KEY_PREFIX:$CORBIE_KEY_SECRET" \
  -H "Content-Type: message/rfc822" \
  --data-binary @message.eml
```

- **The body is the whole RFC 5322 message**, headers and all, exactly what an SMTP client sends after `DATA`. Line endings may be CRLF or bare LF; Corbie stores CRLF. Encode binary attachments as base64, as every MIME library does by default: `BINARYMIME` is SMTP-only. The SDKs serialize a built message for you; HTTPS submission is raw-message only and returns no per-recipient detail.
- **SMTP-only envelope extensions are unsupported.** Raw HTTP ignores unknown query parameters, so `DELIVERBY`, `REQUIRETLS`, and DSN parameters have no effect; there is no way to request them. The SDKs reject these options on the HTTPS transport instead of silently dropping them.
- **The envelope is in the query string.** `from` is the `MAIL FROM` address and is required; leave it empty (`from=`) for a null sender. Repeat `to` once per envelope recipient. `Bcc:` headers in the message are merged into the envelope and stripped, as over SMTP.
- **Authenticate with HTTP Basic** using the same listener credential as `AUTH PLAIN`: the credential's `username` and `secret`.
- **The request becomes one SMTP session.** It is authenticated, rate-limited, routed, signed, and accepted exactly as on port 587, and every rule in [Validation & Canonicalization](#validation--canonicalization) applies, including the size and recipient limits. Corbie answers only once the message is accepted or refused, so a response can take as long as the upload. The upload must finish within ten minutes, the bound SMTP puts on `DATA`.

A `202` means what a final `250` means: the message is durably queued.

```json
{ "message_ref": "0194f3a2-5c1d-7e00-8a11-2b3c4d5e6f70" }
```

Any other status is a refusal. A permanent refusal queued nothing. A temporary one (`429` or `503`) can follow a partial publication: a multi-recipient message can have some recipients' tasks queued before a later publication fails, as over SMTP. When Corbie's mail server made the decision, `smtp` carries its reply:

```json
{
  "code": "not_permitted",
  "detail": "From header must use a verified domain granted to this submission listener",
  "smtp": { "code": 550, "enhanced_code": "5.7.1", "message": "From header must use a verified domain granted to this submission listener" }
}
```

| Status | `code` | Retry? |
| --- | --- | --- |
| `400` | `invalid_envelope`, `incomplete_body` | No; fix the request. |
| `401` | `authentication_required`, `authentication_failed` | No; fix the credential. |
| `403` | `not_permitted` (a `5.7.x` refusal: sender authorization, a routing-script reject) | No. |
| `413` | `message_too_large` | No. |
| `415` | `unsupported_media_type` | No; send `Content-Type: message/rfc822`. |
| `422` | `rejected` (any other permanent `5xx`) | No. |
| `429` | `rate_limited` | Yes, after `Retry-After` seconds. |
| `503` | `temporarily_refused`, `submission_unavailable` | Yes, after `Retry-After` seconds. |

Retry a `429` or `503` with the same request. To make that retry safe, and to keep it from queuing a recipient twice after a partial publication, set a deterministic `Message-ID` header, exactly as described in [Idempotent retries](#idempotent-retries--best-effort-message-id-deduplication) below.

The SDKs surface a refusal as an HTTP submission error (`HTTPError` in TypeScript and Python, `*mail.HTTPError` in Go, and `HttpSubmissionException` in Java) carrying the HTTP status, the stable problem `code`, `Retry-After`, and the wrapped SMTP reply when Corbie's mail server made the decision. Inspect its retryable/permanent classification or the problem code to decide whether to retry; none of the SDKs retry automatically.

## Handling SMTP reply codes from Submission

| Reply class | What it means | Recommended client behavior |
| --- | --- | --- |
| **`2xx`** | Final `250 2.0.0 accepted; message_ref=<uuid>` after `DATA` or `BDAT LAST` means Corbie durably queued the message. | Record the `message_ref`; do not re-submit. (Note: `250` after `RCPT TO` only accepts that recipient command, not the message itself.) |
| **`4xx`** | Temporary condition (such as a burst rate-limit guardrail or transient dependency failure). | Keep the message in your local job queue and retry with exponential backoff and jitter. |
| **`5xx`** | Permanent rejection (such as an unverified `From` domain, invalid syntax, or a `corbie.reject` in the routing script). | Do **not** retry without fixing the sender identity, message format, or routing policy. |

## Idempotent retries & best-effort `Message-ID` deduplication

In distributed SMTP systems, a network connection can drop *after* Corbie has durably queued your message tasks but *before* your application receives the final `250 2.0.0` reply, or a multi-recipient submission can encounter a temporary failure partway through task publication. When your client retries that send, you want to avoid queuing duplicate emails.

Submission listeners provide **best-effort `Message-ID` deduplication** out of the box:

1. **Supply a deterministic `Message-ID` header:** Generate a stable RFC 5322 `Message-ID` per logical send in your application (for example, `<order-9042-receipt@acme.com>`) and reuse that exact `Message-ID` if your job worker retries the submission.
2. **Scoped per-recipient deduplication key:** Within Corbie's **24-hour deduplication window**, Corbie derives both a deterministic `message_ref` and a per-recipient deduplication key scoped to your workspace, the listener, your `Message-ID`, and the recipient. Each recipient in a multi-recipient message gets its own deduplication key, so a multi-recipient submission still creates one task per recipient while collapsing duplicate retries for any recipient whose task was already published.
3. **Stable `message_ref` & header preservation:** Retries with the same `Message-ID` on the same listener return the **same logical `message_ref`** (`250 2.0.0 accepted; message_ref=<uuid>`). Corbie copies your original header to `X-Corbie-Original-Message-ID` and stamps `X-Corbie-ID`. A single-recipient message keeps your `Message-ID` as its transport `Message-ID`; each recipient of a multi-recipient message gets its own generated transport `Message-ID`.

Set a deterministic `Message-ID` on the message so a retried send collapses onto the same deduplication key:

```ts title="TypeScript (@corbie-js/mail)"
await client.send(
  new Message()
    .from("Acme Billing <receipts@acme.com>")
    .to("alex@example.net")
    .subject("Your receipt for Order #9042")
    .messageId("<order-9042-receipt@acme.com>")
    .text("Thank you for your order."),
);
```

```python title="Python (corbie)"
client.send(
    Message()
    .from_("Acme Billing <receipts@acme.com>")
    .to("alex@example.net")
    .subject("Your receipt for Order #9042")
    .message_id("<order-9042-receipt@acme.com>")
    .text("Thank you for your order.")
)
```

```go title="Go (corbie-go/mail)"
_, err := client.Send(ctx, mail.NewMessage().
    From("Acme Billing <receipts@acme.com>").
    To("alex@example.net").
    Subject("Your receipt for Order #9042").
    MessageID("<order-9042-receipt@acme.com>").
    Text("Thank you for your order."))
```

```java title="Java (sh.corbie:mail)"
Mail mail = MailBuilder.create()
        .from("Acme Billing <receipts@acme.com>")
        .to("alex@example.net")
        .subject("Your receipt for Order #9042")
        .messageId("<order-9042-receipt@acme.com>")
        .textBody("Thank you for your order.")
        .build();

client.send(mail);
```

> [!WARNING]
> **Important deduplication boundaries**
>
> - **Best-effort at the submission boundary:** `Message-ID` deduplication suppresses duplicate task publication into Corbie's outbound delivery queue within the 24-hour deduplication window. It is **not** an end-to-end exactly-once guarantee across external internet MX servers.
> - **No deduplication without a client `Message-ID`:** If your message omits `Message-ID`, Corbie generates a fresh identifier for each transaction and does not deduplicate across retries.
> - **Never reuse a `Message-ID` for different mail:** Corbie deduplicates by key rather than comparing message bodies. Never reuse the same `Message-ID` for different content or a modified recipient list.
