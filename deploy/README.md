# deploy/base

The Kubernetes base: every in-cluster Corbie subcommand and the dependencies that run beside it,
written as generic Kustomize manifests with no environment values. `deploy/local` (the k3d development
overlay, documented in its README), `cloud/deploy/staging`, and `cloud/deploy/production` are overlays on this directory; they
add a namespace, a tag, secrets, hostnames, and any patching they need.

The base's Helm charts (both NATS tiers, the ClickHouse operator, and the ClickHouse cluster) are a
separate kustomization, `deploy/base/helm`, so an overlay can either inflate them with kustomize
(`deploy/local` does) or install them as Helm releases from the same values files (the hosted
overlays do, through Flux). `make check-deploy` renders both and validates every object with
`kubeconform` (custom resources are skipped: they have no bundled schema). kustomize downloads the
charts into `helm/charts/`, which is gitignored.

## What the base contains

| Object | What it is |
| --- | --- |
| `services/` | one Deployment per long-running subcommand and one Job each for `migrate` and `nats`. Every one runs the same `corbie` image with its subcommand as the argument. `edge` has no Deployment: edge agents run on the machines that hold the sending IPs. |
| `configmap.yaml` | `corbie-config`, the one configuration file every service reads (`APP_CONFIG_FILE`). It is a minimal example: addresses and hostnames carry Corbie's own zone, and every secret is a reference. |
| `certificates.yaml` | cert-manager Issuer and Certificate for the platform CA and the NATS hub's server certificate (`nats-server-tls`, whose `ca.crt` every pod verifies the hub with). |
| `stateful.yaml` | etcd (the authoritative DNS records) and Valkey (rate limits and callout budgets), each single-replica with its own volume. |
| `scanning.yaml`, `rspamd-config.yaml` | ClamAV and Rspamd for inbound scanning, with the Rspamd local configuration. |
| `networkpolicies.yaml` | ingress policies for the base's dependencies, plus the public DNS port of the authoritative CoreDNS and the NATS exporters' port for pods labelled `corbie.sh/metrics-scraper=true`. |
| `dependency-observability.yaml` | the metric Services for both NATS tiers. |
| `serviceaccounts.yaml` | one ServiceAccount per subcommand, named after it. A pod logs in to OpenBao as its ServiceAccount; none mounts the API token. |
| `helm/` | the Helm charts, at pinned versions, with their values files (`nats-*-values.yaml`, `clickhouse-*-values.yaml`). |
| `clickhouse-database-job.yaml` | creates the ClickHouse database the ledger writes to. |
| `nats-client-ingress.yaml` | the public websocket Ingress for the client NATS tier, with a placeholder host. |
| `coredns/Corefile` | the zone file for the authoritative CoreDNS, exposed as the `coredns-corefile` ConfigMap for the overlay that runs the server. |
| `internal-dns.yaml` | the Service in front of the validating resolver the overlay runs. |

The base creates no Secret and holds no shared filesystem: the message spool is a JetStream object
store, and scratch space is each pod's own `emptyDir`.

## What an overlay must supply

- **A namespace.** No object names one; the overlay's `namespace:` sets it. The ClickHouse operator
  chart renders its namespaced objects into `default` until that transformer runs.
- **An image tag.** Overlays retag the `corbie` image with a kustomize `images:` entry.
- **OpenBao's Kubernetes auth method**, mounted at `kubernetes`, with one role per subcommand,
  named after it and bound to its ServiceAccount in the overlay's namespace, with the audience
  `openbao`. Each pod logs in with a projected ServiceAccount token
  (`/var/run/secrets/openbao/token`); there is no Vault agent, init container, or Secret. OpenBao
  needs `system:auth-delegator` to review the tokens. `docs/concepts/configuration.md` describes
  the variables and the role's policy.
- **`clickhouse-auth`** with the passwords `clickhouse-values.yaml` names: `default-password`,
  `corbie-password`, `ledger-writer-password`, `control-plane-analytics-password`,
  `smtp-feedback-password`.
- **The OpenBao Service** named `openbao`, and, if its certificate is not in the cluster's trust
  store, `VAULT_CACERT` and the CA mounted where it points.
- **NATS credentials** written by `corbie nats` (the `nats` Job): `nats-auth-config`,
  `nats-client-auth-config`, and `nats-client-credentials`. The charts and every service mount
  them. Run the job after both tiers are up and before the services start.
- **The Vault secrets the example configuration references**: `services/{service}/…` for each
  service's own material, and `services/platform/…` for what they share (ARC and DSN keys, the SRS
  ring, the relay-grant key, the token signing keys).
- **Hostnames.** The public NATS host in `nats-client-ingress.yaml` and the tier's `advertise`
  value in `helm/nats-client-values.yaml` (both `nats.example.invalid`), the hosts in the example
  configuration, and the platform zone.
- **`control_plane.dns.authorized_sending_sources`**, the installation's own sending addresses;
  the scheduler refuses to start without at least one.
- **A storage class**, if the cluster default is not the one wanted. No claim names one.
- **The `corbie.sh/role: cluster` node label**, or a patch that replaces the node selectors, so
  stateful dependencies land on the nodes that hold their volumes. Every workload in the base has
  one replica.
- **Postgres** and its DSN, resolved through `db.dsn_ref`; the database is not part of the base.

`deploy/base` never creates a Secret, an OpenBao instance, a Postgres cluster, or a DNS record.

## Rendering

```sh
make check-deploy                     # render and validate the base
kustomize build core/deploy/base
kustomize build --enable-helm core/deploy/base/helm
```

An overlay adds `core/deploy/base` (and `core/deploy/base/helm`, unless it installs the charts
itself) as a resource, sets `namespace:` and `images:`, and patches what it changes.
