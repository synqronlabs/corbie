# Mail path

How a message travels from the moment Corbie accepts it to the moment a remote server accepts it
from us. The promise to customers: `250` means the message is safe and will be delivered fast. The
promise to operators: more IPs and more pools mean more delivery capacity, with nothing else to
change.

The design has one rule for each side of the `250`:

- **Before `250`, the accepting service does all the work.** It may read cached configuration and
  write whatever it needs. Latency here is acceptable.
- **After `250`, nothing stands between the queue and the machine that sends.** Edge agents pull
  finished messages straight from durable per-pool queues and deliver them from their own IPs.

## Overview

```text
                       compute (Kubernetes, stateless)                            edge agents (where IPs live)
client --587--> submission --+  1. cached reads, routing script, suppression
internet --25--> mta --------+  2. choose pool, sign, build per-recipient headers
                             +  3. put message ----------> SPOOL (JetStream object store)
                             +  4. publish tasks ---------> EGRESS_<pool> (one stream per pool)
                             +  5. reply 250
                                                           EGRESS_<pool A> --pull--> corbie edge (IPs a1, a2) --25--> remote MX
                                                                           --pull--> corbie edge (IP a3, b1)  --25--> remote MX
                                                           EGRESS_<pool B> --pull--> corbie edge (IP a3, b1)
                                                           OUTCOMES <----------publish--- every edge agent
                       outcomes service: ledger, DSNs, suppressions, reputation
```

## Placement

- **Compute** runs in Kubernetes: `mta`, `submission`, `archive`, `outcomes`, `feedback`,
  `ledgerwriter`, `rawmessage`, `natscallout`, `scheduler`, and the control plane.
- **The bus is its own Kubernetes cluster.** Edge agents and client SDKs connect to it from the
  internet, and the spool is I/O-bound in a way application nodes are not. It holds the `SPOOL`
  bucket, the `EGRESS_<pool>` streams, and the compute accounts. Compute reaches it over a private
  link.

**Accounts and leafnodes do different jobs, and the design uses both.** An account is the isolation
unit *inside* one server: it owns its streams, consumers, key-value buckets, and object stores, and
nothing crosses it without an explicit export. A leafnode joins a *server* to another account, which
is what the client tier is.

- **Edge agents are users in the bus account**, not an account of their own. JetStream is
  account-scoped: an agent in a separate account could not pull the `EGRESS_<pool>` consumers or read
  `SPOOL`, because a pull consumer's API, message, and acknowledgement subjects all live in the
  stream's account. Their isolation is per-agent permissions, computed by the auth callout at
  connect and narrowed to their pools' consumers, `SPOOL`, their own key-value keys, and `OUTCOMES`.
- **Compute services are users in the same account**, with the per-service subject permissions the
  deployment already has today.
- **The client tier stays a leafnode with its own accounts and its own JetStream domain.** Browsers
  are the untrusted audience, so they get a separate server, separate accounts, and a mirror of
  `CLIENT_NOTIFY`; their pulls and acknowledgements never touch the bus. That is what bounds what a
  stolen credential can do, and it is why the tier is not simply another account.
- **The per-listener consumers live on the tier, beside the mirror they read.** With
  `nats_client_tier` configured, the control plane creates `notify-<listener>` on the tier's
  `CLIENT_NOTIFY` mirror with its own tier identity when a listener's notifications are enabled.
  Postgres decides which consumers exist: at start and every minute after, a convergence pass
  ensures the consumer of every enabled listener on the tier, removes the consumer of any listener
  that no longer exists, and removes any `notify-*` consumer from the hub, where no client can reach
  it. The hub then holds only the consumers services read. A disabled listener keeps its consumer,
  and with it its acknowledgement floor, on the server where the consumer already is.
- **Without a client tier**, the per-listener consumers stay on the hub's `CLIENT_NOTIFY`. The same
  convergence pass ensures and removes them there, and there is no hub sweep. The shipped hub has no
  WebSocket listener and its callout admits only edge agents, so no listener client can read them:
  a deployment that serves client notifications needs the tier.
- **Adding a tier to a deployment** moves the consumers, not their floors. The pass creates a tier
  consumer only for an enabled listener, and that consumer starts at the beginning of the mirror's
  retention. A disabled listener whose consumer is only on the hub loses it to the hub sweep, so
  re-enabling it creates a new tier consumer with no floor carried over.
- **Edge agents** run outside Kubernetes, on the machines that hold sending IPs.

