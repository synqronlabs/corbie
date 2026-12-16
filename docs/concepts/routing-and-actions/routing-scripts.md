---
title: Writing Routing Scripts
description: Write a listener's routing in Lua 5.4 using the mail facts, the corbie effects, a deps manifest, logging, and HTTP decision points.
sidebar:
  order: 2
---

A routing script is a Lua 5.4 program that defines `handle(mail, corbie)`. Corbie calls it for every message the listener accepts:

| Listener | Calls per message | `mail.envelope` |
| --- | --- | --- |
| Submission | once | every accepted recipient (after `Bcc` merge) |
| MTA | once per accepted recipient | `mail.envelope.rcpt` is the current recipient; `mail.envelope.rcpt_to` and `mail.message.recipient_count` cover all accepted recipients routed to the same listener (same workspace) |

The script runs inside the SMTP `DATA` window, before Corbie answers, so it can reject or defer without the client ever seeing acceptance. Each call starts with fresh globals: nothing carries over between messages, and there is no clock, randomness, file, or network access other than `corbie.http`.

## Declaring resources with `deps`

Declare every resource the script can name at the top, as a literal table:

```lua
local deps = {
  forward  = { "owner-inbox" },          -- verified forwarding destinations
  relay    = { "internal-mailhub" },     -- SMTP relays
  storage  = { "inbound-archive" },      -- S3 storage integrations
  endpoint = { "risk-check" },           -- webhook endpoints, for corbie.http
  template = { "out-of-office-en" },     -- active auto-reply templates
  pool     = { "vip-outbound" },         -- dedicated IP pools, by lease ref
  sets     = { "vip-recipients" },       -- recipient sets
}
```

When you save, Corbie resolves each name in your workspace and checks it is usable: a forward destination must be verified, a template active with a DKIM-verified `From` domain, a pool leased to you on the listener's traffic class. Effects may compute a name (a table lookup, a string join), but only declared names are accepted at run time. While a published script declares a resource, that resource cannot be deactivated or deleted. A declared recipient set can still be emptied; the script then sees no members.

Dedicated pools are named by their lease's `ref`, not by a pool ID. The dashboard does not show tenants their dedicated pools yet; list your leases and their `ref` values with `GET /v1/tenants/{slug}/dedicated-ip-pools`.

## Facts (`mail`)

`mail` is read-only. The schema is `corbie/mail/v1`; fields are only ever added, and a published revision keeps the schema it was saved with.

| Field | Listener | Contents |
| --- | --- | --- |
| `mail.listener` | both | `id`, `type`, `stream`, `display_name` |
| `mail.tenant` | both | `id`, `slug` |
| `mail.message` | both | `ref`, `size_bytes`, `header_bytes`, `body_bytes`, `subject`, `message_id`, `date`, `has_8bit`, `body_type`, `is_mime`, `recipient_count` (on MTA, recipients routed to this listener) |
| `mail.envelope` | both | `mail_from`, `rcpt_to` (array; on MTA, recipients routed to this listener), `rcpt` (MTA, the current recipient) |
| `mail.sender` | both | `domain`, `local_part` of `mail_from` |
| `mail.from` | both | `address`, `domain`, `local_part` of the first mailbox in the first `From` header, `mailbox_count` (mailboxes in that header), and `count` (`From` headers) |
| `mail.headers` | both | `:get(name)`, `:all(name)`, `:count(name)`, `:names()`, case-insensitive |
| `mail.session` | both | `remote_addr`, `tls_active`, `tls_version`, `ehlo_name` |
| `mail.received_at` | both | `unix`, `yyyy`, `mm`, `dd`, `hh`, `weekday` |
| `mail.route` | MTA | `domain`, `local_part` |
| `mail.auth` | MTA | `spf`, `dkim` (with `results[].signed_headers` and `:covers(name)`), `dmarc`, `arc` |
| `mail.verdicts` | MTA | `action`, `score`, `required_score`, `is_spam`, `has_malware`, `malware_names`, `is_skipped`, `error` |
| `mail.body` | MTA, opt-in | `mail.body:text(max_bytes)` returns up to 64 KiB of the decoded `text/plain` part, or the readable text of the HTML part when there is none, and `truncated`. `mail.body:attachments()` lists up to 32 attachments (`filename`, `content_type`, `size_bytes`, `inline`) and also returns `truncated` and the attachment `count`. `mail.body:links()` returns up to 64 `urls`, 32 `hosts`, and 16 `mismatched` links whose visible text names a different domain than the one they open, with `truncated`, `url_count`, `host_count`, and `mismatched_count`. Each method returns `nil` when body access is off. A truncated result may be missing what the script looks for; see [the reference](../../reference/routing-scripts.md). |

