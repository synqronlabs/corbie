---
title: Script Recipes
description: Short, copyable routing scripts for common inbound and outbound jobs, from spam quarantine and alias routing to staging allowlists and compliance Bcc.
sidebar:
  order: 3
---

Each recipe is a complete script. Paste it into a listener's **Routing script** tab, replace the `ref` names with resources from your workspace, simulate it, and publish. [Writing Routing Scripts](routing-scripts.md) covers every fact and effect used here.

## The script behind the homepage

The routing map on the Corbie homepage runs this script. It archives every message to a compliance bucket first, whatever happens to it next. Then it asks [Jev](https://docs.typesafe.ai/api/system-one), TypeSafe AI's hosted classifier, what kind of mail it is: a scam is blocked, billing is forwarded to the billing team and then dropped (so a copy reaches billing and nothing is delivered to your mailboxes), and technical support — like anything else, including a failed call, which is logged — is relayed to your mail server.

To run it, create a webhook endpoint `jev` for `https://api.typesafe.ai/v1/systemone`, store your TypeSafe key on it as an [API credential](../webhooks-and-events/webhooks.md#calling-a-third-party-api), and turn on the listener's body access so `mail.body:text()` can send the message text. The script pins the versioned model name `jev-1.14` rather than the moving `jev-latest` alias; TypeSafe model names and access are per account, so check `GET /v1/models` with your key and use the exact name it returns.

```lua
local deps = {
  endpoint = { "jev" },
  storage  = { "compliance-archive" },
  forward  = { "billing-team" },
  relay    = { "your-mail-server" },
}

function handle(mail, corbie)
  -- Every message is archived, whatever happens to it next.
  corbie.archive:s3{
    ref = "compliance-archive",
    key = mail.received_at.yyyy .. "/" .. mail.received_at.mm .. "/" .. mail.message.ref .. ".eml",
  }

  local jev = corbie.http{
    ref = "jev", method = "POST", timeout_ms = 800,
    headers = { ["content-type"] = "application/json" },
    body = corbie.json:encode{
      model = "jev-1.14",
      state = { subject = mail.message.subject, text = mail.body:text(2048) },
      questions = {
        kind = {
          type = "choice",
          instructions = "What kind of email is this?",
          criteria = {
            scam = "phishing, a scam, or a request for credentials or payment",
            billing = "an invoice, a receipt, or a payment question",
            support = "a technical support request",
            other = "anything else",
          },
        },
      },
    },
  }
  local answers = (jev.status == 200 and jev.json and jev.json.answers) or {}
  local kind = answers.kind and answers.kind.choice
  if type(kind) ~= "string" then
    local why = jev.error
      or (jev.status ~= 200 and "HTTP " .. tostring(jev.status))
      or "response missing answers.kind.choice"
    corbie.log("jev fallback: " .. why .. " (" .. tostring(jev.duration_ms) .. "ms)")
    kind = "other"
  end

  if kind == "scam" then
    return corbie.drop{ reason = "phishing or scam" }
  end
  if kind == "billing" then
    corbie.forward:smtp{ ref = "billing-team" }
    return corbie.drop{ reason = "forwarded to billing" }
  end
  return corbie.relay:smtp{ ref = "your-mail-server" }
end
```

Jev answers with the chosen option, such as `{"answers": {"kind": {"type": "choice", "choice": "billing", "confidence": 0.94}}}`. Anything other than a `200` with an answer (a timeout, an error status, or an unexpected body) leaves the kind as `other` and logs the reason with `corbie.log`, so mail simply reaches your mail server and the fallback is visible in the message's `accepted` event; return `corbie.defer{}` in that case if you would rather have senders retry. The billing branch still has to finish with a terminal, and `corbie.drop` is the one that delivers nothing after the forward.

`corbie.http` accepts `timeout_ms` up to 800 ms; a literal value above 800 is refused when saving, publishing, or simulating, and a computed value is capped at 800 and by the remaining shared 2 s budget for an inbound message's recipients. [TypeSafe's docs](https://docs.typesafe.ai/concepts/system-one) say most Jev calls finish in about 100 ms, but there is no latency guarantee, and long requests or automatic regional routing can take longer. If the classifier does not answer reliably within 800 ms, check the endpoint's latency from your network, send less text in `state`, use a faster endpoint or model, or return `corbie.defer{}` if classification must succeed before delivery. The timeout actually applied is recorded as `timeout_ms` in `http_calls`.

## Inbound (MTA listeners)

### Hand every message to your application

Your workers read each message from the [Client Notification Stream](../webhooks-and-events/client-notification-stream.md); nothing needs a mailbox. Turn on the listener's notifications first.

```lua
function handle(mail, corbie)
  return corbie.drop{ reason = "processed from the notification stream" }
end
```

### Quarantine spam, deliver the rest

```lua
local deps = { storage = { "quarantine" }, relay = { "google-workspace" } }

function handle(mail, corbie)
  if mail.verdicts.has_malware then
    return corbie.reject{ text = "message rejected: malware detected" }
  end
  if mail.verdicts.is_spam then
    corbie.archive:s3{ ref = "quarantine", key = "spam/" .. mail.message.ref .. ".eml" }
    return corbie.drop{ reason = "spam" }
  end
  corbie.header:set("X-Spam-Score-Acme", tostring(mail.verdicts.score))
  return corbie.relay:smtp{ ref = "google-workspace" }
end
```

### Classify mail with your own model

Send a compact summary of each message to your own classifier and route on its answer. Turn on the listener's body access first; the script reads the readable text (from the HTML part when there is no plain text), the link hosts, how many links show one domain but open another, and the attachment names and sizes, never their contents.

```lua
local deps = {
  endpoint = { "classifier" },
  storage  = { "quarantine" },
  relay    = { "google-workspace", "finance" },
}

function handle(mail, corbie)
  local links = mail.body:links() or { hosts = {}, mismatched = {} }
  local attachments = {}
  for _, file in ipairs(mail.body:attachments() or {}) do
    attachments[#attachments + 1] = { name = file.filename, type = file.content_type, bytes = file.size_bytes }
  end

  local r = corbie.http{
    ref = "classifier", method = "POST", timeout_ms = 300,
    headers = { ["content-type"] = "application/json" },
    body = corbie.json:encode{
      subject = mail.message.subject,
      from = mail.from.address,
      text = mail.body:text(4096),
      hosts = links.hosts,
      mismatched_links = #links.mismatched,
      attachments = attachments,
    },
  }
  local label = (r.error == nil and r.json and r.json.label) or "unknown"

  if label == "phishing" then
    corbie.archive:s3{ ref = "quarantine", key = "phishing/" .. mail.message.ref .. ".eml" }
    return corbie.drop{ reason = "classified as phishing" }
  end
  if label == "invoice" then
    return corbie.relay:smtp{ ref = "finance" }
  end
  return corbie.relay:smtp{ ref = "google-workspace" }
end
```

Your `classifier` endpoint runs whatever model you like, typically a fast one that picks a label from a fixed list, and answers `{"label": "phishing"}`, `{"label": "invoice"}`, or anything else for the inbox. If it is slow or down, the label is `unknown` and mail still reaches the inbox. When a message has several recipients, the identical call reaches your endpoint once.

### Ask Jev to triage mail

[Jev](https://docs.typesafe.ai/api/system-one) by TypeSafe AI is a hosted model that answers yes/no, multiple-choice, and rubric questions about the content you send it. Create a webhook endpoint `jev` for `https://api.typesafe.ai/v1/systemone`, store your TypeSafe key on it as an [API credential](../webhooks-and-events/webhooks.md#calling-a-third-party-api) (`Authorization: Bearer <key>`), and turn on the listener's body access. One call asks every question. The script pins `jev-1.14`; use the exact model name `GET /v1/models` returns for your key.

```lua
local deps = {
  endpoint = { "jev" },
  relay    = { "google-workspace", "finance" },
}

function handle(mail, corbie)
  local links = mail.body:links() or { hosts = {}, mismatched = {} }
  local r = corbie.http{
    ref = "jev", method = "POST", timeout_ms = 800,
    headers = { ["content-type"] = "application/json" },
    body = corbie.json:encode{
      model = "jev-1.14",
      state = {
        subject = mail.message.subject,
        from = mail.from.address,
        text = mail.body:text(4096),
        link_hosts = links.hosts,
        mismatched_links = #links.mismatched,
      },
      questions = {
        phishing = { type = "noul", instructions = "Is this email a phishing attempt?" },
        topic = {
          type = "choice",
          instructions = "What is this email mainly about?",
          criteria = { invoice = "a bill or payment request", support = "a customer support request", other = "anything else" },
        },
      },
    },
  }
  local answers = (r.error == nil and r.status == 200 and r.json and r.json.answers) or {}
  if r.error or r.status ~= 200 or type(answers.phishing) ~= "table" or type(answers.topic) ~= "table" then
    local why = r.error
      or (r.status ~= 200 and "HTTP " .. tostring(r.status))
      or "response missing answers.phishing or answers.topic"
    corbie.log("jev fallback: " .. why .. " (" .. tostring(r.duration_ms) .. "ms)")
  end
  local phishing = answers.phishing or {}
  if type(phishing.noul) == "number" and phishing.noul >= 0.9 then
    return corbie.reject{ text = "message rejected by recipient policy", reason = "phishing" }
  end
  local topic = answers.topic or {}
  local choice = type(topic.choice) == "string" and topic.choice or "other"
  corbie.header:set("X-Topic", choice)
  if choice == "invoice" and type(topic.confidence) == "number" and topic.confidence >= 0.7 then
    return corbie.relay:smtp{ ref = "finance" }
  end
  return corbie.relay:smtp{ ref = "google-workspace" }
end
```

`answers.phishing.noul` is the probability that the answer is yes, and `answers.topic` carries the chosen option with its `confidence`. Any failure (a timeout, an error status, an unreadable reply, or a reply missing either answer) delivers to the inbox and logs the reason with `corbie.log`, so the classifier never blocks mail. A message for several recipients is classified once. The content you put in `state` is sent to TypeSafe, so include only what the questions need. `corbie.http` caps `timeout_ms` at 800 ms; if calls do not fit inside it, apply the timeout and model guidance in [the homepage recipe above](#the-script-behind-the-homepage), using `corbie.defer{}` when classification must succeed before delivery.

### Route aliases with a table

A lookup table replaces a list of conditions. Unknown addresses fall through to the default.

```lua
local deps = { relay = { "google-workspace", "helpdesk", "erp" } }

local routes = {
  support = "helpdesk",
  help    = "helpdesk",
  orders  = "erp",
}

function handle(mail, corbie)
  return corbie.relay:smtp{ ref = routes[mail.route.local_part] or "google-workspace" }
end
```

### Refuse mail that spoofs your own domain

```lua
local deps = { relay = { "google-workspace" } }

function handle(mail, corbie)
  if mail.from.domain == "acme.com" and mail.auth.dmarc.status ~= "pass" then
    return corbie.reject{ code = 550, enhanced = "5.7.1", text = "acme.com mail must pass DMARC" }
  end
  return corbie.relay:smtp{ ref = "google-workspace" }
end
```

### Reply out of hours, deliver either way

An auto-reply is a terminal, so send it only when nobody is around and relay otherwise. `mail.received_at` is in UTC, and `hh` is a two-digit string.

```lua
local deps = { template = { "closed-for-the-day" }, relay = { "helpdesk" } }

local weekend = { saturday = true, sunday = true }

function handle(mail, corbie)
  local hour = tonumber(mail.received_at.hh)
  if weekend[mail.received_at.weekday] or hour < 8 or hour >= 18 then
    return corbie.reply{ template = "closed-for-the-day" }
  end
  return corbie.relay:smtp{ ref = "helpdesk" }
end
```

### Archive everything, copy the CFO on invoices

```lua
local deps = { storage = { "mail-archive" }, forward = { "cfo" }, relay = { "microsoft-365" } }

function handle(mail, corbie)
  corbie.archive:s3{
    ref = "mail-archive",
    key = mail.received_at.yyyy .. "/" .. mail.received_at.mm .. "/" .. mail.message.ref
      .. "-" .. corbie.hash:sha256_hex(mail.envelope.rcpt):sub(1, 12) .. ".eml",
  }
  if mail.route.local_part == "invoices" then
    corbie.forward:smtp{ ref = "cfo" }  -- skipped and reported without an aligned DKIM pass
  end
  return corbie.relay:smtp{ ref = "microsoft-365" }
end
```

The hash of the recipient keeps two recipients of the same message from writing the same object.

## Outbound (submission listeners)

### Send only to your team from staging

```lua
local deps = { sets = { "qa-team" } }

function handle(mail, corbie)
  if corbie.sets:any("qa-team", mail.envelope.rcpt_to) then
    return corbie.deliver:shared()
  end
  return corbie.drop{ reason = "staging recipient outside qa-team" }
end
```

### Newsletters from a dedicated pool

```lua
local deps = { pool = { "newsletter-ips" } }

function handle(mail, corbie)
  if mail.sender.domain == "news.acme.com" then
    return corbie.deliver:dedicated{ pool = "newsletter-ips" }
  end
  return corbie.deliver:shared()
end
```

### Compliance Bcc and a feedback ID

```lua
function handle(mail, corbie)
  corbie.header:set("X-Feedback-ID", (mail.headers:get("X-Campaign") or "transactional") .. ":acme")
  if mail.headers:get("X-Category") == "contract" then
    corbie.recipients:add("legal-archive@acme.com")
  end
  return corbie.deliver:shared()
end
```

### Explain a decision while you debug

`corbie.log` lines appear in the message's `accepted` event and in simulation results, even when the script faults.

```lua
function handle(mail, corbie)
  corbie.log("rcpts=" .. #mail.envelope.rcpt_to .. " size=" .. mail.message.size_bytes
    .. " tls=" .. tostring(mail.session.tls_active))
  return corbie.deliver:shared()
end
```

## Before you publish

- **Simulate** each branch with a fixture that should take it: a spam verdict, an alias, an out-of-hours `received_at`. [Writing Routing Scripts](routing-scripts.md#saving-simulating-and-publishing) shows the loop from the admin SDKs.
- **Declare** every `ref` in `deps`. Saving checks that each one exists, is ready, and belongs to your workspace.
- **Keep the fallback explicit.** Ending with a terminal (`return corbie.relay:smtp{ … }`) is clearer than relying on the listener-type default.
