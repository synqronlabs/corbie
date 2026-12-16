---
title: Guides
description: Send your first email with Corbie in your stack, or manage workspace configuration as code with Terraform and OpenTofu.
---

These guides take you from a blank project to your first message sent through
Corbie, or manage your workspace configuration as code. Pick the stack or tool
you already use.
Every framework guide mirrors a complete,
runnable project in the
[Corbie examples repository](https://github.com/synqronlabs/corbie-examples),
so you can start from working code at any point.

## Before you start

Every guide connects to a **submission listener** over `STARTTLS` and
authenticates with a listener **credential**:

- Create a **submission listener** and copy its **submission endpoint** (for
  example `@@SMTP_SUBMISSION_HOST@@:@@SMTP_SUBMISSION_PORT@@`). Create a credential for the listener and
  store its secret safely — Corbie shows the secret only once.
- Verify a **sending domain** and grant it to that listener, so the address in
  the `From` header is authorized to send.

If your environment cannot speak SMTP, the same mail SDKs can
[submit over HTTPS](../concepts/sending-and-receiving/outbound-submission.md#submitting-over-https)
to `POST /v1/messages` with the same listener credential.

[Create a submission credential](create-a-listener-credential.md) walks
through both steps in the dashboard. For the concepts behind them, see
[Listeners](../concepts/sending-and-receiving/README.md) and
[Domains and sending policies](../concepts/domains/README.md).

## Node.js

- [Send emails with Node.js](send-with-nodejs.md): Plain Node.js scripts and every mail action with @corbie-js/mail.
- [Send emails with Next.js](send-with-nextjs.md): Route handlers, React email templates, and signup codes in the App Router.
- [Send emails with Bun](send-with-bun.md): Runnable Bun scripts with no build step.
- [Send emails with Astro](send-with-astro.md): API endpoints, server actions, and React templates in an Astro app.
- [Send emails with Nuxt](send-with-nuxt.md): Server routes and Vue email templates with @corbie-js/vue.
- [Send emails with Express](send-with-express.md): An Express API with one self-contained route per example.

## Go

- [Send emails with Go](send-with-go.md): The corbie-go SDK from a plain Go CLI.
- [Send emails with Gin](send-with-gin.md): A Gin REST API with one handler per example.

## Java

- [Send emails with Java](send-with-java.md): The sh.corbie:mail SDK from a plain Java program.
- [Send emails with Spring Boot](send-with-spring-boot.md): A Spring Boot API with one controller per example.

## Configuration as code

- [Manage workspace configuration with Terraform](manage-workspace-with-terraform.md): Manage domains, listeners, routing scripts, and other workspace-scoped resources with the Terraform and OpenTofu provider.
