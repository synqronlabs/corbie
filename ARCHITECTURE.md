# Architecture

Corbie is a multi-workspace email platform: inbound and submission SMTP, scriptable routing, and
outbound delivery, configured through one control-plane API. This document is the map of the code.
It says where things live, which way dependencies point, and why. When the code and this document
disagree, one of them is a bug.

This repository is Corbie's open core. Corbie Cloud, the hosted product, is built on it in a
separate private repository and extends it only through the extension points below; "cloud" in
this document means that product.

## Repository layout

This repository is the Go module `corbie.sh`, licensed AGPL-3.0. Its packages are at the root (the
service table and "Packages" below say what each holds); `docs/` is the user documentation,
`openapi/` the control-plane contract, `deploy/` the Kubernetes base and local overlay, and
`legal/` the contributor license agreements.

Core changes land here first. Corbie Cloud's private repository mirrors this one as `core/`,
updated only by a pull request that copies a commit of this repository, and builds `corbie-cloud`
against that copy with a `replace corbie.sh => ../core` directive.

The core module path is the product's own domain, as with `tailscale.com`, so imports never depend
on where the repository is hosted. From launch on, `https://corbie.sh/?go-get=1` must serve a
`go-import` meta tag pointing at the public repository; the marketing site owns that tag and must
keep serving it. The dashboard lives at `app.corbie.sh` and plays no part in module resolution.
The cloud module stays private and keeps a hosting path.

The module boundary is the open-core boundary, and the compiler enforces it: `core` cannot import
`cloud`. Nothing in core names Paddle, plans, prices, or invoices.

## Services

