# Kubernetes base

`make check-deploy` renders this directory with Kustomize and Helm, validates every object with
kubeconform, and checks the ClickHouse cluster with `core/tools/checkclickhouse`. The local k3d
overlay is `deploy/local`; hosted staging and production are T48's overlays in `cloud/deploy`.

## Overlay contract

The base is provider-neutral and assumes nothing about a cluster except what this contract names.
An overlay that does not satisfy it either fails to schedule or starts with the wrong identity:

- **Cluster nodes.** Every pod selects `corbie.sh/role: cluster`. Label the node group that runs the
  bus, ClickHouse, and the control plane with that label, or patch every `nodeSelector` in the
  overlay. ClickHouse and NATS expect node-local storage there.
- **Storage.** No manifest names a StorageClass, so every PersistentVolumeClaim uses the cluster's
  default. Set a default class, or patch each claim; T48's provider-neutral storage class is the
  intended one.
- **Environment.** The base sets `APP_ENV=production`. A staging overlay must set `APP_ENV=staging`
  (or `local`) or the NATS client refuses the stream profile.
- **Identity and connected apps.** `corbie controlplane` refuses to start without
  `control_plane.identity` and `control_plane.connected_apps`; the overlay supplies the provider,
  dashboard URL, connected-app key, and their OpenBao references and policies. Followups 62, 68, and
  80 carry the details.
- **Platform mail and OpenBao.** The scheduler resolves `services/scheduler/platform_mail` and no
  other service does (followup 79). The overlay's OpenBao policy must grant exactly that path.
- **NATS.** `corbie nats` writes `nats-auth-config`, `nats-client-auth-config`,
  `nats-client-credentials`, and the CA-only `nats-ca` before the pods start. The client tier's
  websocket `advertise` is an overlay value; the base placeholder must not reach production.
- **ClickHouse.** One `ClickHouseCluster` and one `KeeperCluster` named `corbie`; the service users'
  passwords come from `clickhouse-auth`, and each user's grants are the exact lists in
  `checkclickhouse`. Any change to `helm/clickhouse-values.yaml` updates the check in the same commit.
