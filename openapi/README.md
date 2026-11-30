# Control-plane OpenAPI contract

This directory is the authoritative, OpenAPI-first contract for the control-plane HTTP API. An
operation is described here before it is implemented. Representation, pagination, mutation, error,
and tracing rules are in [`CONVENTIONS.md`](./CONVENTIONS.md).

## Ownership

- `openapi.yaml` and the files it references are the source of truth for the HTTP transport
  contract.
- `ogen.yaml` is the generator policy; the Makefile pins the ogen version.
- Generated Go code is written to `controlplane/api/gen`. It is gitignored and regenerated; never
  edit it by hand.
- Ogen types stay at the HTTP boundary. Resource services and the database must not depend on the
  generated package (`core/ARCHITECTURE.md`).
- The hosted product's operations are a separate contract in `cloud/openapi`.

## Clients

The ogen-generated Go package is server transport code, not a supported client. Consumers that need
bindings may generate their own from this contract; Corbie does not yet guarantee compatibility with
a particular client generator.

## Contract rules

- Use stable, unique `operationId` values.
- Use `/v2` in every path key; the generated server is mounted without path rewriting.
- Declare every success and expected error response.
- Follow `CONVENTIONS.md`; reusable parameters, headers, and responses belong under `components/`
  rather than being redefined per operation.
- Represent errors as RFC 9457 Problem Details using `application/problem+json`, with a stable
  `code` extension.
- Set `additionalProperties: false` on objects unless free-form data is an intentional part of the
  contract.
- Use Go RE2-compatible regular expressions. Do not use lookaheads or lookbehinds.
- Represent polymorphic payloads with explicit discriminators where possible.
- Keep structural wire validation in the contract. Tenant ownership, quotas, referential checks, and
  other domain validation remain explicit Go logic.
- Record authorization with `x-platform-only`, `x-tenant-bound`, and `x-required-scopes`. Generated
  request validation is not authorization.
- Do not configure ogen to ignore unsupported features. Generation must fail when the contract
  cannot be represented safely.
- Keep external `$ref` values relative to this directory. `tools/openapirefs` rejects URLs, absolute
  paths, and paths that escape it.

## Generation

```sh
make openapi
```

checks the references with `tools/openapirefs`, then generates `controlplane/api/gen`. `make
generate` runs it with the other generators, and CI generates before it builds, lints, or tests.

## Expected ogen diagnostics

Ogen reports two non-fatal warnings while generating this contract:

- Go canonicalizes `X-Trace-ID` and `WWW-Authenticate` as `X-Trace-Id` and `Www-Authenticate`. HTTP
  field names are case-insensitive, and the contract keeps the conventional spelling.
- Ogen does not itself enforce that an RFC 9457 body's `status` equals the HTTP response status.
  The problem constructors in `controlplane/api` derive both from the same status, and their tests
  assert it.

Convenient errors are disabled in `ogen.yaml` because the contract declares each expected error
response instead of using an OpenAPI `default` response.
