---
title: Why Corbie
description: Discover how Corbie combines modern SMTP extensions, programmable routing scripts, and real-time delivery telemetry.
sidebar:
  order: 1
---

Most developer email platforms treat SMTP as a legacy detail hidden behind a rigid JSON-to-email endpoint. That works when all you need is to render a basic template and hope it arrives, and Corbie works perfectly well for that usecase.

We believe email is unique in its ability to function as the first universal asynchronous decentralized communications platform. Anyone can run a server, messages queue and retry between independent hosts, and neither side needs to be online at the same time. Nothing built since has matched that combination of openness, durability, and reach.

That is also why email infrastructure is hard. The protocol carries decades of operational history, and hiding it behind a single JSON endpoint is convenient but misses out on the core philosophy of an open system.

Dylan Beattie's talk is the clearest explanation we have found of why email matters and why it is so stubborn, and it is the talk that inspired us to build Corbie:

[*Email vs Capitalism, or, Why We Can't Have Nice Things* — Dylan Beattie, NDC Oslo 2023](https://www.youtube.com/watch?v=mrGfahzt-4Q)

**Corbie is a programmable mail transport and routing layer.** It exposes modern SMTP standards, lets you decide what happens to every message with a short routing script, and streams real-time telemetry back to your code. Most importantly, it keeps **you, the developer,** in the driver's seat.

```d2 title="How Corbie processes outbound and inbound mail"
direction: down

sources: Traffic Sources {
  app: Your Application (Submission)
  internet: Remote Mail Servers (Inbound MTA)
}

corbie: Corbie Runtime {
  listeners: Listener & Protocol Checks
  scripts: Routing Scripts (sandboxed Lua)
  queues: Durable Delivery Queues
}

outcomes: Delivery & Observability {
  egress: Edge agents: Direct MX / Dedicated IP / Smarthost, and S3 archive
  stream: Live Client Notification Stream & Analytics
}

sources.app -> corbie.listeners: STARTTLS + credential
sources.internet -> corbie.listeners: SPF / DKIM / DMARC / Rspamd
corbie.listeners -> corbie.scripts: Verified context
corbie.scripts -> corbie.queues: Side effects + Terminal outcome
corbie.queues -> outcomes.egress: Durable execution
corbie.queues -> outcomes.stream: Real-time accepted & attempt events
```

## Modern SMTP extensions

Corbie's SMTP submission, inbound, and outbound delivery services implement modern IETF extensions that make email faster, safer, and more predictable:

| Extension | RFC | What it unlocks for your application |
| --- | --- | --- |
| **`CHUNKING` (`BDAT`) & `BINARYMIME`** | [RFC 3030](https://www.rfc-editor.org/rfc/rfc3030.html) | Stream message payloads in explicitly sized byte chunks (`BDAT <size> LAST`) instead of scanning every byte for `\r\n.\r\n` and dot-stuffing. Ideal for large attachments and high-throughput streaming. |
| **`DELIVERBY`** | [RFC 2852](https://www.rfc-editor.org/rfc/rfc2852.html) | Attach a protocol-level delivery deadline (`BY=300;R`). If a destination MX defers your 2FA code past your deadline, Corbie expires the task instead of delivering a useless code hours later. |
| **`REQUIRETLS`** | [RFC 8689](https://www.rfc-editor.org/rfc/rfc8689.html) | Require verified TLS for the outbound MX hop. Unlike opportunistic `STARTTLS`, if the recipient server lacks TLS support, Corbie fails terminally (`require_tls_unsupported`) rather than downgrading to cleartext. |
| **`DSN`** | [RFC 3461](https://www.rfc-editor.org/rfc/rfc3461.html) | Fine-grained Delivery Status Notification controls (`RET=FULL\|HDRS`, `ENVID`, `NOTIFY`, `ORCPT`) preserved from inbound acceptance through outbound delivery. |
| **`PIPELINING`** | [RFC 2920](https://www.rfc-editor.org/rfc/rfc2920.html) | Batch `MAIL FROM`, multiple `RCPT TO`, and `BDAT` commands in a single network flight without waiting for per-command round trips. |
| **`SMTPUTF8` & `8BITMIME`** | [RFC 6531](https://www.rfc-editor.org/rfc/rfc6531.html), [RFC 6152](https://www.rfc-editor.org/rfc/rfc6152.html) | Native UTF-8 mailbox local parts and internationalized headers, with automatic requirement detection for outbound delivery. |
| **Best-Effort `Message-ID` Deduplication** | [RFC 5322](https://www.rfc-editor.org/rfc/rfc5322.html) | Protocol-native submission idempotency: supply a stable `Message-ID` header and Corbie deduplicates retried task publications per workspace, listener, `Message-ID`, and recipient across a 24-hour deduplication window. |

[Dive deeper into SMTP extensions →](../sending-and-receiving/smtp-extensions.md)

## Programmable routing scripts

Instead of hardcoding a single destination per domain, every listener runs a **routing script**: a short Lua program, executed in a sandbox with strict time and memory limits, that decides what happens to each message.

Scripts can read:

- **Session & network metadata:** `mail.session.remote_addr`, `mail.session.tls_active`, `mail.session.tls_version`, with `corbie.cidr:contains(...)`
- **Envelope & recipient sets:** `mail.envelope.mail_from`, `mail.envelope.rcpt_to`, with `corbie.sets:contains(...)` and `corbie.sets:any(...)`
- **Decoded RFC 5322 headers:** `mail.headers:get("X-Environment")`, `mail.headers:all("List-Unsubscribe")`
- **Inbound cryptographic authentication:** `mail.auth.spf`, `mail.auth.dkim`, `mail.auth.dmarc`, `mail.auth.arc`
- **[Rspamd](https://rspamd.com/) spam & malware verdicts:** `mail.verdicts.is_spam`, `mail.verdicts.score`, `mail.verdicts.has_malware`

A script combines **side effects** with **one terminal outcome**, so one inbound message can be archived to S3, tagged, and relayed to your primary mail server, or deferred with a `4xx` while your own risk service is down. Computed rejection text, per-domain policy tables, and template selection are ordinary code.

```lua
-- Archive authenticated, malware-free mail for billing@, then relay it.
local deps = { storage = { "billing-archive" }, relay = { "primary-mailhub" } }

function handle(mail, corbie)
  if mail.envelope.rcpt == "billing@acme.com"
      and mail.auth.dmarc.status == "pass"
      and not mail.verdicts.has_malware then
    corbie.archive:s3{ ref = "billing-archive", key = "billing/" .. mail.message.ref .. ".eml" }
  end
  return corbie.relay:smtp{ ref = "primary-mailhub" }
end
```

[Learn how routing scripts work →](../routing-and-actions/README.md)

## Operational insight: event stream and analytics

Debugging email delivery on most platforms feels like staring into a black box. Corbie gives you two complementary views, plus [mail analytics](../deliverability/analytics.md) across your whole workspace:

### Client Notification Stream (pull)

Connect over websocket to Corbie's client-facing event stream using **the listener's credential**, the same one you use for SMTP submission. Pull durable, explicitly acknowledged `accepted` and per-attempt `attempt` events (`smtp`, `s3`) with 24-hour retention without exposing a public HTTP server or punching firewall holes.

### Raw .eml access & script logs

Inbound `accepted` events include a single-message scoped `Bearer` JWT (~25-hour TTL) and SHA-256 digest so your workers can stream the raw `.eml` file on demand, plus the routing decision and your script's own `corbie.log` lines.

Every outbound delivery attempt reports the exact source IP, remote MX hostname, SMTP status code (`250`, `421`, `550`), enhanced status code (`2.0.0`, `4.7.0`, `5.1.1`), normalized delivery reason (`delivered`, `destination_throttled`, `extension_smtputf8`, `require_tls_unsupported`), truncated remote server banner, and `next_retry_at_utc`.

[See the Client Notification Stream in action →](../webhooks-and-events/client-notification-stream.md)

## Domain onboarding with CNAME delegation

Corbie uses **CNAME delegation** for outbound domains. You publish four records once:

1. `bounces.<domain>` (`CNAME`): delegates the return-path identity and bounce MX handling to Corbie while maintaining relaxed DMARC alignment.
2. `s1._domainkey.<domain>` (`CNAME`): delegates the active RSA-2048 DKIM selector.
3. `s2._domainkey.<domain>` (`CNAME`): delegates the standby DKIM selector for zero-downtime key rotation.
4. `_dmarc.<domain>` (`TXT`): publishes your DMARC policy.

You never have to touch your root `@` SPF record, and each submission listener enforces its own explicit **Sending Domain Policy** (`exact` or `include_subdomains`). Every email carries your bounce subdomain, not ours.

[Learn about Domains & DNS onboarding →](../domains/outbound-dns.md)