Every service is a subcommand of one binary. Core builds `corbie`; cloud builds `corbie-cloud`,
which contains every core subcommand plus the cloud ones. `build/Dockerfile` builds the `corbie`
image from this repository alone (Corbie Cloud's own `build/Dockerfile` builds `corbie-cloud`), and Kubernetes runs one image with different arguments. `corbie version` prints the build version.

| Subcommand | Package | Does |
| --- | --- | --- |
| `corbie controlplane` | `controlplane/server` | The HTTP API and every authoritative configuration write. Sole token issuer. |
| `corbie mta` | `service/mta` | Public inbound SMTP on port 25. Resolves each recipient to a workspace route, runs its routing script, and accepts the result through `accept`. |
| `corbie submission` | `service/submission` | Authenticated SMTP submission on port 587. Authenticates the client to one workspace listener, runs its routing script, and accepts the result through `accept`. Also takes a raw message over HTTPS on port 443 (`POST /v1/messages`), which it submits as an SMTP session over an in-memory connection. |
| `corbie edge` | `service/edge` | Runs on machines that hold sending IPs, outside the cluster. Pulls its pools' tasks from NATS and delivers them from its own IPs, to remote MX hosts and to workspace smarthosts, within warmup and throttles. Holds no platform credentials, and fetches a smarthost's for one delivery from the control plane. |
| `corbie outcomes` | `service/outcomes` | Turns delivery outcomes into ledger events, DSNs, and suppressions. |
| `corbie archive` | `service/archive` | Copies accepted messages from the spool to workspace object storage. |
| `corbie feedback` | `service/feedback` | Ingests DSN and ARF reports and one-click unsubscribes; applies suppression. |
| `corbie ledgerwriter` | `service/ledgerwriter` | Persists mail ledger events into ClickHouse. |
| `corbie rawmessage` | `service/rawmessage` | Authorizes raw `.eml` downloads and streams them from the spool. |
| `corbie natscallout` | `service/natscallout` | Authenticates client notification connections on the client NATS tier. |
| `corbie webhooks` | `service/webhooks` | POSTs each webhook subscription's selected client notification events to its endpoint, retrying until a `2xx` or the stream's retention ends. |
| `corbie scheduler` | `service/scheduler` | Runs durable reconciliation jobs: domain DNS provisioning, deprovisioning, and verification, inbound-route DNS verification, the domain status notices, and sends the system mail queue. |
| `corbie migrate` | `store/postgres/migrations`, `store/clickhouse/migrations` | Applies schema. |
| `corbie nats` | `bus` | Bootstraps JetStream streams and prints callout keys. |
| `corbie connected-apps` | `controlplane/connectedapp` | Registers, lists, and suspends connected apps (operators only). |
| `corbie platform-admin` | `cmd/corbie/cli` | Grants or revokes a user's platform-administrator flag (operators only). |
| `corbie dev-sink` | `cmd/corbie/cli` | A local SMTP and webhook sink for negative delivery tests (development only). |
| `corbie version` | `cmd/corbie/cli` | Prints the build version. |

`corbie-cloud` adds the hosted workers: billing, abuse control, and outbound scanning.

Abuse control and outbound scanning are hosted features. Core keeps the two things they act
through: the workspace's **holds** (`access`, `outbound`), which the accepting services check at
acceptance, edge agents check before sending, and operators can set through the API; and the
**`OUTCOMES` stream**, which any service may consume. A hold is set by one actor with its own owner
token, so cloud's abuse hold and cloud's billing hold are independent. Sender **reputation** is core:
the feedback service maintains it and submission throttles by it. Inbound Rspamd scanning in `mta`,
switched per workspace, is also core.

## The mail path

```text
internet --25--> mta --------+--> SPOOL (JetStream object store) <--------- read ----------+
                             |                                                             |
client --587--> submission --+--> EGRESS_<pool> (one stream per pool) <-- pull -- edge (where IPs live) --25--> remote MX
                             |                                                    |                     --587--> workspace smarthosts
                             |   (routing script decides the tasks;               |
                             |    signing happens here, before 250)               +--> OUTCOMES --> outcomes --> ledger, DSNs, suppression
                             +--> archive --> workspace object storage
                             +--> notify --> client NATS tier
                             +--> ledger events --> ledgerwriter --> ClickHouse
remote DSN/ARF -------------------------------------> feedback --> suppression lists
```

The SMTP services read configuration from Postgres through cached queries, never by calling the
control plane. Work crosses service boundaries only as JetStream messages defined in
`api/proto/corbie`. All work happens before `250`: routing, suppression, holds, pool choice, and
signing.
A message is accepted only after it is in the spool and its tasks are durably published. After
`250`, edge agents pull finished messages straight from their pools' streams; nothing reads
Postgres on the delivery path. No two services share a filesystem. Sending IPs live on edge agents,
which connect out to NATS, so compute can move without touching an IP, and capacity grows by adding
IPs, pools, and agents. The full design is `docs/design/delivery.md`.

## Package layout (core)

```text
cmd/corbie/        main: flag parsing and subcommand wiring only
  cli/               the subcommand dispatcher and core's command table; corbie-cloud imports it
config/            two-phase configuration loading, one file per service section
controlplane/      the HTTP API (see "Control plane")
identity/          tokens, sessions, roles and their scopes, the principal
  signin/            sign-in: the OIDC relying party, the GitHub client, Valkey state, users
service/           one package per long-running service listed above
routing/           the routing-script engine
  luabox/            Lua 5.4 compiled to WebAssembly, run by wazero (guest/ holds the C sources)
  policy/            the corbie effect surface, intent validation, outcome mapping
  runtime/           evaluates a listener's published script inside the SMTP services
  actionvalidation/  routing action payload contract
  recipientsets/     recipient-set snapshots for corbie.sets
  httpcall/          corbie.http calls to workspace webhook endpoints
mail/              message and address libraries with no network or storage access
  mailaddr/  mailbody/  mailfacts/  dsn/  srs/  smtputf8/  feedbackreport/  feedbacktoken/  autoreplytmpl/
ledger/            mail event model and publisher
notify/            client notification bodies and publisher
rawtoken/          the signed token that authorizes a raw .eml download
outbox/            durable protocol-generated SMTP tasks (local DSNs, SRS returns)
accept/            the shared accept path: build, sign, spool, publish, then answer. Used by
                     mta, submission, and outcomes; owns the per-recipient header block,
                     the spool content contract, and the pod's session and scratch caps
egresspool/        choosing the pool for an outbound task at acceptance
delivery/          the retry policy of the services that deliver to a remote server (edge, archive)
  smtp/            the SMTP delivery core of edge: task envelope and deadline, pooled
                     raven transport, destination throttles, result classification
  relaygrant/      the signed grant that lets an edge agent fetch one task's smarthost credentials
jobs/              scheduler job types, subjects, and dedupe keys shared with the control plane
systemmail/        mail Corbie sends to its own users: invites, security notices, and the
                     submission transport the scheduler sends them over, on raven's SMTP client
store/
  postgres/          pool, migrations, sqlc queries, generated code under gen/
  clickhouse/        connection, migrations
  spool/             the message spool: put streamed from a file, get, over the JetStream object store
  objectkey/         spool and archive object key rules
bus/               NATS JetStream publish and consume, callout key material
secrets/           OpenBao-backed stores (Vault API): workspace resource secrets, DKIM keys
dns/               CoreDNS etcd record projection
dnsname/           public DNS-name validation shared by domains, inbound routes, and analytics
ratelimit/         token, concurrency, and pending reservations (memory and Valkey)
quota/             workspace resource limits and usage, checked by every resource create
uuidutil/          name-based UUIDs (RFC 9562 version 5) over the standard uuid package
credentials/       listener credential hashing (Argon2id, bcrypt)
httpguard/         dialing untrusted URLs only after rejecting non-public addresses
tlsreload/         validated certificate rotation
rspamd/            Rspamd HTTP client
telemetry/         OpenTelemetry setup and health probes
testutil/          shared test fixtures
api/proto/         protobuf sources for bus messages
openapi/           the control-plane OpenAPI source
deploy/            Kubernetes base and the local development overlay
docs/              concepts, design records, and the style guide
tools/             developer scripts
```

Go packages in core are importable by `cloud`, so core uses `internal/` only for helpers private to
one package tree. The supported interfaces are the HTTP API, the SMTP surface, the configuration
schema, and the bus messages. The Go API is not a stability promise.

## Dependency rules

These are enforced by `depguard` in `.golangci.yml`. A change that needs to break one changes
this section first. The rules that forbid importing a sibling package (3, 4, and 5) do not apply to
test files, because an external test package imports the package it tests.

1. `mail/*` imports only the standard library, other `mail/*` packages, the generated bus messages
   under `api/proto/gen`, and a reviewed list of pure third-party libraries kept in the `rule1-mail`
   depguard rule: the `mail` and `io` packages of `github.com/synqronlabs/raven`, `google/uuid`, `x/net/html`,
   `x/net/publicsuffix`, `golang-jwt`, and `bluemonday` (and `testify` in tests). Adding a library
   changes this list in the same commit. Nothing in `mail/*` reaches the network or a storage
   service; `mail/mailfacts` reads a message body only through the opener its caller supplies, and
   the SMTP services open that file through their scratch root.
2. `routing/*` imports `mail/*`, its own packages, and `store`, `secrets`, and `config` where it
   reads live configuration, and `httpguard`, through which every call a script makes to a
   registered endpoint dials, so that no caller can reach a private address. It also imports the
   generated bus messages under `api/proto/gen`, because a routing decision travels with every task,
   and `telemetry` for its logging and tracing.
3. A `service/*` package never imports another `service/*` package or any `controlplane/*`
   package. Shared types live in the library that owns them, and shared mail-path work lives in
   `accept`, `outbox`, `ledger`, or `notify` rather than being duplicated between services.
4. A `controlplane/<resource>` package imports `controlplane/api` helpers, `identity`, `store`,
   `jobs`, `secrets`, and libraries. It does not import another resource package, except
   `controlplane/tenant` for tenant resolution.
5. Only `cmd/corbie` and `controlplane/server` construct services and wire dependencies.
6. Generated code lives only under `store/postgres/gen` (its mocks included), `controlplane/api/gen`,
   `api/proto/gen`, and `bus/mocks`, is never edited by hand, and is never committed: `make generate`
   recreates it, and `.gitignore` keeps it out.
7. Nothing in `core` imports Paddle, the cloud module, or a commercial concept. `make check` builds
   each module with `GOWORK=off`, so the compiler refuses a core import of cloud; depguard refuses
   it inside the workspace too, and `make check-boundary` catches commercial names that no import
   reveals.

### Boundary checks

- `make check-boundary` fails when a Go, SQL, template, YAML, or test-fixture file in this repository
  contains a commercial term, matched at word boundaries and covering names as well as imports. The
  terms are in `.boundary-terms`. Documentation under `docs/` and this file are exempt,
  because they must describe the boundary. Exceptions are listed, with a reason, in
  `.boundary-allow`.
- No ZITADEL product code, SDK, schema, or configuration is used. The one exception is the OIDC
  library `github.com/zitadel/oidc/v3`, which `identity` uses for sign-in and connected apps
  (`docs/concepts/identity/`). `depguard` allows that module and denies every other
  `github.com/zitadel` module; a file that imports it has a `.boundary-allow` entry naming the
  import.
- A `service/*` package never imports `controlplane`; a type both need lives in the library that
  owns it (usually `secrets`).

## Control plane

The control plane is organized by feature. Each resource package owns its business rules and its
thin HTTP methods. There are no global `handlers`, `services`, or `repositories` packages.

```text
controlplane/
  server/        builds the http.Server, composes resource handlers, runs background work
  api/           middleware, authentication, problem responses, error mapping, pagination
    gen/           ogen output for openapi/
  connectedapp/  connected apps: the device-flow server, the consent operations, and app tokens
  tenant/        tenant resolution, lifecycle states, and holds (a tenant is a workspace)
  member/        workspace members and the at-least-one-owner check
  invite/        invites, accepted with a token the system mail sender mints
  me/            the signed-in user, sign-out, and creating a workspace
  signin/        the public sign-in operations
  domain/        sending and receiving domains, DKIM, DNS instructions   (reference resource)
  listener/  routingscript/  inboundroute/  recipientset/  autoreply/  forwarding/  relay/
  storage/  webhook/  webhooksub/  credential/  apitoken/  suppression/  ratelimit/  quota/  analytics/
  deliverability/  ippool/  audit/      (deliverability: measured reputation)
  relaycreds/    answers edge agents' requests for a relay's smarthost credentials, over NATS
```

Rules every resource follows. `controlplane/domain` is the worked example:

- **One `Service` type per resource** holds the business operations. It takes a `store` querier or
  transaction runner and returns typed domain errors (`domain.ErrAlreadyClaimed`). It never sees
  HTTP types.
- **One `Handler` type per resource** implements that resource's slice of the generated ogen
  interface. Each method decodes, calls the service, and encodes. It holds no business rules.
- **`server` composes the API by embedding** every resource `Handler` in one struct that
  satisfies the generated interface. Cloud adds its own handlers to the same composition.
- **Errors map to HTTP once**, in `api`. A resource registers its error-to-problem table, and
  handlers do not contain status-code `switch` statements or constraint names.
- **The tenant is resolved once** per request by middleware (`tenant.Resolve`, after
  authentication), into a `tenant.Tenant` carrying a typed lifecycle state that a handler reads with
  `tenant.FromContext`; an unknown slug answers `404 tenant_not_found`. A handler never looks the slug
  up again, and its queries still filter by the resolved tenant's ID. The lifecycle has two values, `active` and `closed`; every other restriction is a
  hold. Resources never compare state strings. A closed workspace (stored as `closing`, with
  `closing_at`, until it is deleted) is read-only for its members: reads keep working, so they can
  export their configuration, and writes answer `409 tenant_closed`.
- **Each operation's policy comes from the contract.** `make openapi` generates
  `gen.OperationPolicies` from each operation's `x-tenant-bound`, `x-platform-only`, and
  `x-required-scopes`; middleware reads it, and an operation missing from it is refused.
- **A held workspace refuses writes.** `server` answers a write to a workspace under an `access`
  hold with `423 tenant_held` before the operation runs, after authentication; reads, platform
  operations, and the hosted product's mounted routes are not held.
- **Dependencies are checked at construction.** A missing dependency fails startup, not a request.
- **Files are named by what they hold** (`service.go`, `handler.go`, `errors.go`, `validate.go`),
  with no version prefixes.

## Identity and authorization

Corbie relies on external identity providers and holds no secret credentials: a passkey is stored as
a public key. `docs/concepts/identity/` describes it for users. In short:

- A **user** is global, has one or more sign-in methods (a provider identity or a passkey), and is
  never keyed by email.
- A **workspace** (a `tenant` row) is the membership unit and, in the hosted product, the billed
  unit. Members have roles; every workspace has at least one owner.
- The control plane is the relying party for generic OIDC providers and passkeys, the OAuth client
  for GitHub, and the sole issuer of opaque session and API tokens, stored as SHA-256 hashes.
- Authorization builds a principal (user, machine, or app) from a session or token lookup and
  checks route scopes, then ownership at the database boundary. `api.Authorizer` is the generated
  server's security handler: from the contract's policy for the operation, a platform-only one needs
  a platform administrator's session, a user-bound one (`x-user-bound`) a session, and a
  tenant-bound one a member's session or one of that workspace's API tokens with every required
  scope. A non-member, and a token on another workspace, are told the workspace does not exist.
  `identity` is a library and never imports the control plane.
- Connected apps are third-party integrations installed in one workspace. Their principal is the
  intersection of the approving member's current scopes and the installation's granted scopes; the
  access token is the OIDC library's encrypted value, checked against its row on every request. The
  app-facing `/oauth` endpoints sit outside `/v1` and are mounted by `cmd/corbie`; operators register
  apps with `corbie connected-apps`.
- Platform administrators are users with an operator-set flag. That flag is never settable through
  the API.

## Data

| Store | Owns | Notes |
| --- | --- | --- |
| Postgres | All configuration and identity; workflow jobs; outboxes | Core and cloud migration sets with separate version tables; core first. Cloud tables reference core tables, never the reverse. |
| ClickHouse | The mail ledger and analytics | Append-only. Cloud billing reads usage from it. |
| NATS JetStream | Work between services; the spool; edge agent and hold configuration | Runs in the environment's Kubernetes cluster, on block storage sized for synchronous writes (`docs/design/delivery.md`). Fixed streams are created by `corbie nats bootstrap`; each `EGRESS_<pool>` stream and consumer is converged by the control plane's pool journal from the pool row. Messages are protobuf. Edge agents connect over a public TLS listener as users in the bus account with callout-minted per-agent permissions: JetStream is account-scoped, so an agent in a separate account could not pull its pools' streams. The client tier remains a leafnode with its own accounts and JetStream domain. |
| JetStream object store (`SPOOL`) | Accepted messages until they expire | Retention is the bucket's maximum age. On a single node, JetStream syncs every write. |
| Object storage (archives) | Archived messages | Workspace-configured S3-compatible buckets. |
| OpenBao | Secrets: DKIM keys, workspace integration secrets, SSO client secrets | Vault-compatible API; rows hold references, never secret values. Development uses dev mode. |
| etcd + CoreDNS | DNS records Corbie publishes | DKIM and verification records. |
| Valkey | Distributed rate-limit state | |

## Extension points

Cloud extends core in a small number of explicit places. Add a new one only when a cloud feature
cannot be built from these.

1. **API composition.** Cloud handlers for billing and plan changes, from the cloud OpenAPI spec, are
   embedded into the server's composed API. Cloud contributes its routes, error tables, and workspace
   lifecycle to core's control-plane command through `cli.CoreWith` (`cli.ControlPlaneExtension`), so
   neither core's command table nor its command names anything commercial.
2. **Workspace lifecycle hooks.** `tenant.Lifecycle` fires after the transaction commits, never fails
   the core operation, and is idempotent. Core's implementation does nothing; cloud's ends the
   subscription on closure and adds whatever it needs later. Cloud supplies it through the same
   `ControlPlaneExtension`, and core passes it to `tenant.NewService`. Hosted workspace creation is
   composed by cloud's own endpoint — choose a plan, core creates the workspace, cloud records
   billing and opens checkout — so core never grows a "waiting for payment" state. Because the hook
   spans a money operation, cloud records its intent durably and retries.
3. **Limits, feature settings, and holds are core data.** Quotas, rate limits, per-workspace feature
   switches (for example inbound Rspamd scanning), and the workspace's holds are core tables. A hold
   is a `(scope, owner, reason)` row, where `scope` is `access` or `outbound` and `owner` is an
   opaque token the caller chooses; the effective state is derived, so any number of actors can hold
   a workspace and each can only release its own hold. Core never interprets the reason. Cloud
   writes holds through core's service functions (`tenant.Service.SetHold` and `ReleaseHold`), and
   its own owner token lives in cloud code. The platform hold API sets and releases only the
   `operator` owner's holds. Every change is recorded in `tenant_hold_events` and then published to
   `EDGE_HOLDS`; a change that commits but is not published answers `503 hold_publish_failed`, and
   repeating it publishes it. Cloud also provisions the core limit profile a plan grants, assigns
   it to the workspace, and sets the per-workspace feature switches, by explicit writes in its own
   schema set; no trigger changes a core row, and no core code names a plan.
4. **Usage is a ledger fact.** Ledger events carry neutral usage units. Cloud prices them.
5. **Delivery outcomes.** Edge agents publish one outcome per task to the `OUTCOMES` stream, carrying
   the spool key, the size and digest, the envelope, and the task's per-recipient header block, so a
   consumer sees the message as delivered rather than the stored object alone. Cloud's outbound
   scanner consumes it like any other service.
6. **System mail templates.** Cloud registers its billing, account, and abuse templates with
   `systemmail`.
7. **Subcommands.** Cloud adds its own workers to its binary: `corbie-cloud` runs core's dispatcher,
   `cmd/corbie/cli`, with `cli.Core()` plus its own commands.
8. **Configuration sections.** A deployment has one configuration file. Core's `config.Load` reads
   the sections core owns and ignores every other key; cloud reads its own top-level sections
   (`paddle`, `billing_worker`, `abuse_control`, `outbound_scan`) from the same file and overlay with
   `config.LoadSection`, into types in `cloud/config` that carry their own defaults, validation, and
   secret resolution through core's `config.SecretRef` and secret provider. Core names none of
   cloud's sections.
9. **Bus identities.** Core's `nats` bootstrap job renders the hub's users and writes each service's
   password to the cluster Secret and to `services/<name>/nats` in OpenBao. Cloud adds its workers'
   users through `cli.CoreOptions.NATSUsers` (`natsauth.ServiceUser`): a name and the subjects it
   may publish, built from `natsauth`'s grant helpers. Every such user subscribes only to its own
   inbox, is exempt from the hub's auth callout like core's services, and keeps its password across
   runs; a user added to a running deployment gets a new password on the next run. A cloud user
   may not take a core user's name. Core names none of them.

## Configuration and secrets

Non-sensitive configuration is YAML, loaded in two phases: a bootstrap phase that connects to
OpenBao, then a resolution phase that replaces secret references with values. Sensitive values are
always secret references outside development. `docs/reference/configuration.md` is the schema's
authoritative description. Cloud's sections live in the same file (extension point 8).

## Deployment

Compute and the bus run on Kubernetes; edge agents run on their own machines and reach the bus
over its public TLS listener. The bus shares the environment's cluster. The spool is I/O-bound, so
its storage latency bounds large messages; `docs/design/delivery.md` says when it moves to
node-local NVMe.
`deploy/base` holds generic Kustomize manifests for every service and its dependencies.
`deploy/local` is the k3d development overlay:

- single-replica Postgres, ClickHouse, NATS, Valkey, etcd, CoreDNS, and OpenBao in dev mode;
- one edge agent pod holding one pool, delivering to Mailpit as the destination for all outbound
  mail;
- Dex with a static test user, as the identity provider;
- inbound SMTP exposed through port mappings.

`make dev-up` creates the cluster, builds and loads the image, applies the overlay, runs migrations,
and prints the URLs. `Makefile` holds every target core needs on its own: generation, build, the
image, lint, tests, and the local stack. The hosted staging and production overlays, edge agent
machines, and infrastructure code live in Corbie Cloud's repository.

## Terms

| Term | Meaning |
| --- | --- |
| Workspace | The same entity as a tenant, under its user-facing name. One `tenants` row is one workspace; there is no separate workspace table and no mapping between them. Code and schema say `tenant`; the API, dashboard, and docs say workspace. |
| Listener | An SMTP entry point owned by a workspace: an MTA route or a submission endpoint. |
| Routing script | The Lua program a listener runs on each message to decide its effects. |
| Effect | An action a routing script requests: deliver, forward, archive, reply, reject, notify. |
| Ledger | The append-only record of what happened to each message. |
| Platform administrator | An operator of a Corbie installation. |
| Hold | A core record that blocks one scope of a workspace's behaviour, `access` or `outbound`. It has an owner (the actor that set it) and a free-text reason; core never interprets the reason. |
