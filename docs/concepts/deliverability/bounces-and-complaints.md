---
title: Bounces, Complaints & Unsubscribes
description: How Corbie correlates asynchronous DSN bounces, ARF spam complaints, and RFC 8058 one-click unsubscribes back to the original delivery task.
sidebar:
  order: 2
---

When Corbie delivers an outbound message, it rewrites the SMTP envelope return path (`MAIL FROM`) to a per-delivery token under your delegated bounce subdomain:

```text
MAIL FROM:<b+9f8e7d6c5b4a@bounces.acme.com>
```

Because `bounces.acme.com` is a CNAME pointing to `@@DNS_DELEGATION_HOST@@`, any asynchronous bounce or feedback report sent to that return path arrives directly at Corbie's feedback processing, which decodes the token and correlates the signal back to the exact delivery task and recipient that produced it.

The listener's [`accepted` event](../webhooks-and-events/raw-email-access.md#example-accepted-payload) reports this address as `envelope.return_path`; `envelope.mail_from` stays the `MAIL FROM` your client sent.

## Synchronous vs. Asynchronous Bounces (DSNs)

A delivery failure can happen at two different points:

| Bounce Type | When it happens | How Corbie handles it |
| --- | --- | --- |
| **Synchronous SMTP rejection** | During the live outbound SMTP session (for example, the remote MX returns `550 5.1.1 User unknown` to `RCPT TO` or `DATA`). | Recorded immediately on the delivery attempt (`status: "failed"`, `smtp_code: 550`, `enhanced_status_code: "5.1.1"`). |
| **Asynchronous DSN ([RFC 3464](https://www.rfc-editor.org/rfc/rfc3464.html))** | After the remote MX initially returned `250 OK`, a downstream hop fails and sends a `multipart/report; report-type=delivery-status` email to `b+<token>@bounces.<domain>`. | Parsed by Corbie, matched via the return-path token (or forwarded-DSN fingerprint), recorded as a feedback event, and evaluated for suppression. |

### Hard bounces vs. Soft bounces

- **Permanent failure reported by a DSN (any `5.x.x` status, such as `5.1.1` bad mailbox, `5.2.2` mailbox full, or a `5.7.x` policy block):** Corbie records the bounce and **adds the recipient to your workspace suppression list** (`reason: "bounce"`, `source: "dsn"`) so you do not keep sending to it. When the same address draws bounces or complaints from several workspaces within a window (by default 5 workspaces within 90 days, set by the operator of your installation), Corbie also adds it to the global suppression list.
- **Transient failure (`4.x.x` DSN or a deferred attempt):** Recorded in analytics and attempt events, but does **not** suppress the recipient address. A message deferred by the remote server is retried until it is delivered or expires.
- **Synchronous rejection during the session:** Recorded on the delivery attempt as `failed`, with the remote server's codes.

---

## Spam complaints (ARF)

When a recipient clicks "Report Spam" at providers that support Abuse Reporting Format ([RFC 5965](https://www.rfc-editor.org/rfc/rfc5965.html), `multipart/report; report-type=feedback-report`), Corbie parses the ARF report, correlates it to the original send, records a complaint event in [Mail Analytics](analytics.md), and **adds the recipient address to the global suppression list** (`reason: "spam_complaint"`). A recipient who reports mail as spam is not sent to again from any workspace on the installation. Global suppressions are applied to every delivery but are not listed among your workspace's own suppressions.

---

## One-Click Unsubscribe ([RFC 8058](https://www.rfc-editor.org/rfc/rfc8058.html))

Major mailbox providers (including Gmail and Yahoo) require bulk senders (`marketing` streams) to support one-click unsubscribe via `List-Unsubscribe` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`.

When a mail client POSTs to Corbie's one-click unsubscribe endpoint (`POST /v1/feedback/unsubscribe/{token}`):

1. Corbie cryptographically verifies the unsubscribe token.
2. It records the `unsubscribe` feedback event against your workspace.
3. It immediately adds the recipient to your workspace suppression list (`reason: "unsubscribe"`) so future sends on your workspace are suppressed automatically.

### Forwarding your own unsubscribe URL

On a `marketing` stream Corbie adds its own one-click headers even when the submitted message already has them, so the recipient's client always has a working one-click option. If the message also carries `List-Unsubscribe` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`, Corbie keeps your existing header in the delivered message and records your URL in its signed token. When the recipient uses Corbie's URL, Corbie records the unsubscribe and applies the suppression, then best-effort `POST`s `List-Unsubscribe=One-Click` to your URL, so your subscription list learns about the opt-out even though the request went to Corbie.

Corbie records at most two URLs from the message. Each must appear in angle brackets as an absolute `https` URL of at most 2048 bytes; `mailto:` links, plain `http`, and longer values are skipped. Without the matching `List-Unsubscribe-Post` header, Corbie collects nothing and only records the unsubscribe on its side. Forwarding is best-effort inside the request: Corbie waits for the destination within a short timeout, refuses redirects and private, loopback, and link-local destinations, and ignores failures, so the unsubscribe is recorded and the endpoint still returns `200` either way. On `transactional` and `system` streams Corbie adds no one-click headers and forwards nothing; forwarded mail and SRS returns carry no one-click headers at all.

The mail SDKs expose the same unauthenticated unsubscribe call if you process the token yourself:

```ts title="TypeScript (@corbie-js/mail/feedback)"
import { Client } from "@corbie-js/mail/feedback";

const feedback = new Client({ baseUrl: "@@FEEDBACK_BASE_URL@@" });
await feedback.unsubscribe(token);
```

```python title="Python (corbie.feedback)"
from corbie.feedback import Client

feedback = Client(base_url="@@FEEDBACK_BASE_URL@@")
feedback.unsubscribe(token)
```

```go title="Go (corbie-go/mail/feedback)"
client, err := feedback.New(
    feedback.WithBaseURL("@@FEEDBACK_BASE_URL@@"),
)
if err != nil {
    return err
}

if err := client.Unsubscribe(ctx, token); err != nil {
    return err
}
```

```java title="Java (sh.corbie:mail)"
FeedbackClient feedback = FeedbackClient.builder()
        .baseUrl("@@FEEDBACK_BASE_URL@@")
        .build();

feedback.unsubscribe(token);
```

---

## Spam & Ham training

Corbie also provides authenticated HTTP endpoints (`Content-Type: message/rfc822`) for submitting raw `.eml` samples to train [Rspamd](https://rspamd.com/)'s Bayesian classifier as **spam** or **ham** (false positives). Training is scoped to the listener that accepted or rendered the matched message, which the ledger record supplies, so a sample only improves the filter that actually handled that mail. The mail SDKs authenticate with the listener credential (username and secret) over HTTP Basic auth and match the submitted bytes by SHA-256:

```ts title="TypeScript (@corbie-js/mail/feedback)"
import { Client } from "@corbie-js/mail/feedback";

const feedback = new Client({
  baseUrl: "@@FEEDBACK_BASE_URL@@",
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
});

await feedback.learnSpam(rawMessageBytes);
await feedback.learnHam(rawMessageBytes);
```

```python title="Python (corbie.feedback)"
import os

from corbie.feedback import Client

feedback = Client(
    base_url="@@FEEDBACK_BASE_URL@@",
    username=os.environ["CORBIE_KEY_PREFIX"],
    secret=os.environ["CORBIE_KEY_SECRET"],
)
feedback.learn_spam(raw_message_bytes)
feedback.learn_ham(raw_message_bytes)
```

```go title="Go (corbie-go/mail/feedback)"
client, err := feedback.New(
    feedback.WithBaseURL("@@FEEDBACK_BASE_URL@@"),
    feedback.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
)
if err != nil {
    return err
}

result, err := client.LearnSpam(ctx, bytes.NewReader(rawMessage))
if err != nil {
    return err
}
log.Printf("learned as %s", result.Disposition)
```

```java title="Java (sh.corbie:mail)"
FeedbackClient feedback = FeedbackClient.builder()
        .baseUrl("@@FEEDBACK_BASE_URL@@")
        .credentials(System.getenv("CORBIE_KEY_PREFIX"), System.getenv("CORBIE_KEY_SECRET"))
        .build();

feedback.learnSpam(rawMessage);
feedback.learnHam(rawMessage);
```

> [!NOTE]
> **Privacy by design at SynqronLabs**
>
> Privacy and security are a core principle at SynqronLabs, and message bodies are the most sensitive data Corbie touches. Corbie keeps them only while delivery needs them. The accept path writes each message to the service's scratch volume and removes that copy once the message is accepted; in the shipped deployment the volume is ephemeral, so nothing outlives the pod. The accepted message is stored in the spool, and the object store expires it after the installation's spool age, **96 hours (four days)** by default and set by the operator, regardless of delivery outcome. There is no separate cleanup job: the object store removes each object when its age passes. Corbie keeps no message body beyond that, except the raw `.eml` a routing script copies to the workspace's own S3-compatible storage, whose retention the workspace controls.
>
> Rather than retaining your message bodies to prove a training sample is genuine, the mail ledger stores a SHA-256 of every accepted and every rendered `.eml`. The learning endpoint hashes the bytes you submit, then looks that hash up in the ledger's hash index scoped to your workspace. Hash rows are kept for 730 days.
>
> A match confirms the submitted bytes correspond to an accepted or rendered message recorded for your workspace, so only your own mail can train the classifier, and training keeps working long after the spooled file itself is gone.
