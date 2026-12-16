---
title: Introduction to Real-Time Events
description: How Corbie delivers mail events to your application through the Client Notification Stream, and how routing scripts call your services with signed HTTP requests.
sidebar:
  label: Webhooks & Events
  order: 5
---

Corbie connects to your application in two directions:

1. **[Client Notification Stream](client-notification-stream.md) (Corbie to you, durable):** a pull-based event stream per listener, read over `wss://` with the listener's credential. When notifications are enabled on the listener, an accepted message publishes an `accepted` event (inbound ones with a signed link to the raw `.eml`; on Submission listeners, none for a recipient suppressed at acceptance), and each delivery attempt publishes `attempt` events. The same events can also be POSTed to a listener [webhook subscription](client-notification-stream.md#receiving-events-on-a-webhook).
2. **[Webhook endpoints and `corbie.http`](webhooks.md) (a routing script asks you, synchronous):** a routing script calls one of your registered HTTPS endpoints while a message is being received, and uses the answer to decide what happens to it. Requests are HMAC-SHA256 signed, except to an endpoint with a stored third-party credential, which receives that credential instead.

## Choosing between them

| Capability | Client Notification Stream | `corbie.http` to a webhook endpoint |
| --- | --- | --- |
| **Purpose** | Receive mail and delivery outcomes | Make a routing decision with your own data |
| **Direction** | Your workers pull and `Ack` events | Corbie calls your HTTPS URL during `DATA` |
| **Needs a public URL?** | **No**: works behind NAT, in private networks, and on laptops | **Yes** |
| **Durability** | Kept 24 hours, redelivered until acknowledged | One attempt per call, bounded by an 800 ms ceiling |
| **Authentication** | The listener's credential | `X-Corbie-Signature` HMAC-SHA256, or the endpoint's stored credential |
| **Scaling** | Connections sharing a credential share the work queue | Your ingress |

To receive inbound mail in your application, use the stream. To let your service accept, reject, defer, or tag a message as it arrives, use `corbie.http`.

## Server-side integration references (`*_ref`)

Routing scripts never contain URLs, passwords, S3 keys, or signing secrets. You create a workspace integration (a relay, storage integration, webhook endpoint, forwarding destination, or auto-reply template) and declare its immutable **`*_ref`** in the script's `deps`:

```d2 title="Routing scripts reference server-side integrations by immutable ref"
direction: down

script: Routing script deps {
  shape: rectangle
}
ref: Immutable reference (webhook_ref / storage_ref / relay_ref) {
  shape: rectangle
}
secrets: Platform credential store {
  shape: rectangle
}
external: External destination (HTTPS / S3 / SMTP relay) {
  shape: rectangle
}

script -> ref: Safe to keep in source
ref -> secrets: Resolved per workspace at run time
secrets -> external: Authenticated with server-side credentials
```

## Explore events

- [Client Notification Stream](client-notification-stream.md): Connect over wss:// with your listener credential to pull durable accepted and per-attempt delivery events.
- [Webhook Endpoints & Signatures](webhooks.md): Register endpoints for corbie.http, verify X-Corbie-Signature headers, and rotate signing secrets.
- [Event Payloads & Raw Email Access](raw-email-access.md): Inspect the shared v1 event schema and stream raw .eml files using scoped 25-hour Bearer JWTs.
- [Stream Payloads Reference](../../reference/webhooks.md): Field-by-field schema for accepted events, the routing decision, and smtp and s3 attempt events.
