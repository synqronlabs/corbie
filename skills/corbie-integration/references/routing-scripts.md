# Routing scripts (Lua 5.4)

A routing script is Lua 5.4 source defining `function handle(mail, corbie)`. Corbie calls it during the SMTP `DATA` window, before returning `250`, so the script can accept, reject, defer, or tag a message as it arrives.

| Listener | Calls per message | `mail.envelope` |
| --- | --- | --- |
| Submission | Once, after `Bcc:` merge | All accepted recipients in `rcpt_to` |
| MTA | Once per accepted recipient | `rcpt` is that recipient; `rcpt_to` and `mail.message.recipient_count` cover all accepted recipients of the message routed to the same listener (and workspace) |

Each call gets fresh globals; nothing persists between messages or recipients. Available standard libraries: `string`, `table`, `math`, `utf8`. Unavailable: `os`, `io`, `package`, `debug`, `require`, `load`, `dofile`, `coroutine`. There is no clock, randomness, filesystem, or network except `corbie.http`. Source is limited to 128 KiB and the workspace's `max_script_source_bytes`; a saved revision stays pinned to its schema version (`corbie/mail/v1`; fields are only ever added). Scripts are not meant for general-purpose computation—keep them small, deterministic, and fast.

## Declare resources with `deps`

The first statement may be a literal table declaring every workspace resource the script can name:

```lua
local deps = {
  forward  = { "owner-inbox" },        -- verified SMTP forward destinations
  relay    = { "internal-mailhub" },   -- SMTP relays
  storage  = { "inbound-archive" },    -- S3 storage integrations
  endpoint = { "risk-check" },         -- webhook endpoints for corbie.http
  template = { "out-of-office-en" },   -- active auto-reply templates
  pool     = { "vip-outbound" },       -- dedicated IP pools, by lease ref
  sets     = { "vip-recipients" },     -- recipient sets
}
```

- Names use letters, digits, `.`, `_`, and `-` (start alphanumeric).
- On save/publish Corbie resolves and checks each name in your workspace: forward destinations must be verified, relays/endpoints/storage/templates active, templates need a DKIM-verified exact `From:` domain, pools must be leased to the workspace on the listener's traffic class, sets must exist.
- Effects may compute a name (lookup table/join), but only declared names are accepted at runtime; an undeclared name faults.
- While a published script declares a resource, that resource cannot be deactivated or deleted (`409`). A declared recipient set can still be emptied; the script then sees no members.
- Dedicated pools are named by their lease `ref`, not pool UUID. List them with `GET /v1/tenants/{slug}/dedicated-ip-pools`.

Never put URLs, API keys, passwords, or signing secrets in script source. Corbie resolves refs server-side and authenticates them; only the script author chooses the ref name and what data to send.

## Facts: `mail` (read-only, schema `corbie/mail/v1`)

