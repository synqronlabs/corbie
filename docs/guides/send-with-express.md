---
title: Send emails with Express
description: Learn how to send your first email from an Express route with @corbie-js/mail.
sidebar:
  order: 6
---

Send email from an Express API with the `@corbie-js/mail` SDK. Each route
handler creates its own client, so a route file can be copied on its own.

This guide shows a router you can drop in. The
[Express examples](https://github.com/synqronlabs/corbie-examples/tree/main/expressjs)
implement every Corbie mail action as its own self-contained route.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- **Node.js 22.18 or later**, which runs the example's TypeScript directly.

## Guide

1. **Install the SDK**

   ```bash title="pnpm"
   pnpm add @corbie-js/mail express
   ```

   ```bash title="npm"
   npm install @corbie-js/mail express
   ```

   ```bash title="yarn"
   yarn add @corbie-js/mail express
   ```

   ```bash title="bun"
   bun add @corbie-js/mail express
   ```

2. **Configure your credentials**

   Store the values from the dashboard in `.env` and load it when you start the
   server, for example with Node's `--env-file` flag.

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

   The example exports one `Router` per example and mounts it in `src/server.ts`
   with `app.use("/api/send-email", sendEmailRouter)`.

   ```ts title="TypeScript"
   import { Router, type Request, type Response } from "express";
   import { Client, Message } from "@corbie-js/mail";

   export const sendEmailRouter = Router();

   sendEmailRouter.post("/", async (req: Request, res: Response) => {
     const { to } = req.body;

     const client = new Client({
       host: process.env.CORBIE_HOST!,
       port: Number(process.env.CORBIE_PORT ?? @@SMTP_SUBMISSION_PORT@@),
       username: process.env.CORBIE_USERNAME!,
       secret: process.env.CORBIE_SECRET!,
     });

     const result = await client.send(
       new Message()
         .from(`Acme <${process.env.CORBIE_MAIL_FROM}>`)
         .to(to)
         .subject("Welcome to Acme")
         .text("This message was sent with @corbie-js/mail."),
     );

     await client.close();
     res.json({ messageRef: result.messageRef });
   });
   ```

   ```js title="JavaScript"
   import { Router } from "express";
   import { Client, Message } from "@corbie-js/mail";

   export const sendEmailRouter = Router();

   sendEmailRouter.post("/", async (req, res) => {
     const { to } = req.body;

     const client = new Client({
       host: process.env.CORBIE_HOST,
       port: Number(process.env.CORBIE_PORT ?? @@SMTP_SUBMISSION_PORT@@),
       username: process.env.CORBIE_USERNAME,
       secret: process.env.CORBIE_SECRET,
     });

     const result = await client.send(
       new Message()
         .from(`Acme <${process.env.CORBIE_MAIL_FROM}>`)
         .to(to)
         .subject("Welcome to Acme")
         .text("This message was sent with @corbie-js/mail."),
     );

     await client.close();
     res.json({ messageRef: result.messageRef });
   });
   ```

## Examples

- [Express (TypeScript)](https://github.com/synqronlabs/corbie-examples/tree/main/expressjs/typescript): Every example as a self-contained route with a JSON index.
- [Express (JavaScript)](https://github.com/synqronlabs/corbie-examples/tree/main/expressjs/javascript): The same API without TypeScript.

The full example also covers rendered templates, attachments with `cid:`
images, `DELIVERBY` delivery deadlines, pre-serialized raw messages, spam/ham
feedback, a signup one-time-code flow, and MIME parsing.
