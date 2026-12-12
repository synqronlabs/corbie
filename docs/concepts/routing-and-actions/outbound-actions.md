---
title: Outbound Submission Effects
description: Edit headers, add policy blind-copy recipients, and route outbound mail across shared pools, dedicated pools, and smarthosts from a routing script.
sidebar:
  order: 4
---

A routing script on a **Submission Listener** (`listener_type: "submission"`) runs once per submitted message, sees every recipient in `mail.envelope.rcpt_to`, and decides how Corbie delivers it. Without a terminal call, the message is delivered through your workspace's leased pools for the listener's stream type, or a shared pool if it leases none ([IP pools](../sending-and-receiving/ip-pools.md#shared-vs-dedicated-ip-pools)).

## Summary of submission effects

| Effect | Terminal? | Purpose |
| --- | --- | --- |
| `corbie.header:set(name, value)` / `:append(name, value)` / `:remove(name)` | No | Edit custom RFC 5322 headers before DKIM signing. |
| `corbie.recipients:add(address)` | No | Add an envelope recipient (policy Bcc / compliance archival) without changing the visible headers. |
| `corbie.deliver:shared()` | **Yes** | Deliver to the recipients' MX servers from Corbie's shared pool for the listener's traffic class, even when your workspace leases dedicated pools. |
| `corbie.deliver:dedicated{ pool = "…" }` | **Yes** | Deliver from a dedicated IP pool leased to your workspace. |
| `corbie.deliver:smarthost{ ref = "…", pool = "…" }` | **Yes** | Relay through one of your SMTP relays, optionally from a dedicated pool. |
| `corbie.drop{ reason = "…" }` | **Yes** | Accept the submission (`250 OK`) and discard it. |
| `corbie.reject{ code, enhanced, text }` | **Yes** | Refuse the submission with a `5xx`. |
| `corbie.defer{ code, enhanced, text }` | **Yes** | Answer with a `4xx` so the client retries later. |

## Editing headers and recipients

Edits apply in the order you make them, and Corbie signs the edited message with your outbound DKIM key:

```lua
function handle(mail, corbie)
  corbie.header:set("X-Feedback-ID", "billing:" .. mail.tenant.slug)
  corbie.header:remove("X-Internal-Debug")
  if mail.headers:get("X-Category") == "invoice" then
    corbie.recipients:add("compliance-archive@acme.com")
  end
  return corbie.deliver:shared()
end
```

> [!WARNING]
> **Protected headers cannot be edited**
>
> To preserve sender authorization, MIME integrity, and trusted scan results, scripts can never edit `From`, `Sender`, `Return-Path`, `Delivered-To`, `Envelope-To`, `X-Envelope-To`, `Bcc`, `Message-ID`, `X-Corbie-ID`, `X-Corbie-Original-Message-ID`, `Received`, `MIME-Version`, `Content-Type`, `Content-Transfer-Encoding`, `Content-Disposition`, `DKIM-Signature`, `ARC-Seal`, `ARC-Message-Signature`, `ARC-Authentication-Results`, `Authentication-Results`, `Received-SPF`, `VBR-Info`, and the scanner headers `X-Spam-Status`, `X-Spam-Flag`, `X-Spam-Level`, `X-Spam-Score`, `X-Virus-Status`, and `X-Virus-Scanned`. Naming one in the source is a save-time error. Literal `Bcc` headers are merged into the envelope and removed before the script runs.

## Choosing how to deliver

```lua title="Dedicated pool for some recipients"
local deps = { pool = { "vip-outbound" }, sets = { "vip-recipients" } }

function handle(mail, corbie)
  if corbie.sets:any("vip-recipients", mail.envelope.rcpt_to) then
    return corbie.deliver:dedicated{ pool = "vip-outbound" }
  end
  return corbie.deliver:shared()
end
```

```lua title="Smarthost relay"
local deps = { relay = { "corporate-gateway" }, pool = { "vip-outbound" } }

function handle(mail, corbie)
  return corbie.deliver:smarthost{ ref = "corporate-gateway", pool = "vip-outbound" }
end
```

```lua title="Computed rejection"
function handle(mail, corbie)
  for _, rcpt in ipairs(mail.envelope.rcpt_to) do
    if corbie.addr:domain(rcpt) ~= "acme.com" then
      return corbie.reject{
        code = 550, enhanced = "5.7.1",
        text = "staging only sends to @acme.com, not " .. corbie.addr:domain(rcpt),
      }
    end
  end
end
```

Every `From` address and the `MAIL FROM` sender must still belong to a verified sending domain granted to the listener; a script cannot widen that.

> [!TIP]
> **Preventing accidental staging sends**
>
> On a staging submission listener, deliver only to an allowlist and drop the rest:
>
> ```lua
> local deps = { sets = { "qa-team" } }
>
> function handle(mail, corbie)
>   if corbie.sets:any("qa-team", mail.envelope.rcpt_to) then
>     return corbie.deliver:shared()
>   end
>   return corbie.drop{ reason = "staging recipient outside qa-team" }
> end
> ```
