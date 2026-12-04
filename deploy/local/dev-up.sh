#!/usr/bin/env bash
# Brings the local stack up on k3d. It is safe to re-run: the cluster, generated state, and
# Kubernetes objects are reused, while a new image is built and imported.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
state="$root/deploy/local/.state"
cluster="${CORBIE_K3D_CLUSTER:-corbie-local}"
context="k3d-$cluster"
namespace=corbie
mkdir -p "$state"
chmod 700 "$state"

export DOCKER_HOST="${DOCKER_HOST:-unix://${XDG_RUNTIME_DIR}/podman/podman.sock}"
export DOCKER_SOCK="${DOCKER_SOCK:-${XDG_RUNTIME_DIR}/podman/podman.sock}"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/config}"
# We mount the host resolver into the node; k3d's DNS rewrite cannot coexist with that mount.
export K3D_FIX_DNS=0

if ! command -v k3d > /dev/null || ! command -v kubectl > /dev/null; then
  echo "dev-up: k3d and kubectl are required" >&2
  exit 1
fi

# Rootless Podman gives the node a network DNS address that does not forward to the host
# resolver on every desktop. Mount the host's resolv.conf into the k3s node.
resolv_args=(--volume /etc/resolv.conf:/etc/resolv.conf@server:0)

if ! k3d cluster list 2> /dev/null | awk 'NR > 1 {print $1}' | grep -qx "$cluster"; then
  # k3d's load balancer publishes the host ports. 5353/udp is taken by mDNS on some
  # desktops, so TCP DNS is 5353 and UDP DNS is 5354; both reach the authoritative server.
  k3d cluster create "$cluster" \
    --servers 1 \
    --agents 0 \
    --api-port 16443 \
    --port "8080:80@loadbalancer" \
    --port "8443:443@loadbalancer" \
    --port "2525:25@loadbalancer" \
    --port "2587:587@loadbalancer" \
    --port "5353:53/tcp@loadbalancer" \
    --port "5354:53/udp@loadbalancer" \
    --k3s-arg "--node-label=corbie.sh/role=cluster@server:0" \
    --k3s-arg "--kubelet-arg=feature-gates=KubeletInUserNamespace=true@server:0" \
    "${resolv_args[@]}" \
    --timeout 10m \
    --wait
fi
kubectl config use-context "$context" > /dev/null
kubectl label node --all corbie.sh/role=cluster --overwrite > /dev/null

if [[ ! -f "$state/env" ]]; then
  umask 077
  {
    echo "PG_PASSWORD=$(openssl rand -hex 16)"
    echo "CH_DEFAULT_PASSWORD=$(openssl rand -hex 16)"
    echo "CH_CORBIE_PASSWORD=$(openssl rand -hex 16)"
    echo "CH_LEDGER_PASSWORD=$(openssl rand -hex 16)"
    echo "CH_ANALYTICS_PASSWORD=$(openssl rand -hex 16)"
    echo "CH_FEEDBACK_PASSWORD=$(openssl rand -hex 16)"
    echo "DEX_CLIENT_SECRET=$(openssl rand -hex 24)"
    echo "SRS_PRIMARY=$(openssl rand -hex 32)"
    echo "RELAY_GRANT_PRIMARY=$(openssl rand -hex 32)"
    echo "SIGNING_RAW_MESSAGE=$(openssl rand -hex 32)"
    echo "SIGNING_FEEDBACK=$(openssl rand -hex 32)"
    echo "CONNECTED_APPS_KEY=$(openssl rand -base64 32 | tr -d '\n')"
    echo "EDGE_AGENT_ID=$(cat /proc/sys/kernel/random/uuid)"
    (cd "$root" && go run ./tools/edgekey)
  } > "$state/env"
  openssl req -x509 -newkey rsa:2048 -sha256 -days 365 -nodes \
    -keyout "$state/smtp-mta.key" -out "$state/smtp-mta.crt" \
    -subj "/CN=smtp.corbie.localhost" \
    -addext "subjectAltName=DNS:smtp.corbie.localhost,DNS:smtp.corbie.internal,DNS:localhost" > /dev/null 2>&1
  openssl req -x509 -newkey rsa:2048 -sha256 -days 365 -nodes \
    -keyout "$state/smtp-submission.key" -out "$state/smtp-submission.crt" \
    -subj "/CN=smtp.corbie.localhost" \
    -addext "subjectAltName=DNS:smtp.corbie.localhost,DNS:smtp.corbie.internal,DNS:localhost" > /dev/null 2>&1
  openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$state/arc.key" > /dev/null 2>&1
  openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$state/dsn.key" > /dev/null 2>&1
  openssl genrsa -traditional -out "$state/dkim1.key" 2048 > /dev/null 2>&1
  openssl genrsa -traditional -out "$state/dkim2.key" 2048 > /dev/null 2>&1
