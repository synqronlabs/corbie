---
title: Event Payloads & Raw Email Access
description: Inspect the shared v1 acceptance payload and download full RFC 5322 (.eml) messages using single-message scoped Bearer JWTs.
sidebar:
  order: 4
---

`accepted` events on the [Client Notification Stream](client-notification-stream.md) use the v1 JSON payload below for both listener types. MTA events carry a populated `raw_email` block; Submission events carry an empty one, so test its fields rather than its presence.

Rather than stuffing multi-megabyte attachments into JSON bodies, Corbie delivers structured metadata, decoded headers, and a **`raw_email` access block** containing a signed, single-message `Bearer` JWT so your workers can stream the original `.eml` bytes on demand.

## Example `accepted` payload

An event from an MTA listener. The identifiers, digest, and token are illustrative.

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
  "verdicts": {
    "action": "no action",
    "score": 0.4,
    "required_score": 6.0,
    "is_spam": false,
    "has_malware": false,
    "malware_names": [],
    "is_skipped": false,
    "error": ""
  },
  "envelope": {
    "mail_from": "customer@sender.org",
    "rcpt_to": ["support@acme.com"]
  },
  "message": {
    "subject": "Question about invoice #2049",
    "from": ["Pat Taylor <customer@sender.org>"],
    "to": ["Acme Support <support@acme.com>"],
    "message_id": "<9f8a7b6c@sender.org>",
    "date": "Thu, 15 Oct 2026 16:01:40 +0000"
  },
  "headers": [
    { "name": "Authentication-Results", "value": "@@SMTP_MTA_HOST@@; spf=pass smtp.mailfrom=sender.org; dkim=pass header.d=sender.org; dmarc=pass header.from=sender.org" },
    { "name": "Content-Type", "value": "multipart/mixed; boundary=\"bcaec5\"" },
    { "name": "Date", "value": "Thu, 15 Oct 2026 16:01:40 +0000" },
    { "name": "From", "value": "Pat Taylor <customer@sender.org>" },
    { "name": "Message-Id", "value": "<9f8a7b6c@sender.org>" },
    { "name": "Subject", "value": "Question about invoice #2049" },
    { "name": "To", "value": "Acme Support <support@acme.com>" }
  ],
  "raw_email": {
    "url": "@@RAW_EMAIL_BASE_URL@@/messages/01958f45-1200-7a10-9c00-abcdef123456.eml",
    "token_type": "Bearer",
    "access_token": "<single-message JWT>",
    "expires_at_utc": 1792170101,
    "size_bytes": 48290,
    "sha256_hex": "303676b0417dfa12ed5435f5b881277a45e887a6ab8b5ad38296fafc53a080f2",
    "content_type": "multipart/mixed"
  }
}
```

`envelope.mail_from` is the client's `MAIL FROM` as the listener accepted it, on both listener types. On a Submission listener Corbie delivers with a per-delivery bounce address instead, and the event reports it beside the sender as `envelope.return_path`:

```json
{
  "envelope": {
    "mail_from": "billing@acme.com",
    "return_path": "b+9f8e7d6c5b4a@bounces.acme.com",
    "rcpt_to": ["customer@example.org"]
  }
}
```

`return_path` is omitted when no rewrite applies: always on MTA listeners, and on Submission listeners for a null reverse path (`MAIL FROM:<>`) or a dropped message.

## Downloading and verifying the raw `.eml` message

On MTA listeners, both `headers[]` and the downloadable `.eml` include an `Authentication-Results` header prepended by the receiving MTA. Its authserv-id is the installation's `smtp_mta.domain` (for example `@@SMTP_MTA_HOST@@`), and it reports exactly the SPF, DKIM, DMARC, and ARC verdicts the routing script saw in `mail.auth`. Only that authserv-id is authoritative; any `Authentication-Results` header already present in the message came from an earlier hop.

The `raw_email` block is populated on **MTA listener** `accepted` events:

- **Scoped to a single message:** The `access_token` is an HS256 JWT bound strictly to `(tenant_id, listener_id, task_id, sha256_hex)`. It cannot be used to read any other message.
- **25-hour lifetime:** By default the token lives 25 hours, which is also the minimum: the operator of your installation can raise it but not shorten it. It is deliberately longer than the 24-hour notification stream retention, so a worker catching up on a backlog can still download the raw message.
- **Integrity check:** Always verify that the downloaded byte stream matches `raw_email.sha256_hex`. The first-party mail SDKs download, verify the declared size and SHA-256 digest, and parse the message in one call.

```ts title="TypeScript (@corbie-js/mail/mime)"
import { fetchAndParseRawEmail } from "@corbie-js/mail/mime";

// `event.accepted.rawEmail` from an `accepted` notification event.
const email = await fetchAndParseRawEmail(event.accepted.rawEmail);
console.log(email.subject, email.attachments.length);
```

```python title="Python (corbie.mime)"
from corbie.mime import fetch_and_parse_raw_email

email = fetch_and_parse_raw_email(event.accepted.raw_email)
print(email.subject, len(email.attachments))
```

```go title="Go (corbie-go/mail/mime)"
email, err := mime.FetchAndParseRawEmail(ctx, event.Accepted.RawEmail, nil)
if err != nil {
    return err
}
for _, attachment := range email.Attachments {
    log.Printf("%s (%s), inline=%t", attachment.Filename, attachment.ContentType, attachment.Inline)
}
```

```java title="Java (sh.corbie:mail)"
// `message` is the AcceptedMessage from an inbound `accepted` event.
ParsedEmail parsed = message.parse();   // downloads, verifies size + SHA-256, and parses
System.out.println(parsed.subject());
for (Attachment file : parsed.attachments()) {
    System.out.println(file.filename() + " (" + file.size() + " bytes)");
}
```

```sh title="curl"
curl -sS -fL "$RAW_EMAIL_URL" \
  -H "Authorization: Bearer $RAW_EMAIL_ACCESS_TOKEN" \
  -o message.eml

# Verify SHA-256 integrity
echo "$RAW_EMAIL_SHA256_HEX  message.eml" | sha256sum -c -
```
