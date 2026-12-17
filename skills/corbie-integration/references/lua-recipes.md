# Routing script recipes

Complete, copyable scripts for common jobs. Replace every `ref` in `deps` with a resource from the user's workspace, simulate each branch, then publish. Arguments, facts, and limits are in [routing-scripts.md](routing-scripts.md).

## Inbound (MTA listeners)

### Hand every message to your application

Your workers read each message from the notification stream or webhook subscription; no mailbox is needed. Turn notifications on (or add a webhook subscription) first.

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

The archive uses only `mail.message.ref`; on a multi-recipient message, include a recipient hash if every recipient might take the same branch (see the archive recipe below).

### Classify mail with your own model

Enable body access first (publishing or simulating a script that references `mail.body` while access is off is refused). Send a compact summary to your classifier endpoint and route on its answer; never send attachment contents (they aren't exposed anyway).

```lua
local deps = {
  endpoint = { "classifier" },
  storage  = { "quarantine" },
  relay    = { "google-workspace", "finance" },
}

function handle(mail, corbie)
  local text, text_truncated = mail.body:text(4096)
  local files, files_truncated = mail.body:attachments()
  if text == nil or text_truncated or files == nil or files_truncated then
    return corbie.reject{
      code = 550, enhanced = "5.7.1",
      text = "message content could not be inspected safely",
    }
  end
  local links = mail.body:links()
  if links == nil or links.truncated then
    return corbie.reject{
      code = 550, enhanced = "5.7.1",
      text = "message links could not be inspected safely",
    }
  end

  local attachments = {}
  for _, file in ipairs(files) do
    attachments[#attachments + 1] = { name = file.filename, type = file.content_type, bytes = file.size_bytes }
  end

  local r = corbie.http{
    ref = "classifier", method = "POST", timeout_ms = 300,
    headers = { ["content-type"] = "application/json" },
    body = corbie.json:encode{
      subject = mail.message.subject,
      from = mail.from.address,
      text = text,
      hosts = links.hosts,
      mismatched_links = links.mismatched_count or #links.mismatched,
      attachments = attachments,
    },
  }
  local label = (r.error == nil and r.status == 200 and r.json and r.json.label) or "unknown"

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

Here a timeout or bad answer falls through to the inbox (`unknown`). If your policy must hold mail while the classifier is unavailable, use `corbie.defer{ text = "classifier unavailable" }` in that branch instead. The recipe rejects when any body view is unavailable or truncated (`text == nil` also covers a message with no text/HTML part); remember that `mail.body:links()` omits URLs longer than 2048 bytes without setting `truncated`. When a message has several recipients, the identical call reaches the endpoint once; include `mail.envelope.rcpt` in the body when decisions must differ per recipient.

### Route aliases with a table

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

An auto-reply is a terminal, so send it only when nobody is around and relay otherwise. `mail.received_at` is UTC and `hh` is a two-digit string (`tonumber` it).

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

The recipient hash keeps two recipients of the same message from writing the same object. `forward:smtp` is skipped and reported unless the message has an aligned passing DKIM signature.

```lua
local deps = { storage = { "mail-archive" }, forward = { "cfo" }, relay = { "microsoft-365" } }

function handle(mail, corbie)
  corbie.archive:s3{
    ref = "mail-archive",
    key = mail.received_at.yyyy .. "/" .. mail.received_at.mm .. "/" .. mail.message.ref
      .. "-" .. corbie.hash:sha256_hex(mail.envelope.rcpt):sub(1, 12) .. ".eml",
  }
  if mail.route.local_part == "invoices" then
    corbie.forward:smtp{ ref = "cfo" }
  end
  return corbie.relay:smtp{ ref = "microsoft-365" }
end
```

### Look up a mailbox during SMTP acceptance

`corbie.http` returns transport failures in `r.error`; defer so the sender retries rather than bouncing legitimate mail.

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

### VIP recipients on a dedicated pool

```lua
local deps = { pool = { "vip-outbound" }, sets = { "vip-recipients" } }

function handle(mail, corbie)
  if corbie.sets:any("vip-recipients", mail.envelope.rcpt_to) then
    return corbie.deliver:dedicated{ pool = "vip-outbound" }
  end
  return corbie.deliver:shared()
end
```

### Smarthost relay

```lua
local deps = { relay = { "corporate-gateway" }, pool = { "vip-outbound" } }

function handle(mail, corbie)
  return corbie.deliver:smarthost{ ref = "corporate-gateway", pool = "vip-outbound" }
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

### Reject sends outside your domain

```lua
function handle(mail, corbie)
  for _, rcpt in ipairs(mail.envelope.rcpt_to) do
    if corbie.addr:domain(rcpt) ~= "acme.com" then
      return corbie.reject{
        code = 550, enhanced = "5.7.1",
        text = "staging only sends to @acme.com, not " .. corbie.addr:domain(rcpt),
      }
    end
  end
  return corbie.deliver:shared()
end
```

### Explain a decision while debugging

`corbie.log` lines appear in simulation, the message's `accepted` event (`routing_decision.log`), and `fault` events—even when the script faults. Keep secrets and message content out of logs.

```lua
function handle(mail, corbie)
  corbie.log("rcpts=" .. #mail.envelope.rcpt_to .. " size=" .. mail.message.size_bytes
    .. " tls=" .. tostring(mail.session.tls_active))
  return corbie.deliver:shared()
end
```

## Before publishing

- **Declare** every `ref` in `deps` under the right kind; saving checks workspace ownership and readiness.
- **Simulate** each branch with a fixture that should take it (spam verdict, alias, out-of-hours `received_at`, `http_stubs` for block/allow/error) and assert on `terminal.kind`, `intents`, `skipped`, and `fault`.
- **End with an explicit terminal.** Submission defaults to shared/leased pools and MTA defaults to drop, so an explicit terminal makes the intended behavior obvious and avoids accidental drops.
- **Include a per-recipient discriminator** (`mail.message.ref` plus recipient hash) in archive keys and in `corbie.http` bodies when behavior differs per recipient.
