# Control Plane API and workspace setup

Configuration uses the Control Plane JSON API under `/v1`, with the workspace slug in the path: `/v1/tenants/{slug}/...`. Code/schema calls it a tenant; user-facing docs call it a workspace. Durable configuration can also be managed from HCL with the first-party Terraform/OpenTofu provider (see [Configuration as code](#configuration-as-code-terraform--opentofu)).

- **Workspace API token**: `Authorization: Bearer <token>`. Created in the dashboard or with `POST /v1/tenants/{slug}/api-tokens` (scope `api_tokens.write`). Token values start with `cbt_`, are shown once, and are stored only as a hash. Request body: `{"name":"...","scopes":[...],"expires_at":"..."?}`; response `{"token":"...","api_token":{...}}`. Token scopes must be a subset of the creating member's scopes.
- **Connected application tokens**: applications registered by the operator use the OAuth 2.0 device flow (user approves a code at dashboard `/connect`); access token lives 1 hour, refresh token 30 days and is rotated on each use. Reusing an old refresh token is treated as theft and revokes the connection. Use this only if the user is integrating such an app; otherwise use a workspace API token. Note `/v1/workspaces` is the user-bound workspace-creation endpoint, not a workspace lister.
- **Listener credentials** are separate: `POST .../listeners/{id}/credentials` mints `username` + one-time `secret` for SMTP/HTTP submission and the notification stream. They cannot call `/v1/tenants/...`.
- Wrong-workspace requests and unknown workspace resources are answered `404` as if the workspace did not exist. Never probe other workspaces or bypass scoping.

## Scopes and roles

A missing scope is `403`. Write operations that store secrets also require `credentials.write` in addition to the resource write scope (for example webhook endpoint create/rotate/credential, storage integration create/update, SMTP relay create/update).

| Area | Read | Write | Delete |
| --- | --- | --- | --- |
| Workspace & recipient sets | `tenant.read` | `tenant.write` | — |
| Domains & inbound routes | `domains.read` | `domains.write` | `domains.delete` |
| Listeners | `listeners.read` | `listeners.write` | `listeners.delete` |
| Routing scripts | `rules.read` (includes simulation) | `rules.write` (drafts) | `rules.publish` (publish/rollback/delete live) |
| Listener credentials | `listener_credentials.read` | `listener_credentials.write` | `listener_credentials.delete` |
| Webhook endpoints | `webhook_endpoints.read` | `webhook_endpoints.write` | `webhook_endpoints.delete` |
| Webhook subscriptions | `webhook_subscriptions.read` | `webhook_subscriptions.write` | `webhook_subscriptions.delete` |
| Storage integrations (S3) | `storage_integrations.read` | `storage_integrations.write` | `storage_integrations.delete` |
| SMTP relays | `smtp_relays.read` | `smtp_relays.write` | `smtp_relays.delete` |
| SMTP forward destinations | `smtp_forward_destinations.read` | `smtp_forward_destinations.write` | `smtp_forward_destinations.delete` |
| Auto-reply templates | `auto_reply_templates.read` | `auto_reply_templates.write` | `auto_reply_templates.delete` |
| Connected applications | `connected_apps.read` | `connected_apps.write` | — |
| Audit log, inbound routing outcomes & mail analytics | `audit.read` | — | — |
| API tokens | `api_tokens.read` | `api_tokens.write` | `api_tokens.delete` |
| Secret material writes | — | `credentials.write` | — |

Sending Domain Policy `PUT` requires `listeners.write` **and** `domains.write`; reads need `listeners.read` and `domains.read`. Roles: `owner` and `admin` hold all scopes above; `operator` lacks `tenant.write`, `credentials.write`, `audit.read`, `members.write`, and API-token/connected-app write scopes. Only owners manage owners/close the workspace.

## API conventions

- Collections use `page_size` and `page_token`; the next cursor is returned in the `X-Next-Page-Token` response header.
- Search uses `q` (3–200 Unicode chars after trimming, case-insensitive literal substring, `%`/`_`/`\` not wildcards) combined with filters via AND. Timestamp filters use RFC 3339; `*_from` inclusive, `*_to` exclusive.
- Secrets (listener credential secrets, webhook signing secrets, endpoint credentials, API tokens) are returned once or never; store them in a secret manager. Do not blindly retry an uncertain credential-creation request—`POST .../credentials` can mint a second credential.
- Workspace resource quotas are readable at `GET /v1/tenants/{slug}/quotas` (`tenant.read`): `effective`, `usage`, `over_limit`. Defaults include 50 script revisions per listener, 10 webhook subscriptions per listener, 25 recipient sets, 5,000 members per set / 10,000 total, and a 128 KiB script source cap; `-1` means unlimited. The workspace's `mta_rspamd_scanning_enabled` (in `effective`) controls whether MTA Rspamd scanning is allowed.

## Resource map

All paths below are relative to `/v1/tenants/{slug}` unless noted.

### Domains, inbound routes, sending policies

| Method and path | Scope | Notes |
| --- | --- | --- |
| `GET /domains` | `domains.read` | Filters `status`, `spf_verified`, `dkim_verified`, `dmarc_verified`, search `q` |
| `POST /domains` | `domains.write` | Body `{domain_name, dmarc_report_address?}`. Response has `required_customer_records` (three CNAMEs + `_dmarc` TXT). Creating a domain that exists inbound-only switches sending on (200). |
| `GET /domains/{id}` | `domains.read` | Domain + required DNS records/status |
| `PUT /domains/{id}` | `domains.write` | Body requires `sending_enabled` and `dmarc_report_address` (nullable); address must be null when sending is off; toggling on regenerates DKIM/publishes records |
| `DELETE /domains/{id}` | `domains.delete` | Also deletes the domain's inbound route |
| `POST /domains/{id}/dkim-rotation` | `domains.write` | Refused unless verified, no rotation in progress, last rotated >= 7 days ago |
| `GET /domains/{domain_id}/listener-grants` | `listeners.read` + `domains.read` | Submission listeners authorized for the domain |
| `GET /inbound-routes` | `domains.read` | Filters `mta_listener_id`, `is_verified`, search `q` |
| `POST /inbound-routes` | `domains.write` | Body `{domain_name, mta_listener_id, onboard_domain_if_missing?}`. Returns `required_customer_records` (TXT challenge + MX) |
| `GET /inbound-routes/{id}` | `domains.read` | Route + TXT/MX verification state |
| `PUT /inbound-routes/{id}` | `domains.write` | Body `{domain_name, mta_listener_id}`; domain must already be onboarded; changing domain rotates challenge and resets verification |
| `DELETE /inbound-routes/{id}` | `domains.delete` | |
| `GET /listeners/{id}/sending-domain-policy` | `listeners.read` + `domains.read` | Complete allowlist |
| `PUT /listeners/{id}/sending-domain-policy` | `listeners.write` + `domains.write` | Atomic replace: `{"grants":[{"domain_id":"..."}]}`; empty disables all sending identities for the listener |

Domain verification checks DNS every 5 minutes; submission caches verified domains and policies for up to 2 minutes. CNAMEs must not be HTTP-proxied. Inbound route acceptance begins within a few minutes after TXT + MX verify (MX priority is not verified; use priority 10 and avoid lower competing MX).

### Listeners and credentials

| Method and path | Scope | Notes |
| --- | --- | --- |
| `GET /listeners` | `listeners.read` | Ordered by display name, id |
| `POST /listeners` | `listeners.write` | Body `{display_name, listener_type, stream_type, rspamd_scanning_enabled?}` where `listener_type` is `submission` or `mta` and `stream_type` is `transactional` or `marketing`. Type and stream are immutable; `system` cannot be created. `rspamd_scanning_enabled` defaults true for MTA, false for submission. |
| `GET /listeners/{id}` | `listeners.read` | |
| `PUT /listeners/{id}` | `listeners.write` | Replaces `display_name` only |
| `DELETE /listeners/{id}` | `listeners.delete` | Cascades subscriptions |
| `PUT /listeners/{id}/rspamd-scanning` | `listeners.write` | Body `{"enabled": bool}` |
| `GET /listeners/{id}/notifications` | `listeners.read` | `{enabled, subject, consumer}` |
| `PUT /listeners/{id}/notifications` | `listeners.write` | Body `{"enabled": bool}`; enabling provisions durable consumer `notify-<listener_id>`; disabling stops publishing but retains consumer (handled events are not replayed) |
| `GET /listeners/{id}/credentials` | `listener_credentials.read` | Metadata without secrets |
| `POST /listeners/{id}/credentials` | `listener_credentials.write` | Returns `username` + one-time `secret`; works for submission and MTA listeners |
| `DELETE /listeners/{id}/credentials/{credential_id}` | `listener_credentials.delete` | Credentials cached about 1 min by submission; create replacement, deploy, then delete old |

### Routing scripts

All under `/listeners/{id}/script`; see [routing-scripts.md](routing-scripts.md) for request/response bodies, simulation schema, and workflow. Summary:

| Method and path | Scope |
| --- | --- |
| `GET /script`, `GET /script/revisions`, `GET /script/revisions/{revision}`, `POST /script/export`, `POST /script/revisions/{revision}/simulate` | `rules.read` |
| `POST /script/revisions` | `rules.write` |
| `POST /script/revisions/{revision}/publish`, `POST /script/rollback`, `DELETE /script` | `rules.publish` |
| `PUT /script/body-access` | `listeners.write` (MTA only; submission returns `422 validation_failed`; publishing/simulating a script referencing `mail.body` while off returns `422 validation_failed`; turning off while the live script references `mail.body` returns `409 script_body_access_in_use`) |

### Webhook endpoints and subscriptions

| Method and path | Scope | Notes |
| --- | --- | --- |
| `GET /webhook-endpoints`, `GET /webhook-endpoints/{id}`, `GET /webhook-endpoints/ref/{webhook_ref}` | `webhook_endpoints.read` | Never returns signing secrets or stored credential values |
| `POST /webhook-endpoints` | `webhook_endpoints.write` + `credentials.write` | Body `{webhook_ref, display_name, target_url}`; `webhook_ref` matches `^[A-Za-z0-9][A-Za-z0-9._-]*$`, <=100 chars; URL public HTTPS; returns `signing_secret` once |
| `PUT /webhook-endpoints/{id}` | `webhook_endpoints.write` + `credentials.write` | Body `{display_name, target_url}` |
| `DELETE /webhook-endpoints/{id}` | `webhook_endpoints.delete` | Refused (`409`) while a subscription or published routing script uses it |
| `PUT /webhook-endpoints/{id}/active` | `webhook_endpoints.write` | Body `{"is_active": bool}`; cannot deactivate while used |
| `POST /webhook-endpoints/{id}/rotate-secret` | `webhook_endpoints.write` + `credentials.write` | Returns new `signing_secret` once; replaces signing key immediately |
| `PUT /webhook-endpoints/{id}/credential` | `webhook_endpoints.write` + `credentials.write` | Body `{"header":"Authorization","value":"Bearer ..."}` (header default Authorization or `X-*`, not `X-Corbie-*`); write-only third-party credential; values are not stored in script/simulation/log output |
| `DELETE /webhook-endpoints/{id}/credential` | `webhook_endpoints.write` + `credentials.write` | Idempotent; restores signing |
| `GET /listeners/{id}/webhook-subscriptions` | `webhook_subscriptions.read` | |
| `POST /listeners/{id}/webhook-subscriptions` | `webhook_subscriptions.write` | Body `{webhook_endpoint_id, event_types}`; endpoint must be active in same workspace and not already subscribed for this listener; `event_types` is a non-empty subset of `accepted`, `attempt`, `fault` or exactly `["*"]` |
| `GET /listeners/{id}/webhook-subscriptions/{subscription_id}` | `webhook_subscriptions.read` | |
| `PUT /listeners/{id}/webhook-subscriptions/{subscription_id}` | `webhook_subscriptions.write` | Body `{event_types}` only; endpoint cannot change |
| `DELETE /listeners/{id}/webhook-subscriptions/{subscription_id}` | `webhook_subscriptions.delete` | Drops pending undelivered events |

### Recipient sets, suppressions, quotas, analytics

| Method and path | Scope | Notes |
| --- | --- | --- |
| `GET/POST /recipient-sets`; `GET/PUT/DELETE /recipient-sets/{set_ref}` | `tenant.read` / `tenant.write` | Create body `{set_ref, display_name?, description?}`; search matches ref/name/description; a published script's declared set cannot be deleted (`409 recipient_set_referenced`) |
| `GET/POST /recipient-sets/{set_ref}/members`; `DELETE /recipient-sets/{set_ref}/members/{email_address}` | `tenant.read` / `tenant.write` | Single member body `{email_address}`; list filters `added_from`, `added_to`, search `q` |
| `POST /recipient-sets/{set_ref}/members:batch-add`; `POST /recipient-sets/{set_ref}/members:batch-delete` | `tenant.write` | Body `{"email_addresses":[...]}` up to 1000; returns `{requested, normalized, added, existing, deleted, missing}`; retry-safe |
| `GET/POST /suppressions`; `GET/PUT/DELETE /suppressions/{email_address}` | `tenant.read` / `tenant.write` | List filters `q`, `reason` (`bounce` or `unsubscribe`); create `{email_address, reason?}`; update replaces `{reason}` (nullable). System-managed feedback suppressions cannot be modified/deleted. Delete restores delivery for customer-managed entries |
| `GET /quotas` | `tenant.read` | Effective limits, usage, `over_limit`, feature flags (including `mta_rspamd_scanning_enabled`) |
| `GET /dedicated-ip-pools` | `listeners.read` | Active lease refs for `deps.pool` (body params use `ref`) |
| `GET /inbound-routing-outcomes` | `audit.read` | Persisted policy rejections (`smtp_rejected`, `mixed_suppressed`) |
| `GET /reputation` | `tenant.read` | Workspace reputation score; outbound hold is in `GET /v1/tenants/{slug}` (`held.outbound`) |
| `GET /mail-analytics/{overview,listener-overview,breakdown,series,comparison,activity-heatmap,task-size-statistics,lifecycle,domain-lifecycle}` | `audit.read` | `start_at` inclusive / `end_at` exclusive zero-offset UTC; most windows max 31 days; lifecycle endpoints require `observation_end_at` and max 7-day cohort / 8-day horizon; hourly buckets <=72h else daily, zero-filled |
| `GET /audit-log` | `audit.read` | Filters include `actor_kind`, `actor_id`, `action`, `resource_type`, `status`, `created_from`, `created_to`, search `q` |
| `GET /v1/tenants/{slug}` | `tenant.read` | Workspace details including hold state (`held.outbound`); get the workspace slug from the dashboard/onboarding (there is no list-workspaces operation for a workspace token) |

### Server-side integrations referenced by `deps`

Create these before saving a routing script that declares their refs. Secret writes need `credentials.write`; the API never returns secret values after creation/update.

| Resource | Endpoints (base under `/v1/tenants/{slug}`) | Create/update fields |
| --- | --- | --- |
| Storage integration (`storage_ref`) | `/storage-integrations`, `/{integration_id}`, `/ref/{storage_ref}`, `/{id}/active` body `{is_active}` | `storage_ref`, `display_name`, `access_key`, `secret_key`, `bucket_name`, `region`, `endpoint_url` (empty for AWS regional endpoint), `force_path_style` (bool). Update requires all fields again |
| SMTP relay (`relay_ref`) | `/smtp-relays`, `/{relay_id}`, `/ref/{relay_ref}`, `/{id}/active` body `{is_active}` | `relay_ref`, `display_name`, `host`, `port`, `username`, `password`. Update requires all fields again |
| Forward destination (`destination_ref`) | `/smtp-forward-destinations`, `/{destination_id}`, `/ref/{destination_ref}`, `/{id}/send-verification`, `/v1/smtp-forward-destination-verifications/confirm` body `{token}` | `destination_ref`, `display_name`, `email_address`. Must complete verification email/token (`verification_status: verified`) before use; scripts cannot forward to unverified destinations |
| Auto-reply template (`template_ref`) | `/auto-reply-templates`, `/{template_id}`, `/ref/{template_ref}`, `/{id}/active` body `{is_active}`, `GET /{id}/content` | `template_ref`, `display_name`, `from_address`, `subject`; optional `text_body`, `html_body`, `headers[]`. HTML is sanitized at authoring time; `from_address` must belong to a workspace sending-enabled, DKIM-verified domain (`sender_readiness.ready`). `PUT` replaces display name/from/subject/text/html/headers |

### Admin SDKs

The first-party admin SDKs wrap the same API and scopes:

- TypeScript: `@corbie-js/admin` (`AdminClient`, `admin.workspace(slug)`, `ws.domains()`, `ws.listeners()`, `ws.inboundRoutes()`, `ws.recipientSets()`, `ws.suppressions()`, `ws.webhookEndpoints()`, `ws.webhookSubscriptions(listenerId)` / `listener.webhookSubscriptions()` with `webhookEventType`, `listener.routingScript()`, `listener.credentials()`, `listener.sendingDomainPolicy()`, `listener.updateNotifications(true)`, `domain.rotateDkimKey()`, `domain.replace({ dmarcReportAddress, sendingEnabled })`, `ws.mailAnalytics().breakdown(...)`, etc.).
- Go: `github.com/synqronlabs/corbie-go/v2/admin` (Go 1.27+; `admin.New(admin.WithBaseURL(...), admin.WithToken(...))`, `client.Workspace(slug).Listeners`, `.Domains` with `RotateDKIMKey`/`Replace`, `.RoutingScripts`, `.SendingDomainPolicies`, `.RecipientSets`, `.Suppressions`, `.MailAnalytics`, `.Quotas`, `.WebhookSubscriptions`, etc.).
- Java: `sh.corbie:admin` (`new AdminClient(baseUrl, token)`, `admin.workspace(slug).listeners()`, `.domains()` with `rotateDkimKey()`/`replace(...)`, `.inboundRoutes()`, `.recipientSets()`, `.suppressions()`, `.mailAnalytics()`, listener `.webhookSubscriptions()`, `.routingScripts()`, `.credentials()`, `.sendingDomainPolicy()`, `.updateNotifications(true)`).
- Python has the mail SDK (`corbie`) only; use the Control Plane HTTP API with `requests`/`httpx` and `Authorization: Bearer`.

## Configuration as code (Terraform / OpenTofu)

The first-party provider `registry.terraform.io/synqronlabs/corbie` (built on `corbie-go/v2/admin`) works with Terraform 1.0+ and OpenTofu 1.6+. Configure it with a workspace API token and workspace slug via `token`/`workspace` or `CORBIE_API_TOKEN`/`CORBIE_WORKSPACE` (and optional `base_url` / `CORBIE_BASE_URL`). It uses the same scopes as the admin SDKs; add `credentials.write` for resources that store secrets.

```hcl
provider "corbie" {
  # Prefer environment variables: CORBIE_API_TOKEN, CORBIE_WORKSPACE
  # token     = var.corbie_token
  # workspace = var.corbie_workspace
}

resource "corbie_domain" "example" {
  domain_name          = "example.com"
  dmarc_report_address = "dmarc@example.com"
}

resource "corbie_listener" "outbound" {
  display_name  = "Outbound transactional"
  listener_type = "submission"
  stream_type   = "transactional"
}

resource "corbie_sending_domain_policy" "outbound" {
  listener_id = corbie_listener.outbound.id
  domain_ids  = [corbie_domain.example.id]
}

resource "corbie_routing_script" "outbound" {
  listener_id = corbie_listener.outbound.id
  source      = <<-EOT
    local deps = {}
    function handle(mail, corbie)
      return corbie.deliver:shared()
    end
  EOT
}
```

- Manages workspace-scoped configuration: domains, sending policies, listeners/notifications, routing scripts, inbound routes, recipient sets, auto-reply templates, forwarding destinations, SMTP relays, storage integrations, and webhook endpoints/subscriptions. It does not manage workspace creation/closure, members/invites, API tokens, listener credentials, connected apps, platform resources, analytics, audit log, suppressions, quotas, or rate-limit overrides—use the dashboard/API/admin SDKs for those.
- `corbie_routing_script` saves a revision and publishes only if valid; destroying it unpublishes the script (MTA returns to drop-all). `corbie_sending_domain_policy` destroy clears all grants; `corbie_listener_notifications` destroy disables notifications.
- DNS ownership verification stays outside Terraform: resources expose computed state and `required_customer_records`; publish records with your DNS provider, then refresh. Forward destinations verify by email confirmation token, not DNS.
- Secrets live in Terraform state (marked sensitive): protect/encrypt remote state. Values the API never returns again must be supplied again on import/update; the webhook signing secret is only available at creation.

## Minimal onboarding recipes

### Outbound submission listener ready for sending

```sh
# 1) Domain (capture id + publish required_customer_records in DNS)
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/domains" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"domain_name":"acme.com","dmarc_report_address":"dmarc@acme.com"}'

# 2) Submission listener (capture id)
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"display_name":"app-transactional","listener_type":"submission","stream_type":"transactional"}'

# 3) Grant the verified domain to the listener
curl -sS -X PUT "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/sending-domain-policy" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"grants":[{"domain_id":"'"$DOMAIN_ID"'"}]}'

# 4) Listener credential (secret shown once; store in secret manager)
curl -sS -X POST "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/credentials" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"

# 5) Optional: notification stream
curl -sS -X PUT "$CORBIE_API_URL/v1/tenants/$CORBIE_WORKSPACE/listeners/$LISTENER_ID/notifications" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"enabled": true}'
```

### Inbound MTA listener feeding an app

1. Create MTA listener.
2. Publish the drop/relay script; if it reads `mail.body`, enable body access first (publish/simulate is refused while off, and access cannot be turned off while the live script references `mail.body`).
3. Create Inbound Route and publish its TXT + MX records.
4. Mint an MTA listener credential; enable notifications (returns subject/consumer) or create a webhook endpoint + subscription.
5. Start a worker consuming events, verify webhook signatures or stream acks, download/verify `raw_email`, and dedupe/retry idempotently.

Remember propagation: script/endpoint/signing changes are picked up within about 30 seconds (webhook subscription refresh every 15 seconds; submission credential cache about 1 minute, listener cache about 5 minutes); domain/policy changes can take up to 2 minutes in submission due to caches, and DNS checks run every 5 minutes. Don't advise immediate retries to verify a config change.