The hop to the bus is on the accept path: every spool write and every task publication crosses it,
and `250` waits for the acknowledgement. Keep compute and the bus in one region, alert on publish
round-trip time, and answer `451` rather than `250` while the bus is unreachable.

## Services

Each service does one thing.

| Service | Its one job |
| --- | --- |
| `mta` | Accept inbound mail and turn it into a stored message plus tasks |
| `submission` | The same, for authenticated clients, over SMTP or HTTPS |
| `edge` | Deliver its pools' tasks from its own IPs, to recipients' MX hosts and to workspace smarthosts, as fast as warmup and throttles allow |
| `outcomes` | Turn delivery results into ledger entries, DSNs, suppressions, and reputation |
| `archive` | Copy messages to workspace buckets |
| `feedback` | Inbound DSN and ARF reports and one-click unsubscribe requests |
| `controlplane` | Configuration, the API, pools, holds, the IP inventory, and the smarthost credentials agents fetch |

Client notifications are a publisher library, not a service: `mta` and `submission` publish the
accepted event, `outcomes` publishes delivery status, and the client tier fans them out. The
`webhooks` service reads one consumer per webhook subscription, `hook-<subscription>` on the hub,
and POSTs each event the subscription selected to its endpoint; it acknowledges the others without
sending them. Postgres decides which of these consumers exist, as for `notify-<listener>`: the
control plane's convergence pass creates a missing one, starting at the subscription's creation
time so no event is missed, and removes one whose subscription is gone, including every
subscription of a deleted listener. The service is off the mail path: nothing waits on it, and an
endpoint that is down only grows its consumer's backlog, which the stream's 24-hour retention
bounds.

HTTPS submission (`POST /v1/messages` on port 443) is not a second accept path. Each request is
relayed as one SMTP session to the same `submission` server over an in-memory connection that
reports the HTTP client's address, so source admission, authentication, the routing script, and
every step below apply unchanged; the request is answered `202` only after the final `250`. A body
that ends early abandons the session inside `DATA`, so nothing partial is accepted.

Behind a proxy that passes TLS through, such as one that routes port 443 by SNI, both submission
listeners can take the client's address from a PROXY protocol header instead
(`smtp_submission.proxy_protocol`). Only the trusted proxies may connect then, and each connection
must open with a header, so no client can name its own address to get past source limits.

## Accepting a message

`mta` and `submission` accept in this order:

1. **Stream `DATA` to local scratch.** The body goes to a file on the pod's own scratch volume as it
   arrives, so a message is never held whole in memory.
2. **Decide.** Routing script, Rspamd where enabled, suppression, the workspace's holds (`access`,
   `outbound`), and rate limits, all from the existing in-memory caches backed by Postgres.
