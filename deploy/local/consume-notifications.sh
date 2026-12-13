#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Runs the notification-consumer example. It creates a short-lived nats-box pod, creates a pull
# consumer over the CLIENT_NOTIFY event subjects on the hub, and fetches one event. The hub
# credential is read from the generated Secret; the CA is mounted from the NATS Secret.
set -euo pipefail
pod=dev-notify
cleanup() { kubectl -n corbie delete pod "$pod" --ignore-not-found > /dev/null 2>&1 || true; }
trap cleanup EXIT

password="$(kubectl -n corbie get secret nats-client-credentials -o jsonpath='{.data.CONTROLPLANE_PASSWORD}' | base64 -d)"
kubectl -n corbie delete pod "$pod" --ignore-not-found > /dev/null 2>&1 || true
kubectl -n corbie create -f - > /dev/null << YAML
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {app.kubernetes.io/name: controlplane}
spec:
  restartPolicy: Never
  containers:
    - name: nats
      image: natsio/nats-box:0.19.2
      command: [sh, -c, sleep 3600]
      env:
        - {name: NATS_URL, value: "tls://nats.corbie.svc.cluster.local:4222"}
        - {name: NATS_CA, value: /etc/nats/ca.crt}
        - {name: NATS_USER, value: controlplane}
        - {name: NATS_PASSWORD, value: "$password"}
        - {name: NATS_INBOX_PREFIX, value: _INBOX.corbie.controlplane}
      volumeMounts:
        - {name: nats-ca, mountPath: /etc/nats, readOnly: true}
  volumes:
    - name: nats-ca
      secret:
        secretName: nats-ca
        items: [{key: ca.crt, path: ca.crt}]
YAML
kubectl -n corbie wait --for=condition=Ready "pod/$pod" --timeout=180s > /dev/null

kubectl -n corbie exec "$pod" -- nats --inbox-prefix _INBOX.corbie.controlplane consumer add CLIENT_NOTIFY dev-notify \
  --filter 'tenant.*.listener.*.events.>' --pull --ack explicit --deliver all \
  --replay instant --max-deliver=-1 --defaults > /dev/null
kubectl -n corbie exec "$pod" -- nats --inbox-prefix _INBOX.corbie.controlplane consumer next CLIENT_NOTIFY dev-notify --count 1 --ack
