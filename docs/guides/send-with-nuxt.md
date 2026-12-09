---
title: Send emails with Nuxt
description: Learn how to send your first email from a Nuxt server route with @corbie-js/mail.
sidebar:
  order: 5
---

Send email from Nuxt with the `@corbie-js/mail` SDK. A Nitro server route keeps
your listener credential on the server, and [`@corbie-js/vue`](https://www.npmjs.com/package/@corbie-js/vue)
renders Vue single-file components into the message body.

This guide shows a route you can drop in. The
[Nuxt examples](https://github.com/synqronlabs/corbie-examples/tree/main/nuxtjs)
implement every Corbie mail action as its own page with a working demo.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- **Node.js 22.12 or later**, or Bun, to run `nuxt dev`.

## Guide

1. **Install the SDK**

   ```bash title="pnpm"
   pnpm add @corbie-js/mail
   ```

   ```bash title="npm"
   npm install @corbie-js/mail
   ```

   ```bash title="yarn"
   yarn add @corbie-js/mail
   ```

   ```bash title="bun"
   bun add @corbie-js/mail
   ```

2. **Configure your credentials**

   Store the values from the dashboard in `.env`; Nuxt loads it in development.
   Deployments should set the same names as real environment variables.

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

   A file named `send-email.post.ts` under `server/api/` answers `POST` requests
   to `/api/send-email`.

   ```ts title="server/api/send-email.post.ts"
   import { Client, Message } from "@corbie-js/mail";

   export default defineEventHandler(async (event) => {
     const { to } = await readBody(event);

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
     return { messageRef: result.messageRef };
   });
   ```

> [!NOTE]
> **Vue email templates**
>
> Nitro bundles server routes with Rollup, which does not understand `.vue`
> files. The example adds `@vitejs/plugin-vue` to `nitro.rollupConfig` in
> `nuxt.config.ts`, then renders a shared single-file component with
> `@corbie-js/vue`'s `vue()` renderer:
>
> ```ts
> import { h } from "vue";
> import { vue } from "@corbie-js/vue";
> import Welcome from "#shared/emails/Welcome.vue";
>
> const message = new Message()
>   .from(`Acme <${from}>`)
>   .to(to)
>   .subject("Welcome to Acme")
>   .render(vue(), h(Welcome, { name: "Ada" }));
> ```

## Examples

- [Nuxt examples](https://github.com/synqronlabs/corbie-examples/tree/main/nuxtjs/typescript): Every example with a working demo page and the code it runs.
- [Vue email template](https://github.com/synqronlabs/corbie-examples/blob/main/nuxtjs/typescript/shared/emails/Welcome.vue): A shared single-file component rendered with @corbie-js/vue.

The full example also covers attachments with `cid:` images, `DELIVERBY`
delivery deadlines, pre-serialized raw messages, a signup one-time-code flow,
and MIME parsing.
