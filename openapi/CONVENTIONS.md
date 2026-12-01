# Control-plane API conventions

These conventions are part of the authoritative `/v1` HTTP contract. New
resource families must follow them unless an operation documents a deliberate
exception in its OpenAPI description and the related migration documentation.

## Representations

- JSON property and query parameter names use `snake_case`.
- Resource identifiers use UUID strings. Human-readable identifiers use
  explicit names such as `slug` or `listener_ref`; a value called `id` is never
  a display name.
- Timestamps use OpenAPI `date-time`, are returned in UTC, and retain available
  sub-second precision. Durations use documented integer units rather than an
  OpenAPI `duration` format.
- An optional response property is omitted when no value exists. JSON `null`
  is used only when null is a meaningful domain value and the schema explicitly
  sets `nullable: true`.
- Collections are JSON arrays and are returned as `[]`, not `null`.
- Response objects set `additionalProperties: false` unless free-form data is
  an intentional part of that schema.

## Lists, filtering, and sorting

- Paginated lists use `page_size` and `page_token`. Operations that support full
  cursor navigation return available tokens in `X-Previous-Page-Token`,
  `X-Next-Page-Token`, and `X-Last-Page-Token`; omitting `page_token` always
  requests the first page. Other operations return `X-Next-Page-Token` only.
  `page_size` defaults to 100 and is limited to 500.
- Page tokens are opaque. Clients must not parse, construct, or persist them as
  durable resource identifiers. Invalid or expired tokens return `400` with
  code `invalid_page_token`.
- Tokens are keyset cursors bound to the tenant, active filters, ordering, and
  page size. Reusing a token with different list parameters returns `400`.
- Tokens are opaque API state, not authorization credentials; every page still
  performs normal authorization and tenant-scoped database queries. Pagination
  is not a database snapshot, so concurrent mutations may affect later pages.
- List ordering must be deterministic and include a unique tie-breaker. The
  operation description declares its default ordering.
- Filters are typed, allow-listed query parameters declared by each operation.
  The API does not define a free-form filter expression.
- Sorting is added only where a use case requires it. Each operation then
  declares an allow-list of sort fields and directions; arbitrary database
  column names are never accepted.
- Exact total counts are not returned unless an operation explicitly declares
  one. Missing direction tokens mean no page exists in that direction.

## Mutations

- `POST` creates or invokes a non-idempotent action, `PUT` fully replaces the
  writable representation at a known URI, and `DELETE` removes or schedules
  removal. Successful synchronous creates return `201` and a `Location` header;
  durable asynchronous creates or deletes return `202`. Successful replacements
  return `200`; synchronous deletes return `204` when no response body is useful.
- Writable `PUT` fields are required unless omission has defined replacement
  semantics. Server-owned fields are not accepted in mutation bodies.
- PATCH is not a default operation. A resource that needs partial updates
  must first define its media type and null/clear semantics in this document.
- The API does not currently promise generic `Idempotency-Key` replay. An operation
  with naturally idempotent storage or an operation-specific deduplication key
  documents that guarantee explicitly. Clients must not automatically retry a
  non-idempotent request after an uncertain outcome.
- Mutation handlers preserve the existing 2 MiB request-body limit. Oversized
  content returns `413` with code `request_too_large`.

## Errors

Errors use RFC 9457 Problem Details with `application/problem+json` and a
stable `urn:corbie:problem:<code>` type. `detail` and entries in `errors` must
be safe to expose and must not contain secrets or inappropriate tenant data.

Status categories are consistent across resources:

| Status | Meaning |
| --- | --- |
| `400` | Structurally malformed path, query, headers, body, or page token |
| `401` | Missing/invalid authentication or an unusable authenticated principal |
| `403` | Authenticated principal lacks tenant, platform, or scope access |
| `404` | Route or tenant-authorized resource does not exist |
| `405` | Route exists but does not support the request method |
| `409` | Current resource state, uniqueness, or lifecycle conflict |
| `413` | Request content exceeds the boundary limit |
| `415` | Unsupported request media type |
| `422` | Structurally valid request fails domain validation |
| `423` | The workspace is under an `access` hold, which refuses writes |
| `429` | Rate or quota limit prevents the operation |
| `500` | Unexpected internal failure |
| `502` | A required upstream returned an invalid or failed response |
| `503` | A required dependency is temporarily unavailable |

`errors` is optional and is used for actionable validation issues. Its
`pointer` is an RFC 6901 JSON Pointer when the issue targets request JSON.
Clients must branch on `code`, not on human-readable titles or details.
`Retry-After` may accompany `429` and `503` responses.

A workspace under an `access` hold refuses every write: each operation marked
`x-tenant-bound: true` with method `POST`, `PUT`, `PATCH`, or `DELETE` declares
`423` with code `tenant_held`, and reads keep working. The hold is released by
whoever set it; the problem does not say why it was set.

A closed workspace is read-only for its members until it is deleted: its
writes answer `409` with code `tenant_closed`, and its reads keep working.

Every authenticated operation marked `x-tenant-bound: true` is eligible for a
platform-managed tenant-wide operation rate limit. When a default policy exists
for its `operationId`, it may return `429` with `Retry-After`; if the configured
distributed limiter or policy lookup is unavailable, it fails closed with
`503`. Tenant-bound operations list these boundary responses alongside their
domain-specific responses.

## Tracing, authentication, and authorization

- Every declared response includes the optional `X-Trace-ID` header. Problem
  responses repeat the same identifier in `trace_id` when a valid trace exists.
- Standard W3C trace context headers are accepted by OpenTelemetry middleware;
  clients do not supply `X-Trace-ID` as a request identifier.
- Bearer authentication remains declared globally. Each operation is exactly one
  of `x-tenant-bound: true` (a workspace's operation, under `/v1/tenants/{slug}`),
  `x-user-bound: true` (a signed-in person's operation outside any workspace, such
  as `/v1/me`, which needs a session and no scope), `x-platform-only: true`, or
  public (`security: []`). Every operation that is not public declares
  `x-required-scopes`, as an empty list when it needs none. `make openapi`
  generates the fail-closed operation policy registry from these.
- Tenant authorization is necessary but not sufficient: handlers still verify
  ownership of referenced secondary resources before reading or mutating them.

## Contract implementation

- Declare every expected operation response explicitly. Ogen's convenient or
  default errors are not used.
- Transport validation handles wire shape and formats. Domain validation,
  ownership, state transitions, quotas, and side effects remain explicit Go
  logic.
- Ogen-generated Go remains an internal server transport boundary. Publishing
  supported client packages is a separate decision and does not block resource
  ports.
