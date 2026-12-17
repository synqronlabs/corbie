# Inbound email into an application

An **MTA listener** (`listener_type: "mta"`) accepts mail from external MTAs for domains bound to it by verified **Inbound Routes**. For each accepted recipient Corbie verifies SPF/DKIM/DMARC/ARC, optionally scans with Rspamd, runs the listener's Lua routing script in that recipient's context, and emits events.

Two ways an application receives inbound mail:

- **Let the script accept and drop, then process from events** (`return corbie.drop{ reason = "processed from the notification stream" }`). Each `accepted` event carries metadata, decoded headers, auth/verdicts, and a signed `raw_email` link. Use [events.md](events.md) for the Client Notification Stream or webhook subscription.
- **Let the script relay, forward, archive, or auto-reply** to existing mail infrastructure. Routing scripts are covered in [routing-scripts.md](routing-scripts.md) and [lua-recipes.md](lua-recipes.md).

Without a published routing script an MTA listener **accepts and drops every message**. Deleting the live script also returns it to drop-all. Publish the script before pointing `MX` at Corbie.

## Setup order

1. **Create the MTA listener** (use a transactional or marketing stream; `system` is reserved):

   ```sh
   curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"display_name":"app-inbound","listener_type":"mta","stream_type":"transactional"}'
   ```

   For MTA listeners `rspamd_scanning_enabled` defaults to true; scanning also requires the workspace to be allowed `mta_rspamd_scanning_enabled` (check `GET /v1/tenants/{slug}/quotas`). Toggle per listener with `PUT /v1/tenants/{slug}/listeners/{id}/rspamd-scanning {"enabled": true|false}`.

2. **Write, simulate, and publish the routing script first.** A script that only feeds your app is:

   ```lua
   function handle(mail, corbie)
     return corbie.drop{ reason = "processed from the notification stream" }
   end
   ```

   `corbie.drop` returns `250`, delivers nothing, and **still runs staged non-terminal effects**—so archive-then-drop works. `corbie.reject` and `corbie.defer` **discard** staged effects. Use `POST .../script/revisions`, `POST .../script/revisions/{rev}/simulate`, then `POST .../script/revisions/{rev}/publish`. If the script uses `mail.body` (`text()`, `attachments()`, or `links()`), first opt the MTA listener into body access with `PUT .../script/body-access {"enabled": true}`: publishing or simulating a script that references `mail.body` while access is off is refused (`422 validation_failed`), and turning access off while the live script references `mail.body` is refused (`409 script_body_access_in_use`). Submission listeners cannot enable it.

3. **Create the Inbound Route.** Either bind an existing workspace domain or set `onboard_domain_if_missing: true` to register the domain and route in one request:

   ```sh
   curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/inbound-routes" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{
       "domain_name": "inbound.acme.com",
       "mta_listener_id": "'"$MTA_LISTENER_ID"'",
       "onboard_domain_if_missing": true
     }'
   ```

   Publish the returned `required_customer_records`: a `TXT` ownership challenge and an `MX` record pointing at Corbie's inbound fleet (prefer priority `10`, and do not publish a competing lower-preference MX). A root domain already used for employee mail (Google Workspace/Microsoft 365) should keep its root MX; use a dedicated subdomain such as `inbound.acme.com`, `replies.acme.com`, or `parse.acme.com`. Corbie re-checks route DNS every 5 minutes and MTA servers cache routes for up to 5 seconds; while `pending` or `suspended`, Corbie rejects `RCPT TO` for the domain with a generic `550`. Once verified, mail enters the listener.

4. **Connect your app.** To pull events, enable the listener's notification stream and mint a listener credential (on an MTA listener the credential is only used to read the stream; SMTP inbound is public):

   ```sh
   curl -sS -X PUT "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$MTA_LISTENER_ID/notifications" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"enabled": true}'

   curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$MTA_LISTENER_ID/credentials" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN"
   ```

   Alternatively, or in addition, subscribe a webhook endpoint to the listener's events (`accepted`, `attempt`, `fault`, or `["*"]`) — subscriptions work without enabling notifications. See [events.md](events.md) for both consumption paths.

