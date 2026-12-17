---
title: Routing Scripts Reference
description: The deps manifest, the corbie/mail/v1 facts, every corbie effect and helper with its arguments, the limits, and the routing script API.
sidebar:
  order: 2
---

This reference lists everything a routing script can use. For the model and worked examples, see [Writing Routing Scripts](../concepts/routing-and-actions/routing-scripts.md).

A script is Lua 5.4 source that defines `function handle(mail, corbie)`. The standard `string`, `table`, `math`, and `utf8` libraries are available; `os`, `io`, `package`, `debug`, `require`, `load`, `dofile`, and `coroutine` are not.

## `deps` manifest

The first statement may declare `local deps = { … }`, a literal table whose keys are kinds and whose values are lists of string literals:

| Kind | Resolves to | Checked on save and publish |
| --- | --- | --- |
| `forward` | SMTP forward destinations (`destination_ref`) | verified |
| `relay` | SMTP relays (`relay_ref`) | active |
| `storage` | storage integrations (`storage_ref`) | active |
| `endpoint` | webhook endpoints (`webhook_ref`) | active |
| `template` | auto-reply templates (`template_ref`) | active, with a DKIM-verified exact `From` domain |
| `pool` | dedicated IP pools, by lease `ref` | leased to the workspace, on the listener's traffic class |
| `sets` | recipient sets (`set_ref`) | exists |

Names use letters, digits, `.`, `_`, and `-`. An effect that names something not declared under its kind faults.

While a published script declares a resource, that resource cannot be deactivated or deleted; the API answers `409`. A declared recipient set may still be emptied, and the script then sees no members.

## Facts: `mail` (`corbie/mail/v1`)

| Field | Type | Listener |
| --- | --- | --- |
| `mail.schema` | `string` | both |
| `mail.listener.id` / `.type` / `.stream` / `.display_name` | `string` | both |
| `mail.tenant.id` / `.slug` | `string` | both |
| `mail.message.ref` | `string` | both |
| `mail.message.size_bytes` / `.header_bytes` / `.body_bytes` | `integer` | both |
| `mail.message.subject` / `.message_id` / `.date` / `.body_type` | `string` | both |
| `mail.message.has_8bit` / `.is_mime` | `boolean` | both |
| `mail.message.recipient_count` | `integer` | both; on MTA, the number of accepted recipients routed to this listener |
| `mail.envelope.mail_from` | `string` | both |
| `mail.envelope.rcpt_to` | `string[]` | both; on MTA, every accepted recipient of the message routed to this listener (and so to this workspace) |
| `mail.envelope.rcpt` | `string` | MTA; the current recipient this invocation is for |
| `mail.sender.domain` / `.local_part` | `string` | both |
| `mail.from.address` / `.domain` / `.local_part` | `string`: the first mailbox of the first `From` header | both |
| `mail.from.mailbox_count` | `integer`: mailboxes in the first `From` header | both |
| `mail.from.count` | `integer`: `From` headers | both |
| `mail.headers:get(name)` | `string?` (first value) | both |
| `mail.headers:all(name)` | `string[]` | both |
| `mail.headers:count(name)` | `integer` | both |
| `mail.headers:names()` | `string[]` | both |
| `mail.session.remote_addr` / `.tls_version` / `.ehlo_name` | `string` | both |
| `mail.session.tls_active` | `boolean` | both |
| `mail.received_at.unix` / `.yyyy` / `.mm` / `.dd` / `.hh` / `.weekday` | message receipt time | both |
| `mail.route.domain` / `.local_part` | `string` | MTA |
| `mail.auth.spf` | `status`, `domain`, `identity`, `mechanism`, `explanation`, `record_authentic`, `error` | MTA |
| `mail.auth.dkim` | `status`, `any_pass`, `any_aligned_pass`, `results[]` (`status`, `domain`, `selector`, `identity`, `signed_headers`), `error`, and `:covers(name)` | MTA |
| `mail.auth.dmarc` / `mail.auth.arc` | verification results; DMARC checks every `From` domain and reports the worst result | MTA |
| `mail.verdicts` | `action`, `score`, `required_score`, `is_spam`, `has_malware`, `malware_names`, `is_skipped`, `error` | MTA |
| `mail.body:text(max_bytes)` | two values: up to 64 KiB of decoded `text/plain`, or the text of the `text/html` part when there is none, and `truncated` (`boolean`) | MTA with body access |
| `mail.body:attachments()` | three values: up to 32 `{ filename, content_type, size_bytes, inline }`, `truncated` (`boolean`), and the attachment `count` | MTA with body access |
| `mail.body:links()` | `{ urls, hosts, mismatched, truncated, url_count, host_count, mismatched_count }`: up to 64 URLs, 32 hosts, and 16 `{ text_host, href_host }` links whose visible domain differs from their target | MTA with body access |

