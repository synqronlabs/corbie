---
title: Configuration
description: How a Corbie deployment is configured, where each section lives, and what is deliberately not configuration.
sidebar:
  order: 4
---

How Corbie is configured, where each section lives, and what is deliberately not configuration.
The authoritative field list is the Go types in `config/`; this page explains the shape.

## One file, but not one vocabulary

A deployment has one YAML file (plus an optional overlay), and every service loads the same file.
`config.Load` reads the sections Corbie owns and ignores keys it does not know, so a module built on
Corbie (the hosted Corbie Cloud is one) can read its own top-level sections from the same file
through `config.LoadSection`. Corbie names none of them.

Precedence, lowest first:

1. the compiled defaults in `config/defaults.go`;
2. the values the bootstrap phase resolved (`env`, `service_name`, `log_level`);
3. the file named by `APP_CONFIG_FILE`, or `config.local.yaml` in development;
4. the optional overlay named by `APP_CONFIG_OVERLAY_FILE`.

A missing file is ignored only for the development `config.local.yaml`; an explicit file or overlay
must exist. `development` reads secrets from the local secret file; `local` is the k3d simulation
environment, which reads secrets from OpenBao like staging but may target private simulation
endpoints. `APP_*` variables map to top-level keys (`APP_ENV` → `env`), and `VAULT_*` supplies the
bootstrap Vault settings. The overlay exists so replicas that differ in one small section share a base file and override only that section.

## Two phases, and secrets never in the file

1. **Bootstrap** (`config.LoadBootstrap`) reads only environment: the environment name, service
   name, log level, file paths, the local secret file, and how to reach OpenBao (Kubernetes auth,
   AppRole, or a token in the environment; see below).
2. **Load** (`config.Load`) reads the file and refuses inline secrets. Every sensitive value is a
   secret reference: a `path` and a `field`, with `{service}` expanded to the command's service
   name so one shared file resolves per service.
3. **Resolution.** The command that owns a section calls that section's `Resolve*` or
   `Resolve*Secrets` function, which reads OpenBao and validates the result before the service
   serves traffic. A missing or malformed secret fails startup.

OpenBao is spoken to through the Vault API. Development uses a local secret file
(`APP_LOCAL_SECRET_FILE`); `local` and every other environment use OpenBao. No environment may
hold a secret in configuration, code, a test, or a log.

## Logging in to OpenBao

Every service logs in to OpenBao itself, through the Vault API, and keeps its token alive: it renews
the token and logs in again when renewal stops. Outside development a service needs one of two login
methods; setting both is a startup error.

| Variable | Default | Meaning |
| --- | --- | --- |
| `VAULT_ADDR` | | OpenBao's address, read by the Vault client. `VAULT_CACERT` and the other client variables apply too. |
| `VAULT_KUBERNETES_ROLE` | | Log in with Kubernetes auth as this OpenBao role. |
| `VAULT_KUBERNETES_MOUNT_PATH` | `kubernetes` | Where the Kubernetes auth method is mounted. |
| `VAULT_KUBERNETES_TOKEN_FILE` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | The pod's ServiceAccount token, read again at every login because projected tokens rotate. |
| `VAULT_ROLE_ID`, `VAULT_SECRET_ID` | | Log in with AppRole instead, for deployments outside Kubernetes. |
| `VAULT_TOKEN` | | Development only: a fixed token, used when neither method is set. |
| `VAULT_MOUNT_PATH` | `secret` | The KV v2 mount secret references read from. |
| `VAULT_RENEW_INCREMENT_SECONDS` | | The increment requested at each renewal. |

Kubernetes auth needs, on the OpenBao side, the auth method enabled and one role per service, bound
to that service's ServiceAccount and namespace, with the service's policy:

```sh
bao auth enable kubernetes
bao write auth/kubernetes/config kubernetes_host=https://kubernetes.default.svc
bao write auth/kubernetes/role/corbie-mta \
    bound_service_account_names=corbie-mta \
    bound_service_account_namespaces=corbie \
    token_policies=corbie-mta token_ttl=1h token_max_ttl=24h
```

