---
title: Quotas & Rate Limits
description: Understand workspace resource quotas, the guardrail profile they come from, and real-time traffic limits.
sidebar:
  order: 5
---

Every workspace has its own **resource quotas** and **traffic guardrails**. They come from a **guardrail profile** that the operator of your installation assigns to the workspace, optionally with per-workspace overrides, so each workspace is limited independently of every other. A workspace can also tighten its own MTA (inbound) rate limits, and each MTA listener can tighten them further.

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

Resource quotas bound how many configuration objects a workspace can hold—such as maximum domains, listeners, routing script size and retained revisions per listener, listener credentials (`max_listener_credentials`), webhook endpoints (`max_http_endpoints`), webhook subscriptions on one listener (`max_webhook_subscriptions_per_listener`), and recipient sets. Workspace users can read the effective limits and current usage; only the operator changes them, through the guardrail profile and its per-workspace overrides. One value is per workspace only: `mta_rspamd_scanning_enabled`, which allows [Rspamd scanning](../sending-and-receiving/inbound-mta.md#rspamd-spam--malware-scanning) on the workspace's MTA listeners, is set in its overrides and rejected in a profile; removing the overrides leaves it as it is.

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
- **Concurrency:** Bounds simultaneous SMTP sessions or in-flight messages. Submission applies it per source IP and per workspace; MTA applies it per source IP, workspace, and listener.

### 3. Submission vs. Inbound MTA protection

| Service | What is protected | Behavior when exceeded |
| --- | --- | --- |
| **Submission** | Per-source-IP session rate, burst, and concurrency; failed-authentication lockouts; and a per-workspace recipient-rate throttle scaled by workspace reputation, with its own concurrency cap. | Returns a temporary **`4xx`**: `421` for a source session limit, `451` for the workspace throttle, or `454` for an authentication lockout. Your application should keep the message queued and retry with exponential backoff + jitter. |
| **Inbound MTA** | Per-source limits, plus workspace and per-listener message, recipient, and task rates and concurrency. | Returns a temporary **`4xx`** (`421` for a session limit, `451` otherwise) so the sending server retries later without losing mail. |

## Inspecting quotas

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
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/quotas" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"
```

## Inspecting and tuning MTA rate limits

MTA rate limits control inbound acceptance: messages, recipients, generated tasks, and concurrency. Each workspace inherits the MTA's compiled-in default, then the operator's global override, then its guardrail profile (with any operator overrides). A workspace user can add a stricter **workspace override**, and each MTA listener can add a stricter **listener override**. Every value must be no higher than what it inherits; a wider value is rejected with `422` and code `mta_rate_limit_not_strict_enough`. Deleting an override restores inheritance.

| Scope | Endpoint | Read scope | Write scope |
| --- | --- | --- | --- |
| Workspace | `/v1/tenants/{slug}/mta-rate-limit-override` | `tenant.read` | `tenant.write` |
| MTA listener | `/v1/tenants/{slug}/listeners/{listener_id}/mta-rate-limit-override` | `tenant.read` | `tenant.write` |

Listener overrides apply only to MTA listeners; a submission listener is rejected. Every response reports the stored `override` (or `null`), the `inherited` policy, the `effective` policy, and an `effective_source` of `default`, `global`, `guardrail`, `tenant`, or `listener`.

### Workspace override

```ts title="TypeScript (@corbie-js/admin)"
const ws = admin.workspace("acme-prod");

const current = await ws.mtaRateLimits().get();
console.log(current.effective, current.effectiveSource);

await ws.mtaRateLimits().put({
  messageRatePerMinute: 600,
  recipientRatePerMinute: 1_200,
  taskRatePerMinute: 600,
  burst: 50,
  maxConcurrency: 8,
});
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")

current, err := ws.MTARateLimits.GetOverride(ctx)
if err != nil {
    return err
}
log.Printf("effective=%+v source=%s", current.Effective, current.EffectiveSource)

if _, err := ws.MTARateLimits.PutOverride(ctx, admin.MTARateLimitPolicy{
    MessageRatePerMinute:   600,
    RecipientRatePerMinute: 1200,
    TaskRatePerMinute:      600,
    Burst:                  50,
    MaxConcurrency:         8,
}); err != nil {
    return err
}
```

```java title="Java (sh.corbie:admin)"
Workspace ws = admin.workspace("acme-prod");

MTARateLimitOverride current = ws.mtaRateLimits().get();
System.out.println(current.effective() + " from " + current.effectiveSource());

ws.mtaRateLimits().put(new MTARateLimitPolicy(600, 1_200, 600, 50, 8));
```

```sh title="curl"
curl -sS "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/mta-rate-limit-override" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN"

curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/mta-rate-limit-override" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"message_rate_per_minute":600,"recipient_rate_per_minute":1200,"task_rate_per_minute":600,"burst":50,"max_concurrency":8}'
```

### Listener override

```ts title="TypeScript (@corbie-js/admin)"
const listener = await ws.listeners().get(listenerId);
const rateLimit = listener.mtaRateLimit();

await rateLimit.put({
  messageRatePerMinute: 300,
  recipientRatePerMinute: 600,
  taskRatePerMinute: 300,
  burst: 25,
  maxConcurrency: 4,
});

await rateLimit.delete();
```

```go title="Go (corbie-go/admin)"
if _, err := ws.MTARateLimits.PutListenerOverride(ctx, listenerID, admin.MTARateLimitPolicy{
    MessageRatePerMinute:   300,
    RecipientRatePerMinute: 600,
    TaskRatePerMinute:      300,
    Burst:                  25,
    MaxConcurrency:         4,
}); err != nil {
    return err
}
```

```java title="Java (sh.corbie:admin)"
Listener listener = ws.listeners().get(listenerId);

listener.mtaRateLimit().put(new MTARateLimitPolicy(300, 600, 300, 25, 4));
```

```sh title="curl"
curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$LISTENER_ID/mta-rate-limit-override" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"message_rate_per_minute":300,"recipient_rate_per_minute":600,"task_rate_per_minute":300,"burst":25,"max_concurrency":4}'
```