| Field | Type / contents | Listener |
| --- | --- | --- |
| `mail.schema` | `"corbie/mail/v1"` | both |
| `mail.listener.id`, `.type`, `.stream`, `.display_name` | strings | both |
| `mail.tenant.id`, `.slug` | strings | both |
| `mail.message.ref` | Corbie message reference | both |
| `mail.message.size_bytes`, `.header_bytes`, `.body_bytes` | integers for the whole message | both |
| `mail.message.subject`, `.message_id`, `.date`, `.body_type` | strings; `body_type` is `7BIT`, `8BITMIME`, or `BINARYMIME` (corrected to `7BIT` if no 8-bit bytes) | both |
| `mail.message.has_8bit`, `.is_mime` | booleans | both |
| `mail.message.recipient_count` | integer; on MTA, accepted recipients of the message routed to the same listener and workspace | both |
| `mail.envelope.mail_from` | string | both |
| `mail.envelope.rcpt_to` | string array; on MTA, all accepted recipients of the message routed to the same listener and workspace (never recipients of another listener/workspace) | both |
| `mail.envelope.rcpt` | string (the recipient for this invocation) | MTA |
| `mail.sender.domain`, `.local_part` | parts of `mail_from` | both |
| `mail.from.address`, `.domain`, `.local_part` | first mailbox of first `From` header | both |
| `mail.from.mailbox_count` | mailboxes in first `From` header | both |
| `mail.from.count` | number of `From` headers | both |
| `mail.headers:get(name)` | first value or nil | both |
| `mail.headers:all(name)` | string array | both |
| `mail.headers:count(name)` | integer | both |
| `mail.headers:names()` | string array | both |
| `mail.session.remote_addr`, `.tls_version`, `.ehlo_name` | strings | both |
| `mail.session.tls_active` | boolean | both |
| `mail.received_at.unix`, `.yyyy`, `.mm`, `.dd`, `.hh`, `.weekday` | receipt time in UTC; strings are zero-padded; `weekday` is lowercase English (e.g. `saturday`) | both |
| `mail.route.domain`, `.local_part` | parts of `mail.envelope.rcpt` | MTA |
| `mail.auth.spf` | `status`, `domain`, `identity`, `mechanism`, `explanation`, `record_authentic`, `error` | MTA |
| `mail.auth.dkim` | `status`, `any_pass`, `any_aligned_pass`, `results[]` (`status`, `domain`, `selector`, `identity`, `signed_headers`), `error`, `:covers(name)` | MTA |
| `mail.auth.dmarc` | verification result; checks every `From` domain and reports worst | MTA |
| `mail.auth.arc` | verification result | MTA |
| `mail.verdicts` | `action`, `score`, `required_score`, `is_spam`, `has_malware`, `malware_names`, `is_skipped`, `error` | MTA |
| `mail.body:text(max_bytes)` | two values: decoded `text/plain` (or HTML extracted text fallback), max 64 KiB, and `truncated` (boolean); single `nil` when body access is off or the message has neither text/plain nor text/html | MTA with body access |
| `mail.body:attachments()` | `items` (up to 32 `{filename, content_type, size_bytes, inline}`), `truncated`, `count` as three return values, or a single `nil` without body access | MTA with body access |
| `mail.body:links()` | `{urls, hosts, mismatched, truncated, url_count, host_count, mismatched_count}` or `nil` without body access | MTA with body access |

Header names are case-insensitive. Facts that don't apply to a listener type are **absent (nil)**, so indexing them faults: on a submission listener `mail.auth`, `mail.verdicts`, `mail.route`, and `mail.envelope.rcpt` are nil; a shared script that runs on both types must guard or branch on `mail.listener.type`. Auth statuses are strings such as `pass`, `fail`, `softfail`, `neutral`, `none`, `temperror`, `permerror`, `policy` (`mail.auth.dmarc` also has `aligned_spf_pass`/`aligned_dkim_pass`, `dmarc` has `reject`/`applied`/`policy`, `arc` has `oldest_pass`/`failed_instance`).

On an MTA listener the script is invoked once per accepted recipient: `mail.envelope.rcpt` is the current recipient, while `mail.envelope.rcpt_to` and `mail.message.recipient_count` describe all accepted recipients of the message routed to the same listener (and therefore the same workspace). Recipients routed to other listeners or workspaces in the same SMTP transaction are omitted so addresses never cross a workspace boundary.

**Body access and nil semantics.** `mail.body` is available only on MTA listeners and is off by default; enable it with `PUT /v1/tenants/{slug}/listeners/{id}/script/body-access {"enabled": true}` (scope `listeners.write`). Submission listeners cannot enable it (`422 validation_failed`). Publishing or simulating a script that references `mail.body` is refused while access is off (`422 validation_failed`; drafts may still be saved), and turning access off while the live script references `mail.body` is refused (`409 script_body_access_in_use`). When access is off, every body method returns `nil` (and `mail.body:attachments()` returns a single `nil`, not three values). When access is on but the message has neither a `text/plain` nor a `text/html` part, `mail.body:text(max_bytes)` returns a single `nil` (distinct from a present part returning `text, false`). `max_bytes` must be an integer `1..65536` or the call faults. Attachment contents are never exposed, and each kind of content is read at most once per message across recipients.