Header names are case-insensitive. `mail.message.body_type` is `7BIT`, `8BITMIME`, or `BINARYMIME`: the client's `BODY=` parameter, or `7BIT` when a body declared `8BITMIME` has no 8-bit bytes. The sizes, `has_8bit`, and `body_type` describe the whole message, which is received before the script runs.

On an MTA listener the script runs once for each accepted recipient. `mail.envelope.rcpt` is the recipient of the current invocation; `mail.envelope.rcpt_to` and `mail.message.recipient_count` describe all accepted recipients of the message routed to the same listener (and therefore the same workspace), not just the current one. Recipients routed to other listeners or workspaces in the same SMTP transaction are omitted so addresses never cross a workspace boundary.

When body access is off, every `mail.body` method returns `nil` (`attachments()` returns a single `nil`, not three values). A script that references `mail.body` cannot be published or simulated while body access is off, and body access cannot be turned off while the live script references `mail.body`. When body access is on but the message has neither a `text/plain` nor a `text/html` part, `mail.body:text(max_bytes)` returns a single `nil` (not `nil, false`), which is distinct from a present message with `truncated == false`.

The body results are capped, and each reports truncation separately:

- `mail.body:text(max_bytes)`: `truncated` is `true` when more text exists than was returned: `max_bytes` cut it, the `text/plain` part exceeded 64 KiB, the `text/html` part exceeded 256 KiB or its extracted text exceeded 64 KiB, or the MIME walk was incomplete.
- `mail.body:attachments()`: `truncated` is `true` when there are more than 32 attachments, or the walk stopped at the 64-part or 8-level limit or at malformed MIME. A long text or HTML part does not set it, because the full walk still finds attachments.
- `mail.body:links()`: `truncated` is `true` when a list passed its cap (64 URLs, 32 hosts, or 16 mismatches), a text part (64 KiB) or HTML part (256 KiB) was longer than the bytes read for links, or the walk was incomplete.

The counts include entries past the caps but not parts the walk never reached. `mail.body:links()` omits URLs longer than 2048 bytes from both its lists and counts without setting `truncated`; a script that relies on complete link results must treat an omitted or unknown URL result as unsafe rather than clean.

A script that blocks on content should treat a truncated result as unknown, not as clean:

```lua
local files, truncated = mail.body:attachments()
if truncated then
  corbie.reject{ text = "message has too many parts to inspect" }
end
```

## Effects

Non-terminal effects are kept in the order they are staged; on an MTA listener, archive and forward copies are delivered concurrently and can complete in any order. A script stages exactly one terminal: a second terminal call faults, which discards every staged intent, including the first terminal, and applies the fault fallback.

