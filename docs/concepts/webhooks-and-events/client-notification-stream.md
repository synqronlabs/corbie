---
title: Client Notification Stream
description: Pull durable, acknowledged acceptance and per-attempt delivery events over WebSocket (wss://) using your listener's existing credential, or have them POSTed to a webhook endpoint.
sidebar:
  order: 2
---

The Client Notification Stream is how your application receives mail and delivery outcomes from Corbie. Push delivery needs a public endpoint, TLS certificates, and ingress rules, and cannot easily be consumed from a background worker inside a private network or a developer laptop. For tools that can only receive HTTP, the same events can also be [POSTed to a webhook](#receiving-events-on-a-webhook).

Corbie's **Client Notification Stream** solves this with a pull-based **event stream** over WebSocket (`wss://`):

- **Zero new credentials:** Authenticate with the **exact same credential** (`username` and `secret`) you already use for SMTP submission on that listener (and you can mint credentials on MTA listeners specifically for stream consumption).
- **Pre-created durable consumer:** Enabling notifications on a listener automatically provisions a durable pull consumer (`notify-<listener_id>`) with **24-hour retention**.
- **Explicit acknowledgement & work-queue scaling:** Each event is redelivered until your worker calls `Ack()`. Multiple workers connecting with the same listener credential automatically share the durable consumer as a load-balanced work queue.
- **Strict workspace isolation:** Corbie issues a short-lived, least-privilege token scoped strictly to your listener's durable consumer and inbox prefix.

```d2 title="Client Notification Stream architecture"
direction: down

workers: Your Backend Workers (any language)
tier: Client-Facing Event Tier (WebSocket) {
  callout: Authenticates Listener credential
  mirror: Listener Event Stream & Durable Consumer (notify-listener)
}
hub: Corbie Runtime (Submission / MTA / SMTP & S3 Delivery)

workers -> tier.callout: Connect with listener credential (username + secret)
tier.callout -> tier.mirror: Grant pull & ack on notify-<listener_id>
hub -> tier.mirror: Publish .events.accepted, .events.attempt & .events.fault
tier.mirror -> workers: Pull & Explicitly Ack Events
```

## Event subjects per listener

When enabled, a listener publishes three event kinds under its subject namespace:

| Subject suffix | Event kind | When it is published | Includes `raw_email` JWT? |
| --- | --- | --- | --- |
| `tenant.<tenant_id>.listener.<listener_id>.events.accepted` | **`accepted`** | Immediately when a Submission or MTA listener accepts a message and its routing script resolves (even if the terminal action is `DROP`). On Submission listeners there is one per recipient, and none for a recipient suppressed when the message is accepted. | **Yes** on MTA listeners (~25h TTL); empty on Submission listeners |
| `tenant.<tenant_id>.listener.<listener_id>.events.attempt` | **`attempt`** | When a delivery channel starts an attempt (`attempted`) and again when it finishes (`delivered`, `deferred`, `failed`, or `expired`; SMTP also reports `suppressed`). | Never |
| `tenant.<tenant_id>.listener.<listener_id>.events.fault` | **`fault`** | When an MTA listener's routing script faults. The message is deferred with `451` and the sender retries, so there is no `accepted` event; this one explains why. At most one per script revision per minute from each MTA replica, with `suppressed_faults` counting the same-revision faults that replica did not report since its previous event. | Never |

MTA `accepted` payloads include the listener's `Authentication-Results` header in `headers[]` and in the raw `.eml` downloaded through `raw_email`; `raw_email.sha256_hex` covers that exact copy.

### Correlating side-effect attempts back to acceptance

When an inbound message's routing script triggers several effects (for example, `corbie.archive:s3` + `corbie.forward:smtp` + `corbie.relay:smtp`), each worker publishes its own `attempt` event tagged with `"channel": "s3" | "smtp"` and a **`correlation_id`** equal to the `task_id` of the `accepted` event. For outbound submission messages, the `attempt` event's `task_id` directly matches the `accepted` event's `task_id`.

## Enabling and consuming the stream

1. ### Enable notifications on your listener

   Call `PUT /v1/tenants/{slug}/listeners/{listener_id}/notifications`. The response returns the exact `subject` and `consumer` (`notify-<listener_id>`) so your client never has to construct them by hand.

   ```ts title="TypeScript (@corbie-js/admin)"
   import { AdminClient } from "@corbie-js/admin";

   const admin = new AdminClient({
     baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
     token: process.env.CORBIE_API_TOKEN!,
   });
   const listener = await admin.workspace("acme-prod").listeners().get(listenerId);

   const setting = await listener.updateNotifications(true);
   console.log(setting.subject, setting.consumer);
   ```

   ```go title="Go (corbie-go/admin)"
   ws := client.Workspace("acme-prod")
   setting, err := ws.Listeners.SetNotifications(ctx, listenerID, true)
   if err != nil {
       return err
   }
   log.Printf("subject=%s consumer=%s", setting.Subject, setting.Consumer)
   ```

   ```java title="Java (sh.corbie:admin)"
   AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", System.getenv("CORBIE_API_TOKEN"));
   Listener listener = admin.workspace("acme-prod").listeners().get(listenerId);

   ListenerNotificationSetting setting = listener.updateNotifications(true);
   System.out.println(setting.subject() + " " + setting.consumer());
   ```

   ```sh title="curl"
   curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$LISTENER_ID/notifications" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{
       "enabled": true
     }'
   ```

   ```json title="Response"
   {
     "enabled": true,
     "subject": "tenant.01958f00-1111-7000-8000-abcdef012345.listener.01958f10-3a00-7d12-9b11-001122334455.events.>",
     "consumer": "notify-01958f10-3a00-7d12-9b11-001122334455"
   }
   ```

2. ### Connect over `wss://` and pull events

   Connect to Corbie's client notification endpoint using your listener's credential (`username` as the username and `secret` as the password). The first-party mail SDKs wrap the connection, consumer binding, acknowledgement, and inbox prefix for you:

   ```ts title="TypeScript (@corbie-js/mail/notify)"
   import { NotificationClient } from "@corbie-js/mail/notify";

   const client = await NotificationClient.connect({
     url: "@@NOTIFICATIONS_URL@@",
     username: process.env.CORBIE_KEY_PREFIX!,
     secret: process.env.CORBIE_KEY_SECRET!,
     listener: listenerId,
   });

   await client.consume((event) => {
     if (event.kind === "accepted") {
       console.log("accepted", event.accepted.taskId);
     } else {
       console.log("attempt", event.attempt.channel, event.attempt.status);
     }
   });
   ```

   ```python title="Python (corbie.notify)"
   import os

   from corbie.notify import NotificationClient, NotificationKind

   with NotificationClient.connect(
       url="@@NOTIFICATIONS_URL@@",
       username=os.environ["CORBIE_KEY_PREFIX"],
       secret=os.environ["CORBIE_KEY_SECRET"],
       listener=listener_id,
   ) as client:
       for delivery in client.events():
           event = delivery.event
           if event.kind is NotificationKind.ACCEPTED:
               handle_accepted(event.accepted)
           else:
               handle_attempt(event.attempt)
           delivery.ack()
   ```

   ```go title="Go (corbie-go/mail/notify)"
   client, err := notify.New(
       notify.WithURL("@@NOTIFICATIONS_URL@@"),
       notify.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
       notify.WithListener(listenerID),
   )
   if err != nil {
       return err
   }
   defer client.Close()

   err = client.Consume(ctx, func(ctx context.Context, event notify.Event) error {
       switch {
       case event.Accepted != nil:
           log.Printf("accepted %s", event.Accepted.TaskID)
       case event.Attempt != nil:
           log.Printf("attempt %s: %s", event.Attempt.TaskID, event.Attempt.Status)
       }
       return nil
   })
   ```

   ```java title="Java (sh.corbie:mail)"
   try (NotificationClient client = NotificationClient.connect(NotificationClientOptions.builder()
           .url("@@NOTIFICATIONS_URL@@")
           .username(System.getenv("CORBIE_KEY_PREFIX"))
           .secret(System.getenv("CORBIE_KEY_SECRET"))
           .listener(listenerId)
           .build())) {
       // consume() blocks until a handler returns STOP, the client closes, or
       // the thread is interrupted. Keep per-event work inside the callbacks.
       client.consume(new NotificationCallbacks() {
           @Override
           public HandlerResult onAccepted(AcceptedMessage message) {
               System.out.println("accepted " + message.taskId());
               return HandlerResult.CONTINUE;
           }

           @Override
           public HandlerResult onAttempt(AttemptEvent event) {
               System.out.println("attempt " + event.channel() + ": " + event.status());
               return HandlerResult.CONTINUE;
           }
       });
   }
   ```

## Receiving events on a webhook

A tool that only speaks HTTP, such as a workflow automation platform, can receive the same events as POST requests instead of pulling them. Subscribe one of your workspace's [webhook endpoints](webhooks.md) to the listener, and choose the event types it receives. Reach the subscriptions from `listener.webhookSubscriptions()` or `ws.webhookSubscriptions(listenerId)` in TypeScript, `ws.WebhookSubscriptions` in Go, and `listener.webhookSubscriptions()` or `ws.webhookSubscriptions()` in Java:

```ts title="TypeScript (@corbie-js/admin)"
import { webhookEventType } from "@corbie-js/admin";

const ws = admin.workspace("acme-prod");
const subscriptions = ws.webhookSubscriptions(listenerId);
const subscription = await subscriptions.create({
  webhookEndpointId: endpointId,
  eventTypes: [webhookEventType.accepted, webhookEventType.attempt],
});

await subscription.replace([webhookEventType.fault]);
await subscription.delete();
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
subscription, err := ws.WebhookSubscriptions.Create(ctx, listenerID, admin.CreateWebhookSubscriptionRequest{
    WebhookEndpointID: endpointID,
    EventTypes:        admin.WebhookEventTypes{api.WebhookEventTypesItem_accepted, api.WebhookEventTypesItem_attempt},
})
if err != nil {
    return err
}
_, err = ws.WebhookSubscriptions.Replace(ctx, listenerID, subscription.ID, admin.ReplaceWebhookSubscriptionRequest{
    EventTypes: admin.WebhookEventTypes{api.WebhookEventTypesItem_fault},
})
if err != nil {
    return err
}
if err := ws.WebhookSubscriptions.Delete(ctx, listenerID, subscription.ID); err != nil {
    return err
}
```

```java title="Java (sh.corbie:admin)"
Listener listener = admin.workspace("acme-prod").listeners().get(listenerId);
WebhookSubscription subscription = listener.webhookSubscriptions()
        .create(CreateWebhookSubscriptionRequest.builder()
                .webhookEndpointId(endpointId)
                .eventTypes(WebhookEventType.ACCEPTED, WebhookEventType.ATTEMPT)
                .build());
subscription.replace(ReplaceWebhookSubscriptionRequest.builder()
        .eventTypes(WebhookEventType.FAULT)
        .build());
subscription.delete();
```

```sh title="curl"
curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$LISTENER_ID/webhook-subscriptions" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "webhook_endpoint_id": "01958f3a-77c0-7d12-9b11-001122334455",
    "event_types": ["*"]
  }'
```

`event_types` is required: one or more of `accepted`, `attempt`, and `fault`, or exactly `["*"]` for every type, including types added later. **Ignore event types your receiver does not recognise**, so a new type never breaks it. Change the selection with `PUT .../webhook-subscriptions/{subscription_id}`, and stop delivery with `DELETE`. Creating, changing, and deleting subscriptions needs the `webhook_subscriptions.write` and `webhook_subscriptions.delete` [scopes](../identity/api-tokens-and-scopes.md), so a token for an automation tool needs no listener scopes.

A listener can have several subscriptions, one per endpoint (10 by default; see [quotas](../deliverability/quotas-and-guardrails.md)). Each is independent: a tool that registers a test webhook beside its production one, and removes it afterwards, leaves the production subscription untouched. The endpoint must be active, and it cannot be deactivated or deleted while a subscription delivers to it. Deleting the listener deletes its subscriptions.

A subscription receives every event of its types published from the moment it is created. Events are published while the listener's notifications are enabled or it has at least one subscription, so a subscription works without enabling notifications. Each subscription has its own position in the stream, so it does not take events from your workers or from other subscriptions: each receives every event.

Each event is one request:

- `POST` to the endpoint URL, with the event JSON exactly as a worker would receive it as the body and `Content-Type: application/json`.
- `X-Corbie-Event` names the type: `accepted`, `attempt`, or `fault` today. `X-Corbie-Listener` is the listener.
- `X-Corbie-Webhook-ID` identifies the event and is the same on every retry, so use it to drop duplicates.
- The request is [signed](webhooks.md#signature-verification) with the endpoint's secret, like a `corbie.http` call. An endpoint with a [stored credential](webhooks.md#calling-a-third-party-api) carries that header instead of a signature. The first-party mail SDKs verify and decode these deliveries from `X-Corbie-Event` and the raw body; see [Notification webhook deliveries](webhooks.md#notification-webhook-deliveries).

Any `2xx` response acknowledges the event. Anything else, a redirect, no answer within 15 seconds, or a connection failure, is retried after 10 seconds, 30 seconds, 2 minutes, 10 minutes, 30 minutes, and then every hour, or after the delay a `Retry-After` header asks for (at most an hour). Retries stop when the event leaves the stream's 24-hour retention. After five failures in a row, Corbie also pauses sending that subscription new events for between 30 seconds and 5 minutes, until a delivery succeeds again. Events can arrive out of order, and more than once.

## Example `attempt` event (`smtp` channel)

Every outbound SMTP delivery attempt reports detailed protocol diagnostics:

```json
{
  "channel": "smtp",
  "task_id": "01958f40-9a10-7c22-8f00-112233445566",
  "tenant_id": "01958f00-1111-7000-8000-abcdef012345",
  "listener_id": "01958f10-3a00-7d12-9b11-001122334455",
  "status": "delivered",
  "attempt": 1,
  "accepted_at_utc": 1760544000,
  "occurred_at_utc": 1760544002,
  "source_ip": "198.51.100.24",
  "destination_domain": "example.net",
  "remote_host": "mx1.example.net",
  "smtp_code": 250,
  "enhanced_status_code": "2.0.0",
  "reason": "delivered",
  "remote_response": "250 2.0.0 OK queued as 4X9z1B2c"
}
```