**Truncation.** Each method reports truncation separately; treat `truncated = true` as unknown, not clean:

- `text(max_bytes)`: `truncated` is true when `max_bytes` cut the returned text, the 64 KiB plain-text limit or 64 KiB extracted-HTML limit was reached, the HTML part exceeded the 256 KiB read limit, or the MIME walk was incomplete.
- `attachments()`: `truncated` is true when there are more than 32 attachments, or the walk stopped at the 64-part or depth-8 limit or at malformed MIME. A long text/HTML part does not set it (the full walk still finds attachments).
- `links()`: `truncated` is true when a list passed its cap (64 URLs, 32 hosts, 16 mismatched), a text part (64 KiB) or HTML part (256 KiB) was cut for links, or the walk was incomplete. URLs longer than 2048 bytes are omitted from both lists and counts **without** setting `truncated`; a script relying on complete link results must treat the possibility of omitted long URLs as unsafe.

The counts include entries past the caps but not parts the walk never reached. Example guarding every content helper:

```lua
local text, text_truncated = mail.body:text(4096)
local files, files_truncated = mail.body:attachments()
if text == nil or text_truncated or files == nil or files_truncated then
  return corbie.reject{ text = "message content could not be inspected safely" }
end
local links = mail.body:links()
if links == nil or links.truncated then
  return corbie.reject{ text = "message links could not be inspected safely" }
end
```

## Effects: `corbie`

Effects are staged in call order, with at most 8 non-terminal effects and 16 header operations per run; exactly one terminal may be staged. A second terminal faults and discards all staged intents, including the first terminal. On an MTA listener, archive and forward copies are delivered concurrently once accepted and can complete in any order.

| Effect | Terminal | Listener | Arguments / behavior |
| --- | --- | --- | --- |
| `corbie.header:set(name, value)` | No | both | RFC 5322 field name 1..76 bytes, not protected; value non-empty, <= 900 bytes, no line breaks. Applied before outbound DKIM signing. On MTA, edits to headers covered by a passing DKIM signature (including headers a passing signature declared absent) are skipped and reported. |
| `corbie.header:append(name, value)` | No | both | As `set`; refused for single-instance headers (`Date`, `From`, `Sender`, `Reply-To`, `To`, `Cc`, `Bcc`, `Message-ID`, `In-Reply-To`, `References`, `Subject`, `Orig-Date`); use `set`. |
| `corbie.header:remove(name)` | No | both | As `set`; protected headers can never be edited. Naming a protected header is a save-time error. |
| `corbie.recipients:add(address)` | No | submission | Adds an envelope recipient (policy Bcc/compliance copy) without changing visible headers; counts toward the 100-recipient limit. |
| `corbie.archive:s3{ref, key}` | No | MTA | `ref` declared `storage`; `key` ends in `.eml`, <= 1024 bytes, `/`-separated, no empty/`.`/`..` segments. Writes emitted `.eml` (with `Authentication-Results` and header edits). |
| `corbie.forward:smtp{ref}` | No | MTA | `ref` declared `forward`; requires an aligned passing DKIM signature at runtime or the effect is skipped and reported. Preserves signed bytes, adds ARC + SRS. |
| `corbie.deliver:shared()` | Yes | submission | Deliver from shared platform pool for the listener's stream, even if workspace leases dedicated pools. |
| `corbie.deliver:dedicated{pool}` | Yes | submission | `pool` a declared `pool` (lease ref). |
| `corbie.deliver:smarthost{ref, pool?}` | Yes | submission | `ref` declared `relay`; optional declared `pool`. |
| `corbie.relay:smtp{ref, pool?}` | Yes | MTA | `ref` declared `relay`; optional declared `pool`; applies platform ARC + SRS. |
| `corbie.reply{template}` | Yes | MTA | `template` declared `template`. Sends auto-reply subject to anti-loop safeguards. |
| `corbie.drop{reason?}` | Yes | both | Accepts the message/recipient and delivers nothing; staged non-terminal effects still run. `reason` <= 200 bytes. |
| `corbie.reject{code?, enhanced?, text?, reason?}` | Yes | both | `code` 5xx (default 550), `enhanced` `5.x.y` (default `5.7.1`), `text` <= 400 bytes; discards staged effects. On mixed MTA messages rejects/suppresses only that recipient; if all reject, refuses SMTP. |
| `corbie.defer{code?, enhanced?, text?, reason?}` | Yes | both | `code` 4xx (default 451), `enhanced` `4.x.y` (default `4.3.0`), `text` <= 400 bytes; discards staged effects. On MTA, any recipient's defer defers the whole message before staged effects. |

