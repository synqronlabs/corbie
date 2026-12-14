# Corbie

Corbie is a multi-workspace email platform: inbound and submission SMTP, scriptable routing, and
outbound delivery, configured through one control-plane API.

- **Inbound and submission SMTP.** An MTA listener receives mail for your domains on port 25; a
  submission listener accepts authenticated mail from your applications on port 587.
- **Routing scripts.** A few lines of sandboxed Lua decide what happens to each message: archive it
  to S3, forward or relay it, reply, reject, defer, or call your own service for a decision.
- **Outbound delivery.** Edge agents on the machines that hold your sending IPs deliver from
  per-pool queues, with IP warmup, throttles, DKIM signing, bounce and complaint handling, and
  suppressions.
- **Events.** Each listener has a durable, pull-based notification stream of accepted messages and
  delivery attempts, with signed links to the raw `.eml`.
- **Workspaces.** Domains, listeners, credentials, scripts, and sender reputation are isolated per
  workspace, and every resource is managed through the control-plane API.

Corbie is pre-release software. Interfaces may still change between releases.

## How it is built

Every service is a subcommand of one binary, `corbie`: the control plane, the MTA, submission, the
edge agent, and the workers that turn outcomes into events, archive copies, and feedback. They
share PostgreSQL for configuration, NATS JetStream for the mail spool and events, ClickHouse for the
mail ledger, and OpenBao for secrets.

[`ARCHITECTURE.md`](ARCHITECTURE.md) is the map of the code: what each package does and which way
dependencies point. [`docs/design/delivery.md`](docs/design/delivery.md) describes the mail path.

## Getting started

You need the Go toolchain pinned in [`go.mod`](go.mod), `make`, and Docker or Podman for the
integration tests and images. `make generate` installs the remaining pinned tools it needs.

```sh
make generate   # generated code and the routing-script sandbox; needed after a fresh checkout
make build      # builds bin/corbie
make test       # unit tests with the race detector
```

`make dev-up` runs the whole platform on a local k3d cluster, with a simulated outside world for DNS
and delivery. [`deploy/local/README.md`](deploy/local/README.md) lists what it needs and how to use
it. `make help` lists every target.

## Container image

Each commit to `main` publishes `ghcr.io/synqronlabs/corbie:main` for linux/amd64 and linux/arm64,
and each release tags that image with its version (`v0.3.0`, …) and `latest`. Images carry an
SBOM and provenance and are signed by [`.github/workflows/image.yml`](.github/workflows/image.yml).
Verify an image before running it:

```sh
cosign verify ghcr.io/synqronlabs/corbie:<tag> \
  --certificate-identity-regexp '^https://github.com/synqronlabs/corbie/\.github/workflows/image\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Documentation

- [`docs/README.md`](docs/README.md): the user documentation, starting with the concepts,
  guides, and references.
- [`openapi/`](openapi/): the control-plane API contract.
- [`docs/reference/routing-scripts.md`](docs/reference/routing-scripts.md): every fact, effect,
  helper, and limit available to a routing script.
- [`docs/style.md`](docs/style.md): the code conventions the checks enforce.

## Contributing and security

[`CONTRIBUTING.md`](CONTRIBUTING.md) explains how to propose a change. Report vulnerabilities
privately as described in [`SECURITY.md`](SECURITY.md), never in a public issue.

## License

Corbie is licensed under the GNU Affero General Public License, version 3. See [`LICENSE`](LICENSE).
