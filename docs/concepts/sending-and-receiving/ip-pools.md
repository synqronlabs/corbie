---
title: IP Pools, Warmup & Outbound Delivery
description: How Corbie isolates sending streams in IP pools, delivers from edge agents, warms up new IPs, and retries destination MX failures.
sidebar:
  order: 5
---

Once a message is accepted and its routing script chooses an outbound delivery (`corbie.deliver:shared`, `corbie.deliver:dedicated`, `corbie.deliver:smarthost`, `corbie.relay:smtp`, or `corbie.forward:smtp`), Corbie has already done everything that needs your configuration: the pool is chosen, the message is signed, and its delivery tasks are durably queued. Signing depends on the action: a submission `corbie.deliver:*` is signed with your workspace domain's DKIM key, while inbound mail sent on with `corbie.forward:smtp` or `corbie.relay:smtp` keeps the original message, gains a prepended `Authentication-Results` header, and is sealed with a platform ARC set rather than a workspace DKIM signature ([SPF, DKIM, DMARC & ARC](../domains/authentication.md)). Only then does your client receive `250`.

Delivery itself happens on **edge agents**: small Corbie processes on the machines that hold the sending IP addresses. Each agent pulls tasks from the queues of the pools its IPs belong to and delivers them from its own IPs.

```d2 title="From acceptance to the destination MX"
direction: right

accept: Acceptance (before 250) {
  script: Routing script
  pool: Pool choice + DKIM signing
}
queue: Pool queue (one per pool)
edge: Edge agents (hold the pool's IPs)
mx: Destination MX / smarthost

accept.script -> accept.pool
accept.pool -> queue: Delivery task
queue -> edge: Pulled by one agent
edge -> mx: SMTP from the pool's IPs
```

## Shared vs. dedicated IP pools

Corbie routes outbound direct-to-MX traffic through separate IP pools, so bulk traffic never harms critical transactional mail:

| Effect | IP pool used | Best for |
| --- | --- | --- |
| **`corbie.deliver:shared()`** | A shared platform pool for the listener's `stream_type` (`transactional` or `marketing`), even when your workspace leases dedicated pools. | Most teams starting out or sending moderate volume who want warmed reputation without managing dedicated IPs. |
| **`corbie.deliver:dedicated{ pool }`** | A dedicated IP pool leased to your workspace, named by its lease `ref`. | High-volume senders who want their IP reputation fully isolated, or who route specific domains or streams through specific IPs. |
| **`corbie.deliver:smarthost{ ref, pool }`** | Your dedicated `pool` when you name one; otherwise a pool reserved for relay traffic. The connection goes to the authenticated upstream SMTP relay `ref`. | Routing specific recipient domains or legacy workloads through an external SMTP gateway. |

When a script ends without a terminal call, or a listener has no script, Corbie uses the listener default: your workspace's leased pools for the listener's stream type, or a shared pool when it leases none. A workspace that leases pools for the stream type but has none that can send (every leased pool or all its IPs paused) has its mail refused with a temporary `451`, and the sender retries; the default never falls back to shared pools. Only an explicit `corbie.deliver:shared()` sends a leasing workspace's mail from shared pools.

When several shared pools serve one stream type, Corbie spreads recipients across them by weight. A newly added pool takes a small share and grows as its IPs warm up, so capacity can move between providers without a sudden change in where your mail comes from.

You can list the dedicated pools leased to your workspace with `GET /v1/tenants/{slug}/dedicated-ip-pools` or on the dashboard. Pools, IPs, leases, and warmup are managed by the operator of your Corbie installation.

> [!NOTE]
> **Dedicated pools are checked before acceptance**
>
> When a script names a dedicated pool, Corbie verifies that the pool is leased to your workspace and active before it accepts the message, for inbound relays as well as submitted mail. A pool that is not yours is never queued for, so mail cannot be sent across workspace boundaries; a pool that is not usable defers the message with a temporary failure.

## Warmup & destination throttling

Mailbox providers (Gmail, Yahoo, Outlook) watch traffic from new IP addresses closely and throttle aggressive senders with `421` or `4.7.x` deferrals. Warmup and throttling run on the edge agent that holds each IP, because it is the only process sending from that IP:

1. **Warmup steps:** A pool can have warmup steps: daily caps that rise from day 1 of each IP's warmup, which is when the IP first starts sending in that pool. The day's cap is spent as a steady rate across the day, with a bounded burst, never in one lump, and after the last step the last cap holds. An IP that has not sent for 30 days starts the ramp again from day 1. A pool without steps sends without a daily cap.
2. **Warmup as backpressure:** An agent whose IPs are young fetches fewer tasks, and other agents on the same pool take the rest. Your mail waits in the pool's queue rather than being pushed through a cold IP.
3. **Destination throttling:** Agents track responses per destination domain, remote MX host, and sending IP. When a remote MX signals backpressure (`421`, `450–452`, or `4.7.x` enhanced codes), the agent slows down to that destination, and pauses one IP for one destination automatically when its deferrals cross a threshold.

Smarthost relays judge credentials, not the sending IP's reputation, so relay traffic is exempt from warmup. A relay pool has no warmup steps, so its IPs send without a daily cap. A relay task that uses one of your dedicated pools waits its turn behind that pool's paced fetches like any other task, but it does not count against the IP's daily cap.

## Retries & terminal failures

When an attempt cannot be completed immediately, Corbie distinguishes between transient conditions that should be retried and permanent conditions that should fail fast:

| Condition | Outcome | Why |
| --- | --- | --- |
| `4xx` SMTP response, DNS temporary error (`dns_temporary`), TCP connect timeout (`connect_failure`, `timeout`), or `destination_throttled` | **Deferred (`deferred`)** | Retried automatically with jittered exponential backoff until whichever comes first: 24 hours after acceptance or the `DELIVERBY` deadline. A retry may come from another agent in the same pool. |
| `5xx` SMTP response (`smtp_permanent`) or no MX records (`no_mx_records`) | **Terminal failure (`failed`)** | Retrying will not succeed; recorded immediately and fed into bounce and suppression handling. |
| Remote MX lacks a required extension (`extension_smtputf8`, `extension_8bitmime`, `require_tls_unsupported`) | **Terminal failure (`failed`)** | If your message requires `SMTPUTF8` or `REQUIRETLS` and the recipient's MX does not support it, Corbie fails on the first attempt instead of retrying an impossible handoff for 24 hours. |

Suppression is checked when the message is accepted and again before every attempt, so an address suppressed while a message waits is not sent to.

Every attempt, whether `delivered`, `deferred`, `failed`, `expired`, or `suppressed`, is published in real time to your [Client Notification Stream](../webhooks-and-events/client-notification-stream.md) and recorded in [Mail Analytics](../deliverability/analytics.md).
