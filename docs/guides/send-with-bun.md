---
title: Send emails with Bun
description: Learn how to send your first email from a Bun script with @corbie-js/mail.
sidebar:
  order: 3
---

Bun runs TypeScript directly and loads `.env` automatically, so a first
Corbie send is a single file with no build step. The `@corbie-js/mail` SDK
negotiates `STARTTLS`, authenticates with your listener credential, and returns
the server's `messageRef`.

The [Bun examples](https://github.com/synqronlabs/corbie-examples/tree/main/bun)
implement every Corbie mail action as its own script.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- **Bun 1.2 or later**.

## Guide

1. **Install the SDK**

   ```bash
   bun add @corbie-js/mail
   ```

2. **Configure your credentials**

   Store the values from the dashboard in `.env`; Bun reads it in every script
   without extra flags.

   ```bash title=".env"
   # The submission endpoint shown in the dashboard.
   CORBIE_HOST=@@SMTP_SUBMISSION_HOST@@
   CORBIE_PORT=@@SMTP_SUBMISSION_PORT@@

   # The submission listener credential. The secret is shown only once.
   CORBIE_USERNAME=crb_tx_ab12cd34ef56
   CORBIE_SECRET=replace-me

   # A sender on a verified, granted sending domain.
   CORBIE_MAIL_FROM=noreply@your-domain.example
   ```

3. **Send an email**

   ```ts title="index.ts"
   import { Client, Message } from "@corbie-js/mail";

   const client = new Client({
     host: process.env.CORBIE_HOST!,
     port: Number(process.env.CORBIE_PORT ?? @@SMTP_SUBMISSION_PORT@@),
     username: process.env.CORBIE_USERNAME!,
     secret: process.env.CORBIE_SECRET!,
   });

   const result = await client.send(
     new Message()
       .from(`Acme <${process.env.CORBIE_MAIL_FROM}>`)
       .to("you@example.com")
       .subject("Hello from Corbie")
       .text("This message was sent with @corbie-js/mail."),
   );

   console.log(`Accepted as ${result.messageRef}`);
   await client.close();
   ```

   ```bash
   bun run index.ts
   ```

   The server's `messageRef` is the durable record of the accepted message. Record
   it so support and delivery feedback can be traced back to the send.

## Examples

- [Bun examples](https://github.com/synqronlabs/corbie-examples/tree/main/bun): Every mail action as a self-contained script.
- [Send an email](https://github.com/synqronlabs/corbie-examples/blob/main/bun/src/examples/send-email.ts): The script this guide is based on.

The full example also covers rendered templates, attachments with `cid:`
images, `DELIVERBY` delivery deadlines, pre-serialized raw messages, spam/ham
feedback, and MIME parsing.
