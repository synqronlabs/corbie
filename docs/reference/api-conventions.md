---
title: API Conventions
description: Cross-cutting behavior shared by the workspace control-plane API.
sidebar:
  order: 1
---

The Corbie control plane exposes JSON APIs under `/v1`. Workspace routes carry
the workspace slug in the path (`/v1/tenants/{slug}/...`) and require a bearer token (a workspace API token or a session) with the scopes
declared for that operation. The generated [control-plane reference](/docs/reference/api/)
is the authoritative list of request and response schemas.

## Paginated collection queries

Collection endpoints use `page_size` and `page_token`. When more rows are
available, the response includes the next offset in `X-Next-Page-Token`.

The following collections also support search and filters:

| Collection | Searchable fields for `q` | Filters |
| --- | --- | --- |
| Domains | domain name | `status`, `spf_verified`, `dkim_verified`, `dmarc_verified` |
| Inbound routes | domain name | `mta_listener_id`, `is_verified` |
| Workspace suppressions | email address | `reason` |
| Recipient sets | set ref, display name, description | none |
| Recipient-set members | email address | `added_from`, `added_to` |
| Audit log | actor ID, action, resource type, resource ID | `actor_kind`, `actor_id`, `action`, `resource_type`, `status`, `created_from`, `created_to` |

Search behavior is consistent across collections:

- Leading and trailing whitespace is removed from `q`.
- A non-empty `q` must contain 3–200 Unicode characters after trimming.
- Whitespace-only `q` values are ignored.
- Matching is a case-insensitive literal substring search. `%`, `_`, and `\`
  have no wildcard meaning.
- A collection's searchable fields are combined with OR.
- `q` and every supplied filter are combined with AND.
- Existing collection ordering is preserved before offset pagination is
  applied.

Timestamp filters use RFC 3339. A `*_from` bound is inclusive and a `*_to`
bound is exclusive.

For example:

```http
GET /v1/tenants/acme/domains?q=example&status=verified&spf_verified=true&page_size=50
```

This returns verified Acme domains whose name contains `example` and whose SPF
check currently passes.

## Sending-domain policies

Submission listeners have an explicit sending-domain allowlist:

```http
GET /v1/tenants/{slug}/listeners/{listener_id}/sending-domain-policy
PUT /v1/tenants/{slug}/listeners/{listener_id}/sending-domain-policy
```

New submission listeners start with an empty policy. `PUT` atomically replaces
the complete list, and an empty `grants` array disables every sending identity
for that listener.

Each grant contains a workspace-owned `domain_id` and one of these scopes:

- `exact`: authorize only the configured domain.
- `include_subdomains`: also authorize child sender domains.

Both `listeners.write` and `domains.write` are required to replace a policy.
The equivalent read scopes are required to retrieve it. Policy grants become
usable only while their domains are verified.

## Reserved system traffic

`stream_type = system` is reserved for mail the platform generates. A workspace
can create only `transactional` and `marketing` listeners; the API rejects any
other `stream_type`.

Auto-replies (`corbie.reply`) and messages an MTA listener forwards
(`corbie.forward:smtp`) are classified as `system` traffic regardless of the
listener's own stream, and are delivered from the installation's `system` IP
pools.