Protected headers that can never be edited: `From`, `Sender`, `Return-Path`, `Delivered-To`, `Envelope-To`, `X-Envelope-To`, `Bcc`, `Message-ID`, `X-Corbie-ID`, `X-Corbie-Original-Message-ID`, `Received`, `MIME-Version`, `Content-Type`, `Content-Transfer-Encoding`, `Content-Disposition`, `DKIM-Signature`, `ARC-Seal`, `ARC-Message-Signature`, `ARC-Authentication-Results`, `Authentication-Results`, `Received-SPF`, `VBR-Info`, and scanner headers `X-Spam-Status`, `X-Spam-Flag`, `X-Spam-Level`, `X-Spam-Score`, `X-Virus-Status`, `X-Virus-Scanned`. Scripts cannot change sender authorization or widen sending-domain policies.

Terminal behavior details:

- **Terminal calls don't exit.** `corbie.drop`, `corbie.reject`, `corbie.defer`, `corbie.deliver:*`, `corbie.relay:smtp`, and `corbie.reply` stage an intent and return `nil`; the Lua function continues. If execution reaches another terminal—including through a helper that stages one and returns—the prelude raises a fault, all staged intents (including the first terminal) are discarded, and the fault fallback applies. Use `return corbie.reject{...}` on every branch and have helpers return the terminal rather than stage it.
- `drop` accepts and drops; staged side effects still execute. On MTA, an MTA script with no terminal is effectively accept-and-drop (also the no-script default); on submission, no terminal uses the workspace's leased pools for the listener's stream, or shared pools if none. `outcome.DefaultApplied`/event `used_listener_default` is true for those defaults and for submission faults; it is false for an explicit terminal such as `drop`.
- `reject` discards staged effects. On a mixed MTA message rejected recipients are suppressed (`250` to sender, no delivery/bounce) and recorded in `GET /v1/tenants/{slug}/inbound-routing-outcomes` and ledger events; if all recipients reject, the SMTP transaction is refused with the first recipient's rejection. A suppressed recipient produces **no** `accepted` event (on either listener type), and no raw-email copy is linked for it.
- `defer` discards staged effects and returns `4xx` so the sender retries. `corbie.http` calls are not undone and will be repeated on retry. A defer from any recipient context defers the whole MTA message before any staged effect runs.
- Non-terminal effects that fail an execution-time check (forward without aligned DKIM, edit to a signed header, resource no longer usable) are skipped and reported in `skipped`; the terminal still runs.
- A submission script fault applies the listener-type default (deliver through the workspace's leased pools for the listener's stream, or a shared pool if none) and records the fault in the `accepted` event; an MTA script fault (or a spent shared inbound budget) defers with `451` and has no `accepted` event. Fault events are sampled per revision; `routing_budget_exhausted` (the shared 2 s inbound budget was already spent) and infrastructure failures are not counted toward quarantine.

## Helpers

