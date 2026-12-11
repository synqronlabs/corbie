---
title: Suppressions & Reputation
description: Prevent repeated sends to bounced, complaining, or unsubscribed addresses and protect your workspace sender reputation.
sidebar:
  order: 3
---

Continuing to send mail to non-existent addresses, users who clicked "Report Spam", or users who unsubscribed is the fastest way to damage your domain and IP reputation with Gmail, Outlook, and Yahoo.

Corbie checks **Suppressions** before it answers `250`, and the edge checks them again before every delivery attempt. A recipient suppressed when the message is accepted gets no queued task: Corbie records it as created and suppressed, carries no usage units for it, and never opens an outbound connection. A recipient suppressed after acceptance is stopped by the edge before its next attempt; that task was already counted as created when it was accepted.

## Suppression scopes

| Scope | Who manages it | What it blocks |
| --- | --- | --- |
| **Workspace Suppression** | Populated automatically by permanent-failure DSNs and one-click unsubscribes in your workspace, or added and removed manually by your team through the API or dashboard. | Outbound deliveries to that address from **your workspace only**. |
| **Global Suppression** | Managed by the platform: spam complaints, addresses that bounce or complain across several workspaces, and entries the operator adds. | Outbound deliveries to that address across **all workspaces**. |

### Suppression reasons

A workspace suppression carries a `reason` when one applies; a manual suppression may have none:

- `bounce` — A permanent address failure (for example `5.1.1`).
- `unsubscribe` — An RFC 8058 one-click unsubscribe.

System-generated suppressions also carry `system_managed: true`, a `source` label for the signal that produced them, such as `dsn` or `one_click_unsubscribe`, and a `feedback_count` with the number of signals that contributed (for a global escalation, the number of distinct workspaces that reported the recipient). Suppressions your team adds through the API have `system_managed: false` and no `source`; system-managed records cannot be modified or deleted through the workspace API.

## Provider-aware matching

Corbie parses every address with raven's RFC 5321/5322 parser, then keys each suppression on the **provider-canonical mailbox** for the address's domain. This means one suppression covers every form a provider treats as the same mailbox:

| Provider | What collapses |
| --- | --- |
| Gmail (`gmail.com`, `googlemail.com`) | `googlemail.com` aliases, dots in the local part, and `+tag` subaddresses. `John.Doe+news@gmail.com` and `johndoe@googlemail.com` share one suppression. A Google Workspace custom domain is treated as any other domain. |
| Outlook / Hotmail / Live / MSN | Case and `+tag` subaddresses. |
| Yahoo / Ymail / Rocketmail | Case and `-tag` subaddresses. |
| iCloud | `icloud.com`, `me.com`, and `mac.com` aliases, plus `+tag`. |
| Proton Mail | `protonmail.com` and `proton.me` aliases, plus `+tag`. |
| Fastmail | `fastmail.com` and `fastmail.fm` aliases, plus `+tag`. |
| GMX, Zoho, AOL | Case and `+tag` subaddresses. |
| Any other domain | Case only; dots, subaddress tags, and the local part are significant. |

Matching is applied to manual suppressions, feedback-derived suppressions (bounces, complaints, and one-click unsubscribes), and the global suppression list. Recipient-set membership uses the same canonicalization, so a set member `john.doe+news@gmail.com` matches a message addressed to `johndoe@googlemail.com`.

Every suppression response reports both values: `email_address` is the lowercased address as stored and displayed, and `canonical_email_address` is the provider-canonical identity used for matching. Add, look up, or delete a suppression through any equivalent form and Corbie resolves it to the same row.

## Managing suppressions via API

You can list, search, add, and delete tenant suppressions using `/v1/tenants/{slug}/suppressions`. List filters accept `q` (address search) and `reason`. If a customer fixes a full or recreated mailbox, deleting a customer-managed suppression immediately restores delivery to that address.

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient, suppressionReason } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

// Search bounces for a domain.
const bounces = await ws.suppressions().list({
  search: "example.net",
  reason: suppressionReason.bounce,
});
for await (const suppression of bounces) {
  console.log(suppression.emailAddress, suppression.reason);
}

// Manually suppress an address, then remove it.
const added = await ws.suppressions().create({
  emailAddress: "do-not-contact@example.net",
  reason: suppressionReason.bounce,
});
await added.delete();
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
suppression, err := ws.Suppressions.Create(ctx, admin.CreateTenantSuppressionRequest{
    EmailAddress: "do-not-contact@example.net",
    Reason:       api.NewOptSuppressionReason(admin.SuppressionReasonBounce),
})
if err != nil {
    return err
}
if err := ws.Suppressions.Delete(ctx, suppression.EmailAddress); err != nil {
    return err
}
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Workspace ws = admin.workspace("acme-prod");

// Manually suppress an address, then remove it.
TenantSuppression added = ws.suppressions().create(b -> b
        .emailAddress("do-not-contact@example.net")
        .reason(SuppressionReason.BOUNCE));
added.delete();
```

```sh title="curl"
# 1. List or search suppressions
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/suppressions?q=example.net&reason=bounce" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"

# 2. Manually suppress an address
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/suppressions" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "email_address": "do-not-contact@example.net",
    "reason": "bounce"
  }'

# 3. Remove a suppression by its (URL-encoded) email address (re-enable sending)
curl -sS -X DELETE "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/suppressions/$EMAIL_ADDRESS" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"
```

## Workspace reputation & auto-pause protection

Corbie scores each workspace independently from its hard bounces, spam complaints, unsubscribes, and policy rejections:

- The **reputation score** is tracked per workspace, so a staging campaign never lowers a production workspace's score. Delivery still shares pool and IP reputation, so a separate workspace on a shared pool is not fully insulated.
- Corbie keeps the score per workspace from its bounces, complaints, unsubscribes, and policy rejections (`GET /v1/tenants/{slug}/reputation`). When the installation enables the submission reputation throttle, submission throughput scales with the score: a workspace whose score falls is paced down, and recovers its rate as the score recovers.
- The operator of your installation can place an **outbound hold** on a workspace. While it is held, submission answers `451 4.7.1` and queues nothing, so your client keeps the mail and retries rather than bouncing it. A message already queued when the hold is placed is not sent: its delivery is recorded as `suppressed`. `GET /v1/tenants/{slug}` reports whether the workspace is held (`held.outbound`), without who holds it or why.
