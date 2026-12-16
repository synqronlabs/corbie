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
| `s1._domainkey.acme.com` | `CNAME` | `<token>.s1._domainkey.@@DKIM_DELEGATION_HOST@@` | Delegates one of the two RSA-2048 DKIM selectors. |
| `s2._domainkey.acme.com` | `CNAME` | `<token>.s2._domainkey.@@DKIM_DELEGATION_HOST@@` | Delegates the other selector. One selector signs and the other is the standby, which a key rotation writes its new key to. |
| `_dmarc.acme.com` | `TXT` | `v=DMARC1; p=quarantine; rua=mailto:dmarc@acme.com` | Publishes your domain's DMARC alignment policy and optional aggregate report address. |

> [!WARNING]
> **Disable HTTP proxying ("Orange Cloud") on CNAMEs**
>
> In Cloudflare and similar DNS providers, set all three CNAME records to **DNS only** (grey cloud). Enabling HTTP proxying intercepts DNS queries and prevents both Corbie and receiving mail servers from resolving your SPF, MX, and DKIM records.

## Registering a domain via API

Create a domain in your workspace using `POST /v1/tenants/{slug}/domains`. The response includes the `required_customer_records` array with the exact DNS names and values to copy into your DNS provider. The admin SDKs wrap the call and expose those records as typed objects. The Terraform and OpenTofu provider's `corbie_domain` resource does the same and exposes them as computed `required_customer_records`; see [Manage workspace configuration with Terraform](../../guides/manage-workspace-with-terraform.md).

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
  "verification_token": "vabcdefghijklmnopqrstuvwxyz",
  "sending_enabled": true,
  "dkim_active_selector": "s1",
  "dkim_rotated_at": "2026-12-12T09:30:00Z",
  "dkim_rotation_requested_at": null,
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
      "value": "vabcdefghijklmnopqrstuvwxyz.@@BOUNCES_DELEGATION_HOST@@",
      "verified": false
    },
    {
      "purpose": "dkim_active",
      "name": "s1._domainkey.acme.com",
      "type": "CNAME",
      "value": "vabcdefghijklmnopqrstuvwxyz.s1._domainkey.@@DKIM_DELEGATION_HOST@@",
      "verified": false
    },
    {
      "purpose": "dkim_staging",
      "name": "s2._domainkey.acme.com",
      "type": "CNAME",
      "value": "vabcdefghijklmnopqrstuvwxyz.s2._domainkey.@@DKIM_DELEGATION_HOST@@",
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
| `pending` | One or more required DNS or authentication checks fail. Beyond the four customer records, verification also needs Corbie's own published records (the SPF and MX records at the return-path target and the DKIM key records for both selectors) and a `_dmarc` policy of `p=quarantine` or `p=reject` with a matching `rua` when a report address is set. A domain can therefore stay `pending` while all four customer records resolve. |
| `verified` | `spf_verified`, `dkim_verified` (both `s1` and `s2`), and `dmarc_verified` all pass. While a [key rotation](#dkim-key-rotation) publishes a new standby key, the domain stays verified on its active selector for up to 48 hours. The domain is ready to send once granted in a [Sending Domain Policy](sending-policies.md). |
| `suspended` | A previously verified domain no longer passes required DNS checks (for example, if a CNAME was deleted or proxied). Once Corbie observes the suspension, outbound submissions using this domain are rejected until DNS is restored and the domain verifies again. Corbie checks DNS every five minutes, and submission listeners cache domain status for up to two minutes, so both suspension and recovery take effect within a few minutes rather than instantly. |

## DKIM key rotation

Corbie rotates every verified domain's DKIM key on a schedule, every 180 days unless the operator of your installation sets another interval. You can also start a rotation at once with `POST /v1/tenants/{slug}/domains/{domain_id}/dkim-rotation`. Rotation needs no change to your DNS, because both selectors are already delegated to Corbie:

1. Corbie writes a new key to the standby selector and publishes it. The active selector keeps signing.
2. Once DNS serves the new key, the standby becomes the active selector (`dkim_active_selector` changes), and the old key stays published as the new standby. Mail already signed with the old key keeps verifying.

While a rotation is in progress, the domain's `dkim_rotation_requested_at` is set; `dkim_rotated_at` is when the active selector last changed. A rotation request is refused with `409 dkim_rotation_not_allowed` unless the domain is verified, has no rotation in progress, and last rotated at least 7 days ago.

```ts title="TypeScript (@corbie-js/admin)"
const rotated = await domain.rotateDkimKey();
console.log(rotated.dkimActiveSelector, rotated.dkimRotatedAt, rotated.dkimRotationRequestedAt);
```

```go title="Go (corbie-go/admin)"
rotated, err := ws.Domains.RotateDKIMKey(ctx, domain.ID)
if err != nil {
    return err
}
log.Printf("selector=%s rotated=%v", rotated.DkimActiveSelector, rotated.DkimRotatedAt)
```

```java title="Java (sh.corbie:admin)"
Domain rotated = domain.rotateDkimKey();
System.out.println(rotated.dkimActiveSelector() + " " + rotated.dkimRotatedAt());
```

## Switching sending off and on

`POST /v1/tenants/{slug}/domains` on a domain the workspace already has for inbound mail only switches sending on for it and answers `200`. To switch sending off again without deleting the domain, replace the domain with `sending_enabled: false`:

```ts title="TypeScript (@corbie-js/admin)"
await domain.replace({ dmarcReportAddress: null, sendingEnabled: false });
await domain.replace({ dmarcReportAddress: "dmarc@acme.com", sendingEnabled: true });
```

```go title="Go (corbie-go/admin)"
_, err := ws.Domains.Replace(ctx, domain.ID, admin.ReplaceDomainInput{SendingEnabled: false})
if err != nil {
    return err
}
reportAddress := "dmarc@acme.com"
_, err = ws.Domains.Replace(ctx, domain.ID, admin.ReplaceDomainInput{
    DMARCReportAddress: &reportAddress,
    SendingEnabled:     true,
})
if err != nil {
    return err
}
```

```java title="Java (sh.corbie:admin)"
domain.replace(null, false);
domain.replace("dmarc@acme.com", true);
```

```bash
curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/domains/$DOMAIN_ID" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"sending_enabled": false, "dmarc_report_address": null}'
```

Both fields of `PUT /v1/tenants/{slug}/domains/{domain_id}` are required. Switching sending off undoes only what switching it on did:

- Corbie queues the removal of the platform's records for the domain (the bounce, DKIM, and DMARC targets your CNAMEs point at) and of its DKIM keys. You can then remove the four records from your DNS.
- The domain, its [inbound route](inbound-routes.md), and every [sending-domain-policy](sending-policies.md) grant that names it stay. Submissions from the domain are refused until sending is switched on again, and the grants then apply again unchanged. Submission servers cache a domain for up to two minutes, so a submission already authorized for the domain can still be accepted within two minutes of switching sending off.
- If Corbie is publishing the domain's records or rotating its DKIM key when you switch sending off, the request waits for that to finish, so the removal never runs before it.
- `dmarc_report_address` must be `null` while sending is off; any other value, including an empty string, is refused with `422`.

Send `sending_enabled: true` to switch sending on again. Corbie generates new DKIM keys, publishes the platform's records, and verifies the domain again, as for a new domain; the four records you publish keep the same names and values.

| Case | Result |
| --- | --- |
| `sending_enabled` already has the value sent | Nothing about sending changes. With sending on, the report address is replaced and verification runs again. |
| Switching on before the removal queued by switching off has run | `409 sending_cleanup_pending`. Retry shortly. |
| The workspace is on hold | `423 tenant_held`, before anything changes. |
| The workspace is closed | `409 tenant_closed`, before anything changes. |

Deleting the domain with `DELETE /v1/tenants/{slug}/domains/{domain_id}` removes the domain and its inbound route as well.
