---
title: Corbie Documentation
description: Programmable SMTP infrastructure, real-time delivery streaming, and full-fidelity mail routing for developers.
---

## Official SDKs

We maintain first-party SDKs for every integration surface, and the guides in this documentation use them for their runnable examples. Raw **`curl`** examples are kept alongside so the underlying HTTP API contract stays visible.

| Language | Mail runtime | Control Plane API |
| --- | --- | --- |
| **TypeScript** | [`@corbie-js/mail`](https://synqronlabs.github.io/corbie-js) | [`@corbie-js/admin`](https://synqronlabs.github.io/corbie-admin-js/) |
| **Python** | [`corbie`](https://synqronlabs.github.io/corbie-py/) | — |
| **Go** | [`corbie-go/v2/mail`](https://github.com/synqronlabs/corbie-go) | [`corbie-go/v2/admin`](https://github.com/synqronlabs/corbie-go) |
| **Java** | [`sh.corbie:mail`](https://synqronlabs.github.io/corbie-java/mail/) | [`sh.corbie:admin`](https://synqronlabs.github.io/corbie-java/admin/) |

The mail SDKs cover SMTP and HTTPS submission, signed endpoint-call and notification webhook verification, inbound MIME parsing, the client notification stream, and recipient feedback. The admin SDKs cover workspace configuration: domains, listeners, webhook subscriptions, routing scripts, suppressions, and analytics.

> [!NOTE]
> **Two credential planes**
>
> Corbie uses two different credentials, and they are not interchangeable:
>
> - **Control Plane bearer token** is a scoped [workspace API token](concepts/identity/api-tokens-and-scopes.md). It authorizes the Control Plane API and the admin SDKs: domains, listeners, routing scripts, suppressions, and analytics.
> - **Listener credentials** (`username` + `secret`) are scoped to a single listener. They authorize SMTP or HTTPS submission and that listener's [Client Notification Stream](concepts/webhooks-and-events/client-notification-stream.md).
>
> In the SDKs, the admin library takes the Control Plane bearer token and the mail library takes a listener credential.
>
> The examples in this documentation name the credential they use. See [API Tokens & Scopes](concepts/identity/api-tokens-and-scopes.md) for how to create each.

## Configuration as code

The first-party [Terraform and OpenTofu provider](https://registry.terraform.io/providers/synqronlabs/corbie/latest) manages the durable configuration of a workspace from HCL: domains, listeners, routing scripts, sending-domain policies, inbound routes, recipient sets, auto-reply templates, forwarding destinations, SMTP relays, storage integrations, and webhook endpoints and subscriptions. It uses the same scoped workspace API token as the admin SDKs.

See [Manage workspace configuration with Terraform](guides/manage-workspace-with-terraform.md) for setup and examples, and the [provider documentation](https://registry.terraform.io/providers/synqronlabs/corbie/latest/docs) for every resource and data source.

## Use with coding agents

Install the Corbie integration skill in Claude Code, Codex, OpenCode, Cursor, or another Agent Skills client:

```sh
npx skills add synqronlabs/corbie --skill corbie-integration
```

Once deployed, `npx skills add corbie.sh --skill corbie-integration` installs the same skill from this site's well-known endpoint. The skill routes an agent to the right references for submission, inbound MTA listeners, Lua routing scripts, webhooks, and the Control Plane API; see [skills/corbie-integration/SKILL.md](../skills/corbie-integration/SKILL.md).

## Start here

- [Why Corbie](concepts/start-here/why-corbie.md): See how protocol-native SMTP extensions, programmable routing scripts, and real-time event streaming set Corbie apart.
- [Quickstart](concepts/start-here/quickstart.md): Verify a domain with 4 DNS records, create a listener, send your first message, and stream live delivery events.
- [Sending Guides](guides/README.md): Send your first email with Corbie in the language or framework you already use, from Node.js to Go and Java.
- [Terraform & OpenTofu Provider](guides/manage-workspace-with-terraform.md): Manage domains, listeners, routing scripts, and other workspace-scoped configuration from HCL.
- [How Email & Corbie Work](concepts/start-here/how-email-works.md): Build a clear mental model of envelopes, headers, submission vs. inbound MTA relay, and SMTP delivery states.
- [Users, Workspaces & Members](concepts/identity/README.md): Understand how Corbie isolates domains, credentials, routing policies, and sender reputation per workspace.

## Explore by topic

- [Domains & DNS](concepts/domains/README.md): CNAME delegation, per-listener sending policies, inbound MX routes, and SPF/DKIM/DMARC/ARC authentication.
- [Sending & Receiving](concepts/sending-and-receiving/README.md): Submission and MTA listeners, SMTP extensions, per-recipient inbound contexts, and dedicated IP pools.
- [Routing Scripts](concepts/routing-and-actions/README.md): Decide what happens to every message in a few lines of sandboxed Lua: archive, forward, relay, reply, reject, or defer.
- [Webhooks & Event Stream](concepts/webhooks-and-events/README.md): The pull-based notification stream, webhook subscriptions, signed corbie.http calls to your services, and scoped JWT access to raw .eml messages.
- [Deliverability & Analytics](concepts/deliverability/README.md): Bounce/ARF correlation, RFC 8058 one-click unsubscribes, automatic suppressions, and mail analytics.
- [Control Plane API Reference](/docs/reference/api/): Complete OpenAPI v1 reference for workspaces, listeners, domains, routing scripts, webhook endpoints, and analytics.
- [Routing Scripts Reference](reference/routing-scripts.md): Every fact, effect, helper, and limit available to a routing script.
