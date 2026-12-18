---
title: Reference
description: The Corbie control-plane API contract, the routing script reference, and event payloads.
---

These pages are the exact, versioned contracts behind the Corbie API and event
streams. The [Concepts](../README.md) and [Guides](../guides/README.md) topics explain how
to use them; these pages state what each field is.

- [API Conventions](api-conventions.md): Base URL, authentication, pagination, error codes, and idempotency shared by every control-plane endpoint.
- [Control Plane API](/docs/reference/api/): Generated OpenAPI v1 reference for workspaces, listeners, domains, routing scripts, suppressions, and analytics.
- [Routing Scripts](routing-scripts.md): The deps manifest, the mail facts, every corbie effect and helper, the limits, and the script API.
- [Stream Payloads & Signing](webhooks.md): Event fields and the routing decision on the client notification stream, and the signed headers on corbie.http requests.
- [Configuration](configuration.md): The deployment's configuration file, its sections, secret references, and the OpenBao login, for operators running Corbie.
- [Observability](observability.md): The traces, metrics, and logs every service emits, their names and units, and what a deployment provides for them.
