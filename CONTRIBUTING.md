# Contributing to Corbie

Thank you for helping. This document explains how to propose a change and what a change needs
before it can be merged.

Security vulnerabilities are not reported here: follow [`SECURITY.md`](SECURITY.md).

Everyone taking part in the project follows the [Code of Conduct](CODE_OF_CONDUCT.md). Report
conduct problems to [abuse@corbie.sh](mailto:abuse@corbie.sh).

## Before you start

Open an issue before starting anything larger than a small fix, and say what you intend to change
and why. Changes to public behavior, the control-plane API, the configuration schema, stored
schema, or anything touching security and workspace isolation are agreed in the issue first.

## Contributor license agreement

Contributions need a signed contributor license agreement. The first time you open a pull request, a
bot asks you to sign the [individual agreement](legal/individual-cla.md); the pull request can be
merged once you have. It licenses your contribution to Synqronlabs Private Limited, which
publishes Corbie; you keep the copyright. If your employer owns what you write, it signs the
[corporate agreement](legal/corporate-cla.md) and names you in it.

## Setting up

You need the Go toolchain pinned in [`go.mod`](go.mod), `make`, and Docker or Podman. Then:

```sh
make lint-deps   # the pinned linters
make generate    # generated code and the routing-script sandbox
```

Generated code (sqlc, ogen, protobuf, and mocks) is never edited by hand and never committed. Change
its source and run `make generate`. [`deploy/local/README.md`](deploy/local/README.md) describes the
local stack that `make dev-up` runs.

## Writing the change

Read [`ARCHITECTURE.md`](ARCHITECTURE.md) for where code belongs and which way dependencies point,
and [`docs/style.md`](docs/style.md) for the conventions the checks enforce, including the function
size limits.

In order, the priorities are correctness, simplicity, readability, operational safety, and then
performance with evidence. Prefer boring, explicit code, and do not add an abstraction until the
duplication it removes exists.

- **Workspaces are security boundaries.** Verify ownership before reading or changing any resource a
  request references, including references inside routing scripts and integrations. Authorization
  happens at the route and again at the database boundary; keep both.
- **Secrets.** Never put credentials, keys, or tokens in code, configuration, tests, or logs. Never
  log message content.
- **Errors and logging.** Handle an error once, with context, and map domain errors to protocol
  responses only at the boundary. Log with `log/slog`.
- **Goroutines.** Every goroutine has an owner that stops it, and respects context cancellation.
- **Dependencies.** The standard library first, then an existing dependency, then a mature library.
  Never reimplement protocols, cryptography, parsers, or authentication.
- **Schema.** Change it only through a new migration in
  [`store/postgres/migrations`](store/postgres/migrations), safe for existing rows and for a rolling
  deployment. Say so in the pull request if a migration removes or rewrites data.
- **The API.** [`openapi/`](openapi/) is the control-plane contract; change it there, never with
  hand-written types that duplicate it.

## Tests

Tests are part of the change. A bug fix starts with a test that fails without it; a feature starts
with the smallest test that states its behavior. Test behavior through exported APIs. Mail-path
changes keep the characterization tests passing, and change them only in a commit that explains why.

## Documentation

A behavior change is incomplete without its documentation, updated in the same pull request:

| Area | Document |
| --- | --- |
| Control-plane API | [`openapi/`](openapi/) |
| Structure and dependency rules | [`ARCHITECTURE.md`](ARCHITECTURE.md) |
| Concepts, guides, and references | [`docs/`](docs/README.md) |
| Conventions | [`docs/style.md`](docs/style.md) |

When you rename or remove something, search the documentation for every reference to it.

## Checks

Run `make check` before opening a pull request; continuous integration runs the same target. It
runs, in order:

```sh
make fmt-check            # gofmt and goimports; `make fmt` fixes what it reports
make lint                 # golangci-lint, including the dependency rules
make lint-proto           # buf lint over the protobuf sources
make lint-limits          # the function limits in docs/style.md
make lint-license         # the license header on every source file
make check-boundary       # the terms the open core must not name
make check-mod            # go.mod and go.sum are tidy
make check-deploy         # the Kubernetes base renders into valid objects
make check-deploy-local   # so does the local overlay
make test                 # unit tests with the race detector
```

A pull request merges only when `make check`, `Integration tests`, `Image`, and the CLA check have
passed, and only by squashing, so its title becomes the commit on `main`. Say in the pull request
which checks you ran. Run `make test-integration` (it needs Docker) when the change touches the database, the bus, or a
service's wiring, and `make check-deploy` when it touches `deploy/`. Do not skip, weaken, or delete a
test to make a suite pass.

## Commits and pull requests

- Conventional commits: `type(scope): summary`, imperative, 72 characters or fewer, for example
  `fix(submission): reject an empty MAIL FROM on listeners that need one`.
- Keep a pull request to one change. Refactoring goes in its own commit, separate from the
  behavior it prepares for.
- Never commit secrets, `.env` files, or local credentials.

## Dependencies

[Renovate](https://docs.renovatebot.com/) opens one grouped pull request a week per ecosystem for
minor and patch updates, after a three-day minimum release age (`renovate.json`). The pinned Go
tools in `Makefile` and `tools/versions.mk` carry a `# renovate:` comment naming their module.
Renovate cannot generate source, so its own `go mod tidy` fails; the Renovate go.sum workflow
(`.github/workflows/renovate-gosum.yml`) generates and tidies without credentials, then pushes only
the checked `go.mod` and `go.sum` to Renovate's pull request from a separate job.

## Releases

Maintainers release with [release-please](https://github.com/googleapis/release-please). Each
merge to `main` updates a release pull request from the conventional commit subjects; merging it
tags `vX.Y.Z` (the Go module version), writes `CHANGELOG.md`, and tags the image built from that
commit with the version. The first release was `v0.3.0`: tags up to `v0.2.0` in the image's registry
belong to earlier builds of Corbie Cloud.