fi
# shellcheck disable=SC1091
source "$state/env"
if [[ ! -f "$state/dkim1.key" ]]; then
  openssl genrsa -traditional -out "$state/dkim1.key" 2048 > /dev/null 2>&1
  openssl genrsa -traditional -out "$state/dkim2.key" 2048 > /dev/null 2>&1
fi

postgres_dsn="postgres://corbie:${PG_PASSWORD}@postgres:5432/corbie?sslmode=disable"
clickhouse_dsn="clickhouse://corbie:${CH_CORBIE_PASSWORD}@corbie-clickhouse-headless:9000/default"
clickhouse_ledger_dsn="clickhouse://ledger_writer:${CH_LEDGER_PASSWORD}@corbie-clickhouse-headless:9000/default"
clickhouse_analytics_dsn="clickhouse://control_plane_analytics:${CH_ANALYTICS_PASSWORD}@corbie-clickhouse-headless:9000/default"
clickhouse_feedback_dsn="clickhouse://smtp_feedback:${CH_FEEDBACK_PASSWORD}@corbie-clickhouse-headless:9000/default"

echo "dev-up: building the corbie image"
(
  cd "$root"
  podman build -f build/Dockerfile --build-arg BINARY=corbie --build-arg VERSION=local -t corbie:local .
  podman tag localhost/corbie:local docker.io/library/corbie:local
)
# A rootless Podman socket cannot be mounted into k3d's tools container, so import directly
# into the k3s node instead of through the tools node.
k3d image import --mode direct -c "$cluster" docker.io/library/corbie:local

echo "dev-up: installing cert-manager"
helm repo add jetstack https://charts.jetstack.io > /dev/null 2>&1 || true
helm repo update jetstack > /dev/null 2>&1
helm upgrade --install cert-manager jetstack/cert-manager \
  --namespace cert-manager --create-namespace --version v1.21.3 \
  --set crds.enabled=true --wait --timeout 5m > /dev/null

kubectl apply -f "$root/deploy/local/namespace.yaml" > /dev/null

apply_secret() {
  kubectl -n "$namespace" create secret generic "$@" --dry-run=client -o yaml | kubectl apply -f - > /dev/null
}

apply_secret postgres-auth --from-literal=password="$PG_PASSWORD"
apply_secret clickhouse-auth \
  --from-literal=default-password="$CH_DEFAULT_PASSWORD" \
  --from-literal=corbie-password="$CH_CORBIE_PASSWORD" \
  --from-literal=ledger-writer-password="$CH_LEDGER_PASSWORD" \
  --from-literal=control-plane-analytics-password="$CH_ANALYTICS_PASSWORD" \
  --from-literal=smtp-feedback-password="$CH_FEEDBACK_PASSWORD"
