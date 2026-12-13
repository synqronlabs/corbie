---
title: High-Performance SMTP Extensions
description: Stream binary payloads with CHUNKING (BDAT), enforce delivery SLAs with DELIVERBY, and mandate end-to-end encryption with REQUIRETLS.
sidebar:
  order: 3
---

Most email services reduce SMTP to its 1982 baseline but Corbie's [open-source SMTP engine, raven](https://github.com/synqronlabs/raven) implements modern IETF extensions across submission, inbound, and outbound delivery.

## Extension support matrix

The **Submission** column covers mail your application sends through a submission listener, **Inbound** covers mail external servers deliver to your MTA listeners, and **Outbound** covers delivery from Corbie to the destination mail server.

| Extension | RFC | Submission | Inbound | Outbound |
| --- | --- | --- | --- | --- |
| **`CHUNKING` (`BDAT`)** | [RFC 3030](https://www.rfc-editor.org/rfc/rfc3030.html) | Supported | Supported | Supported |
| **`BINARYMIME`** | [RFC 3030](https://www.rfc-editor.org/rfc/rfc3030.html) | Supported (with `BDAT`) | Supported (with `BDAT`) | Enforced when body requires binary |
| **`DELIVERBY`** | [RFC 2852](https://www.rfc-editor.org/rfc/rfc2852.html) | Supported (`min 300s`) | Supported (`min 300s`) | Enforced as hard task deadline |
| **`REQUIRETLS`** | [RFC 8689](https://www.rfc-editor.org/rfc/rfc8689.html) | Supported (after `STARTTLS`) | Supported (after `STARTTLS`) | Enforced on remote MX hop |
| **`DSN`** | [RFC 3461](https://www.rfc-editor.org/rfc/rfc3461.html) | Rejected on Submission | Supported (`RET`, `ENVID`, `NOTIFY`, `ORCPT`) | Preserved to remote MX / local DSN |
| **`PIPELINING`** | [RFC 2920](https://www.rfc-editor.org/rfc/rfc2920.html) | Supported | Supported | Supported |
| **`SMTPUTF8`** | [RFC 6531](https://www.rfc-editor.org/rfc/rfc6531.html) | Supported | Supported | Derived & enforced when UTF-8 present |
| **`8BITMIME`** | [RFC 6152](https://www.rfc-editor.org/rfc/rfc6152.html) | Supported | Supported | Derived & enforced when 8-bit present |
| **`SIZE`** | [RFC 1870](https://www.rfc-editor.org/rfc/rfc1870.html) | Advertised (`25 MiB`) | Advertised (`100 MiB`) | `SIZE=` sent to the remote; its `MAIL FROM` rejection is honored |
| **`ENHANCEDSTATUSCODES`** | [RFC 2034](https://www.rfc-editor.org/rfc/rfc2034.html) | Supported | Supported | Parsed & recorded on every attempt |

---

## Fast streaming with `CHUNKING` & `BINARYMIME`

Classic SMTP `DATA` requires the sender to scan every single byte of the message for lines starting with `.` (dot-stuffing) and requires the server to scan every incoming byte for the `\r\n.\r\n` terminator.

With **`CHUNKING`** ([RFC 3030](https://www.rfc-editor.org/rfc/rfc3030.html)), your client sends one or more `BDAT <byte-length> [LAST]` commands followed by the exact number of raw bytes:

- **Zero dot-stuffing or byte scanning:** Both client and server transfer fixed-length byte buffers directly from memory or disk.
- **No `354` round-trip wait:** Combined with `PIPELINING`, your client can pipeline `MAIL FROM`, `RCPT TO`, and `BDAT <len> LAST` in a single network write.
- **`BINARYMIME` support:** Pass `BODY=BINARYMIME` on `MAIL FROM` alongside `BDAT` to transmit unencoded binary MIME parts.

The first-party mail SDKs negotiate and use `CHUNKING`/`BDAT` automatically whenever the submission server advertises it, so there is no opt-in. The Java SDK additionally exposes `SmtpClient.bdat(byte[], boolean)` when you want to drive the command directly.

---

## Time-bounded delivery with `DELIVERBY`

A password-reset link or 6-digit login code that sits in a retry queue for four hours because a destination MX was greylisting confuses users when it finally arrives.

Corbie supports **`DELIVERBY`** ([RFC 2852](https://www.rfc-editor.org/rfc/rfc2852.html)) with a minimum window of **300 seconds (5 minutes)**. Pass `BY=<seconds>;R` on `MAIL FROM`:

```text
MAIL FROM:<auth@acme.com> BY=300;R
```

The mail SDKs expose the same parameter as a typed option:

```ts title="TypeScript (@corbie-js/mail)"
await client.send(message, {
  deliveryBy: { seconds: 300, mode: "R" },
});
```

```python title="Python (corbie)"
from corbie import DeliveryBy, DeliveryByMode

client.send(
    Message()
    .from_("noreply@acme.com")
    .to("customer@example.com")
    .deliver_by(DeliveryBy(300, DeliveryByMode.RETURN))
    .text("Time-sensitive notice.")
)
```

```go title="Go (corbie-go/mail)"
msg := mail.NewMessage().
    From("noreply@acme.com").
    To("customer@example.com").
    Subject("Time-sensitive").
    Text("Please deliver promptly.").
    DeliveryBy(mail.DeliveryBy{Within: 5 * time.Minute, Mode: mail.DeliveryReturn})
```

```java title="Java (sh.corbie:mail)"
Envelope envelope = Envelope.builder()
        .from("noreply@acme.com")
        .to(List.of(Recipient.of("customer@example.com")))
        .deliveryBy(new DeliveryBy(300, DeliveryByMode.RETURN, false))
        .build();

client.sendRaw(envelope, rawMessageBytes);
```

How Corbie enforces `DELIVERBY`:

1. At acceptance time, Corbie computes the task's effective deadline: whichever comes first, 24 hours after acceptance or the `DELIVERBY` deadline.
2. If the destination MX defers delivery (`4xx`), Corbie caps retry backoff to the remaining deadline.
3. On direct-to-MX delivery, `BY` is sent only when the destination advertises `DELIVERBY`. A destination that does not advertise it still receives the message, and Corbie enforces the deadline locally. When relaying through a smarthost or relay action, the relay must advertise `DELIVERBY`; otherwise the task fails instead of silently losing the deadline.
4. Once the deadline passes, Corbie marks the task **`expired`** instead of continuing to retry stale mail, and emits an `expired` attempt event to your [Client Notification Stream](../webhooks-and-events/client-notification-stream.md).

---

## Mandatory transport encryption with `REQUIRETLS`

By default, Internet SMTP uses opportunistic `STARTTLS` ([RFC 7435](https://www.rfc-editor.org/rfc/rfc7435.html)): Corbie always attempts TLS first when connecting to a remote MX, but falls back to plaintext if the remote server does not support TLS.

When sending sensitive or regulated mail where cleartext fallback is unacceptable, pass **`REQUIRETLS`** ([RFC 8689](https://www.rfc-editor.org/rfc/rfc8689.html)) on `MAIL FROM` (available once your submission session has completed `STARTTLS`):

```text
MAIL FROM:<hipaa-alerts@acme.com> REQUIRETLS
```

```ts title="TypeScript (@corbie-js/mail)"
await client.send(message, { requireTls: true });
```

```python title="Python (corbie)"
client.send(
    Message()
    .from_("hipaa-alerts@acme.com")
    .to("customer@example.com")
    .require_tls()
    .text("Confidential.")
)
```

```go title="Go (corbie-go/mail)"
msg := mail.NewMessage().
    From("hipaa-alerts@acme.com").
    To("customer@example.com").
    Subject("Confidential").
    Text("Please protect this message in transit.").
    RequireTLS()
```

```java title="Java (sh.corbie:mail)"
// REQUIRETLS is an envelope parameter, set on a raw send:
Envelope envelope = Envelope.builder()
        .from("hipaa-alerts@acme.com")
        .to(List.of(Recipient.of("customer@example.com")))
        .requireTls(true)
        .build();

client.sendRaw(envelope, rawMessageBytes);
```

If the destination MX does not advertise `STARTTLS` or fails TLS negotiation, Corbie **refuses to send the message in cleartext** and fails the task terminally with `reason: "require_tls_unsupported"`.

---

## Delivery Status Notifications (`DSN`) on Inbound & Outbound

On **inbound** and **outbound** connections, Corbie supports [RFC 3461](https://www.rfc-editor.org/rfc/rfc3461.html) Delivery Status Notification parameters:

- **`MAIL FROM` parameters:** `RET=FULL` or `RET=HDRS`, and `ENVID=<xtext>`
- **`RCPT TO` parameters:** `NOTIFY=NEVER` or combinations of `SUCCESS,FAILURE,DELAY`, and `ORCPT=<type>;<addr>`

Corbie preserves these parameters across `corbie.relay:smtp` and `corbie.forward:smtp`, and uses them when generating RFC 3464 bounce DSNs for authenticated reverse paths.

> [!NOTE]
> **DSN is disabled on Submission**
>
> On submission listeners, Corbie rejects client-supplied `DSN` parameters because outbound submission already provides structured, per-attempt delivery telemetry via the [Client Notification Stream](../webhooks-and-events/client-notification-stream.md) and [bounce/suppression correlation](../deliverability/bounces-and-complaints.md).
