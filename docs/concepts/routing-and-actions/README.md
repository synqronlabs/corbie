---
title: Introduction to Routing Scripts
description: How a listener's Lua routing script decides what happens to each message, with side effects and exactly one terminal outcome.
sidebar:
  label: Routing Scripts
  order: 4
---

Once a listener accepts a message, Corbie runs that listener's **routing script**: one Lua program you write, with the message's facts as input and the platform's effects as output.

```lua
local deps = {
  storage = { "inbound-archive" },
  relay   = { "internal-mailhub" },
}

function handle(mail, corbie)
  if mail.verdicts.is_spam then
    corbie.archive:s3{ ref = "inbound-archive", key = "spam/" .. mail.message.ref .. ".eml" }
    return corbie.drop{ reason = "spam" }
  end
  return corbie.relay:smtp{ ref = "internal-mailhub" }
end
```

## The model: staged effects, one terminal

A script never sends mail or calls a service directly. Each `corbie` call **stages an intent**; after `handle` returns, Corbie validates every intent and executes them together.

1. **Side effects** (non-terminal): edit headers, add recipients, archive to S3, forward a copy. They run in the order you staged them.
2. **Terminal** (one): deliver, relay, auto-reply, drop, reject, or defer. The first terminal call wins.

If the script stages no terminal, the **listener-type default** applies: a submission listener delivers through the shared pool, and an MTA listener accepts and drops. A listener without a published script uses the same default.

```d2 title="How a routing script decides a message"
direction: down

accept: Listener accepts the message
run: "handle(mail, corbie) stages intents"
check: Corbie validates every intent
fault: Script faulted? {
  shape: diamond
}
fallback: "Fault fallback: MTA defers (451), submission delivers"
exec: Execute side effects + terminal

accept -> run -> check -> fault
fault -> fallback: Yes
fault -> exec: No
```

Because the decision is ordinary code, ordering is control flow: an `if` that returns early is the whole story, with no rule priorities to keep consistent.

## Safety by construction

- **Declared resources only.** Every relay, archive, template, forward destination, pool, endpoint, or recipient set a script names is declared once in `local deps = { … }`. Corbie checks ownership and readiness when you save and again when you publish, and refuses an undeclared name at run time.
- **Platform rules still hold.** Forwarding requires an aligned DKIM pass, inbound header edits never touch DKIM-signed headers, auto-replies keep their anti-loop safeguards, and reject or defer codes stay in range. A script cannot opt out of any of them.
- **Faults fail safe.** A runtime error, the 1 s time budget, or the 8 MiB memory limit discards the staged intents. An MTA listener then answers `451` so the sender retries and no mail is lost; a submission listener delivers through the shared pool. A failure on Corbie's side also answers `451`.
- **Revisions, not edits.** Saving creates a draft; only publishing changes what is live, and every publish is audited with a source diff. Roll back to any earlier live revision in one step.

## Explore routing scripts

- [Writing Routing Scripts](routing-scripts.md): The mail facts, the corbie effects, deps, logging, HTTP decision points, failures, and publishing.
- [Script Recipes](recipes.md): Short, copyable scripts: spam quarantine, alias tables, spoof protection, office hours, staging allowlists, and more.
- [Outbound Submission Effects](outbound-actions.md): Edit headers, add policy recipients, and deliver through shared or dedicated pools or a smarthost.
- [Inbound MTA Effects](inbound-actions.md): Archive to S3, forward with ARC and SRS, tag headers without breaking DKIM, auto-reply, relay, or defer.
- [Recipient Sets](recipient-sets.md): Keep reusable address lists for allowlists and staged migrations, and check membership with corbie.sets.
