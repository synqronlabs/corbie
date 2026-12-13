---
title: SPF, DKIM, DMARC & ARC
description: How Corbie signs outbound messages, verifies inbound senders, and preserves cryptographic trust when forwarding mail.
sidebar:
  order: 5
---

Email authentication lets receiving mail servers verify that a message claiming to come from `acme.com` was genuinely sent by an authorized server and was not tampered with in transit.

Corbie handles the cryptographic heavy lifting automatically in both directions: outbound signing, inbound verification, and authenticated forwarding.

| Standard | RFC | Question it answers |
| --- | --- | --- |
| **SPF** (Sender Policy Framework) | [RFC 7208](https://www.rfc-editor.org/rfc/rfc7208.html) | Was the connecting IP address authorized to send using the SMTP envelope's `MAIL FROM` (Return-Path) domain? |
| **DKIM** (DomainKeys Identified Mail) | [RFC 6376](https://www.rfc-editor.org/rfc/rfc6376.html) | Does the message carry a valid cryptographic signature (`DKIM-Signature`) from the signing domain (`d=`), proving the signed headers and body were not altered? |
| **DMARC** (Domain-based Message Authentication, Reporting, and Conformance) | [RFC 7489](https://www.rfc-editor.org/rfc/rfc7489.html) | Does either a passing SPF domain or a passing DKIM domain **align** with the human-visible `From:` header domain? |
| **ARC** (Authenticated Received Chain) | [RFC 8617](https://www.rfc-editor.org/rfc/rfc8617.html) | When an intermediary forwards a message (which breaks the original sender's IP-based SPF check), what authentication results did the intermediary observe when it first accepted the message? |

## Outbound authentication in Corbie

When your application submits a message through a submission listener from `From: receipts@acme.com`:

1. **Aligned Return-Path Rewriting (SPF):** Corbie rewrites the outbound SMTP envelope sender (`MAIL FROM`) to `<b+<delivery_token>@bounces.acme.com>`. Because `bounces.acme.com` is a subdomain of `acme.com` delegated via CNAME to Corbie, the recipient's server checks Corbie's SPF record, sees a pass, and confirms **relaxed DMARC SPF alignment** with `acme.com`—plus any asynchronous bounce DSN routes directly back to Corbie with the correlation token intact.
2. **RSA-2048 DKIM Signing:** When it accepts the message, before answering `250`, Corbie signs it once using the active DKIM selector (`s1` or `s2`) for `acme.com`. The signature covers the `X-Corbie-Feedback-ID` header Corbie adds and, on marketing-stream mail only, the one-click `List-Unsubscribe` and `List-Unsubscribe-Post` headers. The signed message is what every delivery attempt sends.

### Outbound signing policies

Corbie selects the right signing behavior automatically based on the routing-script effect that produced the outbound delivery task:

| Outbound path | When it is used | Signing behavior |
| --- | --- | --- |
| Normal submission | Normal outbound submission (`corbie.deliver:shared`, `corbie.deliver:dedicated`, `corbie.deliver:smarthost`) | Rewrites the return path to `b+<token>@bounces.<domain>` and signs with the workspace domain's active RSA-2048 DKIM key. A null reverse path (`MAIL FROM:<>`) stays null, and the `From:` header's domain signs instead. |
| Forwarded inbound mail | Inbound `corbie.forward:smtp` | Preserves the signed headers and body, prepends an `Authentication-Results` header, seals the hop with a platform **ARC** set, and rewrites non-null envelope return paths with **SRS** (`@@FORWARD_DELEGATION_HOST@@`). |
| Relayed inbound mail | Inbound `corbie.relay:smtp` | Seals the hop with platform **ARC** and rewrites non-null return paths with **SRS** before relaying to your upstream mail server. |
| Platform bounce notifications | Locally generated bounce DSNs ([RFC 3464](https://www.rfc-editor.org/rfc/rfc3464.html)) | Sends with a null reverse path (`MAIL FROM:<>`) from the system IP pool and signs with Corbie's dedicated platform DKIM selector. |

## Inbound verification at the MTA boundary

When an external server delivers a message to a Corbie MTA listener, Corbie verifies **SPF, DKIM, DMARC, and ARC** once on the raw message and exposes those results to your [routing script](../routing-and-actions/routing-scripts.md) as `mail.auth`:

```lua
local deps = { forward = { "ops-inbox" } }

function handle(mail, corbie)
  -- Reject inbound messages that fail DMARC.
  if mail.auth.dmarc.status == "fail" then
    return corbie.reject{ code = 550, enhanced = "5.7.1", text = "DMARC policy failure" }
  end
  -- Forward only messages with a passing DMARC check or an aligned DKIM pass.
  if mail.auth.dmarc.status == "pass" or mail.auth.dkim.any_aligned_pass then
    corbie.forward:smtp{ ref = "ops-inbox" }
  end
end
```

Every emitted copy of an inbound message carries an `Authentication-Results` header naming the receiving MTA (its configured `smtp_mta.domain`) as the verifier, for example:

```text
Authentication-Results: @@SMTP_MTA_HOST@@; spf=pass smtp.mailfrom=sender.org;
    dkim=pass header.d=sender.org header.s=sel header.i=@sender.org;
    dmarc=pass header.from=sender.org; arc=none
```

That header is present in the `accepted` event's `headers` array and its `raw_email` download, in archived S3 objects, and on forwarded or relayed mail. It is the unauthenticated assessment; the ARC set added at the forwarding hop carries the authenticated `ARC-Authentication-Results`.

## `corbie.forward:smtp` preserves sender authentication

A naive email forwarding would re-send an incoming message from a new IP address while keeping the original sender's `MAIL FROM`. That causes SPF to fail at the final destination, and if the forwarder re-wraps headers, DKIM breaks too.

Corbie's `corbie.forward:smtp` avoids both traps:

1. It requires at least one **aligned passing DKIM signature** on the incoming message; without one the forward is skipped and reported.
2. It preserves the signed headers and body so the original sender's DKIM signature normally still verifies at the final destination. Corbie adds headers only by prepending them: its own `Authentication-Results` header and the ARC set described below. It does not add a workspace DKIM signature. A signature that oversigned a previously absent `Authentication-Results` header can be the exception, and the ARC set covers the hop for receivers that validate ARC.
3. It seals the original SPF/DKIM/DMARC verification results in a cryptographic **ARC** chain (`ARC-Authentication-Results`, `ARC-Message-Signature`, `ARC-Seal`).
4. It rewrites non-null envelope reverse paths using **SRS** (Sender Rewriting Scheme) under Corbie's forwarding identity so downstream bounces return cleanly without triggering SPF failures.