3. **Choose the pool** for each outbound task: the workspace's dedicated pool if it leases one,
   otherwise a shared pool for the message's stream type (transactional, marketing, system, or
   relay for a task to a workspace smarthost),
   spreading recipients across eligible pools by weighted hash. A pool's weight there is its
   effective weight: its stored weight times the average warmth of its active IPs, never below 5%
   of the stored weight. An IP's warmth is its daily cap today over its pool's final warmup cap; an
   IP in a pool without warmup steps is warm. So a pool of young IPs takes a small share that grows as they warm,
   and an operator sets only the weight a fully warm pool should have. An eligible pool is `active` and
   holds at least one `active` IP. By default a workspace's mail never leaves its leased pools:
   when it leases pools for the stream type and none is eligible, the message is refused with a
   temporary failure (`451`), and the sender retries. The one exception is a routing script's
   explicit `corbie.deliver:shared()`, which sends from the shared pools whatever the workspace
   leases (decided with the operator on 2026-12-12, #105).
4. **Sign and prepare.** Compute the body hash once from the scratch file. For each task, build the
   header block that differs per recipient: the bounce address carrying the feedback token, the
   one-click unsubscribe headers, and the DKIM signature covering them (RFC 8058 requires that
   coverage). Forwarded mail gets ARC headers and an SRS envelope sender. The feedback and SRS
   references are written to Postgres here.
5. **Store the message** once in the spool: the scratch file with the headers shared by all
   recipients. A routing script's header edits and `mta`'s Authentication-Results line are part of
   the stored copy, not the header block, because an edit can remove or rewrite a header. Tasks
   whose copies are byte-identical share one object; a transaction whose recipient contexts edit
   differently, or that reaches several workspaces, stores one object per distinct copy, each under
   its own message ID.
6. **Publish the tasks** to the chosen pools' streams, asynchronously, and wait for all
   acknowledgements together.
7. **Reply `250`**, then delete the scratch file.

Rules:

- `250` is sent only after the spool write and every task publication are acknowledged. Any failure
  before that is a temporary error, and the client retries.
- **A held workspace queues nothing.** An `access` hold is refused at `MAIL` with `550 5.7.1` in both
  services and at `RCPT` in `mta`. An `outbound` hold is refused at `MAIL` with `451 4.7.1` in
  `submission`, while `mta` keeps accepting inbound mail but publishes no outbound task for that
  workspace. Suppressing at acceptance is what makes a release take effect on the next message
  instead of after a backlog.
- **Inbound mail for an `outbound`-held workspace is stored, not forwarded.** `mta` accepts it,
  `archive` keeps it, no outbound task is published, the task is recorded as created and suppressed
  with the hold as its reason (`outbound_hold`, or `access_hold` where an edge agent catches an
  `access` hold), and the workspace's owners are told once. No DSN goes to the external sender: a
  billing problem must not become a reputation problem.
- **A suppressed recipient queues nothing.** The accept path looks up every outbound recipient in
  one batch before `250`; a suppressed task is recorded as created and suppressed with no usage
  units, and is not published. The edge checks suppression again before every attempt, which closes
  the window after acceptance.
- Each pod has a scratch size limit and a session cap, and answers `421` to new sessions when either
  runs out, rather than failing a transfer midway.
- **A backend failure is never read as a negative answer.** A reverse path with no verified,
  sending-enabled domain gets no feedback token, but a failed domain lookup fails acceptance (`451`), so the
  client retries instead of the message going out without its token. A feedback or SRS return
  address whose reference lookup fails is answered `451`, not refused or routed as ordinary mail. A
  rate limiter that cannot answer is logged as an outage (`rate_limiter_unavailable` in `mta`,
  `source_abuse_backend_error` in `submission`) with its error, apart from a source over its quota;
  either way the client sees only a generic temporary reply.
- Messages Corbie generates (auto-replies, DSNs, SRS returns) take the same path: build, sign, store,
  publish.
- Effects that are not outbound SMTP (archive, notifications) are tasks on their own streams,
  published in step 6 and served by their own services.

## The spool

- A JetStream object store bucket, `SPOOL`, written once per message by `mta` or `submission` and read
  by `edge`, `archive`, `rawmessage`, and the hosted scanner.
- Keys are generated by Corbie, never from request input:
  `<tenant_id>/<yyyy-mm-dd>/<message_id>`.
- **The object is the message with the headers shared by every recipient.** Per-recipient headers
  (the `Message-ID`, the bounce address carrying the feedback token, the one-click unsubscribe
  headers, and the DKIM signature covering them) travel in the task. Anything that must show the
  message as delivered — the `.eml` download, the archive, the hosted scanner — therefore needs the
  task's header block as well as the object, so the task carries it and the outcome event restates
  it. This is the spool content contract.
- **Retention and bytes are separate budgets, and both are pinned.** Retention is at least the maximum
  task lifetime plus the raw-message download window plus a day of margin, because object chunks
  expire individually and a late retry must never read a partially expired object. The default is 96
  hours: a 24 hour task lifetime, the 25 hour raw-message download token, and a day of margin. The
  hosted scanner reads the spool when it consumes `OUTCOMES`, so its backlog must stay inside that
  window; an object that expired before the scan is a lost sample. `MaxBytes` is capped so that a
  lost replica can be rebuilt from its peers inside the recovery target: rebuild copy time, not
  disk, is what bounds the spool. Size from `accepted messages/day × average size × retention days`,
  multiplied by the stream replica count.
- **Metadata lookups go to the stream leader.** Readers use the stream's leader-routed
  `STREAM.MSG.GET` API for object metadata, not direct get. A direct-get request can be answered by
  a non-leader replica from its local store; while a large object is replicating, a lagging
  follower can report a freshly written object as missing.
- **Storage latency bounds large messages.** An object is written as sequential 128 KiB chunk
  commits, so a 100 MiB message is roughly 800 synchronous commits before `250`. Network block
  storage at a few thousand IOPS (gp3's baseline) turns that into a queue at volume; node-local
  NVMe does not. The hosted environments start on network block storage (an OCI block volume on
  staging, gp3 on production), which is enough at launch volume, and move JetStream to node-local
  NVMe when accept latency for large messages or sustained write IOPS says so. The chunk size is
  the knob if the commit count ever dominates.
- **Bodies are encrypted at rest on the bus and edge hosts.** Network block storage uses the
  provider's volume encryption; a node-local disk needs LUKS or equivalent on the data directory,
  because it has none and every workspace's mail passes across it. Edge agents keep in-flight
  copies on a tmpfs, never on disk.
- `rawmessage` authorizes a download and streams the object.
- No cleaner service exists: expired objects leave through the bucket's maximum age, including an
  object written before a publish that then failed.
- One bucket serves every pool. It cannot be split per pool while the pool is chosen per task,
  because one message's recipients can hash to several pools; throughput grows by adding bus nodes,
  not by splitting the bucket.

## Pools and queues

- **A pool is one stream**, `EGRESS_<pool_id>`, with work-queue retention: a task is removed when it
  is acknowledged, so the stream holds only the backlog.
- **Each pool has one durable pull consumer**, shared by every edge agent that holds an IP in the
  pool. JetStream gives each task to exactly one agent.
- **A pool is one provider's IP family.** Providers block port 25 and reputation attaches to an IP
  family, so an operator runs one pool per provider and stream type. Two providers' pools can serve
  one stream type at the same time; that overlap is how capacity moves between providers.
- **Pool eligibility carries a weight.** Recipients are spread across the eligible pools for their
  stream type by a weighted hash, so a new pool takes a small share and ramps up while its IPs warm.
  A uniform hash would hand a brand-new pool an equal share on its first day.
- **Streams and consumers are reconciled, never created inline.** Postgres holds the intent; a
  scheduler job converges each pool's stream and consumer and leaves the pool `provisioning` until
  they exist. Creating them inside the API call would be a dual write across two clusters.
- **The control plane owns the outcome, operators never touch NATS.** Retiring a drained pool deletes
  its stream and consumer through the same reconciliation.
- **Scaling.** In a NATS cluster each stream has its own leader, so more pools spread queues across
  servers, and more bus nodes give them room. A single pool too busy for one stream leader is split
  into two pools.
- **Draining.** A pool can lose its last IP only when its stream is empty, or through an explicit
  operator action that republishes its backlog to another pool.
- **A full stream rejects at acceptance.** Each stream has a byte budget; when it is reached, task
  publication fails and the accept path answers `451`. Watch backlog against budget per pool. The
  stream profile reserves one egress budget that every pool shares equally (8 shares by default),
  so the file store's total is fixed however pools come and go; a pool past the last share is
  refused until one is retired.

## Edge agents

`corbie edge` runs on each machine that holds sending IPs, as a systemd service from one static
binary. It depends on NATS only.

- **Enrollment.** `corbie edge enroll <token>` exchanges a single-use token for the agent's own
  credentials: an nkey seed, kept in a file on the agent's data directory (`edge.nats.seed_file`)
  that the agent refuses to start with when others can read it. Credentials rotate and revoke
  through the API. Revoking one disconnects the agent and leaves its IPs in their pools, so an
  operator drains the host first.
- **Connection.** One TLS connection to NATS as a user in the bus account. The auth callout computes
  the agent's permissions at connect time: pull from the consumers of the pools its IPs belong to,
  read `SPOOL`, read its own configuration, and publish outcomes and reports under its own agent ID.
  When its set of pools changes, the control plane bumps its configuration generation and the agent
  reconnects. The callout is therefore the delivery fleet's authentication gate: an outage refuses
  new connections and reconnects while established agents keep delivering.
- **Configuration** comes from two key-value buckets written by the control plane and watched by the
  agent: one entry for the agent itself (its IPs, each IP's pool, status, its pool's warmup steps and
  its warmup start, the last reported sent count for today, and a generation number that tells it to reconnect),
  and one key per held workspace (`holds.<tenant_id>`). A hold change is therefore one write, not one
  per agent, and the held set stays small. The agent caches both on disk and keeps working if compute
  is down.
  The buckets are `EDGE_AGENTS` (`agents.<agent_id>.config`) and `EDGE_HOLDS`; suppression is a
  third, `SUPPRESSION`.
- **One fetch loop per pool** it holds IPs in. A loop sends only from that pool's IPs and fetches only
  as many tasks as those IPs' warmup allowance, per-destination throttles, and free capacity
  permit. Machine-wide resources (CPU, file descriptors, connections) have their own caps, so one
  busy pool cannot starve another on the same machine. A loop whose last fetch found nothing
  reserves one delivery slot for the next fetch rather than one per task its IPs may send, so idle
  pools cannot hold every slot between them. A pool configured with no IP on this agent logs a warning and its
  loop stops until the configuration changes.
- **Delivering a task.** Read the message from `SPOOL`, resolve MX, open or reuse a connection from
  the chosen IP with raven, apply TLS requirements (STARTTLS, `REQUIRETLS`, MTA-STS, DANE), and
  stream the task's header block followed by the stored message. Send in-progress acknowledgements
  during long transfers.
- **MTA-STS lookups follow RFC 8461 section 5.1.** A fetched policy is refetched at most daily but
  stays valid for its whole `max_age`: when a refresh fails (a DNS error, an HTTPS failure, a bad
  policy document) or the `_mta-sts` record disappears, the agent keeps applying the cached policy,
  logs a warning, and asks again after five minutes, so an `enforce` policy it knows is never
  silently downgraded. A domain with no `_mta-sts` record (NXDOMAIN, no record, or not exactly one
  valid `v=STSv1` record) has no policy. When the lookup fails and no unexpired policy is cached,
  the agent logs a warning with the recipient domain and delivers as though the domain published no
  policy, as the RFC requires; it does not defer, since deferring would let whoever can break the
  policy fetch delay mail without making it safer. The cache is in memory, so an agent restart
  forgets it.
- **Results.** Publish one outcome event per task, then acknowledge it. On a temporary failure,
  negatively acknowledge it with the delay from the retry policy (or the delay the remote server
  asked for). A task past its maximum lifetime becomes a terminal failure. The outcome records
  whether the sending session used TLS, and for a suppressed task how many feedback signals recorded
  the suppression.
- **Suppression is checked again before every attempt.** The accept path checked it when the message
  was accepted; before each attempt the agent looks up `suppress.g.<sha256>` and
  `suppress.t.<tenant_id>.<sha256>` in the key-value bucket. Postgres stays authoritative and a
  scheduler job reconciles drift. This closes the window where a recipient is suppressed after
  acceptance or while a task waits out a retry delay.
- **Held workspaces.** A task for a workspace under an `access` or `outbound` hold is acknowledged as
  suppressed with the hold as its reason, not sent, and not retried. Nothing is queued for a held
  workspace at acceptance, so this only catches tasks published in the seconds before the hold.
  Negatively acknowledging them instead would burn the delivery count, raise terminal-failure DSNs
  for mail that was never attempted, and deliver a backlog the moment the hold lifts.
- **Reports.** Every minute, and when anything changes: its IPs (bind and public address), FCrDNS
  results (or that the resolver could not answer), capacity, version, and each IP's sent count for
  today.
- **Holds no platform credentials.** No database access, no DKIM keys, no API tokens, and no stored
  workspace credentials: a smarthost's credentials are fetched for one delivery and discarded
  ("Smarthost relays"). It does read stored messages for every workspace and keeps a connection to
  the bus, so an edge host is inside the trust boundary: the fleet is operator-run on providers we
  pay for, hosts are drained and decommissioned by an operator, and no third party gets access to
  one.

### Agent permissions

The auth callout mints one JWT per agent at connect time, scoped to the pools that agent's IPs are in.
Permission is deny by default: the table is the whole grant, and everything else is refused.

| The agent may | Subject space |
| --- | --- |
| Pull and acknowledge its pools' tasks | consumer message-next and consumer info on `EGRESS_<pool>` for that pool's durable, and publish to its acknowledgement space |
| Read the spool | create, pull from, look up, and delete ordered ephemeral consumers on the object store stream, filtered to its chunk subjects; leader-routed message get for object metadata; direct get of object metadata, retained while agents on older binaries roll forward; and stream info for it |
| Watch its own configuration | the same ordered consumers on the agent key-value stream, filtered to `agents.<agent_id>.>`, and direct get of its own keys |
| Watch held workspaces | the same on the hold key-value stream, filtered to `holds.>` |
| Read suppression before an attempt | message-get on the suppression key-value stream |
| Publish results | the `OUTCOMES` stream on `outcomes.<agent_id>`, and `EDGE_REPORTS` on `edge.reports.<agent_id>` |
| Fetch a smarthost credential | request on `relay.credentials.<agent_id>`, answered by the control plane |
| Use its inbox | `_INBOX.corbie.edge.<agent_id>.>` |

It may not create, update, delete, or purge a stream, create a consumer outside those four streams, read
another pool's consumer or acknowledgements, read another agent's configuration, write to the spool,
or touch the control plane's streams and buckets.

Two consequences to keep in mind rather than discover:

- **Spool reads need consumer-create on the object store stream.** The client library reads an object
  through an ordered ephemeral consumer, so an agent necessarily holds consumer-create there. It can
  therefore read any object in the bucket — the same reach the trust-boundary decision above already
  accepts. A plain read subscription would be a narrower grant but cannot replay chunks that already
  exist, so this is a property of the object store, not a shortcut.
- **The hub must send a nonce.** An agent proves its identity by signing the server's nonce with its
  nkey, whose public key is its `credential_ref`. A server sends one only when it has an nkey user
  configured, and the configuration file cannot ask for one otherwise, so the hub configures a
  placeholder nkey user whose seed is discarded and whose permissions deny everything. Hub services
  keep configured identities, listed as the callout's `auth_users`; the callout sees only agents.
- **The exact subjects are pinned by a test, not by this table.** The client library chooses some of
  them internally, including the consumer-create form and its filter, and that has changed between
  versions. An integration test connects as an agent and asserts every allowed operation succeeds and a named list
  of denied ones fails.

### The agent-to-pool relationship

```text
IP --belongs to exactly one--> agent   (the machine it is attached to)
IP --belongs to exactly one--> pool    (the operator's choice)

agent pulls pool P  <=>  the agent holds at least one IP in P   (derived, never configured)
```

Agents and pools are many-to-many, but nobody configures that: it follows from each IP's machine
and pool.

## Warmup and throttling

All of it lives in the edge agent that holds the IP, which is the only process sending from that IP.

Decided with the operator on 2026-12-13: warmup belongs to the pool, and an IP has only a start date.

- **Warmup steps** are the pool's: a list of (day, daily cap) steps, day 1 first, days increasing,
  caps never falling. Each of the pool's IPs sends at most a step's cap a day from that day of its
  warmup until the next step, and the cap is spent as a rate across the day with a bounded burst,
  never as a lump. Past the last step the last cap holds, so it is the most an IP in the pool ever
  sends a day. A pool without steps sends without a cap, and a relay pool has none. Changing a
  pool's steps reaches its agents with the next configuration sweep, within a minute.
- **The warmup start** is day 1 of an IP's warmup: the first time it becomes active in its pool, so
  days spent waiting for its PTR check do not count. An operator adding an IP that is already warm
  gives an earlier start. Leaving the pool clears it, so a new pool starts a new ramp.
- **Idle IPs.** An IP in a pool with steps that has neither started its warmup nor sent for 30 days
  starts the ramp again from day 1. The scheduler's hourly `warmup-restart` scan sets its start to
  now; the control plane derives each IP's last send from the agent's reports.
- **Counting.** The agent counts sends per IP per day in memory and writes the counts to a local
  file every few seconds. A new or rebuilt agent seeds today's counts from the per-IP count the
  control plane last recorded.
- **Per-destination throttling** by domain, MX host, and IP plus domain, as in mxRaven, plus an
  automatic pause of one IP for one destination when its 421 and 4.7.x replies cross a threshold.
- **Warmup is backpressure.** An agent whose IPs are young fetches fewer tasks; other agents on the
  same pool take the rest. When every IP in a pool reaches its cap, the pool's backlog grows, which
  is a metric and an alert. The fix is more IPs in that pool.

## IP inventory

| Fact | Owner |
| --- | --- |
| Which IPs exist, on which agent, bind and public address, PTR, FCrDNS result, sent counts | Reported by the agent |
| Pool membership and weight, `active` or `paused`, the pool's warmup steps, an already warm IP's warmup start, dedicated leases | Operator, through the API |
| VMs, IPs, and PTR records at providers | OpenTofu, or the provider console for retained machines; edge hosts are converged by Ansible |

Schema (core):

| Table | Columns |
| --- | --- |
| `edge_agents` | id, name, status (`enrolling`, `active`, `revoked`), enrollment token hash and expiry, credential reference, version, configuration generation, last seen |
| `ip_addresses` | public IP, bind IP, agent, PTR hostname, FCrDNS checked at, pool, status (`provisioning`, `active`, `paused`), pause reason, warmup started at, last sent at, today's sent count and its date (both reported) |
| `ip_pools` | name, stream type, status (`provisioning`, `active`, `paused`, `draining`), weight, warmup steps (day, daily cap) |
| `dedicated_ip_leases` | workspace, pool |

Rules:

- An IP reported for the first time is `provisioning` with no pool.
- An IP can become `active` only while its PTR equals its hostname and the hostname resolves back to
  it. A failed recheck pauses it and raises an alert. A recheck fails only on a definitive answer: no
  PTR record, no address record for the name, or an address record that does not match. When the
  agent's resolver cannot answer (a timeout, `SERVFAIL`), the agent logs it, reports the check as
  indeterminate, and checks again at its next report; the control plane keeps the IP's recorded
  check and status.
- An agent is enrolled with a single-use token; rotating or revoking its credentials is an API
  operation. An operator drains a host by removing its IPs from their pools, waiting for the backlog
  to clear, then revoking the agent.
- A pool is dedicated when it has a lease; there is no separate pool type.
- Reputation is measured, not stored: per-IP deferral and bounce rates by destination from the
  ledger, the automatic per-destination pauses above, and a daily blocklist check of every sending
  IP by the scheduler. Workspace reputation (`tenant_reputation_states`) is separate and unchanged.

## Outcomes

Edge agents publish one outcome per attempt to the `OUTCOMES`
stream before they acknowledge the task, and know nothing about what happens next. An outcome
carries the spool key, size and digest, the envelope, and the task's per-recipient header block, so
a consumer that runs after the task was acknowledged still sees the message as it was delivered.
It also carries the delivery core's reason for the result, whether the sender started delivery,
and the task's inbound failure context, which decides whether a failure earns a local DSN; its ID
derives from the task and the attempt, so a republished attempt is stored once.
The agent hashes the bytes it sends, the header block followed by the object, and the outcome
carries that hash; it is the ledger's `rendered_eml_sha256`, which learning submissions are matched
against. Acceptance records no rendered hash, because no single stored object is the message as
delivered. The
`outcomes` service consumes it and writes ledger events, generates DSNs for terminal failures
(through the normal accept path, on the system pool), and updates suppression and reputation. Other
consumers, such as the hosted product's outbound scanner, subscribe to the same stream.

## Smarthost relays

Every outbound SMTP connection leaves from an edge agent, so delivery to a workspace's smarthost is a
pool task like any other, with a smarthost target. Decided with the operator on 2026-11-30, replacing
a `relay` service in compute that could not send from a dedicated pool's IPs.

- **Which pool.** A relay the routing script binds to a dedicated pool goes to that pool, once accept
  has verified the lease. Any other relay goes to a pool of the `relay` stream type, chosen by the same
  weighted hash. Relay traffic is exempt from warmup, because smarthosts judge the relay's
  credentials and not the sending IP's reputation (decided with the operator on 2026-12-12, #104).
  A relay pool has no warmup steps, so its IPs send without a cap. A relay task on a dedicated pool waits for an IP like the pool's other
  tasks, so the pool's pacing still spaces its fetches, but its send is refunded when the delivery
  ends: it does not count against the IP's daily cap.
- **The grant.** At acceptance, accept puts a grant in each relay task: the workspace, the relay
  reference, the task ID, and an expiry at the task's deadline, signed with the platform key ring.
  It is the only way to a credential, so an agent can fetch one only for a task it holds.
- **The fetch.** Before it sends, the agent requests the smarthost's host, port, and credentials on
  `relay.credentials.<agent_id>`, carrying the grant and the pool it fetched the task from. The control
  plane answers only for a valid, unexpired grant, a relay that is active, and an agent holding an IP
  in that pool, where the pool is the workspace's dedicated pool or a relay pool. The control plane's
  bus grant lets it publish those answers to the edge inbox prefix (`_INBOX.corbie.edge.>`). It reads the
  credentials from OpenBao. The agent uses them for that delivery and keeps them nowhere. A relay
  the workspace turned off fails the task, as it always has; any other refusal, or a fetch with no
  answer, defers it, so another attempt, perhaps from another agent, can be answered.
- Relays usually listen on 587 or 465, which providers do not block, and are delivered with TLS when
  the smarthost offers it.

## Inbound

MX and submission records point at compute's public address, separate from sending IPs, so changing
sending IPs never touches MX records. Providers restrict outbound port 25; inbound is generally open,
but confirm it for each compute provider.

Changing sending IPs does touch SPF. Every workspace's domain authorises Corbie through the `_spf`
DNS projection (per-IP and /22 or /24 membership records, answered dynamically by CoreDNS), so a
source move adds the new set and removes the old one inside the record TTL — never a single
swap. DKIM keys live in OpenBao and do not move with the IPs.

## Operator experience

1. Buy a VM and IPs and set their PTR records.
2. On the VM: `corbie edge enroll <token>`. The agent reports the sending addresses its
   configuration declares (`edge.binds`) and checks their FCrDNS.
3. In the dashboard or CLI: create a pool with warmup steps or pick one, add the discovered IPs,
   and activate them. Each IP's warmup starts when it becomes active.

The agent starts pulling that pool. Moving an IP to another pool is a change of its pool field.

**Moving providers** is the same sequence at a second provider, run alongside the first: create a
new pool for the stream type, with warmup steps, and add its fresh IPs. The pool's share grows on
its own as its IPs warm, because its effective weight follows their warmth; lower the old pool's
weight when the new one should take over. Warm sending traffic is not portable at all — a new provider means
new IPs and a new ramp — so compute and sending-IP moves are separate operations. Compute can move on
its own, because no IP lives in compute.

## Durability and delivery guarantees

- Delivery is at least once. A task leaves its stream only when acknowledged; an agent that dies
  mid-task leaves it to be redelivered to another agent after the acknowledgement deadline.
- On a single bus node, JetStream must sync every write to disk, so that `250` means the message
  survives a crash. With three replicas, replication provides durability.
- Losing a node loses one replica and JetStream copies a replacement from a peer. That copy is what
  bounds the spool's byte budget, so node replacement is one host at a time, waiting for a healthy
  replica count, and no node that runs JetStream is preemptible.

## Changed from mxRaven

- **Signing happens once per task, at acceptance.** mxRaven signed on every delivery attempt, minting
  a new feedback token each time, and prepended the `X-Corbie-Feedback-ID` header and, on marketing
  mail, the one-click unsubscribe headers after the DKIM signature, which therefore did not cover
  them. The signature now covers both.
- **A pause is retryable, not permanent.** `submission` answers `451 4.7.1` for an `outbound` hold
  instead of the old `554`, so a short pause does not force the customer's queue to bounce mail.
- **Holds are suppressed at acceptance.** mxRaven published the task and dropped it at egress; nothing
  is queued for a held workspace now, and a task caught by a hold is acknowledged rather than
  redelivered.
- **Suppression is re-checked before every attempt** through a key-value projection instead of a
  database read per attempt.
- **Warmup is the pool's steps** with an intra-day rate, not per-IP rate parameters and burst settings.
- **The spool is a JetStream object store on the bus**, not a shared SeaweedFS filesystem, and
  one message is stored once instead of once per recipient.
- **Pool choice is weighted**, so capacity can move between providers gradually.

## Removed from mxRaven

- The shared spool filesystem, its SeaweedFS CSI volume, and `spoolcleaner`.
- Egress running in the cluster with host networking, per-pool egress Deployments, `owned_pools`,
  and `source_bindings`.
- Per-attempt database reads during delivery.
- Per-IP warmup parameters, burst settings, per-IP `max_concurrency`, `reputation_score`,
  `pool_type`, and `ip_pool_lifecycle`.

## To verify before relying on it

1. Object store throughput for 100 MiB messages (the configured maximum), written and read
   concurrently, and the accept latency of ~800 chunk commits on each environment's storage.
2. Time from `250` to the remote server's reply, with an edge agent pulling over the internet in the
   same region as compute.
3. Two agents on one pool with different warmup states: fetch shares follow their allowances, and an
   IP spends its daily cap as a rate rather than a burst.
4. Negative acknowledgements delayed by hours: tasks survive a bus restart and redeliver on time.
5. Rebuild time for one lost replica at the intended spool byte budget.
6. Auth callout permissions for an agent holding IPs in two pools, reconnection when its generation
   changes, and a denied read outside its own pools.
7. Accept-time cost of per-recipient DKIM signatures at the 100-recipient ceiling.
8. Inbound port 25 on each candidate compute provider.
9. Key-value lookup latency for suppression before an attempt, at the expected suppression count.
10. Weighted pool shares: a new pool at 5% takes about 5%, and a release takes effect on the next
    attempt.