| Effect | Listener | Arguments |
| --- | --- | --- |
| `corbie.header:set(name, value)` | both | `name` an RFC 5322 field name (at most 76 bytes, not protected); `value` at most 900 bytes, no line breaks |
| `corbie.header:append(name, value)` | both | as `set`; not for single-instance headers such as `Subject` or `To` |
| `corbie.header:remove(name)` | both | as `set` |
| `corbie.recipients:add(address)` | submission | a mailbox address |
| `corbie.archive:s3{ ref, key }` | MTA | `ref` a declared `storage`; `key` ends in `.eml`, at most 1,024 bytes, `/`-separated, no empty, `.`, or `..` segments |
| `corbie.forward:smtp{ ref }` | MTA | `ref` a declared `forward`; needs an aligned DKIM pass at run time |
| `corbie.deliver:shared()` | submission | terminal; a shared pool even when the workspace leases one (the listener default prefers leased pools) |
| `corbie.deliver:dedicated{ pool }` | submission | terminal; `pool` a declared `pool` |
| `corbie.deliver:smarthost{ ref, pool }` | submission | terminal; `ref` a declared `relay`; `pool` optional |
| `corbie.relay:smtp{ ref, pool }` | MTA | terminal; `ref` a declared `relay`; `pool` optional |
| `corbie.reply{ template }` | MTA | terminal; `template` a declared `template` |
| `corbie.drop{ reason }` | both | terminal; `reason` optional, at most 200 bytes |
| `corbie.reject{ code, enhanced, text, reason }` | both | terminal; `code` 5xx (default 550), `enhanced` `5.x.y` (default `5.7.1`), `text` at most 400 bytes |
| `corbie.defer{ code, enhanced, text, reason }` | both | terminal; `code` 4xx (default 451), `enhanced` `4.x.y` (default `4.3.0`), `text` at most 400 bytes |

Protected headers that can never be edited: `From`, `Sender`, `Return-Path`, `Delivered-To`, `Envelope-To`, `X-Envelope-To`, `Bcc`, `Message-ID`, `X-Corbie-ID`, `X-Corbie-Original-Message-ID`, `Received`, `MIME-Version`, `Content-Type`, `Content-Transfer-Encoding`, `Content-Disposition`, `DKIM-Signature`, `ARC-Seal`, `ARC-Message-Signature`, `ARC-Authentication-Results`, `Authentication-Results`, `Received-SPF`, `VBR-Info`, and the scanner headers `X-Spam-Status`, `X-Spam-Flag`, `X-Spam-Level`, `X-Spam-Score`, `X-Virus-Status`, and `X-Virus-Scanned`. On MTA listeners an edit to a header covered by a passing DKIM signature is skipped.

At most 8 non-terminal effects and 16 header operations per call.

## Helpers

| Helper | Returns |
| --- | --- |
| `corbie.sets:contains(ref, address)` | `boolean` |
| `corbie.sets:any(ref, addresses)` | `boolean` |
| `corbie.cidr:contains(address, cidr)` | `boolean` |
| `corbie.addr:domain(s)` / `:local(s)` / `:normalize(s)` | `string` |
| `corbie.text:slugify(s)` | `string`, at most 64 bytes |
| `corbie.text:matches(s, pattern)` | `boolean`; RE2 syntax, pattern at most 1,024 bytes |
| `corbie.hash:sha256_hex(s)` | `string` |
| `corbie.json:encode(value)` / `corbie.json:decode(s)` | `string` / value |
| `corbie.log(line)` | records a log line |
| `corbie.http{ ref, method, query, headers, body, timeout_ms }` | `{ duration_ms, status?, headers?, body?, json?, error? }` |

### `corbie.http`

`corbie.http` makes one request to a declared `deps.endpoint`. `method` defaults to `POST`. `timeout_ms` defaults to 100 and has a maximum of 800; a literal `timeout_ms` above 800 is a validation error when saving, publishing, or simulating. Values computed at run time are silently capped at 800 so already-published revisions keep running, and the remaining shared MTA transaction budget can cap the time further. The timeout actually applied is recorded as `timeout_ms` in `http_calls`.

The result always has `duration_ms`. When an HTTP response was received — including any non-2xx or 5xx status — it also has `status`, `headers`, `body` (at most 64 KiB), and `json` when the body parses as JSON. `headers` contains only `content-type`, `retry-after`, and `x-*` response headers, lowercased; every other response header is hidden. When no response was received (a timeout, a transport failure, or a local refusal), the result has only `duration_ms` and `error`, never `status`, `headers`, or `body`.

`error` is a value the script branches on, never an exception. Its stable values are:

| `error` | Meaning |
| --- | --- |
| `timeout` | No response arrived before the call's timeout. |
| `transport error` | DNS, connection, or TLS failure. |
| `response body could not be read` | The response body could not be read. |
| `endpoint is unavailable` | The declared endpoint is missing, inactive, or could not be resolved. |
| `circuit open` | The endpoint failed repeatedly and its circuit breaker is open. |
| `endpoint concurrency limit reached` | 8 calls to the endpoint are already in flight. |
| `invocation budget exhausted` | The shared MTA transaction routing budget was spent before the call; this local refusal is not cached. |
| `endpoint URL is invalid` | The endpoint URL is unusable. |
| `request could not be built` | The request could not be constructed. |
| `endpoint credential is invalid` | The endpoint's stored credential is invalid. |
| `request could not be signed` | The request could not be signed. |
| `http is unavailable` | No HTTP caller is configured. |
| `method "<METHOD>" is not allowed` | The method is not `GET`, `POST`, `PUT`, `PATCH`, or `DELETE`. |
| `at most 16 request headers are allowed` | The call sets too many headers. |
| `request header "<name>" ...` | A header name is invalid, uses the host-owned `x-corbie-` prefix, is not settable, or its value is longer than 1,024 bytes or contains line breaks. Invalid header values stay in `error`, not a fault, because their values often come from the sender. |

Call setup errors — an endpoint not declared under `deps.endpoint`, more than 2 calls in one invocation, request bodies over 32 KiB in total, a non-positive `timeout_ms`, or a malformed `headers` or `query` table — are script faults, not `error` values. When several recipients on the same listener run the same revision in one transaction, an identical call (endpoint, method, headers, query, and body) reuses the first result, including failures and caller refusals (`method`, `request header`, `endpoint is unavailable`, `circuit open`, and concurrency); only a call refused for an exhausted invocation budget is not cached. Repeated calls are marked `cached` in `http_calls`.

## Limits

| Limit | Value |
| --- | --- |
| Source size | 128 KiB (and your workspace's `max_script_source_bytes`) |
| Time per call | 1 s |
| Time per inbound message, across recipients | 2 s |
| Memory per call | 8 MiB |
| `corbie.log` lines per call | 8, each at most 256 bytes, then one `log limit reached` line |
| `corbie.http` calls per call | 2 |
| `corbie.http` timeout | 100 ms by default, at most 800 ms; a literal above 800 is refused at save, publish, and simulation, and runtime values are capped at 800 and the remaining transaction budget |
| `corbie.http` request body / response body | 32 KiB / 64 KiB |
| Quarantine | 20 faults in 5 minutes for one revision |
| Revisions kept per listener | 50 (your workspace's `max_script_revisions_per_listener`) |

## API

All operations are under `/v1/tenants/{slug}/listeners/{listener_id}`:

| Method | Path | Scope | Purpose |
| --- | --- | --- | --- |
| `GET` | `/script` | `rules.read` | The live revision and body-access setting |
| `GET` | `/script/revisions` | `rules.read` | Revisions, newest first |
| `POST` | `/script/revisions` | `rules.write` | Save a draft (`{ "source": "…" }`); returns its diagnostics |
| `GET` | `/script/revisions/{revision}` | `rules.read` | One revision with its source |
| `POST` | `/script/revisions/{revision}/simulate` | `rules.read` | Run against a synthesized message and HTTP stubs |
| `POST` | `/script/revisions/{revision}/publish` | `rules.publish` | Make a draft without errors live |
| `POST` | `/script/rollback` | `rules.publish` | Make an earlier live revision live again (`{ "revision": n }`) |
| `DELETE` | `/script` | `rules.publish` | Remove the live script; the listener uses its default (MTA listeners drop mail). Revisions are kept for rollback |
| `POST` | `/script/export` | `rules.read` | The live source and resolved dependencies |
| `PUT` | `/script/body-access` | `listeners.write` | Allow the `mail.body` methods on an MTA listener; turning it off is refused while the live script references `mail.body` |

Field-level schemas are in the generated [control-plane reference](/docs/reference/api/).