Both listener types receive the whole message before the script runs, so the sizes and `has_8bit` describe the message as received. `body_type` is `7BIT`, `8BITMIME`, or `BINARYMIME`: the client's `BODY=` parameter, corrected to `7BIT` when a body declared `8BITMIME` has no 8-bit bytes.

`mail.auth` is Corbie's own verification result, so a script cannot forge it. Body access is off by default; turn it on per MTA listener on the dashboard's Routing script tab or with `PUT /v1/tenants/{slug}/listeners/{id}/script/body-access`. A script that uses `mail.body` cannot be published or simulated while body access is off, and body access cannot be turned off while the live script uses `mail.body`. The body is read only when your script calls a `mail.body` method, and each kind of content is read at most once per message however many recipients it has. Attachment contents are never exposed. These facts are made for passing a compact summary to your own classifier with `corbie.http`; see [Classify mail with your own model](recipes.md#classify-mail-with-your-own-model).

## Effects (`corbie`)

The effects available on each listener type are listed in [Outbound Submission Effects](outbound-actions.md) and [Inbound MTA Effects](inbound-actions.md). On both:

- `corbie.drop{ reason = "…" }` accepts the message and delivers nothing. Staged side effects still run, so "archive, then drop" works.
- `corbie.reject{ code = 550, enhanced = "5.7.1", text = "…" }` refuses with a `5xx` and discards staged side effects. On an MTA listener, a recipient that rejects in a message other recipients accept is suppressed instead: the message gets `250` and that recipient is not delivered ([Inbound Actions](inbound-actions.md)).
- `corbie.defer{ code = 451, enhanced = "4.3.0", text = "…" }` answers with a `4xx` so the sender retries later, and discards staged side effects.

Helpers that never cause an effect:

| Helper | Returns |
| --- | --- |
| `corbie.sets:contains(ref, address)`, `corbie.sets:any(ref, addresses)` | recipient-set membership (declared sets only) |
| `corbie.cidr:contains(address, cidr)` | whether an IP is in a range |
| `corbie.addr:domain(s)`, `:local(s)`, `:normalize(s)` | address parts |
| `corbie.text:slugify(s)`, `corbie.text:matches(s, pattern)` | a key-safe slug; an RE2 match |
| `corbie.hash:sha256_hex(s)` | a hex digest |
| `corbie.json:encode(t)`, `corbie.json:decode(s)` | JSON |

Header values, reject and defer text, and object keys are re-checked after the script returns: line breaks are refused and lengths are capped. HTTP request bodies are only size-capped (see [Calling your service with `corbie.http`](#calling-your-service-with-corbiehttp)).

## Logging with `corbie.log`

```lua
corbie.log("score " .. mail.verdicts.score .. " from " .. mail.sender.domain)
```

Each call adds one line (at most 8 lines of 256 bytes, line breaks escaped; after the eighth, Corbie adds one final `log limit reached` line and ignores later calls) to the message's `accepted` event on the listener's [Client Notification Stream](../webhooks-and-events/client-notification-stream.md), under `routing_decision.log`. Lines are kept even when the script faults, which is how you find out why a message took the default. Simulation shows them too. An MTA fault defers the message, so it has no `accepted` event; its log lines arrive in a `fault` event instead.

## Calling your service with `corbie.http`

A script can ask one of your **webhook endpoints** for a decision during `DATA`:

```lua
local deps = { endpoint = { "risk-check" } }

function handle(mail, corbie)
  local r = corbie.http{
    ref = "risk-check", method = "POST",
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
end
```

The URL is always the endpoint's own; the method defaults to `POST`, and the script chooses the method, query, body, and allowlisted headers. Requests are signed exactly like webhooks, so you verify them the same way ([Webhook Endpoints & Signatures](../webhooks-and-events/webhooks.md)). To call a third-party API that authenticates with a key instead, store the key on the endpoint ([Calling a third-party API](../webhooks-and-events/webhooks.md#calling-a-third-party-api)); the script never sees it. At most 2 calls each time the script runs (once per message on a submission listener, once per recipient on an MTA listener), each with a `timeout_ms` default of 100 and maximum of 800. A literal `timeout_ms` above 800 is refused when saving, publishing, or simulating; computed values are capped at 800 and by the remaining transaction budget, and the timeout actually applied is recorded as `timeout_ms` in `http_calls`. An HTTP response — including any non-2xx or 5xx status — gives `r.status`, `r.headers`, `r.body` (at most 64 KiB), and `r.json` when the body parses; only `content-type`, `retry-after`, and `x-*` response headers are visible. When no response arrives (a timeout, transport failure, or local refusal), `r` has only `duration_ms` and `error`; `error` is never an exception, and invalid header values are `r.error`, not a fault. The stable `error` values are listed in [the reference](../../reference/routing-scripts.md#corbiehttp). A failing endpoint trips a circuit breaker so it degrades to your `error` branch quickly. When one inbound message goes to several recipients on the same listener, an identical call (same endpoint, method, headers, query, and body) reaches your endpoint once and every recipient gets that answer, including failures and caller refusals; the repeats are marked `cached` in `http_calls` (only a call refused for an exhausted invocation budget is not cached). If your endpoint needs one call per recipient, include `mail.envelope.rcpt` in the body or a header. Request bodies total at most 32 KiB per run and are sent byte for byte: line breaks and other bytes are not refused or escaped. Values from the message, such as `mail.headers` or the envelope, are chosen by the sender, so build JSON bodies with `corbie.json:encode` rather than joining strings, and escape them yourself if your endpoint reads its input line by line. Your endpoint becomes part of your mail path, so prefer `corbie.defer` as the failure branch.

## Failures

| What happened | Outcome |
| --- | --- |
| Runtime error, 1 s time limit, 8 MiB memory limit, an undeclared name, an invalid argument, a second terminal | The staged effects are discarded. An MTA listener answers `451` and the sender retries, so mail is delayed rather than lost, and publishes a `fault` event with the fault, its line, and the script's log lines (at most one per revision per minute from each MTA replica). A submission listener uses the listener-type default, and the `accepted` event reports the fault and its line. |
| A non-terminal effect fails its check (a forward without an aligned DKIM pass, an edit to a signed header, a destination that stopped being usable) | That effect is skipped and reported; the terminal still runs. |
| A failure on Corbie's side | `451`; the sender retries. |

An MTA message shares one 2 s budget across all its recipients' script calls; spam scanning and authentication checks happen before it starts and never spend it. A recipient reached after the budget is spent is deferred with `451` and does not count toward quarantine. If any recipient's call defers, the whole message is deferred before any staged effect runs, so a retry never repeats a staged mail effect. A `corbie.http` call is the exception: it reaches your endpoint while the script runs, so a retry makes it again. Make your endpoint tolerate being called more than once for the same message.

After 20 faults in 5 minutes, a revision is **quarantined**: it stops running and the fault fallback applies (MTA defers, submission delivers) until the window passes. Publishing a fix lifts the quarantine immediately. Simulate before publishing: an MTA script that faults defers your inbound mail until it is fixed.

## Saving, simulating, and publishing

Scripts are kept as numbered revisions. On the dashboard, open a listener's **Routing script** tab; through the API, use `/v1/tenants/{slug}/listeners/{id}/script`:

| Step | API | Scope |
| --- | --- | --- |
| Save a draft (compiled and checked; kept even with errors, which are reported with their line, and their column when known) | `POST …/script/revisions` | `rules.write` |
| Simulate a saved revision against a message you describe, with stubbed HTTP responses | `POST …/script/revisions/{rev}/simulate` | `rules.read` |
| Publish a draft without errors | `POST …/script/revisions/{rev}/publish` | `rules.publish` |
| Roll back to a revision that was live before | `POST …/script/rollback` | `rules.publish` |
| Remove the live script, keeping its revisions | `DELETE …/script` | `rules.publish` |

Publishing takes effect within 30 seconds, and every publish or rollback that changes the live revision is recorded in the audit log with a diff. Publishing the revision that is already live changes nothing and records nothing. Removing the script returns the listener to its default: a submission listener delivers through your workspace's leased pools for the listener's stream type, or a shared pool when it leases none, and an **MTA listener drops every message it accepts**, so publish a replacement first if mail should keep flowing. The removed revision stays in the history, and rolling back to it restores it. Simulation never sends mail or calls your endpoints.

For declarative deployments, the [Terraform and OpenTofu provider](../../guides/manage-workspace-with-terraform.md) saves a draft revision for `corbie_routing_script` and publishes it only when valid; destroying the resource removes the live script.

The same loop from code saves the `corbie.http` script above, simulates it with the risk service stubbed to answer `block`, and publishes only when the draft is clean:

```ts title="TypeScript (@corbie-js/admin)"
import { readFile } from "node:fs/promises";
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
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

```go title="Go (corbie-go/admin)"
source, err := os.ReadFile("routing.lua")
if err != nil {
    return err
}
scripts := client.Workspace("acme-prod").RoutingScripts

draft, err := scripts.CreateRevision(ctx, listenerID, string(source))
if err != nil {
    return err
}
if !draft.Publishable {
    for _, d := range draft.Diagnostics {
        log.Printf("%d:%d %s", d.Line, d.Column, d.Message)
    }
    return errors.New("routing script has errors")
}

result, err := scripts.SimulateRevision(ctx, listenerID, draft.Revision, api.SimulateScriptRevisionRequest{
    Fixture: api.NewOptSimulationFixture(api.SimulationFixture{
        MailFrom: api.NewOptString("someone@unknown.example"),
        RcptTo:   []string{"support@acme.example"},
    }),
    HTTPStubs: []api.SimulationHTTPStub{{
        Endpoint: "risk-check",
        Status:   api.NewOptInt32(200),
        Body:     api.NewOptString(`{"verdict":"block"}`),
    }},
})
if err != nil {
    return err
}
if result.Terminal.Kind != api.ScriptIntentKindReject {
    return fmt.Errorf("expected reject, got %s", result.Terminal.Kind)
}

_, err = scripts.PublishRevision(ctx, listenerID, draft.Revision)
return err
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
RoutingScriptsClient script = admin.workspace("acme-prod").listeners().get(listenerId).routingScripts();

ScriptRevision draft = script.createRevision(Files.readString(Path.of("routing.lua")));
if (!draft.publishable()) {
    draft.diagnostics().forEach(d -> System.err.println(d.line() + ":" + d.column() + " " + d.message()));
    return;
}

ScriptSimulationResult result = script.simulate(draft.revision(), new SimulateScriptRevisionRequest(
        null, // a neutral fixture
        List.of(new SimulationHTTPStub("risk-check", 200, "{\"verdict\":\"block\"}", null, null)),
        null));
if (result.terminal().kind() != ScriptIntentKind.REJECT) {
    throw new IllegalStateException("expected reject, got " + result.terminal().kind());
}

script.publish(draft.revision());
```

Run the simulation step in CI to keep a script's behaviour pinned as it changes.
