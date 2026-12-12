---
title: Introduction to Domains
description: How Corbie separates outbound sending domains, per-listener sending policies, and inbound MX routes.
sidebar:
  label: Domains
  order: 2
---

In an email address like `receipts@acme.com`, the domain is `acme.com`. It connects your organization's public DNS identity to the servers that send and receive mail on its behalf.

Corbie lets you use a domain in two independent directions:

- **Outbound sending:** Your applications send messages *from* addresses at the domain through a submission listener.
- **Inbound receiving:** External mail servers deliver messages *to* addresses at the domain through an MTA listener.

You can configure a domain for outbound sending, inbound receiving, or both. Completing one direction never automatically enables the other.

## Checks to protect outbound sending

Before Corbie accepts an outbound message claiming to come from `acme.com`, it enforces two independent checks:

1. **Workspace DNS verification:** Has your workspace proved ownership of `acme.com` and published the required CNAME and DMARC records?
2. **Listener authorization (Sending Domain Policy):** Has this specific submission listener been granted permission to send as `acme.com`?

```d2 title="Outbound domain verification and listener authorization"
direction: down

add: 1. Add domain to workspace
records: 2. Publish 4 DNS records (3 CNAMEs + 1 DMARC TXT)
verify: 3. Domain reaches verified state
grant: 4. Grant domain in listener Sending Domain Policy
send: 5. Listener accepts outbound mail for domain

add -> records
records -> verify
verify -> grant
grant -> send
```

> [!NOTE]
> **Why separate verification from authorization?**
>
> Verifying `acme.com` once at the workspace level means you do not repeat DNS setup for every service. Requiring an explicit **Sending Domain Policy** per listener means a billing microservice's listener granted only `billing.acme.com` (onboarded as its own domain) cannot send as `security@acme.com`.

## Inbound receiving uses Inbound Routes

To receive mail at a domain (or subdomain), you create an **Inbound Route** that binds that domain to an MTA listener and publishes two records: a route-specific `TXT` ownership challenge and an `MX` record pointing to Corbie.

```d2 title="Inbound route onboarding"
direction: down

route: 1. Create Inbound Route bound to MTA listener
dns: 2. Publish TXT challenge + MX record
verified: 3. Route reaches verified state
receive: 4. MTA listener accepts & routes incoming mail

route -> dns
dns -> verified
verified -> receive
```

## Explore Domains

- [Outbound DNS & CNAME Delegation](outbound-dns.md): Onboard a sending domain with 4 DNS records—without editing your root SPF record.
- [Sending Domain Policies](sending-policies.md): Control which submission listeners may send from a verified domain or its subdomains.
- [Inbound Routes](inbound-routes.md): Point MX records at a Corbie MTA listener to receive and route incoming mail.
- [SPF, DKIM, DMARC & ARC](authentication.md): See how Corbie signs outbound mail, rewrites return paths, and preserves signatures when forwarding.