apply_secret dex-auth --from-literal=client-secret="$DEX_CLIENT_SECRET"
apply_secret openbao-bootstrap-values \
  --from-literal=POSTGRES_DSN="$postgres_dsn" \
  --from-literal=CLICKHOUSE_DSN="$clickhouse_dsn" \
  --from-literal=CLICKHOUSE_LEDGER_DSN="$clickhouse_ledger_dsn" \
  --from-literal=CLICKHOUSE_ANALYTICS_DSN="$clickhouse_analytics_dsn" \
  --from-literal=CLICKHOUSE_FEEDBACK_DSN="$clickhouse_feedback_dsn" \
  --from-literal=SRS_PRIMARY="$SRS_PRIMARY" \
  --from-literal=RELAY_GRANT_PRIMARY="$RELAY_GRANT_PRIMARY" \
  --from-literal=SIGNING_RAW_MESSAGE="$SIGNING_RAW_MESSAGE" \
  --from-literal=SIGNING_FEEDBACK="$SIGNING_FEEDBACK" \
  --from-literal=CONNECTED_APPS_KEY="$CONNECTED_APPS_KEY" \
  --from-literal=DEX_CLIENT_SECRET="$DEX_CLIENT_SECRET" \
  --from-file=ARC_PRIVATE_KEY_PEM="$state/arc.key" \
  --from-file=DSN_PRIVATE_KEY_PEM="$state/dsn.key" \
  --from-file=SMTP_MTA_CERT="$state/smtp-mta.crt" \
  --from-file=SMTP_MTA_KEY="$state/smtp-mta.key" \
  --from-file=SMTP_SUBMISSION_CERT="$state/smtp-submission.crt" \
  --from-file=SMTP_SUBMISSION_KEY="$state/smtp-submission.key"
kubectl -n "$namespace" create configmap openbao-bootstrap-script \
  --from-file=openbao-bootstrap.sh="$root/deploy/local/openbao-bootstrap.sh" \
  --dry-run=client -o yaml | kubectl apply -f - > /dev/null

edge_config="$state/corbie-edge-config.yaml"
cat > "$edge_config" << YAML
edge:
  agent_id: $EDGE_AGENT_ID
  data_dir: /var/lib/corbie/edge
  nats:
    url: nats://nats.corbie.svc.cluster.local:4222
    tls_ca_file: /etc/nats/ca.crt
    tls_server_name: nats.corbie.svc.cluster.local
    seed_file: /run/corbie-edge/agent.nk
  binds:
    - public: 192.0.2.10
      bind: 0.0.0.0
    - public: 192.0.2.11
      bind: 0.0.0.0
  max_concurrent: 32
  max_in_flight_per_ip: 8
  delivery:
    allow_private_destinations: true
  probes:
    addr: ":8086"
YAML
kubectl -n "$namespace" create configmap corbie-edge-config \
  --from-file=config.yaml="$edge_config" --dry-run=client -o yaml | kubectl apply -f - > /dev/null
seed_file="$state/agent.nk"
printf '%s\n' "$EDGE_SEED" > "$seed_file"
chmod 600 "$seed_file"
kubectl -n "$namespace" create secret generic edge-seed \
  --from-file=agent.nk="$seed_file" --dry-run=client -o yaml | kubectl apply -f - > /dev/null

echo "dev-up: starting OpenBao, Postgres, Dex, Mailpit, and DNS"
kubectl -n "$namespace" apply -f "$root/deploy/local/dependencies.yaml" > /dev/null
kubectl -n "$namespace" apply -f "$root/deploy/local/dns.yaml" > /dev/null
kubectl -n "$namespace" apply -f "$root/deploy/local/ingress.yaml" > /dev/null
kubectl -n "$namespace" wait --for=condition=available deployment/openbao deployment/postgres deployment/dex deployment/mailpit --timeout=300s

echo "dev-up: writing OpenBao policies, AppRoles, and service secrets"
kubectl -n "$namespace" delete job openbao-bootstrap --ignore-not-found > /dev/null
kubectl -n "$namespace" apply -f "$root/deploy/local/openbao-bootstrap.yaml" > /dev/null
if ! kubectl -n "$namespace" wait --for=condition=complete job/openbao-bootstrap --timeout=300s; then
  kubectl -n "$namespace" logs job/openbao-bootstrap --tail=100 || true
  exit 1
fi
approles=()
while read -r word service role secret; do
  [[ "$word" == APPROLE ]] || continue
  approles+=("--from-literal=${service^^}_ROLE_ID=$role" "--from-literal=${service^^}_SECRET_ID=$secret")
