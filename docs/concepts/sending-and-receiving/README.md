---
title: Introduction to Listeners
description: Listeners are the isolated entry points where email enters Corbie—either from your applications (Submission) or from the Internet (MTA).
sidebar:
  label: Sending & Receiving
  order: 3
---

Every message that enters Corbie arrives through a **listener**. A listener is a logical workspace resource that defines:

1. **Direction (`listener_type`):** Is this traffic coming from your authenticated application (`submission`) or from external mail servers on the Internet (`mta`)?
2. **Stream classification (`stream_type`):** Is this `transactional` traffic (receipts, OTPs, alerts) or `marketing` traffic (newsletters, campaigns)?
3. **Policy boundary:** Which listener credentials, sending domains, inbound routes, and routing script apply to this traffic?

```d2 title="How Corbie separates Submission and MTA listeners"
direction: down

app: Your Application
sender: Remote Mail Server

submission: Submission Listener {
  shape: rectangle
}
mta: MTA Listener {
  shape: rectangle
}

outbound: Outbound Routing Script & Delivery
inbound: Inbound Routing Script & Effects

app -> submission: Credential + Sending Domain Policy
submission -> outbound
sender -> mta: Verified Inbound Route (MX)
mta -> inbound
```

## Choosing a listener type

| Property | Submission Listener (`submission`) | MTA Listener (`mta`) |
| --- | --- | --- |
| **Direction** | Outbound mail from your applications | Inbound mail from external SMTP servers |
| **Authentication** | Required (`STARTTLS` + SASL `AUTH PLAIN`/`LOGIN` with listener credential) | Public SMTP (no credential required to send to your MX; listener credentials are used only to read its [Client Notification Stream](../webhooks-and-events/client-notification-stream.md)) |
| **Domain Binding** | [Sending Domain Policy](../domains/sending-policies.md) (`exact` or `include_subdomains`) | [Inbound Routes](../domains/inbound-routes.md) (`TXT` + `MX`) |
| **Spam/Malware Scanning** | N/A | Optional [Rspamd](https://rspamd.com/) scanning (`rspamd_scanning_enabled`) |
| **Without a routing script** | Delivers every message through your workspace's leased pools for the stream type, or a shared pool if it leases none | Accepts and drops every message |

> [!WARNING]
> **`listener_type` and `stream_type` are immutable**
>
> Once a listener is created, its `listener_type` (`submission` or `mta`) and `stream_type` (`transactional` or `marketing`) cannot be changed. Create separate listeners for transactional and marketing workloads so bulk campaigns never delay password resets or receipts.

## Creating a listener

A new listener has no routing script, so it uses the listener-type default until you publish one on its [routing script](../routing-and-actions/routing-scripts.md). Publish a script on an MTA listener before pointing a domain's MX records at it.

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

const listener = await ws.listeners().create({
  displayName: "auth-transactional",
  listenerType: "submission",
  streamType: "transactional",
});

console.log("created listener", listener.id);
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
listener, err := ws.Listeners.Create(ctx, admin.CreateListenerInput{
    DisplayName:  "auth-transactional",
    ListenerType: admin.ListenerTypeSubmission,
    StreamType:   admin.CreatableListenerStreamTypeTransactional,
})
if err != nil {
    return err
}
log.Printf("created listener %s", listener.ID)
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Workspace ws = admin.workspace("acme-prod");

Listener listener = ws.listeners().create(b -> b
        .displayName("auth-transactional")
        .listenerType(ListenerType.SUBMISSION)
        .streamType(StreamType.TRANSACTIONAL));
```

```sh title="curl"
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "display_name": "auth-transactional",
    "listener_type": "submission",
    "stream_type": "transactional"
  }'
```

## Explore Sending & Receiving

- [Outbound Submission](outbound-submission.md): Connect over STARTTLS, authenticate with listener credentials, and understand message validation and Bcc handling.
- [High-Performance SMTP Extensions](smtp-extensions.md): Use CHUNKING (BDAT), BINARYMIME, DELIVERBY deadlines, REQUIRETLS, DSN, and PIPELINING.
- [Inbound Mail (MTA Listeners)](inbound-mta.md): Receive mail from the Internet with per-recipient routing contexts, SPF/DKIM/DMARC verification, and Rspamd scanning.
- [IP Pools & Outbound Delivery](ip-pools.md): Understand shared transactional/marketing pools, dedicated IP leases, delivery from edge agents, warmup schedules, and retry backoff.
