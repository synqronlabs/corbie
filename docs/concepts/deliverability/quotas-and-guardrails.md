---
title: Quotas & Rate Limits
description: Understand workspace resource quotas, the guardrail profile they come from, and real-time traffic limits.
sidebar:
  order: 5
---

Every workspace has its own **resource quotas** and **traffic guardrails**. They come from a **guardrail profile** that the operator of your installation assigns to the workspace, optionally with per-workspace overrides, so each workspace is limited independently of every other.

```d2 title="Each workspace has its own guardrails"
direction: down

profile: Guardrail profile (assigned by the operator)

workspaces: Isolated Workspaces {
  grid-rows: 2
  prod: Workspace A (acme-prod) {
    guardrails: Resource Quotas & Rate/Burst/Concurrency Guardrails
    safety: Reputation & Suppressions
  }
  staging: Workspace B (acme-staging) {
    guardrails: Tighter Guardrails
    safety: Independent Reputation
  }
}

profile -> workspaces.prod
profile -> workspaces.staging
```

This separation means a runaway loop or leaked listener credential in `acme-staging` hits `acme-staging`'s rate limit without exhausting `acme-prod`'s throughput or taking down your production listeners.

## The three control layers

### 1. Resource Quotas (`/v1/tenants/{slug}/quotas`)

Resource quotas bound how many configuration objects a workspace can hold—such as maximum domains, listeners, routing script size and retained revisions per listener, listener credentials (`max_listener_credentials`), webhook endpoints (`max_http_endpoints`), and recipient sets.

Query your current usage and effective limits at `GET /v1/tenants/{slug}/quotas`.

### 2. Traffic Guardrails (Rate, Burst, and Concurrency)

Live SMTP traffic is protected by three complementary dimensions:

```d2 title="How Burst, Sustained Rate, and Concurrency work together"
direction: down

incoming: Incoming Traffic
burst: 1. Burst (Absorbs short spikes)
rate: 2. Sustained Rate (Paces volume over time)
concurrency: 3. Concurrency (Caps simultaneous connections)
accepted: Accepted Work

incoming -> burst -> rate -> concurrency -> accepted
```

- **Burst:** Allows a short spike of messages (for example, an invoice batch job) to be accepted immediately without waiting.
- **Sustained Rate:** Paces continuous throughput over time once the burst bucket drains.
- **Concurrency:** Bounds the number of simultaneous open SMTP sessions or in-flight requests from a single caller.

### 3. Submission vs. Inbound MTA protection

| Service | What is protected | Behavior when exceeded |
| --- | --- | --- |
| **Submission** | Per-source-IP session budgets, failed-authentication lockouts, and per-tenant submission rate/concurrency limits. | Returns a temporary **`4xx`** SMTP code (`421` / `451`). Your application should keep the message queued and retry with exponential backoff + jitter. |
| **Inbound MTA** | Workspace and per-listener MTA rate limits (`/v1/tenants/{slug}/mta-rate-limit-override` and `/listeners/{id}/mta-rate-limit-override`). | Returns a temporary **`4xx`** deferral so legitimate remote mail servers automatically retry delivery a few minutes later without losing mail. |

## Inspecting and tuning MTA rate limits

You can inspect your workspace's effective MTA rate limits, and optionally configure a stricter override on a specific MTA listener via the Control Plane API or the admin SDKs:

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const ws = admin.workspace("acme-prod");

const quota = await ws.quotas().get();
console.log("effective quotas", quota.effective, "over limit", quota.overLimit);
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
quota, err := ws.Quotas.Get(ctx)
if err != nil {
    return err
}
log.Printf("profile=%s domains=%d", quota.Effective.ProfileRef, quota.Usage.Domains)
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);

TenantQuota quota = admin.workspace("acme-prod").quotas().get();
System.out.println(quota.effective() + " over limit " + quota.overLimit());
```

```sh title="curl"
# View workspace quotas and guardrails
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/quotas" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"

# View MTA rate-limit override
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/mta-rate-limit-override" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"
```