## Processing accepted mail in your app

MTA `accepted` events publish the envelope, parsed message summary, all decoded headers (including Corbie's prepended `Authentication-Results`), routing decision, verdicts, and a populated `raw_email` block. The payload does not include attachments; download the `.eml` through `raw_email.url` with `Authorization: Bearer <raw_email.access_token>`.

Use the mail SDKs to download, verify size + SHA-256, and parse in one call:

```ts
// TypeScript (@corbie-js/mail/mime)
import { fetchAndParseRawEmail } from "@corbie-js/mail/mime";

const email = await fetchAndParseRawEmail(event.accepted.rawEmail);
console.log(email.subject, email.attachments.length);
```

```python
# Python (corbie.mime)
from corbie.mime import fetch_and_parse_raw_email

email = fetch_and_parse_raw_email(event.accepted.raw_email)
print(email.subject, len(email.attachments))
```

```go
// Go (corbie-go/v2/mail/mime)
email, err := mime.FetchAndParseRawEmail(ctx, event.Accepted.RawEmail, nil)
```

```java
// Java (sh.corbie:mail)
ParsedEmail parsed = message.parse(); // AcceptedMessage from an inbound accepted event
```

Raw download by hand:

```sh
curl -sS -fL "$RAW_EMAIL_URL" -H "Authorization: Bearer $RAW_EMAIL_ACCESS_TOKEN" -o message.eml
echo "$RAW_EMAIL_SHA256_HEX  message.eml" | sha256sum -c -
```

`raw_email.access_token` is an HS256 JWT bound to `(tenant_id, listener_id, task_id, spool_key, size_bytes, sha256_hex)` and the raw-message service checks the requested path against the token's task ID — it can read only that message (query-string tokens are rejected). It lives 25 hours by default (the minimum; the operator can raise it), deliberately longer than the stream's 24-hour retention so backlog workers can still download. Always verify the downloaded bytes against `sha256_hex` and `size_bytes`; avoid treating the signed link as proof without the digest check.

`accepted` events are published per accepted recipient context and immediately after the routing script resolves, even when the terminal is `DROP`. A recipient suppressed when the message is accepted—including a mixed-message policy reject suppressed while siblings proceed—gets **no** `accepted` event and no raw-email link; its rejection is recorded as an inbound routing outcome and ledger event instead. Inbound events include attempts for side effects too: `attempt` events with `channel: "smtp"` for relay/forward/reply and `channel: "s3"` for archive carry `correlation_id` equal to the accepted event's `task_id`. A faulting MTA script defers with `451`, so there is no `accepted` event; a sampled `fault` event carries the fault and log lines instead.

## Inbound routing semantics

- **Per-recipient contexts:** at `RCPT TO` Corbie checks each recipient domain against verified Inbound Routes independently, rejecting unknown/unverified domains with `550` without aborting valid siblings. After `DATA`, the script runs once for each accepted recipient, with that recipient in `mail.envelope.rcpt`; `mail.envelope.rcpt_to` and `mail.message.recipient_count` cover all accepted recipients of the message routed to the same listener (and therefore the same workspace), omitting recipients routed to other listeners or workspaces in the same transaction. Use `mail.envelope.rcpt` for the current recipient's decision.
- **Mixed outcomes:** if some recipients reject and others accept, the message returns `250`, rejected recipients are suppressed (not delivered, not bounced) and persisted as inbound routing outcomes (query `GET /v1/tenants/{slug}/inbound-routing-outcomes`, scope `audit.read`), and accepted recipients proceed. A suppressed recipient gets no `accepted` event or raw-email link. If every recipient rejects, the message is refused with the first rejection. `reject` discards staged side effects for that recipient.
- **Deferral:** a `corbie.defer` from any recipient defers the whole message (`4xx`) before any staged effect runs, so a sender retry never repeats a staged mail effect. `corbie.http` calls are the exception—they already happened during the script and will run again on retry, so your endpoint must tolerate repeats.
- **Faults:** runtime errors, the 1 s per-call limit, 8 MiB memory limit, undeclared names, invalid arguments, or a second terminal discard staged effects and defer the message with `451 4.3.0 temporarily unable to accept this message; try again later`. A `fault` event is sampled at most once per script revision per minute per replica (`suppressed_faults` counts the rest). After 20 script faults in 5 minutes a revision is quarantined; publishing a new fixed revision clears the counter immediately. A shared 2-second budget covers all recipients' script calls for one inbound message; recipients reached after the budget are deferred (`451`) with `routing_budget_exhausted` and do not count toward quarantine. Corbie-side infrastructure failures also defer `451` but are not script faults and do not count toward quarantine. Simulate before publishing.
- **No terminal:** an MTA script that stages no terminal accepts and drops the recipient. Staged non-terminal effects still run when the terminal is `drop`; they are discarded on `reject`, `defer`, or fault. Header edits and archive/forward/relay/reply are covered in [routing-scripts.md](routing-scripts.md).

### Built-in authentication and verdicts

Before your script runs, Corbie verifies authentication once and exposes the results as `mail.auth` (and in `Authentication-Results` prepended to every emitted copy: notification headers, raw `.eml`, S3 archive, forwarded, and relayed mail). Only the header with the installation's authserv-id (`smtp_mta.domain`) is authoritative.

- `mail.auth.spf`: `status`, `domain`, `identity`, `mechanism`, `explanation`, `record_authentic`, `error`.
- `mail.auth.dkim`: `status`, `any_pass`, `any_aligned_pass`, `results[]` (`status`, `domain`, `selector`, `identity`, `signed_headers`), `error`, `:covers(name)` for checking whether a passing signature covers a header.
- `mail.auth.dmarc`: `status`, `aligned_spf_pass`, `aligned_dkim_pass`; checks every `From` domain and reports the worst result.
- `mail.auth.arc`: `status`.

Rspamd verdicts (when scanning is enabled and allowed) are in `mail.verdicts`: `action`, `score`, `required_score`, `is_spam`, `has_malware`, `malware_names`, `is_skipped`, `error`. `is_spam` is true when the action is stronger than `no action` or `greylist` (`add header`, `rewrite subject`, `soft reject`, `reject`), not a raw score comparison; Rspamd also uses `soft reject` for rate limits, so inspect `verdicts.action` when distinguishing spam from throttling.

### Body access (MTA, opt-in)

Turn on `script_body_access` / `PUT .../script/body-access` before calling (body access is off by default; submission listeners cannot enable it). Publishing or simulating a script that references `mail.body` while access is off is refused (`422 validation_failed`); turning access off while the live script references `mail.body` is refused (`409 script_body_access_in_use`). With access off, every body method returns `nil` (and `mail.body:attachments()` returns a single `nil`, not three values); with access on but neither a text/plain nor text/html part, `mail.body:text(max_bytes)` also returns a single `nil`. `max_bytes` must be an integer 1..65536 or the call faults.

- `mail.body:text(max_bytes)` — returns **two values**: up to 64 KiB of decoded `text/plain`, falling back to extracted text from `text/html`, and `truncated` (boolean). `truncated` is true when `max_bytes` cut the text, the 64 KiB plain/extracted-HTML limit or 256 KiB HTML read limit was hit, or the MIME walk was incomplete.
- `mail.body:attachments()` — returns three values: up to 32 `{ filename, content_type, size_bytes, inline }`, `truncated`, and the attachment `count`. Attachment contents are never exposed. `truncated` is true when the count passed 32 or the MIME walk hit its 64-part/depth-8 limit or malformed structure; a long text/HTML part does not set it.
- `mail.body:links()` — returns `{ urls, hosts, mismatched, truncated, url_count, host_count, mismatched_count }`: up to 64 URLs, 32 hosts, and 16 links whose visible text domain differs from the href domain. `truncated` also becomes true when the 64 KiB text or 256 KiB HTML part was cut (links past the cut aren't counted) or the walk was incomplete. URLs longer than 2048 bytes are omitted from lists and counts **without** setting `truncated`—treat the possibility of omitted long URLs as unsafe if your policy relies on complete links.

The message body is read at most once per kind per message across recipients. Treat `truncated = true` as unknown rather than clean—for example, reject or defer when your policy requires complete inspection, and guard `text == nil` / `files == nil` / `links == nil`.

## Inbound effects (summary)

Full arguments, limits, and protected headers are in [routing-scripts.md](routing-scripts.md).

| Effect | Terminal | Notes |
| --- | --- | --- |
| `corbie.archive:s3{ref, key}` | No | Writes the emitted `.eml` (with `Authentication-Results` and script header edits) to a workspace S3 integration. Key must end in `.eml`, <= 1024 bytes, `/`-separated, no empty/`.`/`..` segments. Include `message.ref` plus a recipient hash to avoid collisions across recipients. |
| `corbie.forward:smtp{ref}` | No | Sends a copy to a verified forward destination; preserves signed headers/body, adds ARC and SRS, and is skipped + reported unless the message has an aligned passing DKIM signature. |
| `corbie.header:set/append/remove` | No | Edits headers without breaking DKIM; edits to headers covered by a passing signature (including headers it declared absent) are skipped and reported. Protected headers cannot be edited. |
| `corbie.relay:smtp{ref, pool?}` | Yes | Relays to a workspace SMTP relay (for example your mail server); platform ARC + SRS applied; optional dedicated pool. |
| `corbie.reply{template}` | Yes | Sends an active auto-reply template whose `From:` belongs to an owned, sending-enabled, DKIM-verified domain. Corbie suppresses replies to null reverse paths, auto-submitted/bulk/list mail, and its own `From:` mailbox. HTML templates are sanitized at authoring time. |
| `corbie.drop{reason?}` | Yes | Accept recipient (`250`) and deliver nothing; staged side effects still run. |
| `corbie.reject{code?, enhanced?, text?, reason?}` | Yes | Defaults `550`/`5.7.1`; staging side effects are discarded; in mixed messages the recipient is suppressed instead of SMTP-refused. |
| `corbie.defer{code?, enhanced?, text?, reason?}` | Yes | Defaults `451`/`4.3.0`; defers the whole message and discards staged effects. |

Example ingest-only setup: archive every message to S3 and drop, letting your app read the raw message from the event stream:

```lua
local deps = { storage = { "inbound-archive" } }

function handle(mail, corbie)
  corbie.archive:s3{
    ref = "inbound-archive",
    key = mail.received_at.yyyy .. "/" .. mail.received_at.mm .. "/" .. mail.message.ref
      .. "-" .. corbie.hash:sha256_hex(mail.envelope.rcpt):sub(1, 12) .. ".eml",
  }
  return corbie.drop{ reason = "archived for app processing" }
end
```

See [lua-recipes.md](lua-recipes.md) for spam quarantine, alias routing, DMARC spoof rejection, out-of-hours replies, classifier calls, and mailbox lookup with `corbie.http`.

## Related behavior

- Inbound DSN parameters (`RET`, `ENVID`, `NOTIFY`, `ORCPT`) are preserved across `relay` and `forward` and used for RFC 3464 DSNs for authenticated reverse paths.
- Deleting a domain also deletes its inbound route (`DELETE /v1/tenants/{slug}/domains/{domain_id}`).
- Published scripts pin declared resources: a forward destination, relay, storage integration, template, endpoint, or recipient set declared in `deps` cannot be deactivated/deleted until the script stops declaring it (`409`). Recipient sets can still be emptied; the script then sees no members.
