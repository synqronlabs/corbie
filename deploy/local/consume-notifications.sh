#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Reads one event from the demo submission listener's Client Notification Stream the way an SDK
# does: over the client tier's websocket listener, signed in with the listener credential through
# the tier's auth callout, pulling the listener's own `notify-<listener>` consumer with the
# listener's inbox prefix. It runs in a short-lived nats-box pod. The credential and listener come
# from the seed's deploy/local/.state/env.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
env_file="$root/deploy/local/.state/env"
[[ -f "$env_file" ]] || {
  echo "dev-notify: $env_file is missing; run make dev-up first" >&2
  exit 1
}
# shellcheck source=/dev/null
source "$env_file"
for name in SMTP_SUBMISSION_USERNAME SMTP_SUBMISSION_SECRET DEMO_SUBMISSION_LISTENER_ID; do
  [[ -n "${!name:-}" ]] || {
    echo "dev-notify: $name is not in $env_file; rerun the seed" >&2
    exit 1
  }
done
listener="$DEMO_SUBMISSION_LISTENER_ID"

pod=dev-notify
cleanup() { kubectl -n corbie delete pod "$pod" --ignore-not-found > /dev/null 2>&1 || true; }
trap cleanup EXIT

kubectl -n corbie delete pod "$pod" --ignore-not-found > /dev/null 2>&1 || true
kubectl -n corbie create -f - > /dev/null << YAML
apiVersion: v1
kind: Pod
metadata:
  name: $pod
spec:
  restartPolicy: Never
  containers:
    - name: nats
      image: natsio/nats-box:0.19.2
      command: [sh, -c, sleep 3600]
      env:
        - {name: NATS_URL, value: "ws://nats-client.corbie.svc.cluster.local:8080"}
        - {name: NATS_USER, value: "$SMTP_SUBMISSION_USERNAME"}
        - {name: NATS_PASSWORD, value: "$SMTP_SUBMISSION_SECRET"}
YAML
kubectl -n corbie wait --for=condition=Ready "pod/$pod" --timeout=180s > /dev/null

kubectl -n corbie exec "$pod" -- nats --inbox-prefix "_INBOX.$listener" \
  consumer next CLIENT_NOTIFY "notify-$listener" --count 1 --ack
