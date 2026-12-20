---
title: Connected Applications
description: How a third-party application asks a workspace for access, what approving it means, and how to revoke it.
sidebar:
  order: 4
---

A **connected application** is an integration, registered by the operator of your installation, that acts on one workspace with the permissions a workspace owner or admin approved for it. Instead of you creating an API token and pasting it into the application, the application asks, you approve, and you can see and revoke the result at any time.

Workspaces cannot register applications themselves. For your own scripts, CI jobs, admin SDK code, and Terraform/OpenTofu configuration, use a workspace API token as described in [API Tokens & Scopes](api-tokens-and-scopes.md#authenticating-to-the-control-plane-api).

## Approving an application

Applications use the OAuth 2.0 device authorization flow ([RFC 8628](https://www.rfc-editor.org/rfc/rfc8628.html)), so they work from a terminal as well as a browser. When an application starts, it displays a short code and a link:

```text
Open the dashboard at /connect and enter code GQWC-FWFK
```

1. Open the link and sign in if you are not already. The code is valid for 10 minutes.
2. Enter the code, choose the workspace the application may act on, and review the permissions it requests.
3. Approve. The application, which has been waiting, receives its access within a few seconds.

Approve only if you recognise the application and the permissions match what you expect it to do. Approving grants exactly the permissions listed and nothing implied. You can approve fewer than the application asked for.

An application can be installed once per workspace. To change what an installed application may do, revoke it and approve it again.

## Rules that always hold

- **Only owners and admins approve and revoke.** Operators can see which applications are connected but cannot approve or revoke one.
- **A grant never exceeds the approver.** You cannot approve a permission you do not hold yourself.
- **A grant never exceeds the registration.** The operator registers each application with the permissions it may ever request. Approval is bounded by that ceiling, whatever the application asks for.
- **It acts within your role.** The application's access is the intersection of the permissions you approved and the permissions you currently hold in that workspace, checked on every request. If your role changes, the application's access narrows with it on its next call.
- **Revocation is immediate.** Revoking the connection, suspending the application, or removing your membership takes effect on the application's next request.

## Tokens

The application receives an **access token**, which lives one hour, and a **refresh token**, which lives 30 days and is replaced every time the application uses it. If an old refresh token is ever presented again, Corbie treats it as stolen and revokes the connection; the application then needs a fresh approval.

## Connections and revocation

Each workspace lists its connections under **Connected applications** in the dashboard, and at `GET /v1/tenants/{slug}/connected-apps`. Each entry shows the application, the permissions it holds, when it was approved, and when it last called the API. A revoked connection stays in the list as history: its `status` is `revoked` and `revoked_at` says when, while the one that still has access is `active`. Revoking (`DELETE /v1/tenants/{slug}/connected-apps/{installation_id}`) stops the application at once; reconnecting needs a fresh approval.

## Scopes you will see

| Area | Read | Write | Delete |
| --- | --- | --- | --- |
| Workspace & recipient sets | `tenant.read` | `tenant.write` | — |
| Domains | `domains.read` | `domains.write` | `domains.delete` |
| Listeners | `listeners.read` | `listeners.write` | `listeners.delete` |
| Routing scripts | `rules.read` (includes simulation) | `rules.write` (drafts); `rules.publish` to make a script live | — |
| Listener credentials | `listener_credentials.read` | `listener_credentials.write` | `listener_credentials.delete` |
| Webhook endpoints | `webhook_endpoints.read` | `webhook_endpoints.write` | `webhook_endpoints.delete` |
| Webhook subscriptions | `webhook_subscriptions.read` | `webhook_subscriptions.write` | `webhook_subscriptions.delete` |
| Object storage | `storage_integrations.read` | `storage_integrations.write` | `storage_integrations.delete` |
| SMTP relays | `smtp_relays.read` | `smtp_relays.write` | `smtp_relays.delete` |
| Forward destinations | `smtp_forward_destinations.read` | `smtp_forward_destinations.write` | `smtp_forward_destinations.delete` |
| Auto-reply templates | `auto_reply_templates.read` | `auto_reply_templates.write` | `auto_reply_templates.delete` |
| Connected applications | `connected_apps.read` | `connected_apps.write` | — |
| Audit log & analytics | `audit.read` | — | — |
| Secret material | — | `credentials.write` | — |

Platform-wide authority is never grantable to an application, and never appears on an approval screen.

## Calling the API

The application calls the Control Plane API with its access token, limited to the approved permissions in the approved workspace:

```sh title="curl"
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners" \
  -H "Authorization: Bearer $CORBIE_ACCESS_TOKEN"
```

```go title="Go (corbie-go/admin)"
client, err := admin.New(
    admin.WithBaseURL("@@CONTROL_PLANE_BASE_URL@@"),
    admin.WithToken(os.Getenv("CORBIE_ACCESS_TOKEN")),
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

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_ACCESS_TOKEN!,
});

for await (const listener of await admin.workspace("acme-prod").listeners().list()) {
  console.log(listener.id, listener.displayName);
}
```

Calling a workspace you did not approve the application for is refused, even if the token is otherwise valid.

## Errors you may hit

| Response | Meaning |
| --- | --- |
| `404 connected_app_not_found` | The code expired or was mistyped, or the application is unknown. Start again from the application. |
| `409 connected_app_already_installed` | The application is already connected to this workspace. Revoke it first to approve different permissions. |
| `409 connected_app_already_revoked` | The connection was revoked already, by a member or because an old refresh token was reused. It stays in the list as history; there is nothing more to revoke. |
| `422 connected_app_scope_invalid` | The permissions approved must be a non-empty subset of what the application requested and what you may grant. |
| `403 connected_apps_forbidden` | Only an owner or admin manages a workspace's connected applications. |

While it waits, the application itself sees the standard device-flow responses from the token endpoint: `authorization_pending`, `slow_down`, `access_denied`, and `expired_token`.

## Related

- [API Tokens & Scopes](api-tokens-and-scopes.md) for workspace API tokens and listener credentials.
- [Users, Workspaces & Members](README.md) for roles and who can administer a workspace.
