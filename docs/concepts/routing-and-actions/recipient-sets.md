---
title: Recipient Sets
description: Maintain named lists of email addresses for VIP routing, staging allowlists, and phased migrations without editing routing scripts.
sidebar:
  order: 6
---

A **Recipient Set** is a named, workspace-scoped collection of email addresses identified by an immutable `set_ref` (for example, `qa-allowlist` or `migrated-mailboxes`). You declare the `set_ref` once in a routing script's `deps` and add or remove members at any time via the API or dashboard, without publishing a new script.

## Checking membership in a script

| Helper | Listener Type | Returns `true` when |
| --- | --- | --- |
| **`corbie.sets:contains(set_ref, address)`** | `mta` or `submission` | The single `address` (such as `mail.envelope.mail_from`, or `mail.envelope.rcpt` on an MTA listener) is a member of `set_ref`. |
| **`corbie.sets:any(set_ref, addresses)`** | `mta` or `submission` | At least one address in `addresses` (such as `mail.envelope.rcpt_to`) is a member of `set_ref`. |

Only sets declared under `deps.sets` can be checked. Membership is read from a snapshot refreshed about every 30 seconds.

While a published script declares a set, the set cannot be deleted: the API answers `409 recipient_set_referenced`. Publish a script that no longer declares it first. Removing every member is allowed, and the script then sees no members.

### Example: Phased mailbox migration between Google Workspace and Microsoft 365

Suppose half your company has migrated to Microsoft 365 while the rest remain on Google Workspace:

1. Create a recipient set with `set_ref: "m365-users"`.
2. Publish this routing script on your MTA listener:

   ```lua
   local deps = { sets = { "m365-users" }, relay = { "microsoft-365", "google-workspace" } }

   function handle(mail, corbie)
     if corbie.sets:contains("m365-users", mail.envelope.rcpt) then
       return corbie.relay:smtp{ ref = "microsoft-365" }
     end
     return corbie.relay:smtp{ ref = "google-workspace" }
   end
   ```

As each employee migrates, you simply add their address to `m365-users`: no script edits or DNS cutovers required.

## Creating and populating a Recipient Set

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

const set = await ws.recipientSets().create({
  setRef: "m365-users",
  displayName: "Microsoft 365 Migrated Mailboxes",
  description: "Employees routed to the M365 relay",
});

const result = await set.members().batchAdd([
  "alex@acme.com",
  "priya@acme.com",
  "sam@acme.com",
]);
console.log(`${result.added} added, ${result.existing} already present`);
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
set, err := ws.RecipientSets.Create(ctx, admin.CreateRecipientSetRequest{
    SetRef:      "m365-users",
    DisplayName: api.NewOptString("Microsoft 365 Migrated Mailboxes"),
    Description: api.NewOptString("Employees routed to the M365 relay"),
})
if err != nil {
    return err
}

result, err := ws.RecipientSets.BatchAddMembers(ctx, set.SetRef, admin.RecipientSetMembersBatchRequest{
    EmailAddresses: []string{"alex@acme.com", "priya@acme.com", "sam@acme.com"},
})
if err != nil {
    return err
}
log.Printf("%d added, %d already present", result.Added, result.Existing)
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Workspace ws = admin.workspace("acme-prod");

RecipientSet set = ws.recipientSets().create(b -> b
        .setRef("m365-users")
        .displayName("Microsoft 365 Migrated Mailboxes")
        .description("Employees routed to the M365 relay"));

RecipientSetBatchResult result = set.members().batchAdd(List.of(
        "alex@acme.com",
        "priya@acme.com",
        "sam@acme.com"
));
System.out.println(result.added() + " added, " + result.existing() + " already present");
```

```sh title="curl"
# 1. Create the recipient set
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/recipient-sets" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "set_ref": "m365-users",
    "display_name": "Microsoft 365 Migrated Mailboxes",
    "description": "Employees routed to the M365 relay"
  }'

# 2. Batch-add members
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/recipient-sets/$SET_REF/members:batch-add" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "email_addresses": [
      "alex@acme.com",
      "priya@acme.com",
      "sam@acme.com"
    ]
  }'
```
