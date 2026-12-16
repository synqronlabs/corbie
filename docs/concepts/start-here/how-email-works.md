---
title: How Email & Corbie Work
description: Understand envelopes vs. headers, submission vs. inbound relay, and how Corbie moves messages reliably.
sidebar:
  order: 2
---

[Email Explained from First Principles](https://explained-from-first-principles.com/email/) by Kaspar Etter is the clearest end-to-end explanation we know of how email systems actually fit together, and it is where Corbie's creator first learned the fundamentals. We recommend reading it before this page.

This page is sort of an informal guide into how SMTP works, it explains the core mechanics of Internet email that directly shape how you configure and debug Corbie.

## The envelope is separate from the message

Every email in transit has two distinct layers of addressing:

- **The SMTP envelope** (`MAIL FROM` and `RCPT TO`) is read by mail servers during the SMTP conversation. It tells the transport network where to deliver the message and where to send bounce notifications (`Return-Path`) if delivery fails.
- **The RFC 5322 message** (`From:`, `To:`, `Cc:`, `Subject:`, headers, and body) is the document shown to the human reader inside their mail client.

```text
# 1. SMTP Envelope (used for routing and bounce handling)
MAIL FROM:<b+9f8e7d@bounces.acme.com>
RCPT TO:<alex@example.net>

# 2. Message Headers & Body (displayed in the recipient's inbox)
From: Acme Billing <receipts@acme.com>
To: Alex Rivera <alex@example.net>
Subject: Your October invoice (#INV-2049)

Hello Alex, thank you for your payment...
```

> [!TIP]
> **Check both layers when debugging**
>
> Envelope addresses and header addresses often differ on purpose! For example, `Bcc` recipients appear in the SMTP envelope (`RCPT TO`) so they receive the message, but are stripped from the visible message headers so other recipients cannot see them. Similarly, Corbie rewrites the outbound envelope sender (`MAIL FROM`) to your delegated `bounces.<domain>` subdomain for SPF and bounce correlation while keeping your visible `From:` header untouched.

## Submission and Inbound MTA are different jobs

Although both use SMTP, sending mail from your application and receiving mail from the Internet cross completely different trust boundaries:

| Direction | Corbie Resource | Who connects to Corbie? | How is it authorized? |
| --- | --- | --- | --- |
| **Outbound** | **Submission Listener** (`submission`) | Your application, backend worker, or service. | Mandatory TLS (`STARTTLS`), SASL `AUTH PLAIN`/`LOGIN` with a listener **credential**, and a **Sending Domain Policy** allowlist. |
| **Inbound** | **MTA Listener** (`mta`) | Any mail server on the Internet (Gmail, Office 365, etc.) delivering to your domain's MX record. | Publicly reachable without a credential, but strictly restricted to recipient domains bound via a verified **Inbound Route**. |

Keeping these entry points separate guarantees that your public inbound listener can never be abused as an open relay, while your outbound submission listeners can isolate transactional traffic from marketing streams.

### Two credential planes

Configuring the system and moving mail use different credentials:

| Plane | Credential | Created in | Authorizes |
| --- | --- | --- | --- |
| **Control plane** | Workspace API token, sent as `Authorization: Bearer <token>` | The dashboard's **API tokens** page, or `POST /v1/tenants/{slug}/api-tokens`; a token's scopes must be among those of the member who creates it | The Control Plane API and admin SDKs: domains, listeners, routing scripts, suppressions, and analytics. The Terraform/OpenTofu provider manages workspace configuration such as domains, listeners, sending-domain policies, and routing scripts. |
| **Runtime (one listener)** | Listener credential (`username` + `secret`) | The Control Plane API or dashboard, scoped to a single listener | SMTP submission on that listener and its Client Notification Stream. |

A workspace API token can mint listener credentials but cannot send mail; a listener credential can send mail but cannot manage the workspace. See [API Tokens & Scopes](../identity/api-tokens-and-scopes.md).

### Outbound flow (`submission`)

```d2 title="Outbound email flow through Corbie"
direction: down

application: Your Application
submission: Submission Listener (Auth + Domain Policy)
script: Outbound Routing Script
queue: Durable Pool Queue (signed before 250)
edge: Edge Agent (sending IPs)
destination: Destination MX / Smarthost

application -> submission: Authenticated SMTP (DATA / BDAT)
submission -> script: Validated message
script -> queue: Header transforms, DKIM signing, delivery tasks
queue -> edge: Pulled from the pool's queue
edge -> destination: TLS SMTP delivery
```

### Inbound flow (`mta`)

```d2 title="Inbound email flow through Corbie"
direction: down

sender: Remote Sending Server
mta: MTA Listener (Inbound Route + SPF/DKIM/DMARC + Rspamd)
script: Inbound Routing Script
actions: Effects (S3 / Forward / Relay / Reply)

sender -> mta: Public SMTP to your MX
mta -> script: Per-recipient context + Auth verdicts
script -> actions: Durable tasks (e.g. archive + relay)
```

## Delivery is a transfer of responsibility

SMTP does not open a direct end-to-end socket from your application to a recipient's phone. Instead, responsibility moves hop-by-hop:

1. **Acceptance (`2xx`):** When Corbie returns `250 2.0.0 OK` to your application at the end of `DATA` or `BDAT`, Corbie has durably spooled the message, run your routing script, and accepted responsibility for executing the resulting delivery tasks.
2. **Temporary Deferral (`4xx`):** If a destination mail server is busy or rate-limiting (`421`, `450`, `4.7.x`), it returns a `4xx` code. Corbie keeps the task in its durable queue and retries automatically with jittered backoff until the message's deadline (`DELIVERBY` or 24 hours).
3. **Permanent Failure (`5xx`):** If the recipient mailbox does not exist (`550 5.1.1`) or a policy requirement fails (such as `REQUIRETLS` when the remote MX lacks TLS), Corbie stops retrying immediately, records the terminal failure, and updates your suppression and analytics state.

> [!NOTE]
> **SMTP delivery is not inbox placement**
>
> When a remote mail server returns `250 OK` to Corbie (`delivered`), that server has accepted responsibility for the message. The receiving provider (such as Gmail or Microsoft 365) still decides whether to place the message in the primary inbox, a promotions tab, or spam based on your domain's authentication and sender reputation.

## Next steps

- **[Quickstart](quickstart.md)** — Verify a domain, create a listener, and send your first message in minutes.
- **[Domains & DNS](../domains/README.md)** — Learn how CNAME delegation and sending-domain policies work.
- **[Listeners](../sending-and-receiving/README.md)** — Explore Submission and MTA listeners in detail.
