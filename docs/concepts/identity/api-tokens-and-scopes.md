---
title: API Tokens & Scopes
description: Understand the difference between Control Plane bearer tokens and listener credentials, and see which scopes each API operation requires.
sidebar:
  order: 3
---

People sign in to the dashboard (see [Signing In](signing-in.md)). Software uses one of two credentials, for two distinct planes of the system, and they are never interchangeable: managing configuration uses a **workspace API token**; moving mail uses a **listener credential**.

| Credential | Created in | Where it is used | How it is sent | Purpose |
| --- | --- | --- | --- | --- |
| **Workspace API token** | The dashboard or `POST /v1/tenants/{slug}/api-tokens` (scope `api_tokens.write`) | Control Plane HTTP API (`@@CONTROL_PLANE_BASE_URL@@/v1/...`), the admin SDKs, and the Terraform/OpenTofu provider | `Authorization: Bearer <token>` | Automate or manage one workspace declaratively with the scopes you chose, a subset of your own. |
| **Listener credential** (`username` + `secret`) | The Control Plane API or dashboard, scoped to one listener | SMTP submission (`:@@SMTP_SUBMISSION_PORT@@`) and [Client Notification Stream](../webhooks-and-events/client-notification-stream.md) (`@@NOTIFICATIONS_URL@@`) | SASL `AUTH PLAIN`/`LOGIN` for SMTP, or `user`/`pass` for WebSocket | Submit outbound email or pull real-time notification events for **one specific listener**. |

## Authenticating to the Control Plane API

There are two ways to get a Control Plane bearer token, depending on who wrote the caller:

- **Your own automation, the admin SDKs, and the Terraform/OpenTofu provider** use a **workspace API token**. Create one with a name, a list of scopes (a subset of your own), and an optional expiry. The token belongs to the workspace and outlives the member who created it, and its value is shown only once.
- **Applications registered by the operator of your installation** use a **[connected application](connected-applications.md)** approval instead of a token you create:
  1. The application displays a short code and a link to the dashboard's `/connect` page.
  2. A workspace owner or admin enters the code, chooses the workspace, and approves the permissions the application requests.
  3. The application, which has been waiting, receives an access token and a refresh token for that workspace.

  The application can do only what both the approval and the approving member's current role allow, so it loses access as soon as the connection is removed, the application is suspended, or the approving member's role no longer covers it. Approval, review, and revocation all happen under **Connected applications** in the dashboard.

### Which credential to use

| Caller | Credential |
| --- | --- |
| Your own scripts, CI jobs, services, and Terraform/OpenTofu configurations using the admin SDKs, `curl`, or the provider | A workspace API token with the scopes it needs |
| An application registered by the Corbie platform, acting for a workspace | Connected application approval; the application's access token |
| The operator of the installation, across workspaces | A platform administrator's session, not a workspace token |

A workspace API token carries exactly the scopes you chose when you created it and is revoked with `DELETE /v1/tenants/{slug}/api-tokens/{token_id}` (scope `api_tokens.delete`) or from the dashboard, so give each automation its own token with the narrowest scopes that work.

Workspace API tokens start with `cbt_`, so secret scanners can recognize a leaked one. Each has a name, an optional expiry, and a last-used time you can see in the dashboard. Corbie stores only a hash, so a lost token cannot be shown again: create a new one.

Pass either kind of token as `Authorization: Bearer <token>`:

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

for await (const listener of await ws.listeners().list()) {
  console.log(listener.id, listener.displayName);
}
```

```go title="Go (corbie-go/admin)"
client, err := admin.New(
    admin.WithBaseURL("@@CONTROL_PLANE_BASE_URL@@"),
    admin.WithToken(os.Getenv("CORBIE_API_TOKEN")),
)
if err != nil {
    return err
}

ws := client.Workspace("acme-prod")
for listener, err := range ws.Listeners.List(ctx, admin.ListListenersOptions{}) {
    if err != nil {
        return err
    }
    fmt.Println(listener.ID, listener.DisplayName)
}
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);

