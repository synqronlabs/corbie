# Style guide

Corbie follows [Effective Go](https://go.dev/doc/effective_go),
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments), and the
[Google Go style guide](https://google.github.io/styleguide/go/). This page records only the choices
those leave open, and the rules this repository enforces in CI. Consistency matters more than any
single rule here: code in one package should look like code in every other.

## Limits enforced in CI

| Measure | Limit | Linter |
| --- | --- | --- |
| Cyclomatic complexity per function | 15 | `gocyclo` |
| Cognitive complexity per function | 20 | `gocognit` |
| Function length | 80 lines | `funlen` |
| Nested `if` complexity | 5 | `nestif` |
| Parameters per function | 6 | `revive` `argument-limit` |
| Imports across forbidden boundaries | none | `depguard` (see ARCHITECTURE.md) |

A function over a limit is split, not excluded. An exclusion needs a comment naming the reason, and
the reviewer should expect the reason to be unusual, such as a generated protocol state table.

The limits apply to production code; test functions are exempt. They run from
`.golangci-limits.yml` in each module, through `tools/checklimits`, against the module's
`.limits-baseline`. The baseline held functions copied over a limit while the code was ported, keyed
by file, function, and linter; it is now empty and nothing adds to it. An entry that no longer fails
breaks the check.

Code on the mail path (`service/mta`, `service/submission`, `service/edge`, `routing/runtime`) is
pinned by characterization tests that record SMTP replies, published bus messages, and ledger
events for real message samples (`testutil/characterize`). A refactor keeps them green unchanged;
they change only in a commit that explains the behavior change.

## Packages and files

- Package names are short, lower case, one word, and never contain underscores:
  `submission`, not `smtp_submission`.
- A directory's name is its package's name.
- Do not name packages `util`, `common`, `helpers`, `base`, or `misc`.
- A package's doc comment, in `doc.go`, says what the package owns and what it does not.
- Name files by what they hold: `service.go`, `handler.go`, `errors.go`, `validate.go`,
  `store.go`. No version prefixes, and no `legacy_` files.
- Prefer one file per type when the type has more than a few methods.
- Keep a file under about 800 lines. A longer file is usually two concerns.
- Every source file (Go, protobuf, SQL, shell, C, and Lua) starts with the license header in
  [`tools/license-header.txt`](../tools/license-header.txt), before any build constraint: a
  copyright line and `SPDX-License-Identifier: AGPL-3.0-only`. `make license-headers` adds it and
  `make lint-license` checks it. Generated files and the vendored Lua carry none.

## Names

- Exported names do not repeat the package name: `domain.Service`, not `domain.DomainService`.
- Unexported names do not repeat what the package already says: inside `ratelimit`, write
  `tenantHeaders`, not `tenantControlPlaneOperationRateLimitHeaders`.
- A name longer than about 30 characters usually means the package is doing too much.
- OpenAPI `operationId`s are verbs plus a noun (`createDomain`). They become Go method names, so
  they follow the same rules.
- A workspace and a tenant are the same thing. Code and schema say `tenant`; anything a user reads
  (API paths and fields, dashboard, docs, error messages) says workspace. Never use account,
  organization, or customer for either.

## Functions

- Return early to keep the happy path at the left margin.
- A function does one thing at one level of abstraction. A function that validates, opens a
  transaction, maps errors, and publishes events is four functions.
- Constructors validate dependencies and return an error. Request paths never check for nil
  dependencies.
- No naked returns. No named results except for documentation or deferred error handling.
- Pass `context.Context` first. Never store it in a struct.

## Errors

- Wrap with context that the caller lacks: `fmt.Errorf("lock tenant %s: %w", id, err)`.
- Return typed or sentinel domain errors from business logic, and map them to protocol responses
  once, at the boundary.
- Never compare error strings or database constraint names outside the store package that owns the
  constraint. The store translates a constraint violation into a domain error.
- Handle an error once: return it with context, or log it at the boundary that decides. Do not log
  and return.
- Error messages never contain secrets, tokens, message content, or another workspace's data.

## Comments

- Every exported symbol has a doc comment starting with its name, saying what it is for.
- A comment explains intent, an invariant, or a non-obvious decision. It does not restate the code.
- A comment that would be true of any function ("implements the X operation for the calling
  tenant") is worse than none. Write the specific one or delete it.
- Keep comments accurate when the code changes. A wrong comment is a bug.

## Logging and telemetry

- Use `log/slog` with structured fields. Field names are `snake_case` and stable:
  `tenant_id`, `listener_id`, `message_id`.
- Log at the boundary that decides what happens next. Say whether the operation will retry.
- Never log secrets, tokens, message bodies, or full email addresses where a domain is enough.
- Metric and span names start with `corbie.` followed by the service: `corbie.egress.attempts`.
- A metric name says what is counted, without a `_total` or unit suffix; the unit goes in
  `WithUnit`. Durations are seconds (`s`, a Float64 histogram), sizes are bytes (`By`).
- Every histogram passes its buckets (`telemetry.FastDuration`, `SlowDuration`, `Age`, `Size`,
  `Count`); the SDK default buckets fit neither seconds nor bytes.
- Metric labels are bounded sets. A tenant, listener, domain, or address is never a label.
- A new or renamed metric is listed in `docs/reference/observability.md`.
- Span attributes follow the logging rules: an address or authentication identity goes on a span
  only as `telemetry.MailboxSpanAttributes` or `telemetry.HashLogValue` gives it, never as itself.
- A failure that ends an operation marks its span with `telemetry.RecordSpanError`; `RecordError`
  alone leaves the span looking successful. An outcome that is the remote side's, such as a bounce
  or a webhook endpoint's 500, is an attribute, not an error status.
- A consumer of a bus message starts its span from the message's headers (`StartConsumerSpan` or
  `ExtractContext`), so the work joins the trace that queued it.

## Tests

- Test behavior through a package's exported API. Test private helpers only when they hold real
  logic.
- Use table-driven tests where cases share a shape. Do not force it.
- A bug fix starts with a failing test.
- Characterization tests protect copied code before it is refactored. They record current
  behavior, including behavior that looks wrong, and change only in a deliberate commit.
- Integration tests use build tag `integration` and testcontainers. Unit tests need no network.
- Do not skip, weaken, or delete a test to make a suite pass.

## Go version

Both modules declare `go 1.27` with a pinned `toolchain` line. Use what the release gives where it
makes code simpler or tests deterministic; do not rewrite working code only to use a feature.

- **`testing/synctest`** for every test that depends on time or concurrency: warmup ramps,
  throttles, retry backoff, acknowledgement deadlines, and edge agent fetch loops. Use `synctest.Sleep`
  and `httptest.NewTestServer` (an in-memory network) inside bubbles. A test never calls
  `time.Sleep` to wait for something to happen.
- **Goroutine leaks.** Each service serves `/debug/pprof/goroutineleak` on its internal debug
  listener, never on a public one.
- **Profiler labels** go on long-lived goroutines (service, stream, pool) and now appear in crash
  tracebacks. Never put addresses, tokens, or message data in a label.
- **`encoding/json`** is now backed by the v2 implementation. The v1 API behaves the same, but error
  text can differ, so tests assert on behavior, not on JSON error strings. Customer-visible JSON
  (notifications, webhook bodies) is pinned byte for byte by tests. New code that parses untrusted
  JSON may use `encoding/json/v2`, which rejects invalid UTF-8 and duplicate names by default.
  Generated API code uses its own encoder and is unaffected.
- **Generic methods** are allowed when they remove duplication that exists in the code, as with any
  other generic.
- **`go fix` modernizers** run in their own commit, and their diffs are reviewed like any other
  change.
- **UUIDs** use the Go 1.27 standard `uuid` package everywhere: ogen's API types, sqlc's rows and
  parameters, and hand-written code. Nullable UUID columns are `*uuid.UUID`; non-nullable columns
  are `uuid.UUID`. Name-based UUIDs, which the standard package does not provide, are
  `uuidutil.NewSHA1` from `uuidutil`. Do not add `github.com/google/uuid` to a new file.
- **HTTP clients** no longer need to drain a response body before closing it; HTTP/1 `Body.Close`
  now does that, up to a limit.
- **Not used:** `GOEXPERIMENT=simd` and other experiments.

## Concurrency

- Every goroutine has an owner that stops it and waits for it.
- Prefer passing values over sharing memory. Document what a mutex guards beside the field.
- Respect context cancellation at every blocking call.

## Commits

- Conventional commits: `type(scope): summary`, imperative, 72 characters or fewer.
- A commit that copies code from mxRaven names its source in the body:
  `Ported from mxraven@<sha>: <old path>`.
- Copying and refactoring are separate commits.