OpenBao running in the same cluster reviews the token with its own ServiceAccount; one outside it
also needs `token_reviewer_jwt` and `kubernetes_ca_cert` in the config. The role's tokens must be
renewable outside development. The policy is the same one the service's AppRole would carry: read
on its own `services/<service>/…` paths and the shared `services/platform/…` paths it uses, and
the workspace secrets below. Corbie deletes a workspace secret permanently, every version and its
metadata, so a service that deletes needs `delete` on `secret/metadata/…`; `delete` on
`secret/data/…` only soft-deletes the latest version, and nothing uses it.
`deploy/local/openbao-bootstrap.sh` writes these policies.

| Service | Workspace secrets (under the `secret` mount) | Why |
| --- | --- | --- |
| `controlplane` | `data/tenants/*`: create, read, update; `metadata/tenants/*`: delete | Writes DKIM keys and every integration's secrets, and removes one a failed request staged. |
| `scheduler` | `data/tenants/*`: read; `data/tenants/+/domains/+/dkim`: create, read, update; `metadata/tenants/+/domains/+/dkim`, `metadata/tenants/+/resources/*`: delete | Provisions, rotates, and removes DKIM keys; reads relay and storage secrets for the configuration backfill; drains the secret cleanup queue. |
| `mta`, `submission` | `data/tenants/*`: read | DKIM keys for signing; the signing secrets and credentials of the webhook endpoints routing scripts call. |
| `webhooks` | `data/tenants/*`: read | Endpoint signing secrets and credentials. |
| `archive` | `data/tenants/+/resources/storage-integrations/*`, `data/tenants/+/integrations/s3/*`: read | The storage integration an archive action names. |

No other service reads workspace secrets.

`config.Section` and `config.LoadSection` are the extension point for another module's top-level
section: the module owns the type, its defaults, validation, and secret resolution, and core only
provides the file. Corbie Cloud uses this for its own sections.

## Sections