for (Listener listener : admin.workspace("acme-prod").listeners().list()) {
    System.out.println(listener.id() + " " + listener.displayName());
}
```

```sh title="curl"
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"
```

For declarative workspace configuration, the [Terraform and OpenTofu provider](../../guides/manage-workspace-with-terraform.md) takes the same workspace API token through its `token` attribute or `CORBIE_API_TOKEN`.

## Authenticating to the runtime

Listener credentials are **not** workspace API tokens. You mint one for a specific listener through the Control Plane API (`POST /v1/tenants/{slug}/listeners/{listener_id}/credentials`) or the dashboard, and the response returns the credential's `username` and a one-time `secret`. Use it for SMTP submission on that listener and for that listener's Client Notification Stream; it grants no control-plane access. See [Outbound Submission](../sending-and-receiving/outbound-submission.md) and [Client Notification Stream](../webhooks-and-events/client-notification-stream.md).

## Control Plane RBAC scopes

Every Control Plane endpoint checks that the authenticated principal holds the required scopes for your workspace:

| Resource | Read Scope | Write Scope | Delete Scope |
| --- | --- | --- | --- |
| **Workspace / Tenant & Recipient Sets** | `tenant.read` | `tenant.write` | — |
| **Domains & Inbound Routes** | `domains.read` | `domains.write` | `domains.delete` |
| **Listeners** | `listeners.read` | `listeners.write` | `listeners.delete` |
| **Routing Scripts** | `rules.read` (includes simulation) | `rules.write` (drafts); `rules.publish` to publish or roll back | — |
| **Listener Credentials** | `listener_credentials.read` | `listener_credentials.write` | `listener_credentials.delete` |
| **Members & Invites** | `members.read` | `members.write` | — |
| **API Tokens** | `api_tokens.read` | `api_tokens.write` | `api_tokens.delete` |
| **Webhook Endpoints** | `webhook_endpoints.read` | `webhook_endpoints.write` | `webhook_endpoints.delete` |
| **Webhook Subscriptions** | `webhook_subscriptions.read` | `webhook_subscriptions.write` | `webhook_subscriptions.delete` |
| **Storage Integrations (S3)** | `storage_integrations.read` | `storage_integrations.write` | `storage_integrations.delete` |
| **SMTP Relays** | `smtp_relays.read` | `smtp_relays.write` | `smtp_relays.delete` |
| **SMTP Forward Destinations** | `smtp_forward_destinations.read` | `smtp_forward_destinations.write` | `smtp_forward_destinations.delete` |
| **Auto-Reply Templates** | `auto_reply_templates.read` | `auto_reply_templates.write` | `auto_reply_templates.delete` |
| **Connected Applications** | `connected_apps.read` | `connected_apps.write` | — |
| **Audit Log & Mail Analytics** | `audit.read` | — | — |
| **Secret Material Writes** | — | `credentials.write` *(required alongside the resource write scope when storing secrets)* | — |

A request without a required scope is refused with `403`. A request for a workspace the caller does not belong to, or with a token from another workspace, is answered `404`, as if the workspace did not exist.

## What each role can do

A member's role grants a fixed set of scopes in that workspace. A workspace API token or connected application can never hold a scope its creator or approver does not have.

| Scopes | owner | admin | operator |
| --- | --- | --- | --- |
| `tenant.read`, `members.read`, and the read, write, and delete scopes for domains, listeners, listener credentials, auto-reply templates, SMTP forward destinations, SMTP relays, storage integrations, webhook endpoints, and webhook subscriptions | Yes | Yes | Yes |
| `rules.read`, `rules.write`, `rules.publish` | Yes | Yes | Yes |
| `connected_apps.read` | Yes | Yes | Yes |
| `tenant.write`, `credentials.write`, `audit.read` | Yes | Yes | — |
| `members.write`, `api_tokens.read`, `api_tokens.write`, `api_tokens.delete`, `connected_apps.write` | Yes | Yes | — |

Owners and admins hold the same scopes. What only an owner can do, changing or removing another owner and closing the workspace, is checked by role.