| Helper | Returns / notes |
| --- | --- |
| `corbie.sets:contains(ref, address)` | boolean; declared `sets` only |
| `corbie.sets:any(ref, addresses)` | boolean for an address array; declared `sets` only |
| `corbie.cidr:contains(address, cidr)` | boolean; non-IP address returns false, invalid CIDR faults |
| `corbie.addr:domain(s)`, `:local(s)`, `:normalize(s)` | string parts / normalized address; unparsable input returns nil |
| `corbie.text:slugify(s)` | key-safe slug <= 64 bytes |
| `corbie.text:matches(s, pattern)` | boolean; RE2 syntax, pattern <= 1024 bytes |
| `corbie.hash:sha256_hex(s)` | lowercase hex digest |
| `corbie.json:encode(value)` | JSON string; encode untrusted values instead of concatenating |
| `corbie.json:decode(s)` | value, or `nil, error` on bad JSON |
| `corbie.log(line)` | records a log line; strings/numbers/booleans are stringified, tables error (use `corbie.json:encode`) |
| `corbie.http{...}` | `{duration_ms, status?, headers?, body?, json?, error?}` |

Recipient-set membership is read from a snapshot refreshed about every 30 seconds, using provider-canonical address matching (for example Gmail dots/`+tag`/`googlemail.com` collapse). Only sets declared under `deps.sets` can be checked.

## `corbie.http`: synchronous calls to your service

```lua
local deps = { endpoint = { "risk-check" } }

function handle(mail, corbie)
  local r = corbie.http{
    ref = "risk-check",
    method = "POST",
    headers = { ["content-type"] = "application/json" },
    body = corbie.json:encode{ from = mail.envelope.mail_from },
    timeout_ms = 150,
  }
  if r.error ~= nil or r.status ~= 200 then
    return corbie.defer{ text = "risk service unavailable, try again later" }
  end
  if r.json and r.json.verdict == "block" then
    return corbie.reject{ text = "rejected by recipient policy" }
  end
  return corbie.relay:smtp{ ref = "mailhub" }
end
```

