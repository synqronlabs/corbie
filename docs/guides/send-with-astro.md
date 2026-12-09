---
title: Send emails with Astro
description: Learn how to send your first email from Astro with @corbie-js/mail and @corbie-js/react.
sidebar:
  order: 4
---

Send email from Astro with the `@corbie-js/mail` SDK and
[`@corbie-js/react`](https://www.npmjs.com/package/@corbie-js/react), which renders
a React component into the message body. A server endpoint keeps your listener
credential away from the browser and can run per request.

This guide shows an endpoint you can drop in. The
[Astro examples](https://github.com/synqronlabs/corbie-examples/tree/main/astro)
implement every Corbie mail action as its own page with a working demo.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- **Node.js 22.12 or later**, or Bun, to run `astro dev`.

## Guide

1. **Install the SDKs**

   ```bash title="pnpm"
   pnpm add @corbie-js/mail @corbie-js/react react react-dom
   ```

   ```bash title="npm"
   npm install @corbie-js/mail @corbie-js/react react react-dom
   ```

   ```bash title="yarn"
   yarn add @corbie-js/mail @corbie-js/react react react-dom
   ```

   ```bash title="bun"
   bun add @corbie-js/mail @corbie-js/react react react-dom
   ```

   Endpoints that send mail run on the server, so the project needs an SSR
   adapter. The example uses the Node adapter with `output: "server"`:

   ```js title="astro.config.mjs"
   import { defineConfig } from "astro/config";
   import node from "@astrojs/node";

   export default defineConfig({
     output: "server",
     adapter: node({ mode: "standalone" }),
   });
   ```

2. **Configure your credentials**

   Store the values from the dashboard in `.env`. Astro loads the file itself
   and server code reads the values through `import.meta.env`; nothing is
   exposed to the browser because the names do not use the `PUBLIC_` prefix.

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

3. **Create an email template**

   Write the email as a React component with plain elements and inline styles,
   so it renders safely in mail clients.

   ```tsx title="src/emails/welcome.tsx"
   export function WelcomeEmail({ name }: { name: string }) {
     return (
       <div style={{ fontFamily: "Arial, Helvetica, sans-serif", lineHeight: 1.6 }}>
         <h1 style={{ fontSize: "24px" }}>Welcome, {name}!</h1>
         <p>
           This message was rendered from React and sent with <code>@corbie-js/mail</code>.
         </p>
         <p style={{ color: "#666666" }}>The Acme team</p>
       </div>
     );
   }
   ```

4. **Send the email**

   Astro endpoints are plain `.ts` or `.js` files, so the element is built with
   `createElement`; the template itself stays JSX.

   ```ts title="TypeScript"
   import type { APIRoute } from "astro";
   import { createElement } from "react";
   import { Client, Message } from "@corbie-js/mail";
   import { react } from "@corbie-js/react";
   import { WelcomeEmail } from "../../emails/welcome";

   export const POST: APIRoute = async ({ request }) => {
     const { to } = await request.json();

     const client = new Client({
       host: import.meta.env.CORBIE_HOST,
       port: Number(import.meta.env.CORBIE_PORT ?? @@SMTP_SUBMISSION_PORT@@),
       username: import.meta.env.CORBIE_USERNAME,
       secret: import.meta.env.CORBIE_SECRET,
     });

     const result = await client.send(
       new Message()
         .from(`Acme <${import.meta.env.CORBIE_MAIL_FROM}>`)
         .to(to)
         .subject("Welcome to Acme")
         .render(react(), createElement(WelcomeEmail, { name: "Ada" })),
     );

     await client.close();
     return Response.json({ messageRef: result.messageRef });
   };
   ```

   ```js title="JavaScript"
   import { createElement } from "react";
   import { Client, Message } from "@corbie-js/mail";
   import { react } from "@corbie-js/react";
   import { WelcomeEmail } from "../../emails/welcome";

   export const POST = async ({ request }) => {
     const { to } = await request.json();

     const client = new Client({
       host: import.meta.env.CORBIE_HOST,
       port: Number(import.meta.env.CORBIE_PORT ?? @@SMTP_SUBMISSION_PORT@@),
       username: import.meta.env.CORBIE_USERNAME,
       secret: import.meta.env.CORBIE_SECRET,
     });

     const result = await client.send(
       new Message()
         .from(`Acme <${import.meta.env.CORBIE_MAIL_FROM}>`)
         .to(to)
         .subject("Welcome to Acme")
         .render(react(), createElement(WelcomeEmail, { name: "Ada" })),
     );

     await client.close();
     return Response.json({ messageRef: result.messageRef });
   };
   ```

## Examples

- [Astro (TypeScript)](https://github.com/synqronlabs/corbie-examples/tree/main/astro/typescript): Every example with a working demo page and the code it runs.
- [Astro (JavaScript)](https://github.com/synqronlabs/corbie-examples/tree/main/astro/javascript): The same walkthrough without TypeScript.
- [Send with React](https://github.com/synqronlabs/corbie-examples/blob/main/astro/typescript/src/pages/api/send-react.ts): The endpoint this guide is based on.

The full example also covers server actions, attachments with `cid:` images,
`DELIVERBY` delivery deadlines, pre-serialized raw messages, a contact form, a
signup one-time-code flow, and MIME parsing.
