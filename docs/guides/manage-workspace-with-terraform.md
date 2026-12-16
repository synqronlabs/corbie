---
title: Manage workspace configuration with Terraform
description: Use the first-party Corbie Terraform and OpenTofu provider to manage domains, listeners, routing scripts, and other workspace-scoped configuration as code.
sidebar:
  order: 7
---

The first-party [Corbie provider](https://registry.terraform.io/providers/synqronlabs/corbie/latest) works with Terraform 1.0+ and OpenTofu 1.6+ to manage the durable configuration of one Corbie workspace from HCL. You can keep domains, listeners, routing scripts, sending-domain policies, webhook endpoints, and other workspace-scoped resources in version control alongside the rest of your infrastructure. The provider is built on the official Go [`corbie-go/admin`](https://github.com/synqronlabs/corbie-go) SDK and calls the same [Control Plane API](../reference/api-conventions.md) as the admin SDKs.

## Prerequisites

- Terraform 1.0+ or OpenTofu 1.6+.
- A Corbie workspace slug, such as `acme-prod`.
- A [workspace API token](../concepts/identity/api-tokens-and-scopes.md) with the scopes for the resources you manage. For the example below, grant `domains.read`, `domains.write`, `domains.delete`, `listeners.read`, `listeners.write`, `listeners.delete`, `rules.read`, `rules.write`, and `rules.publish`—publishing and removing a routing script uses `rules.publish`. Add `credentials.write` when resources store integration secrets. Create the token in the dashboard or with `POST /v1/tenants/{slug}/api-tokens`.

Use a workspace API token, not a listener credential. When you configure the provider token in HCL, it is stored in Terraform state; prefer supplying it from the environment and protect your state.

## Configure the provider

The provider reads the workspace API token and workspace slug from its `token` and `workspace` attributes, or from `CORBIE_API_TOKEN` and `CORBIE_WORKSPACE` when those attributes are omitted. The example below declares input variables; supply their values through `TF_VAR_corbie_token` and `TF_VAR_corbie_workspace` rather than committing a token. To use `CORBIE_API_TOKEN` and `CORBIE_WORKSPACE` directly instead, remove the two variable blocks and the `token` and `workspace` arguments from the provider block. For an installation whose Control Plane API is not at the default address, set `base_url` or `CORBIE_BASE_URL`.

```hcl title="versions.tf"
terraform {
  required_providers {
    corbie = {
      source = "registry.terraform.io/synqronlabs/corbie"
    }
  }
}

variable "corbie_token" {
  type      = string
  sensitive = true
}

variable "corbie_workspace" {
  type = string
}

provider "corbie" {
  token     = var.corbie_token
  workspace = var.corbie_workspace
  # base_url = "@@CONTROL_PLANE_BASE_URL@@" # optional; or CORBIE_BASE_URL
}
```

## Create a domain, listener, and routing script

The provider manages the same workspace configuration you would create in the dashboard or through the API. This example creates a sending domain, creates a submission listener, grants the listener permission to send from the domain, and publishes a routing script:

```hcl title="corbie.tf"
resource "corbie_domain" "example" {
  domain_name          = "example.com"
  dmarc_report_address = "dmarc@example.com"
}

resource "corbie_listener" "outbound" {
  display_name  = "Outbound transactional"
  listener_type = "submission"
  stream_type   = "transactional"
}

resource "corbie_sending_domain_policy" "outbound" {
  listener_id = corbie_listener.outbound.id
  domain_ids  = [corbie_domain.example.id]
}

resource "corbie_routing_script" "outbound" {
  listener_id = corbie_listener.outbound.id
  source      = <<-EOT
    local deps = {}
    function handle(mail, corbie)
      return corbie.deliver:shared()
    end
  EOT
}
```

Run `terraform init`, `terraform plan`, and `terraform apply` (or the equivalent `tofu` commands) to apply the configuration.

## Publish DNS records

The provider manages the Corbie side of domain, inbound-route, and forwarding configuration. DNS publication and ownership verification stay outside Terraform's reconciliation loop: `corbie_domain` and `corbie_inbound_route` report their verification state and required DNS records as computed attributes, such as `required_customer_records`. Publish those records with your DNS provider or its Terraform provider, then refresh the Corbie resource to observe verification. Before you publish an inbound route's MX record, give Corbie's MX record the highest priority for the domain (the lowest preference number; 10 is suggested), and do not keep another MX record for that domain with a lower number—Corbie does not set or verify MX priority. See [Outbound DNS & CNAME Delegation](../concepts/domains/outbound-dns.md) for a sending domain's records and [Inbound Routes](../concepts/domains/inbound-routes.md) for the MX requirement.

`corbie_smtp_forward_destination` does not verify through DNS. Corbie emails a confirmation token to the destination address, and the recipient must confirm it before a routing script can use the destination.

## Resources and data sources

The provider includes matching resources and data sources for each workspace-scoped configuration area:

| Area | Resource and data source | Manages |
| --- | --- | --- |
| Domains | `corbie_domain` | Sending domains, DMARC report address, sending state, and required DNS records. |
| Sending-domain policies | `corbie_sending_domain_policy` | Domains a submission listener may send from. |
| Listeners | `corbie_listener`, `corbie_listener_notifications` | Submission and MTA listeners, Rspamd scanning, script body access, and client notifications. |
| Routing scripts | `corbie_routing_script` | The published Lua routing script of a listener. |
| Inbound routes | `corbie_inbound_route` | Routes from a domain to an MTA listener. |
| Recipient sets | `corbie_recipient_set` | Named recipient sets and their members. |
| Auto-reply templates | `corbie_auto_reply_template` | Auto-reply templates, content, headers, and active state. |
| Forwarding | `corbie_smtp_forward_destination` | Verified forwarding destinations. |
| SMTP relays | `corbie_smtp_relay` | SMTP relays used by routing scripts. |
| Storage | `corbie_storage_integration` | S3-compatible archive integrations. |
| Webhooks | `corbie_webhook_endpoint`, `corbie_webhook_subscription` | Endpoints, signing secrets, optional stored credentials, and listener subscriptions. |

Each resource page in the [provider documentation](https://registry.terraform.io/providers/synqronlabs/corbie/latest/docs) lists its schema, examples, and `terraform import` syntax. The provider [repository](https://github.com/synqronlabs/terraform-provider-corbie) tracks releases and source.

The provider deliberately does not manage workspace creation and closure, members, invites, API tokens, listener credentials, connected applications, billing and plans, platform resources, analytics, audit logs, suppressions, quotas, rate-limit overrides, or deliverability data. Those are interactive, secret-bootstrap, or operational concerns that do not belong in Terraform state. Manage them through the dashboard, API, or admin SDKs.

## Behavior to know

- **Workspace binding.** The provider configures a single workspace slug, and every resource and data source operates on that workspace.
- **Routing scripts publish revisions.** Creating or updating `corbie_routing_script` saves a draft revision and publishes it only if it validates. An invalid script fails the apply while leaving the previously published script live. Destroying the resource unpublishes the script so the listener uses its type default; Corbie retains revision history.
- **Singleton resources clear on destroy.** Destroying `corbie_sending_domain_policy` replaces the policy with no grants. Destroying `corbie_listener_notifications` disables notifications for the listener.
- **Secrets live in Terraform state.** The provider token, SMTP relay password, storage integration secret key, webhook endpoint signing secret, and stored webhook credential value are marked sensitive. Sensitive attributes are redacted from CLI output but still stored in state, so use encrypted remote state. Values the API never returns again are preserved from prior state; after an import, supply the relay password, storage secret key, or stored webhook credential again before applying. The webhook signing secret is returned only when the endpoint is created and is not available after import.
- **Server-side normalization.** Corbie normalizes auto-reply `html_body` content on write; the resource keeps your configured `html_body` and exposes the stored value as `stored_html_body`. Recipient-set member addresses are normalized to lowercase, while the resource preserves your configured casing and compares case-insensitively.

## Related

- [API Tokens & Scopes](../concepts/identity/api-tokens-and-scopes.md): workspace API tokens, listener credentials, and the scopes each role grants.
- [Outbound DNS & CNAME Delegation](../concepts/domains/outbound-dns.md): the four DNS records each sending domain needs.
- [Writing Routing Scripts](../concepts/routing-and-actions/routing-scripts.md): the Lua API published by `corbie_routing_script`.
