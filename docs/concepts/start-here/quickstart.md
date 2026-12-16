---
title: Quickstart
description: Onboard a domain, configure a submission listener, send an email with standard or chunked SMTP, and watch real-time delivery events.
sidebar:
  order: 3
---

This guide walks you through setting up outbound email in Corbie from scratch, from verifying your domain to sending your first message and finally streaming live delivery attempts.

> [!TIP]
> **Prerequisites**
>
> You need an active Corbie workspace (`tenant_slug`, e.g. `acme-prod`). Remember, this guide uses **two different credentials**, and they are not interchangeable:
>
> - **Control Plane bearer token (`$CORBIE_API_TOKEN`)**: a workspace API token (`POST /v1/tenants/{slug}/api-tokens`), used in steps 1–3. It needs the `domains.write`, `listeners.write`, and `listener_credentials.write` scopes.
> - **Listener credential (`$CORBIE_KEY_PREFIX` + `$CORBIE_KEY_SECRET`)**: scoped to the listener created in step 2, used in step 4 to submit mail and to consume the notification stream. The secret is returned once when you mint it in step 3.
>
> See [API Tokens & Scopes](../identity/api-tokens-and-scopes.md) for how workspace API tokens are issued and where listener credentials come from.

## Procedure

1. ### Register your sending domain

   Add your domain to your workspace. Corbie returns four DNS instructions (three CNAME delegations and one DMARC TXT record) so you never have to modify your root `@` SPF record. You can do this on the dashboard, with the SDKs, or with the Terraform and OpenTofu provider.

   ```ts title="TypeScript (@corbie-js/admin)"
   import { AdminClient } from "@corbie-js/admin";

   const admin = new AdminClient({
     baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
     token: process.env.CORBIE_API_TOKEN!,
   });
   const ws = admin.workspace("acme-prod");

   const domain = await ws.domains().create("acme.com", "dmarc@acme.com");
   for (const record of domain.requiredCustomerRecords) {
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
   AdminClient admin = new AdminClient(
           "@@CONTROL_PLANE_BASE_URL@@",
           System.getenv("CORBIE_API_TOKEN"));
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

   Publish the four returned records (`bounces.acme.com`, `s1._domainkey.acme.com`, `s2._domainkey.acme.com`, and `_dmarc.acme.com`) at your DNS provider with HTTP proxying disabled. Once DNS propagates, the domain's `status` transitions to `verified`.

2. ### Create a submission listener & authorize the domain

   Create an outbound `submission` listener for your transactional stream and grant it permission to send from `acme.com`. These snippets continue from step 1, so your client and the `domain` you created are still in scope.

   ```ts title="TypeScript (@corbie-js/admin)"
   const listener = await ws.listeners().create({
     displayName: "app-transactional",
     listenerType: "submission",
     streamType: "transactional",
   });

   await listener.sendingDomainPolicy().update([
     { domainId: domain.id },
   ]);
   ```

   ```go title="Go (corbie-go/admin)"
   listener, err := ws.Listeners.Create(ctx, admin.CreateListenerInput{
       DisplayName:  "app-transactional",
       ListenerType: admin.ListenerTypeSubmission,
       StreamType:   admin.CreatableListenerStreamTypeTransactional,
   })
   if err != nil {
       return err
   }

   if _, err := ws.SendingDomainPolicies.Replace(ctx, listener.ID, admin.ReplaceSendingDomainPolicyRequest{
       Grants: []api.SendingDomainPolicyGrantRequest{
           {DomainID: domain.ID},
       },
   }); err != nil {
       return err
   }
   ```

   ```java title="Java (sh.corbie:admin)"
   Listener listener = ws.listeners().create(b -> b
           .displayName("app-transactional")
           .listenerType(ListenerType.SUBMISSION)
           .streamType(StreamType.TRANSACTIONAL));

   listener.sendingDomainPolicy().update(List.of(
           new SendingDomainPolicyGrantRequest(domain.id())));
   ```

   ```sh title="curl"
   # 1. Create the submission listener
   curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{
       "display_name": "app-transactional",
       "listener_type": "submission",
       "stream_type": "transactional"
     }'

   # 2. Authorize the listener to send from acme.com
   curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$LISTENER_ID/sending-domain-policy" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{
       "grants": [
         { "domain_id": "'"$DOMAIN_ID"'" }
       ]
     }'
   ```

   See [Introduction to Listeners](../sending-and-receiving/README.md) and [Sending Domain Policies](../domains/sending-policies.md) for the full option surface.

3. ### Mint a listener credential

   Create a credential for the listener. The response returns a `username` (your SMTP username) and a one-time `secret` (your SMTP password). This same credential also authenticates connections to the [Client Notification Stream](../webhooks-and-events/client-notification-stream.md).

   ```ts title="TypeScript (@corbie-js/admin)"
   const issued = await listener.credentials().create();
   // Store issued.username and issued.secret in your secret manager now.
   // The secret is returned once and cannot be retrieved again.
   ```

   ```go title="Go (corbie-go/admin)"
   issued, err := ws.ListenerCredentials.CreateCredential(ctx, listener.ID)
   if err != nil {
       return err
   }
   // Store issued.Username and issued.Secret in your secret manager now.
   // The secret is returned once and cannot be retrieved again.
   ```

   ```java title="Java (sh.corbie:admin)"
   IssuedListenerCredential issued = listener.credentials().create();
   // Store issued.username() and issued.secret() in your secret manager now.
   // The secret is returned once and cannot be retrieved again.
   ```

   ```sh title="curl"
   curl -sS -X POST "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$LISTENER_ID/credentials" \
     -H "Authorization: Bearer $CORBIE_API_TOKEN"
   ```

4. ### Send your first email (with `DELIVERBY` or `CHUNKING`)

   Install the mail SDK for your language and send a message. This step authenticates with the **listener credential** from step 3 (`username` + `secret`, not the Control Plane bearer token). The SDK connects over `STARTTLS` and negotiates Corbie's extended `CHUNKING` (`BDAT`) and `DELIVERBY` behavior automatically. If your environment can make HTTP requests but cannot speak SMTP, the same mail SDKs can submit over HTTPS to `POST /v1/messages`; see [Submitting over HTTPS](../sending-and-receiving/outbound-submission.md#submitting-over-https).

   ```ts title="TypeScript (@corbie-js/mail)"
   import { Client, Message } from "@corbie-js/mail";

   const client = new Client({
     host: "@@SMTP_SUBMISSION_HOST@@",
     username: process.env.CORBIE_KEY_PREFIX!,
     secret: process.env.CORBIE_KEY_SECRET!,
   });

   const result = await client.send(
     new Message()
       .from("Acme <receipts@acme.com>")
       .to("alex@example.net")
       .subject("Welcome to Acme")
       .text("Your workspace is ready."),
   );

   console.log("accepted as", result.messageRef);
   await client.close();
   ```

   ```python title="Python (corbie)"
   import os

   from corbie import Client, Message

   client = Client(
       host="@@SMTP_SUBMISSION_HOST@@",
       username=os.environ["CORBIE_KEY_PREFIX"],
       secret=os.environ["CORBIE_KEY_SECRET"],
   )
   try:
       result = client.send(
           Message()
           .from_("Acme <receipts@acme.com>")
           .to("alex@example.net")
           .subject("Welcome to Acme")
           .text("Your workspace is ready.")
       )
       print("accepted as", result.message_ref)
   finally:
       client.close()
   ```

   ```go title="Go (corbie-go/mail)"
   client, err := mail.New(
       mail.WithAddress("@@SMTP_SUBMISSION_HOST@@", mail.DefaultAddressPort),
       mail.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
   )
   if err != nil {
       return err
   }
   defer client.Close()

   result, err := client.Send(ctx, mail.NewMessage().
       From("Acme <receipts@acme.com>").
       To("alex@example.net").
       Subject("Welcome to Acme").
       Text("Your workspace is ready."))
   if err != nil {
       return err
   }
   log.Printf("accepted as %s", result.MessageRef)
   ```

   ```java title="Java (sh.corbie:mail)"
   SmtpConfig config = SmtpConfig.builder()
           .host("@@SMTP_SUBMISSION_HOST@@")
           .port(@@SMTP_SUBMISSION_PORT@@)
           .startTls()
           .credentials(System.getenv("CORBIE_KEY_PREFIX"), System.getenv("CORBIE_KEY_SECRET"))
           .build();

   Mail mail = MailBuilder.create()
           .from("Acme <receipts@acme.com>")
           .to("alex@example.net")
           .subject("Welcome to Acme")
           .textBody("Your workspace is ready.")
           .build();

   try (SmtpClient client = SmtpClient.connect(config)) {
       SendResult result = client.send(mail);
       System.out.println("accepted as " + result.messageRef());
   }
   ```

5. ### Watch delivery in real time

   Enable the [Client Notification Stream](../webhooks-and-events/client-notification-stream.md) on your listener to receive durable `accepted` and per-attempt `attempt` events over `wss://`, or query the [Mail Analytics API](../deliverability/analytics.md) for delivery rates and SMTP response breakdowns.

   First, turn the stream on. The response returns the `subject` and `consumer` your client binds to:

   ```ts title="TypeScript (@corbie-js/admin)"
   const setting = await listener.updateNotifications(true);
   console.log(setting.subject, setting.consumer);
   ```

   ```go title="Go (corbie-go/admin)"
   setting, err := ws.Listeners.SetNotifications(ctx, listener.ID, true)
   if err != nil {
       return err
   }
   log.Printf("subject=%s consumer=%s", setting.Subject, setting.Consumer)
   ```

   ```java title="Java (sh.corbie:admin)"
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

   Then connect with the listener credential (`username` + `secret`) and consume events. The SDK handles the WebSocket connection, consumer binding, and acknowledgement:

   ```ts title="TypeScript (@corbie-js/mail/notify)"
   import { NotificationClient } from "@corbie-js/mail/notify";

   const notifications = await NotificationClient.connect({
     url: "@@NOTIFICATIONS_URL@@",
     username: process.env.CORBIE_KEY_PREFIX!,
     secret: process.env.CORBIE_KEY_SECRET!,
     listener: listener.id,
   });

   await notifications.consume((event) => {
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
       listener=listener_id,  # the listener you created in step 2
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
   notifications, err := notify.New(
       notify.WithURL("@@NOTIFICATIONS_URL@@"),
       notify.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
       notify.WithListener(listener.ID.String()),
   )
   if err != nil {
       return err
   }
   defer notifications.Close()

   err = notifications.Consume(ctx, func(ctx context.Context, event notify.Event) error {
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
   try (NotificationClient notifications = NotificationClient.connect(NotificationClientOptions.builder()
           .url("@@NOTIFICATIONS_URL@@")
           .username(System.getenv("CORBIE_KEY_PREFIX"))
           .secret(System.getenv("CORBIE_KEY_SECRET"))
           .listener(listener.id())
           .build())) {
       // consume() blocks until a handler returns STOP, the client closes, or
       // the thread is interrupted. Keep per-event work inside the callbacks.
       notifications.consume(new NotificationCallbacks() {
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

   See the [Client Notification Stream](../webhooks-and-events/client-notification-stream.md) reference for the full event schema, acknowledgement semantics, and retention window.

## Next steps

Your new listener has no routing script yet, so it delivers everything through your workspace's leased pools for the stream type, or a shared pool if it leases none. When you want more control, such as tagging, a compliance Bcc, a dedicated pool, or a staging allowlist, publish a script on the listener's **Routing script** tab:

```lua
function handle(mail, corbie)
  corbie.header:set("X-Feedback-ID", "quickstart:" .. mail.tenant.slug)
  return corbie.deliver:shared()
end
```

- [Introduction to Routing Scripts](../routing-and-actions/README.md) explains the model, [Script Recipes](../routing-and-actions/recipes.md) has scripts to start from, and [Writing Routing Scripts](../routing-and-actions/routing-scripts.md) shows how to save, simulate, and publish from the admin SDKs.
- [Inbound Mail (MTA Listeners)](../sending-and-receiving/inbound-mta.md) sets up receiving mail for your domain.
- The [Sending Guides](../../guides/README.md) show the same send from your framework.
- The [Terraform and OpenTofu provider guide](../../guides/manage-workspace-with-terraform.md) manages the domain, listener, sending-domain policy, and routing script declaratively.
