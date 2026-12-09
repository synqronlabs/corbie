---
title: Send emails with Next.js
description: Learn how to send your first email from Next.js with @corbie-js/mail and @corbie-js/react.
sidebar:
  order: 2
---

Send email from a Next.js App Router project with the `@corbie-js/mail` SDK and
[`@corbie-js/react`](https://www.npmjs.com/package/@corbie-js/react), which renders
a React component into the message body. The route handler runs on the server,
so your listener credential never reaches the browser.

This guide shows a route you can drop in. The
[Next.js examples](https://github.com/synqronlabs/corbie-examples/tree/main/nextjs)
implement every Corbie mail action as its own page with a working demo.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- **Node.js 20.9 or later**, or Bun, to run `next dev`.

## Guide

1. **Install the SDKs**

   ```bash title="pnpm"
   pnpm add @corbie-js/mail @corbie-js/react
   ```

   ```bash title="npm"
   npm install @corbie-js/mail @corbie-js/react
   ```

   ```bash title="yarn"
   yarn add @corbie-js/mail @corbie-js/react
   ```

   ```bash title="bun"
   bun add @corbie-js/mail @corbie-js/react
   ```

2. **Configure your credentials**

   Store the values from the dashboard in `.env` so Next.js loads them in
   development and production builds.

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

   ```tsx title="emails/welcome.tsx"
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

   ```tsx title="TypeScript"
   import { Client, Message } from "@corbie-js/mail";
   import { react } from "@corbie-js/react";
   import { WelcomeEmail } from "@/emails/welcome";

   export async function POST(request: Request) {
     const { to } = await request.json();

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
         .render(react(), <WelcomeEmail name="Ada" />),
     );

     await client.close();
     return Response.json({ messageRef: result.messageRef });
   }
   ```

   ```jsx title="JavaScript"
   import { Client, Message } from "@corbie-js/mail";
   import { react } from "@corbie-js/react";
   import { WelcomeEmail } from "@/emails/welcome";

   export async function POST(request) {
     const { to } = await request.json();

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
         .render(react(), <WelcomeEmail name="Ada" />),
     );

     await client.close();
     return Response.json({ messageRef: result.messageRef });
   }
   ```

## Examples

- [Next.js (TypeScript)](https://github.com/synqronlabs/corbie-examples/tree/main/nextjs/typescript): Every example with a working demo page and the code it runs.
- [Next.js (JavaScript)](https://github.com/synqronlabs/corbie-examples/tree/main/nextjs/javascript): The same walkthrough without TypeScript.
- [Send with React](https://github.com/synqronlabs/corbie-examples/blob/main/nextjs/typescript/app/api/send-react/route.tsx): The route this guide is based on.

The full example also covers server actions, attachments with `cid:` images,
`DELIVERBY` delivery deadlines, pre-serialized raw messages, a contact form, a
signup one-time-code flow, and MIME parsing.