- Options: `ref` (declared `endpoint`), `method` (default **`POST`**; allowed `GET`, `POST`, `PUT`, `PATCH`, `DELETE`), `query` (table added to the endpoint URL's existing query, sorted by name and re-encoded), `headers`, `body` (string), `timeout_ms` (positive integer; default 100 ms, maximum 800 ms). A **literal** `timeout_ms` above 800 is a validation error when saving, publishing, or simulating; values computed at runtime are capped at 800 and by the remaining invocation/transaction budget so published revisions keep running. The timeout actually applied is recorded as `timeout_ms` in `http_calls`. Allowed request headers: `accept`, `accept-language`, `content-type`, `idempotency-key`, and `x-*` names other than `x-corbie-*` (at most 16 headers, values <= 1024 bytes, no line breaks). The method, query, headers, and body are the script's; scheme, host, and path are always the endpoint's own.
- **Result shape and errors:** the result always has `duration_ms`. When an HTTP response arrived—including any non-2xx or `5xx`—it also has `status`, `headers`, `body` (raw string, at most 64 KiB), and `json` when the body parses. Visible response headers are only lowercased `content-type`, `retry-after`, and `x-*`. When no response arrived (timeout, transport failure, or local refusal), the result has only `duration_ms` and `error`—never `status`, `headers`, or `body`. Stable `error` values include `timeout`, `transport error`, `response body could not be read`, `endpoint is unavailable`, `circuit open`, `endpoint concurrency limit reached`, `invocation budget exhausted`, `endpoint URL is invalid`, `request could not be built`, `endpoint credential is invalid`, `request could not be signed`, `http is unavailable`, `method "<METHOD>" is not allowed`, `at most 16 request headers are allowed`, and `request header "<name>" ...` for bad header names/values. Invalid method/header values are `r.error`, not faults. Call-setup errors—undeclared endpoint, more than 2 calls, >32 KiB total request bodies, a non-positive `timeout_ms`, or a malformed `headers`/`query` table—raise a Lua error and fault the script. A circuit breaker opens for 30 s after 5 transport/`5xx` failures (4xx resets it), and concurrent calls per endpoint are capped at 8.
- Limits: at most 2 calls per script run; request bodies total <= 32 KiB per run; responses read up to 64 KiB and parsed as JSON when possible. Endpoint resolution/signing material is cached about 30 s, so endpoint/credential changes can take that long to apply. Choose a failure branch deliberately: on inbound, `defer` keeps mail queued at the sender; on submission, `defer` keeps the client's job; `drop`/`reject` on a transient error loses mail. Make your endpoint idempotent, since sender retries re-run the script.
- Identical calls across recipients of one inbound message reuse the first result for the transaction; repeats are marked `cached: true` with `duration_ms` 0 in `http_calls`. Every result is cached, including transport errors, timeouts, and local caller refusals (invalid method/header, endpoint unavailable, open circuit, concurrency limit), so every recipient sees the same answer; only a call refused because the invocation budget was already exhausted is not cached. Include `mail.envelope.rcpt` in the body/headers when the endpoint must decide per recipient.
- When building JSON from message data (`mail.headers`, subject, envelope), always use `corbie.json:encode`; header values and envelope addresses are sender-controlled. Escape line-based inputs on the endpoint side.
- Endpoint requirements: public `https://` hostname, TLS verified, no redirects followed, and DNS/IP checks reject loopback, private, link-local, and cloud metadata ranges at configuration and connection time. Requests are not retried by Corbie.
- Logs: at most 8 `corbie.log` lines per run, each <= 256 bytes; after 8, Corbie adds `log limit reached`. Lines appear in simulation, `accepted` event `routing_decision.log`, and `fault` events. Avoid logging message content or secrets.

### Signing and verification

Unless the endpoint has a stored third-party credential, every `corbie.http` request is signed with the endpoint's 256-bit signing secret:

| Header | Meaning |
| --- | --- |
| `X-Corbie-Webhook-ID` | Unique request UUID |
| `X-Corbie-Timestamp` | Unix epoch seconds when signed |
| `X-Corbie-Signature-Kid` | Signing secret version identifier (e.g. `whk_...`) |
| `X-Corbie-Signature` | `sha256=<hex HMAC-SHA256>` |
| `X-Corbie-Listener` | Listener UUID (unsigned context) |
| `X-Corbie-Revision` | Script revision UUID (unsigned context) |

Canonical string: the six components below joined by a single `\n` between components (no trailing newline):

```text
<X-Corbie-Timestamp>\n<X-Corbie-Webhook-ID>\n<UPPERCASE-HTTP-METHOD>\n<lowercase-host[:port]>\n<escaped-path[?raw-query]>\n<lowercase-hex-SHA256-of-raw-body>
```

Use the exact raw body and the public URL the request was sent to (rebuild host/path behind proxies). The signing secret is used as literal bytes; do not base64-decode it. Reject timestamps outside an acceptable window (SDKs use ±5 minutes) and compare digests in constant time. First-party mail SDKs implement verification (see [events.md](events.md#signature-verification) for TypeScript/Python/Go/Java snippets and key rotation). `X-Corbie-Listener` and `X-Corbie-Revision` are outside the signature—never authorize on them alone.

If the endpoint has a **stored credential** (`PUT /v1/tenants/{slug}/webhook-endpoints/{id}/credential` with `{"header":"Authorization","value":"Bearer ..."}`; default header `Authorization`, or an `X-*` header other than `X-Corbie-*`; needs `webhook_endpoints.write` + `credentials.write`), `corbie.http` calls send that header instead of signing and carry no `X-Corbie-*` headers. Webhook subscription deliveries to the same endpoint still set `X-Corbie-Event`, `X-Corbie-Listener`, and `X-Corbie-Webhook-ID`, but those headers are **not signed** in credential mode—the delivery is authenticated by the stored credential over TLS; only their signature headers (`X-Corbie-Timestamp`, `X-Corbie-Signature-Kid`, `X-Corbie-Signature`) are replaced. Use signing instead if you need proof of origin and integrity. The credential value is write-only, never visible to scripts, logs, or simulations. Use this only for third-party APIs that cannot verify Corbie signatures, and only send data you trust that service with.

## Failure, limits, and quarantine

| Situation | Outcome |
| --- | --- |
| Runtime error, 1 s call limit, 8 MiB memory, undeclared name, invalid effect argument, second terminal | Staged effects discarded. MTA: `451` defer (sender retries) plus sampled `fault` event with fault/line/log (at most one per revision per minute per replica; `suppressed_faults` counts omitted ones). Submission: applies listener-type default (leased pools for its stream, or shared pool if none); `accepted` event reports fault and line. These count toward quarantine. |
| Non-terminal effect fails runtime check | Effect skipped and reported (`skipped`); terminal still executes. |
| Failure on Corbie's side (infrastructure/resource-set load, sandbox failure, Corbie internal error) | `451`; sender retries; not a script fault and not counted toward quarantine. |
| 20 script faults in 5 minutes for one revision | Revision quarantined; fallback applies until window passes or a new revision is published (the fault counter is keyed by revision ID). |
| Inbound message across recipients | One shared 2 s script budget; a recipient reached after budget is deferred `451` with `routing_budget_exhausted` and is **not** counted toward quarantine. Any recipient `defer` defers whole message before staged effects. |
| Revision history | 50 revisions kept per listener by default (`max_script_revisions_per_listener`), newest first. |

| Limit | Value |
| --- | --- |
| Source size | 128 KiB, also capped by workspace `max_script_source_bytes` |
| Time per call / memory | 1 s / 8 MiB |
| Time per inbound message across recipients | 2 s |
| `corbie.log` | 8 lines <= 256 bytes each, then one `log limit reached` line |
| `corbie.http` calls / timeout | 2 per script invocation / 100 ms default, maximum 800 ms; literal above 800 refused at save/publish/simulate, runtime values capped at 800 and remaining transaction budget; applied timeout recorded as `timeout_ms` in `http_calls` |
| HTTP request / response body | 32 KiB per run / 64 KiB |
| HTTP request headers | 16 max, value <= 1024 bytes |
| Non-terminal effects / header ops | 8 / 16 per call |

## Save, simulate, publish, rollback

All operations are under `/v1/tenants/{slug}/listeners/{listener_id}`:

| Method and path | Scope | Purpose |
| --- | --- | --- |
| `GET /script` | `rules.read` | Live revision and `body_access` setting |
| `GET /script/revisions` | `rules.read` | Revision summaries newest first |
| `POST /script/revisions` body `{"source":"..."}` | `rules.write` | Save draft; compiles and validates immediately, created even with errors; returns `revision`, `publishable`, `diagnostics`, `dependencies` |
| `GET /script/revisions/{revision}` | `rules.read` | One revision with source, dependencies, diagnostics |
| `POST /script/revisions/{revision}/simulate` | `rules.read` | Run in sandbox against synthesized fixture and HTTP stubs |
| `POST /script/revisions/{revision}/publish` | `rules.publish` | Make a publishable draft live (re-resolves deps, audits diff, lifts quarantine) |
| `POST /script/rollback` body `{"revision": n}` | `rules.publish` | Make a previously live (superseded) revision live again |
| `DELETE /script` | `rules.publish` | Remove live script; listener uses default; revisions kept for rollback |
| `POST /script/export` | `rules.read` | Live source and resolved dependencies |
| `PUT /script/body-access` body `{"enabled": true}` | `listeners.write` | MTA body access opt-in; publishing/simulating a script referencing `mail.body` while off is refused (`422 validation_failed`), and turning off while the live script references `mail.body` is refused (`409 script_body_access_in_use`) |

Diagnostics are `{severity: "error"|"warning", line, column, message, hint?}` (column 0 when only line is known). Publishing or rollback takes effect within 30 seconds; a publish that doesn't change the live revision records nothing. Deleting an MTA listener's script drops every inbound message it accepts—publish a replacement first.

### Simulation request and result

`POST .../script/revisions/{revision}/simulate` body:

```json
{
  "fixture": {
    "mail_from": "someone@unknown.example",
    "rcpt_to": ["support@acme.example"],
    "headers": [{"name": "Subject", "value": "Hi"}],
    "remote_addr": "203.0.113.10",
    "tls_active": true,
    "body_text": "hello",
    "body_html": "<p>hello</p>",
    "attachments": [{"filename": "a.pdf", "content_type": "application/pdf", "size_bytes": 1200, "inline": false}],
    "received_at": "2026-10-15T16:01:40Z",
    "auth": {"dmarc": {"status": "pass"}},
    "verdicts": {"is_spam": false}
  },
  "http_stubs": [{"endpoint": "risk-check", "status": 200, "body": "{\"verdict\":\"block\"}"}],
  "recipient_sets": {"qa-team": ["alex@acme.example"]}
}
```

Omitted fixture fields take neutral defaults; `auth` and `verdicts` apply to MTA; `http_stubs` has at most 2 entries and can simulate a transport failure with `"error": "timeout"`; `recipient_sets` stands in for workspace membership. For a simulated MTA listener, all fixture `rcpt_to` recipients are retained in `mail.envelope.rcpt_to` and `mail.message.recipient_count`, while `mail.envelope.rcpt` and `mail.route` use the first one (matching a per-recipient production context). The simulator never sends mail, stores anything, or calls real endpoints; drafts with validation errors cannot be simulated (`422`). Simulation also refuses a script that references `mail.body` while the listener's body access is off (`422 validation_failed`). Fixture caps match the real limits (`attachments` maxItems 32, `body_text` max 65536, `body_html` max 262144): the simulator can exercise `mail.body:text(n)` truncation by making `body_text` longer than `n` or by long HTML extracted past 64 KiB, and link-cap truncation (more than 64 URLs/32 hosts/16 mismatched), but cannot trigger `mail.body:attachments().truncated` (32 is the cap, not past it) or raw 64 KiB/256 KiB part-cut truncation, and it cannot simulate body-access-off `nil` because such a script cannot be simulated while access is off. Result fields: `revision`, `terminal` (`ScriptIntent` kind + fields), `default_applied` (true when listener default applied because no terminal or submission fault; MTA fault defers so false), `intents`, `skipped`, `log`, `fault` (`reason`, `message`, `line?`; reasons `runtime_error`, `deadline_exceeded`, `memory_exhausted`, `invalid_effect`, `routing_budget_exhausted`, `quarantined`), `http_calls` (`endpoint`, `status`, `duration_ms`, `timeout_ms`, `request_bytes`, `response_bytes`, `error?`, `cached?`), `trace`, `duration_us`.

### Admin SDK workflow (TypeScript)

```ts
import { readFile } from "node:fs/promises";
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: process.env.CORBIE_API_URL!,
  token: process.env.CORBIE_API_TOKEN!,
});
const listener = await admin.workspace("acme-prod").listeners().get(listenerId);
const script = listener.routingScript();

const draft = await script.createRevision(await readFile("routing.lua", "utf8"));
if (!draft.publishable) {
  for (const d of draft.diagnostics) console.error(`${d.line}:${d.column} ${d.message}`);
  process.exit(1);
}

const result = await script.simulate(draft.revision, {
  fixture: { mailFrom: "someone@unknown.example", rcptTo: ["support@acme.example"] },
  httpStubs: [{ endpoint: "risk-check", status: 200, body: '{"verdict":"block"}' }],
});
if (result.terminal.kind !== "reject") throw new Error(`expected reject, got ${result.terminal.kind}`);

await script.publish(draft.revision);
```

`corbie-go/v2/admin` exposes `client.Workspace(slug).RoutingScripts` (`CreateRevision`, `SimulateRevision`, `PublishRevision`, ...), and Java `sh.corbie:admin` exposes `...listeners().get(id).routingScripts()` (`createRevision`, `simulate`, `publish`). Raw HTTP works everywhere:

```sh
# save draft
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/script/revisions" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  --data "$(jq -n --rawfile s routing.lua '{source:$s}')" > draft.json

# inspect draft.publishable and diagnostics, then simulate
REV=$(jq -r .revision draft.json)
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/script/revisions/$REV/simulate" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"fixture":{"mail_from":"someone@unknown.example","rcpt_to":["support@acme.example"]}}' > sim.json

# publish when satisfied
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/script/revisions/$REV/publish" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"
```

Run the simulation branches in CI to pin behavior as scripts change. For copyable complete scripts, see [lua-recipes.md](lua-recipes.md).