| Section | Owner | What it configures |
| --- | --- | --- |
| `env`, `service_name`, `log_level` | bootstrap | Deployment environment, service identity, log level. |
| `db`, `clickhouse`, `nats`, `etcd` | every service | Datastore and bus endpoints, credentials, TLS. |
| `nats_client_tier` | `nats` job, `controlplane` | The client NATS tier. The `nats` job creates the tier's `CLIENT_NOTIFY` mirror; the control plane creates each listener's `notify-<listener>` consumer on that mirror, recreates any enabled listener's consumer the tier lost and removes those of deleted listeners, at start and every minute after, and removes any it finds on the hub. Optional: without it there is no client tier, and the control plane keeps the consumers on the hub. |
| `vault` | bootstrap | OpenBao address, Kubernetes auth or AppRole, mount, renewal. |
| `accept` | `mta`, `submission`, `outcomes` | Shared accept path: scratch, 421 caps, platform signing, relay grants. |
| `smtp_submission`, `smtp_mta` | the SMTP services | Listeners' protocol limits, rate limits, TLS, header repair. `smtp_submission.proxy_protocol.trusted_proxies` lists the CIDRs of the proxies in front of the submission listeners (SMTP and HTTPS on 443), for a proxy that passes TLS through: when set, a connection must come from one of them and open with a PROXY protocol header (v1 or v2), whose source address is then the client's for source admission, lockouts, the `Received` header, logs, and telemetry; any other connection is closed. Empty, the default, uses the connection's address. |
| `message_spool` | (transitional) | Legacy local spool paths; accepted mail lives in the JetStream spool. |
| `s3_egress` | `archive` | Workspace object-storage fallback settings and scratch. |
| `ledger_writer`, `raw_message`, `smtp_feedback`, `rspamd` | the matching services | Their upstreams, tokens, and limits. |
| `mail_notify` | `mta`, `submission` | Raw-message link signing and client-notification publishing. |
| `script_http` | `mta`, `submission` | Routing-script HTTP guards; private destinations are development- and local-only. |
| `nats_auth_callout` | `natscallout`, `controlplane` | Callout keys, hub keys, budgets. |
| `edge` | `edge` | Agent identity, pools, local counters, and telemetry. `edge.telemetry.enabled` turns on OTLP push and requires `edge.telemetry.endpoint`; it is off by default because an agent outside the cluster has no collector beside it. Export uses TLS, verified against `edge.telemetry.tls_ca_file` (or the system roots) as `edge.telemetry.tls_server_name` when set; `edge.telemetry.insecure` sends plaintext, for a collector on the agent's own host or network. `edge.telemetry.headers_file` names an owner-only (0600) file of `Name: value` lines sent with every export, such as the collector's `Authorization`. These settings apply only when the endpoint comes from `edge.telemetry.endpoint`; an `OTEL_EXPORTER_OTLP_*` endpoint uses the SDK's environment settings instead. `edge.delivery.allow_private_destinations` is a development- and local-only simulation switch; it also lets the agent fetch an MTA-STS policy from a non-public address. Direct-MX delivery applies MTA-STS and DANE; an MTA-STS policy is fetched only from a public address, without a proxy, and a redirect is a failed fetch (RFC 8461 section 3.3); a failed policy lookup keeps applying a cached policy until its `max_age` and, with none cached, delivers without MTA-STS and logs a warning (RFC 8461 section 5.1); DANE trusts only a DNSSEC-authenticated DANE-EE (usage 3) TLSA answer, so the agent's resolver must validate DNSSEC. |
| `outcomes` | `outcomes` | Ledger, DSN, and suppression behavior. |
| `scheduler` | `scheduler` | Workflow lease and probe settings, and `scheduler.dkim_rotation.interval_days`: how old a domain's active DKIM key gets before it is rotated (default 180, never below 7; `docs/design/dkim-rotation.md`). |
| `control_plane` | `controlplane` (and the scheduler for platform mail) | API address, rate limits, DNS, identity (`control_plane.identity`), platform mail, connected apps. `control_plane.client_address` finds the address per-address rate limits key on: `trusted_proxies` lists the CIDRs whose `X-Forwarded-For` is believed (the client is the rightmost hop none of them owns; empty uses the connection's address), and the optional `dashboard_key_ref` names a base64 key of at least 32 bytes with which the dashboard signs each browser's address (`Corbie-Client-Address`, HMAC-SHA256 in `Corbie-Client-Address-Signature`); the dashboard holds the same key as `CONTROL_PLANE_CLIENT_ADDRESS_KEY`. |

`control_plane.identity` deserves its own note: it names the public URL, the dashboard URLs sign-in
may return to, the session lifetimes, one entry per OIDC or GitHub provider, and the passkey relying
party under `webauthn` (`rp_id` and `rp_name`). An OIDC provider may set `issuer_template` when its
ID tokens carry a per-tenant issuer, such as Microsoft's
`https://login.microsoftonline.com/{tenantid}/v2.0`; `issuer` stays the exact discovery issuer and
the template admits one non-empty path-safe tenant segment. The RP ID must be a registrable suffix
of every dashboard URL's host and is permanent for the deployment: changing it invalidates every
passkey. Leaving `webauthn` empty disables passkeys; the passkey operations then answer 503.
`sign_up` says who a first sign-in may make a user: `mode: open` (anyone the providers
authenticate), `mode: invite` (the default: a verified address with a pending workspace invite), or
`mode: domains` with a `domains` list (also any verified address at one of them, matched exactly, so
`example.com` does not admit `mail.example.com`). Existing users always sign in, and the first user
of an empty installation always signs up. Both `invite` and `domains` trust each provider's
`email_verified` claim (GitHub's verified primary address), so offer only providers that verify the
addresses they report. Provider
client secrets are OpenBao references. `control_plane.connected_apps` names the dashboard URL, the
token-key ID, and the OpenBao reference to the 32-byte key that encrypts app access tokens. Both are
read only by the control plane; the scheduler reads only `control_plane.platform_mail`'s SMTP
credentials.

## Validation

Each section has a `Resolve*` function with the rules the code relies on, run at startup: ports and
URLs must be absolute, production URLs must be https, unknown modes are refused rather than
defaulted, required addresses must be mailboxes, and a secret reference must resolve to something
non-empty of the right shape. Tests in `config/` pin the messages.

## Not configuration

- **Limits and holds are data.** Quotas, rate-limit overrides, feature switches, and workspace holds
  are Postgres rows, not configuration; operators change them through the API.
- **Behavioral constants are code.** Retry backoffs, timeouts a design fixes, and protocol budgets
  are compiled, reviewed constants, not tunables. A value becomes configuration only when an
  operator must change it per deployment.