done < <(kubectl -n "$namespace" logs job/openbao-bootstrap)
if [[ ${#approles[@]} -eq 0 ]]; then
  echo "dev-up: the OpenBao bootstrap produced no AppRoles" >&2
  exit 1
fi
apply_secret corbie-approles "${approles[@]}"

echo "dev-up: applying the base and local overlay"
# A Job's pod template is immutable. Deleting the setup jobs lets a changed image or argument
# be applied; their work is idempotent.
kubectl -n "$namespace" delete job nats migrate pool-ensure --ignore-not-found > /dev/null 2>&1 || true
# kubectl apply -k cannot inflate Helm charts, so render with kustomize first.
kustomize build --enable-helm --helm-command helm "$root/deploy/local" > "$state/local.yaml"
# The ClickHouse operator's CRDs are large enough that a client-side apply exceeds the
# last-applied annotation limit, and its custom resources cannot be created in the same
# request as their CRDs. Apply the CRDs server-side, wait, then apply everything.
yq 'select(.kind == "CustomResourceDefinition")' "$state/local.yaml" > "$state/crds.yaml"
kubectl -n "$namespace" apply --server-side --force-conflicts -f "$state/crds.yaml" > /dev/null
kubectl wait --for=condition=Established crd/clickhouseclusters.clickhouse.com crd/keeperclusters.clickhouse.com --timeout=120s > /dev/null
kubectl -n "$namespace" apply --server-side --force-conflicts -f "$state/local.yaml" > /dev/null

echo "dev-up: waiting for ClickHouse"
# The operator creates the StatefulSet asynchronously; wait for the pod to exist before waiting
# on its condition, or kubectl wait fails immediately with NotFound.
for _ in $(seq 1 120); do
  if kubectl -n "$namespace" get pod corbie-clickhouse-0-0-0 > /dev/null 2>&1; then
    break
  fi
  sleep 2
done
kubectl -n "$namespace" wait --for=condition=Ready pod/corbie-clickhouse-0-0-0 --timeout=600s
# ClickHouse can take longer than the bootstrap Job's deadline on a cold image pull. Recreate
# both Jobs now that the server is ready; the migrations then run against a live database.
kubectl -n "$namespace" delete job clickhouse-database-bootstrap migrate --ignore-not-found > /dev/null
kubectl -n "$namespace" apply --server-side --force-conflicts -f "$state/local.yaml" > /dev/null

echo "dev-up: waiting for migrations"
for _ in $(seq 1 30); do
  if kubectl -n "$namespace" wait --for=condition=complete job/migrate --timeout=30s > /dev/null 2>&1; then
    break
  fi
  sleep 5
done
kubectl -n "$namespace" wait --for=condition=complete job/migrate --timeout=300s

echo "dev-up: waiting for NATS credentials and the two tiers"
kubectl -n "$namespace" wait --for=condition=complete job/nats --timeout=600s
kubectl -n "$namespace" rollout status statefulset/nats --timeout=300s
kubectl -n "$namespace" rollout status statefulset/nats-client --timeout=300s
# The auth Secret changed while the servers were running. Restart them before the pool job
# uses the new permissions.
kubectl -n "$namespace" rollout restart statefulset/nats statefulset/nats-client > /dev/null
kubectl -n "$namespace" rollout status statefulset/nats --timeout=300s > /dev/null
kubectl -n "$namespace" rollout status statefulset/nats-client --timeout=300s > /dev/null

echo "dev-up: adding the local DNS stub and Dex host alias"
corefile="$(kubectl -n kube-system get cm coredns -o jsonpath='{.data.Corefile}')"
if ! grep -q 'corbie.internal:53' <<< "$corefile"; then
  printf '%s\n\ncorbie.internal:53 {\n    forward . 10.43.0.53\n}\n\n2.0.192.in-addr.arpa:53 {\n    forward . 10.43.0.53\n}\n' "$corefile" > "$state/coredns-corefile"
  kubectl -n kube-system create cm coredns --from-file=Corefile="$state/coredns-corefile" --dry-run=client -o yaml | kubectl apply -f - > /dev/null
  kubectl -n kube-system rollout restart deployment/coredns > /dev/null
fi
traefik_ip="$(kubectl -n kube-system get svc traefik -o jsonpath='{.spec.clusterIP}')"
if ! kubectl -n kube-system get svc traefik -o jsonpath='{.spec.ports[*].port}' | tr ' ' '\n' | grep -qx 8443; then
  kubectl -n kube-system patch svc traefik --type=json -p='[{"op":"add","path":"/spec/ports/-","value":{"name":"dex-websecure","port":8443,"targetPort":"websecure","protocol":"TCP"}}]' > /dev/null
fi
kubectl -n "$namespace" patch deploy controlplane --type=strategic -p "{\"spec\":{\"template\":{\"spec\":{\"hostAliases\":[{\"ip\":\"$traefik_ip\",\"hostnames\":[\"dex.corbie.localhost\",\"sink.corbie.localhost\"]}]}}}}" > /dev/null
for deployment in mta submission; do
  kubectl -n "$namespace" patch "deploy/$deployment" --type=strategic -p "{\"spec\":{\"template\":{\"spec\":{\"hostAliases\":[{\"ip\":\"$traefik_ip\",\"hostnames\":[\"sink.corbie.localhost\"]}]}}}}" > /dev/null
done
kubectl -n "$namespace" rollout status deployment/controlplane --timeout=180s > /dev/null

echo "dev-up: seeding the simulated edge agent and pools"
pool_id=00000000-0000-4000-8000-000000000100
system_pool_id=00000000-0000-4000-8000-000000000101
PGPASSWORD="$PG_PASSWORD" kubectl -n "$namespace" exec -i deploy/postgres -- psql -v ON_ERROR_STOP=1 -U corbie -d corbie << SQL > /dev/null
INSERT INTO edge_agents (id, name, status, credential_ref, config_generation, version)
VALUES ('$EDGE_AGENT_ID', 'edge-local', 'active', '$EDGE_PUBLIC_KEY', 1, 'local')
ON CONFLICT (id) DO UPDATE SET status='active', credential_ref=EXCLUDED.credential_ref, config_generation=1, version='local';
INSERT INTO ip_pools (id, name, stream_type, status, weight)
VALUES ('$pool_id', 'local-outbound', 'transactional', 'active', 100)
ON CONFLICT (id) DO UPDATE SET status='active';
INSERT INTO ip_pools (id, name, stream_type, status, weight)
VALUES ('$system_pool_id', 'local-system', 'system', 'active', 100)
ON CONFLICT (id) DO UPDATE SET status='active';
INSERT INTO ip_addresses (ip_address, bind_address, agent_id, ptr_hostname, fcrdns_checked_at, pool_id, status)
VALUES ('192.0.2.10', '0.0.0.0', '$EDGE_AGENT_ID', 'mail.corbie.internal', now(), '$pool_id', 'active')
ON CONFLICT (ip_address) DO UPDATE SET agent_id=EXCLUDED.agent_id, bind_address=EXCLUDED.bind_address, pool_id=EXCLUDED.pool_id, status='active', ptr_hostname=EXCLUDED.ptr_hostname, fcrdns_checked_at=now();
INSERT INTO ip_addresses (ip_address, bind_address, agent_id, ptr_hostname, fcrdns_checked_at, pool_id, status)
VALUES ('192.0.2.11', '0.0.0.0', '$EDGE_AGENT_ID', 'mail.corbie.internal', now(), '$system_pool_id', 'active')
ON CONFLICT (ip_address) DO UPDATE SET agent_id=EXCLUDED.agent_id, bind_address=EXCLUDED.bind_address, pool_id=EXCLUDED.pool_id, status='active', ptr_hostname=EXCLUDED.ptr_hostname, fcrdns_checked_at=now();
SQL

echo "dev-up: creating the demo workspace through the control-plane API"
"$root/deploy/local/seed-demo.sh"

cat > "$state/pool-job.yaml" << YAML
apiVersion: batch/v1
kind: Job
metadata: {name: pool-ensure}
spec:
  backoffLimit: 1
  activeDeadlineSeconds: 300
  ttlSecondsAfterFinished: 600
  template:
    metadata: {labels: {app.kubernetes.io/name: pool-ensure, app.kubernetes.io/part-of: corbie}}
    spec:
      serviceAccountName: nats
      restartPolicy: Never
      automountServiceAccountToken: true
      securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534}
      containers:
        - name: ensure
          image: docker.io/library/corbie:local
          imagePullPolicy: IfNotPresent
          args: [nats, --ensure-pool, "$pool_id,$system_pool_id", --edge-agent, $EDGE_AGENT_ID, --edge-ip, "192.0.2.10,192.0.2.11", --edge-pool, "$pool_id,$system_pool_id"]
          env:
            - {name: APP_ENV, value: local}
            - {name: APP_SERVICE_NAME, value: nats}
            - {name: APP_LOG_LEVEL, value: info}
            - {name: APP_CONFIG_FILE, value: /etc/corbie/config.yaml}
            - {name: VAULT_ADDR, value: "http://openbao:8200"}
            - name: VAULT_ROLE_ID
              valueFrom: {secretKeyRef: {name: corbie-approles, key: NATS_ROLE_ID}}
            - name: VAULT_SECRET_ID
              valueFrom: {secretKeyRef: {name: corbie-approles, key: NATS_SECRET_ID}}
          volumeMounts:
            - {name: config, mountPath: /etc/corbie, readOnly: true}
            - {name: nats-ca, mountPath: /etc/nats, readOnly: true}
      volumes:
        - name: config
          configMap: {name: corbie-config}
        - name: nats-ca
          secret: {secretName: nats-server-tls, items: [{key: ca.crt, path: ca.crt}]}
YAML
kubectl -n "$namespace" delete job pool-ensure --ignore-not-found > /dev/null
kubectl -n "$namespace" apply -f "$state/pool-job.yaml" > /dev/null
kubectl -n "$namespace" wait --for=condition=complete job/pool-ensure --timeout=300s
"$root/deploy/local/publish-dns.sh"
# The scheduler scans once at startup, so a restart verifies the domain and inbound route against
# the DNS just published without waiting for its five-minute tick.
kubectl -n "$namespace" rollout restart deployment/scheduler > /dev/null
kubectl -n "$namespace" rollout status deployment/scheduler --timeout=180s > /dev/null
"$root/deploy/local/seed-demo.sh" --verify-domain
"$root/deploy/local/seed-demo.sh" --phase2
"$root/deploy/local/seed-demo.sh" --verify
kubectl -n "$namespace" rollout restart deployment/mta deployment/submission > /dev/null
kubectl -n "$namespace" rollout restart statefulset/nats deployment/edge > /dev/null
kubectl -n "$namespace" rollout status statefulset/nats --timeout=300s > /dev/null

echo "dev-up: waiting for the services"
for deployment in controlplane mta submission natscallout outcomes archive feedback ledgerwriter rawmessage scheduler dev-sink; do
  kubectl -n "$namespace" rollout status "deployment/$deployment" --timeout=300s || true
done

ca_file="$state/ca.crt"
kubectl -n "$namespace" get secret corbie-root-ca -o jsonpath='{.data.ca\.crt}' | base64 -d > "$ca_file"
chmod 644 "$ca_file"

cat << EOF

Corbie local stack is up.

  API        https://api.corbie.localhost:8443
  dashboard  https://app.corbie.localhost:8443
  Dex        https://dex.corbie.localhost:8443/dex  (dev@corbie.localhost / corbie-dev)
  Mailpit    https://mailpit.corbie.localhost:8443
  Dev sink   https://sink.corbie.localhost:8443/control
  SMTP MTA   localhost:2525
  submission localhost:2587
  DNS        localhost:5353/tcp, localhost:5354/udp

The local CA is $ca_file. Use make dev-trust, make dev-dns, and make dev-notify for the local
simulation helpers.
EOF
