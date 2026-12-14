# AGENTS.md

Instructions for coding agents working in this repository. People should start with
[`CONTRIBUTING.md`](CONTRIBUTING.md); everything in it applies to agents too, and this file adds only
what an agent needs on top.

## Project

Corbie is a multi-workspace email platform written in Go: inbound and submission SMTP, scriptable
routing, and outbound delivery, configured through one control-plane API. It is licensed under
AGPL-3.0.

Read these before changing code:

- [`ARCHITECTURE.md`](ARCHITECTURE.md): where things live, which way dependencies point, and the
  extension points other programs build on.
- [`docs/style.md`](docs/style.md): the conventions the checks enforce, including function limits.
- [`CONTRIBUTING.md`](CONTRIBUTING.md): priorities, tenancy, secrets, schema, tests, documentation,
  checks, and commits.
- [`docs/design/delivery.md`](docs/design/delivery.md): the mail path, before touching accepting,
  the spool, delivery, or edge agents.
- [`docs/reference/configuration.md`](docs/reference/configuration.md): the configuration schema.

## Ask before deciding

Ask the person you are working for when a decision is not fixed by the task, the code, or these
documents, and it changes any of:

- public behavior, the control-plane API, or the configuration schema;
- stored schema or what stored values mean;
- security, workspace isolation, or authorization;
- an extension point in `ARCHITECTURE.md`;
- cost or operational risk for people who run Corbie.

Ask with two to five concrete options and say which you recommend. If no one can answer, state the
assumption and stop; do not continue on a guess.

## Rules that are easy to break

- Workspace boundaries are security boundaries. Authorization happens at the route and again at the
  database boundary; never remove either, and never weaken a check to make a test or an
  implementation easier.
- Session, token, and credential code is security-sensitive: changes need focused tests and say in
  the pull request that they need a security review.
- Never log secrets, tokens, keys, or message content.
- Generated code (sqlc, ogen, protobuf, mocks) is never edited by hand and never committed. Change
  the source and run `make generate`; a fresh checkout needs it before anything builds.
- The open core names no commercial terms (`make check-boundary`); hosted billing and plans live
  outside this repository and reach it only through the extension points in `ARCHITECTURE.md`.
- Split a function that exceeds the limits in `docs/style.md`; do not add it to `.limits-baseline`.

## Verification

| Command | Covers |
| --- | --- |
| `make generate` | All generated code and the routing-script sandbox. Needed after a fresh checkout. |
| `make fmt` | gofmt and goimports on every change. |
| `make test` | Unit tests with the race detector. Use the narrowest package while working. |
| `make check` | Everything a pull request must pass except integration tests. Required before a commit. |
| `make test-integration` | Integration tests with testcontainers (needs Docker). Run when a change touches the database, the bus, or a service's wiring. |
| `make dev-up` | The full local stack on k3d. |

`make check` needs the Go toolchain pinned in `go.mod`; some distribution Go packages lay out the
standard library in a way the dependency linter cannot read, and `make lint` refuses them.

Run the narrowest check that makes the change trustworthy, then `make check` before committing. Do
not declare work done while a relevant check fails, and do not skip, weaken, or delete a test to make
a suite pass. Say which checks you ran and which you could not.

## Commits

- Review the working tree read-only before every commit: correctness, these instructions, the style
  guide, workspace boundaries, and documentation. Fix what the review finds, then commit.
- Conventional commits, as `CONTRIBUTING.md` describes. A pull request is squashed, so its title
  becomes the commit on `main` and the release notes.
- Never commit secrets, `.env` files, `*.secrets.yaml`, or local credentials.
