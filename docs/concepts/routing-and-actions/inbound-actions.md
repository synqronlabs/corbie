---
title: Inbound MTA Effects
description: Archive incoming .eml files to S3, forward mail with intact DKIM and ARC/SRS, tag headers without breaking signatures, auto-reply, relay, or defer from a routing script.
sidebar:
  order: 5
---

A routing script on an **MTA Listener** (`listener_type: "mta"`) runs once for **each accepted recipient**, with that recipient in `mail.envelope.rcpt`; `mail.envelope.rcpt_to` and `mail.message.recipient_count` cover all accepted recipients of the message routed to the same listener (and so the same workspace), not only the current one. It can combine side effects (archive, forward, header tags) with one terminal. Without a terminal call, the message is accepted and dropped.

## Summary of MTA effects

| Effect | Terminal? | Purpose |
| --- | --- | --- |
| `corbie.archive:s3{ ref = "…", key = "….eml" }` | No | Write the message as Corbie emits it, as an `.eml`, to one of your S3-compatible storage integrations: the received message with Corbie's `Authentication-Results` header prepended and the script's header edits applied. |
| `corbie.forward:smtp{ ref = "…" }` | No | Forward a copy to a verified address, preserving DKIM and adding ARC and SRS. |
| `corbie.header:set/append/remove` | No | Tag the message for whatever receives it next, without breaking DKIM. |
| `corbie.relay:smtp{ ref = "…", pool = "…" }` | **Yes** | Relay to one of your SMTP servers (for example Google Workspace or Microsoft 365). |
| `corbie.reply{ template = "…" }` | **Yes** | Send an automatic reply, subject to the anti-loop safeguards. |
| `corbie.drop{ reason = "…" }` | **Yes** | Accept the recipient (`250 OK`) and deliver nothing; staged side effects still run. |
| `corbie.reject{ code, enhanced, text }` | **Yes** | Refuse this recipient by policy and discard its staged side effects. In a mixed message the recipient is suppressed instead (see below). |
| `corbie.defer{ code, enhanced, text }` | **Yes** | Answer the whole message with a `4xx` so the sender retries. |

> [!TIP]
> **Delivering to your application without a mail server**
>
> Every accepted message publishes an `accepted` event on the listener's [Client Notification Stream](../webhooks-and-events/client-notification-stream.md), carrying the envelope, headers, verdicts, routing decision, and a signed link to the raw message. If your application processes mail from the stream, a script can simply accept and drop: `return corbie.drop{}`. Turn the listener's notifications on first.

If every recipient of a message rejects, Corbie refuses the message with the first recipient's rejection. In a mixed message, where some recipients reject and others do not, the sender gets `250` for the message: rejected recipients are **suppressed**, not refused, and are recorded as inbound routing outcomes but not delivered, while the others proceed. The sender receives no SMTP refusal or bounce for the suppressed recipients. A defer from any recipient defers the whole message before any staged effect runs, so the sender's retry never repeats a staged mail effect; a `corbie.http` call is the exception: it reaches your endpoint while the script runs, so a retry makes it again.

---

## Archiving with `corbie.archive:s3`

The key is any expression you build, ending in `.eml`, at most 1,024 bytes, with `/` separators and no empty, `.`, or `..` segments:

```lua
local deps = { storage = { "r2-mail-archive" } }

function handle(mail, corbie)
  corbie.archive:s3{
    ref = "r2-mail-archive",
    key = mail.route.domain .. "/" .. mail.received_at.yyyy .. "/" .. mail.received_at.mm .. "/"
      .. corbie.text:slugify(mail.message.subject) .. "-" .. mail.message.ref .. ".eml",
  }
  return corbie.drop{ reason = "archived" }
end
```

Include something unique per message and recipient (such as `mail.message.ref` plus a hash of `mail.envelope.rcpt`) so two recipients never write the same object.

---

## Forwarding with `corbie.forward:smtp`

Forwarding sends a copy and does not change where the message itself goes: a later `corbie.relay:smtp` still relays to the original recipient. To protect your domain and Corbie:

1. **Aligned DKIM required:** a forward is skipped (and reported) unless the message has at least one passing, aligned DKIM signature.
2. **Byte preservation:** the signed headers and body are kept so the sender's DKIM signature still verifies at the destination.
3. **ARC + SRS:** Corbie seals the authentication chain with platform **ARC** and rewrites non-null return paths with **SRS** (`@@FORWARD_DELEGATION_HOST@@`).

```lua
local deps = { forward = { "ops-oncall-inbox" }, relay = { "google-workspace" } }

function handle(mail, corbie)
  if mail.headers:get("X-Priority") == "1" then
    corbie.forward:smtp{ ref = "ops-oncall-inbox" }
  end
  return corbie.relay:smtp{ ref = "google-workspace" }
end
```

---

## Tagging inbound mail without breaking DKIM

Header edits on inbound mail rewrite only the header block, and Corbie never edits a header that a passing DKIM signature covers (including headers a signature declared absent). An edit to a covered header is skipped and reported, so the original signature still verifies downstream:

```lua
function handle(mail, corbie)
  corbie.header:set("X-Acme-Score", tostring(mail.verdicts.score))
  if mail.auth.dmarc.status ~= "pass" then
    corbie.header:append("X-Warning", "sender domain failed DMARC")
  end
end
```

---

## Automatic replies with `corbie.reply`

`corbie.reply` sends a reusable auto-reply template. Corbie keeps its anti-loop and content-safety protections:

- It never replies to a null reverse path (`MAIL FROM:<>`) or to messages carrying `Auto-Submitted`, `X-Auto-Response-Suppress: all|autoreply|oof`, `Precedence: bulk|junk|list`, or `List-Id`, and never replies to the template's own `From` mailbox.
- The template's `From` mailbox must belong to a domain your workspace owns that is enabled for sending and DKIM-verified.
- HTML templates are sanitized when you author them, so scripts, styles, forms, frames, and event handlers never reach the reply.

```lua
local deps = { template = { "out-of-office-en", "out-of-office-de" } }

function handle(mail, corbie)
  local lang = (mail.headers:get("Content-Language") or ""):sub(1, 2)
  return corbie.reply{ template = lang == "de" and "out-of-office-de" or "out-of-office-en" }
end
```

---

## Deferring when your dependency is down

`corbie.defer` keeps mail queued at the sender instead of bouncing it, for example while your own service is unavailable:

```lua
local deps = { endpoint = { "mailbox-lookup" }, relay = { "internal-mailhub" } }

function handle(mail, corbie)
  local r = corbie.http{ ref = "mailbox-lookup", method = "GET", query = { rcpt = mail.envelope.rcpt } }
  if r.error ~= nil or r.status >= 500 then
    return corbie.defer{ text = "mailbox service unavailable, try again later" }
  end
  if r.status == 404 then
    return corbie.reject{ code = 550, enhanced = "5.1.1", text = "no such mailbox" }
  end
  return corbie.relay:smtp{ ref = "internal-mailhub" }
end
```
