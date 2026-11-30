# Control-plane OpenAPI v2 contract

This directory contains the authoritative, OpenAPI-first contract for the
incremental `/v2` control-plane HTTP API. Unlike the legacy v1 contract, a v2
operation must be described here before it is implemented.

The completed internal v1 retirement and its verification record are maintained in
[`../../v2-internal-retirement-tracker.md`](../../v2-internal-retirement-tracker.md).
Normative representation, pagination, mutation, error, and tracing rules are
defined in [`CONVENTIONS.md`](./CONVENTIONS.md).
Migration guidance for internal consumers is maintained in
[`../../v2-migration.md`](../../v2-migration.md).

## Ownership

- `openapi.yaml` and its referenced files are the source of truth for the v2
  HTTP transport contract.
- `ogen.yaml` is the pinned generator policy.
- Generated Go code is written to
  `internal/services/control-plane/apiv2`. It is gitignored and must be
  regenerated; never edit it manually.
- Ogen types must remain at the HTTP boundary. Database and domain packages
  must not depend on the generated package.
- `/v2` is the only supported versioned API. The retired v1 handlers and their
  internal compatibility DTOs have been removed.

## Supported artifacts and clients

The split files in this directory are the canonical source. CI also publishes
a bundled `control-plane-v2.openapi.yaml` artifact for tooling that requires a
single document. Generate the same bundle locally with:

```sh
make openapi-v2-bundle
```

No generated client SDK is supported or published during Phase 7. The
ogen-generated Go package is internal server transport code, not a Go client.
Consumers that need generated bindings may generate and own them from the
bundled contract, but mxRaven does not currently guarantee compatibility with
a particular client generator. Generating or adopting a dashboard TypeScript
client remains outside the approved Phase 7 scope.

## Contract rules

- Use stable, unique `operationId` values.
- Use `/v2` in every path key; the generated server is mounted without path
  rewriting.
- Declare every success and expected error response.
- Follow `CONVENTIONS.md`; reusable parameters, headers, and responses belong
  under `components/` rather than being redefined per operation.
- Represent errors as RFC 9457 Problem Details using
  `application/problem+json`, with a stable mxRaven `code` extension.
- Set `additionalProperties: false` on objects unless free-form data is an
  intentional part of the contract.
- Use Go RE2-compatible regular expressions. Do not use lookaheads or
  lookbehinds.
- Represent polymorphic payloads with explicit discriminators where possible.
- Keep structural wire validation in the contract. Tenant ownership, quotas,
  referential checks, and other domain validation remain explicit Go logic.
- Record authorization with `x-platform-only`, `x-account-bound`,
  `x-tenant-bound`, and `x-required-scopes`. Generated request validation is
  not authorization.
- Do not configure ogen to ignore unsupported features. Generation must fail
  when the contract cannot be represented safely.
- Keep external `$ref` values relative to this directory. The reference check
  rejects URLs, absolute paths, and paths that escape the v2 contract tree.

## Generation and validation

Generate the package with:

```sh
make generate-openapi-v2
```

Validate repository-local references and the contract through ogen with:

```sh
make openapi-v2-validate
```

Regenerate and compile the ignored ogen transport with:

```sh
make openapi-v2-generated-check
```

`make generate` also regenerates the package. CI generates `apiv2` together
with sqlc and protobuf output and passes all generated packages to downstream
build, lint, and test jobs as a short-lived artifact.

## Expected ogen diagnostics

Ogen may report two non-fatal warnings while generating this contract:

- Go canonicalizes `X-Trace-ID` and `WWW-Authenticate` as `X-Trace-Id` and
  `Www-Authenticate`. HTTP field names are case-insensitive, and the contract
  retains the conventional protocol spelling for readability.
- Ogen v1.24.0 does not itself enforce that an RFC 9457 body's `status` equals
  the HTTP response status. V2 constructors derive both values from the same
  status, and boundary/contract tests assert equality.

Convenient errors are disabled in `ogen.yaml` because v2 deliberately declares
each expected error response instead of using an OpenAPI `default` response.

Remaining internal implementation migration is recorded in
`docs/api/v2-internal-retirement-tracker.md`.
