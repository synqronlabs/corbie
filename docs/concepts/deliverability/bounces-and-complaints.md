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
> Privacy and security are a core principle at SynqronLabs, and message bodies are the most sensitive data Corbie touches. Spooled `.eml` files are deliberately short-lived: temporary work files become eligible for deletion once they are 3 hours old, and final spool files once they are **48 hours** old, regardless of delivery outcome. Cleanup runs on a fixed schedule, so a file is removed at the next sweep after it crosses that threshold. Corbie does not retain message bodies beyond it.
>
> Rather than retaining your message bodies to prove a training sample is genuine, the mail ledger already stores a SHA-256 of every accepted and every rendered `.eml`. The learning endpoint hashes the bytes you submit, then looks that hash up in the ledger's hash index scoped to your workspace.
>
> A match confirms the submitted bytes correspond to an accepted or rendered message recorded for your workspace, so only your own mail can train the classifier, and training keeps working long after the spooled file itself is gone.
