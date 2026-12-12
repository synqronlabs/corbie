---
title: Sending Domain Policies
description: Authorize which submission listeners can send from each verified domain or its subdomains.
sidebar:
  order: 3
---

Verifying a domain in your workspace proves you own it, but it does **not** automatically allow every submission listener in your workspace to send from it.

Each submission listener has its own **Sending Domain Policy**: an explicit allowlist of verified workspace domains and their subdomain scopes. New submission listeners start with an empty policy (`grants: []`), which will refuse all outbound mail until you grant at least one domain.

## Checks on every submission

When your application submits a message to a submission listener, Corbie checks **both** identities before running the routing script:

1. **The SMTP envelope sender (`MAIL FROM`):** when non-empty, its domain must match a verified domain granted to the listener.
2. **Every visible `From` header mailbox:** every address in the RFC 5322 `From:` header must also match a verified domain granted to the listener.

A null envelope sender (`MAIL FROM:<>`), as mail clients use for read receipts and other automatic replies, is accepted as [RFC 6409](https://www.rfc-editor.org/rfc/rfc6409.html#section-3.2) requires. Its `From:` header must then name exactly one verified domain granted to the listener: that domain signs the message, and it is delivered with the null reverse path. A `From:` header that spans several domains is refused with `550 5.7.1`.

> [!WARNING]
> **Routing scripts cannot bypass sender authorization**
>
> Sender domain checks run at acceptance time **before** the routing script runs. A script cannot authorize an ungranted `From` domain, and `corbie.header` can never rewrite `From`, `Sender`, or `Return-Path`.

## Choosing a subdomain scope: `exact` vs. `include_subdomains`

Each grant in a listener's sending-domain policy pairs a `domain_id` with a `subdomain_scope`:

| Scope | Allowed for grant on `acme.com` | Rejected for grant on `acme.com` | When to use |
| --- | --- | --- | --- |
| **`exact`** | `receipts@acme.com`, `support@acme.com` | `alerts@status.acme.com`, `news@mail.acme.com` | **Recommended default.** Gives the listener access only to the exact verified domain. |
| **`include_subdomains`** | `receipts@acme.com`, `alerts@status.acme.com`, `news@mail.acme.com` | `user@otherdomain.com` | Multi-service listeners that intentionally send from child subdomains beneath a verified parent domain. |

## Configuring a listener's sending-domain policy

`PUT /v1/tenants/{slug}/listeners/{listener_id}/sending-domain-policy` atomically replaces the complete policy for that listener. Calling it requires both `listeners.write` and `domains.write` scopes.

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient, sendingDomainSubdomainScope } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");
const listener = await ws.listeners().get(listenerId);

const policy = await listener.sendingDomainPolicy().update([
  {
    domainId: "01958f22-6c10-7a11-8a42-9c83012d4b00",
    subdomainScope: sendingDomainSubdomainScope.exact,
  },
  {
    domainId: "01958f25-1102-7c90-9f00-1a2b3c4d5e6f",
    subdomainScope: sendingDomainSubdomainScope.includeSubdomains,
  },
]);
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
policy, err := ws.SendingDomainPolicies.Replace(ctx, listenerID, admin.ReplaceSendingDomainPolicyRequest{
    Grants: []api.SendingDomainPolicyGrantRequest{
        {
            DomainID:       uuid.MustParse("01958f22-6c10-7a11-8a42-9c83012d4b00"),
            SubdomainScope: admin.SendingDomainSubdomainScopeExact,
        },
        {
            DomainID:       uuid.MustParse("01958f25-1102-7c90-9f00-1a2b3c4d5e6f"),
            SubdomainScope: admin.SendingDomainSubdomainScopeIncludeSubdomains,
        },
    },
})
if err != nil {
    return err
}
log.Printf("%d grants in effect", len(policy.Grants))
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Workspace ws = admin.workspace("acme-prod");
Listener listener = ws.listeners().get(listenerId);

SendingDomainPolicy policy = listener.sendingDomainPolicy().update(List.of(
    SendingDomainPolicyGrantRequest.builder()
        .domainId("01958f22-6c10-7a11-8a42-9c83012d4b00")
        .subdomainScope(SendingDomainSubdomainScope.EXACT)
        .build(),
    SendingDomainPolicyGrantRequest.builder()
        .domainId("01958f25-1102-7c90-9f00-1a2b3c4d5e6f")
        .subdomainScope(SendingDomainSubdomainScope.INCLUDE_SUBDOMAINS)
        .build()
));
```

```sh title="curl"
curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$LISTENER_ID/sending-domain-policy" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "grants": [
      {
        "domain_id": "01958f22-6c10-7a11-8a42-9c83012d4b00",
        "subdomain_scope": "exact"
      },
      {
        "domain_id": "01958f25-1102-7c90-9f00-1a2b3c4d5e6f",
        "subdomain_scope": "include_subdomains"
      }
    ]
  }'
```

> [!TIP]
> **Pre-authorizing pending domains**
>
> You can include a domain in a listener's sending-domain policy while its DNS status is still `pending`. The grant is saved immediately and becomes active for sending as soon as the domain reaches `verified`.
