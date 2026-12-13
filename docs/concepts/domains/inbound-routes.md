---
title: Inbound Routes
description: Receive incoming email for your domain or subdomain by binding an Inbound Route to an MTA listener.
sidebar:
  order: 4
---

To receive incoming email from external mail servers (such as Gmail, Microsoft 365, or partner MTAs), you create an **Inbound Route** that connects a domain or subdomain to an **MTA listener** (`listener_type: "mta"`).

Once verified, any email addressed to `<anything>@<route-domain>` arriving at Corbie's inbound SMTP servers is routed into that MTA listener's [programmable routing script](../routing-and-actions/inbound-actions.md).

## Inbound DNS records

An inbound route requires only **two DNS records**:

| Record | Type | Purpose |
| --- | --- | --- |
| **Ownership challenge** | `TXT` | Route-specific verification token that proves your workspace controls DNS for the recipient domain. |
| **Mail exchanger** | `MX` | Directs remote mail servers to deliver incoming email for the domain to Corbie's inbound SMTP fleet. You choose its priority in your DNS provider. |

Corbie does not set or verify the `MX` priority: verification checks only that the record points at Corbie's inbound host. To receive mail reliably, give Corbie's `MX` the highest priority for the domain, which in DNS is the lowest preference number (we suggest `10`), and do not publish another `MX` record with a lower number. Remote servers try lower numbers first, so a competing record with a lower number takes the mail instead of Corbie.

> [!WARNING]
> **Replacing MX records redirects live mail**
>
> If a root domain (like `acme.com`) already delivers employee email to Google Workspace or Microsoft 365, **do not replace its root MX records** unless you intend for Corbie to handle all incoming mail for that domain. For application workflows (such as `replies.acme.com`, `inbound.acme.com`, or `parse.acme.com`), use a dedicated subdomain or configure a Corbie [`RELAY`](../routing-and-actions/inbound-actions.md) rule to split traffic safely.

## Creating an inbound route

You can create an inbound route for an existing workspace domain, or set `onboard_domain_if_missing: true` to register the domain and bind the inbound route in a single atomic request.

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

const route = await ws.inboundRoutes().create({
  mtaListenerId,
  domainName: "inbound.acme.com",
  onboardDomainIfMissing: true,
});

console.log("Publish TXT & MX records:", route.requiredCustomerRecords);
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
route, err := ws.InboundRoutes.Create(ctx, admin.CreateInboundRouteRequest{
    MtaListenerID:          mtaListenerID,
    DomainName:             "inbound.acme.com",
    OnboardDomainIfMissing: api.NewOptBool(true),
})
if err != nil {
    return err
}
for _, record := range route.RequiredCustomerRecords {
    log.Printf("%s\t%s\t->\t%s", record.Type, record.Name, record.Value)
}
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Workspace ws = admin.workspace("acme-prod");

InboundRoute route = ws.inboundRoutes().create(
    CreateInboundRouteRequest.builder()
        .mtaListenerId(mtaListenerId)
        .domainName("inbound.acme.com")
        .onboardDomainIfMissing(true)
        .build()
);

System.out.println("Publish TXT & MX records: " + route.requiredCustomerRecords());
```

```sh title="curl"
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/inbound-routes" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "domain_name": "inbound.acme.com",
    "mta_listener_id": "'"$MTA_LISTENER_ID"'",
    "onboard_domain_if_missing": true
  }'
```

## Verification & acceptance behavior

Like outbound domains, inbound routes move through `pending`, `verified`, and `suspended` states:

- While a route is **`pending`** or **`suspended`**, Corbie's MTA servers reject `RCPT TO` commands for that domain with a generic `550` response so external senders never see internal workspace state.
- Once both the `TXT` challenge and `MX` record pass verification (`is_verified: true`), the bound MTA listener begins accepting mail for the domain and running its routing script. Corbie checks route DNS every five minutes, and MTA servers cache route lookups for up to five seconds, so acceptance starts within a few minutes of the records being published, not instantly. Publish the listener's script first: without one, an MTA listener accepts and drops mail.
