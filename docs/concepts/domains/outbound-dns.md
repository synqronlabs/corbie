---
title: Outbound DNS & CNAME Delegation
description: Verify a sending domain with three CNAME records and one DMARC TXT record—without touching your apex SPF record.
sidebar:
  order: 2
---

When you register a sending domain in Corbie, you publish **four DNS records** in your DNS provider: three `CNAME` delegations and one `_dmarc` `TXT` record.

Because Corbie uses CNAME delegation under `@@DNS_DELEGATION_HOST@@`, **you never have to edit your root `@` SPF record** or worry about RFC 7208's 10-DNS-lookup limit.

## The four required DNS records

For a domain like `acme.com`, Corbie generates a unique `<token>` and returns exact instructions for these four records:

| Record Name | Type | Target / Value | Purpose |
| --- | --- | --- | --- |
| `bounces.acme.com` | `CNAME` | `<token>.@@BOUNCES_DELEGATION_HOST@@` | Delegates the SMTP return-path (`MAIL FROM`) domain for SPF verification and bounce MX routing. |
| `s1._domainkey.acme.com` | `CNAME` | `<token>.s1._domainkey.@@DKIM_DELEGATION_HOST@@` | Delegates the primary RSA-2048 DKIM signing selector. |
| `s2._domainkey.acme.com` | `CNAME` | `<token>.s2._domainkey.@@DKIM_DELEGATION_HOST@@` | Delegates the secondary RSA-2048 DKIM selector for zero-downtime key rotation. |
| `_dmarc.acme.com` | `TXT` | `v=DMARC1; p=quarantine; rua=mailto:dmarc@acme.com` | Publishes your domain's DMARC alignment policy and optional aggregate report address. |

> [!WARNING]
> **Disable HTTP proxying ("Orange Cloud") on CNAMEs**
>
> In Cloudflare and similar DNS providers, set all three CNAME records to **DNS only** (grey cloud). Enabling HTTP proxying intercepts DNS queries and prevents both Corbie and receiving mail servers from resolving your SPF, MX, and DKIM records.

## Registering a domain via API

Create a domain in your workspace using `POST /v1/tenants/{slug}/domains`. The response includes the `required_customer_records` array with the exact DNS names and values to copy into your DNS provider. The admin SDKs wrap the call and expose those records as typed objects.

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

const domain = await ws.domains().create("acme.com", "dmarc@acme.com");
for (const record of domain.requiredCustomerRecords ?? []) {
  console.log(`${record.type}\t${record.name}\t->\t${record.value}`);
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
dmarcReportAddress := "dmarc@acme.com"
domain, err := ws.Domains.Create(ctx, admin.CreateDomainInput{
    DomainName:         "acme.com",
    DMARCReportAddress: &dmarcReportAddress,
})
if err != nil {
    return err
}
for _, record := range domain.RequiredCustomerRecords {
    log.Printf("%s\t%s\t->\t%s", record.Type, record.Name, record.Value)
}
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Workspace ws = admin.workspace("acme-prod");

Domain domain = ws.domains().create("acme.com", "dmarc@acme.com");
for (DnsInstructionRecord record : domain.requiredCustomerRecords()) {
    System.out.println(record.type() + "\t" + record.name() + " -> " + record.value());
}
```

```sh title="curl"
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/domains" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "domain_name": "acme.com",
    "dmarc_report_address": "dmarc@acme.com"
  }'
```

### Example response

```json
{
  "id": "01958f22-6c10-7a11-8a42-9c83012d4b00",
  "tenant_id": "01958f1c-3d77-7be0-9f4a-0c6b1e5d2a38",
  "domain_name": "acme.com",
  "verification_token": "4f9c2a1b",
  "sending_enabled": true,
  "dkim_active_selector": "s1",
  "spf_verified": false,
  "dkim_verified": false,
  "dmarc_verified": false,
  "dmarc_report_address": "dmarc@acme.com",
  "dns_last_checked_at": null,
  "status": "pending",
  "required_customer_records": [
    {
      "purpose": "bounce_spf",
      "name": "bounces.acme.com",
      "type": "CNAME",
      "value": "4f9c2a1b.@@BOUNCES_DELEGATION_HOST@@",
      "verified": false
    },
    {
      "purpose": "dkim_active",
      "name": "s1._domainkey.acme.com",
      "type": "CNAME",
      "value": "4f9c2a1b.s1._domainkey.@@DKIM_DELEGATION_HOST@@",
      "verified": false
    },
    {
      "purpose": "dkim_staging",
      "name": "s2._domainkey.acme.com",
      "type": "CNAME",
      "value": "4f9c2a1b.s2._domainkey.@@DKIM_DELEGATION_HOST@@",
      "verified": false
    },
    {
      "purpose": "dmarc_policy",
      "name": "_dmarc.acme.com",
      "type": "TXT",
      "value": "v=DMARC1; p=quarantine; rua=mailto:dmarc@acme.com",
      "verified": false
    }
  ]
}
```

## Verification lifecycle

Corbie continuously re-checks your domain's DNS records without relying on cached negative answers, so newly published records are detected quickly instead of waiting for stale NXDOMAIN entries to expire.

| Status | Meaning |
| --- | --- |
| `pending` | One or more of the four required DNS records have not resolved to the expected target yet. |
| `verified` | `spf_verified`, `dkim_verified` (both `s1` and `s2`), and `dmarc_verified` all pass. The domain is ready to send once granted in a [Sending Domain Policy](sending-policies.md). |
| `suspended` | A previously verified domain no longer passes required DNS checks (for example, if a CNAME was deleted or proxied). Outbound submissions using this domain are rejected until DNS is restored. |
