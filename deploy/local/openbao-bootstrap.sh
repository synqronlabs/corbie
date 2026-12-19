#!/bin/sh
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Writes the local OpenBao policies, Kubernetes-auth roles, and service secrets. It runs with the
# dev server's root token, never with a service identity. Each service logs in with its own
# ServiceAccount's token for the openbao audience; OpenBao reviews it with its own account.
set -eu

export VAULT_ADDR="${VAULT_ADDR:-http://openbao:8200}"
export VAULT_TOKEN="${VAULT_TOKEN:-root}"
export BAO_ADDR="$VAULT_ADDR"
export BAO_TOKEN="$VAULT_TOKEN"

bao secrets enable -path=secret kv-v2 > /dev/null 2>&1 || true
bao auth enable kubernetes > /dev/null 2>&1 || true
bao write auth/kubernetes/config kubernetes_host=https://kubernetes.default.svc > /dev/null

services="archive controlplane feedback ledgerwriter migrate mta nats natscallout outcomes rawmessage scheduler submission webhooks"

write_policy() {
  service="$1"
  policy="$2"
  printf '%s\n' "$policy" | bao policy write "$service" - > /dev/null
}

for service in $services; do
  policy="path \"secret/data/services/$service/*\" { capabilities = [\"read\"] }
path \"secret/data/services/platform/*\" { capabilities = [\"read\"] }"
  case "$service" in
    # Corbie deletes a tenant secret permanently, every version and its metadata, which needs delete
    # on secret/metadata; delete on secret/data is only a soft delete of the latest version.
    controlplane)
      policy="$policy
path \"secret/data/tenants/*\" { capabilities = [\"create\", \"read\", \"update\"] }
path \"secret/metadata/tenants/*\" { capabilities = [\"delete\"] }"
      ;;
    # The scheduler writes and deletes DKIM keys, and drains the secret cleanup queue, which holds
    # only versioned resource paths. OpenBao applies only the most specific matching path, so the
    # DKIM path repeats read.
    scheduler)
      policy="$policy
path \"secret/data/tenants/*\" { capabilities = [\"read\"] }
path \"secret/data/tenants/+/domains/+/dkim\" { capabilities = [\"create\", \"read\", \"update\"] }
path \"secret/metadata/tenants/+/domains/+/dkim\" { capabilities = [\"delete\"] }
path \"secret/metadata/tenants/+/resources/*\" { capabilities = [\"delete\"] }"
      ;;
    webhooks)
      policy="$policy
path \"secret/data/tenants/*\" { capabilities = [\"read\"] }"
      ;;
    # The archive reads the storage integration each archive action names.
    archive)
      policy="$policy
path \"secret/data/tenants/+/resources/storage-integrations/*\" { capabilities = [\"read\"] }
path \"secret/data/tenants/+/integrations/s3/*\" { capabilities = [\"read\"] }"
      ;;
    mta)
      policy="$policy
path \"secret/data/services/smtp-mta/*\" { capabilities = [\"read\"] }
path \"secret/data/tenants/*\" { capabilities = [\"read\"] }"
      ;;
    submission)
      policy="$policy
path \"secret/data/services/smtp-submission/*\" { capabilities = [\"read\"] }
path \"secret/data/tenants/*\" { capabilities = [\"read\"] }"
      ;;
    nats)
      policy="path \"secret/data/services/+/nats\" { capabilities = [\"create\", \"read\", \"update\"] }
path \"secret/data/services/nats/nats_client_tier\" { capabilities = [\"create\", \"read\", \"update\"] }
path \"secret/data/services/controlplane/nats_client_tier\" { capabilities = [\"create\", \"read\", \"update\"] }
path \"secret/data/services/natscallout/*\" { capabilities = [\"create\", \"read\", \"update\"] }
path \"secret/data/services/platform/*\" { capabilities = [\"read\"] }"
      ;;
  esac
  write_policy "$service" "$policy"
  bao write "auth/kubernetes/role/$service" bound_service_account_names="$service" \
    bound_service_account_namespaces=corbie audience=openbao token_policies="$service" \
    token_ttl=8h token_max_ttl=24h > /dev/null
done

kv_put() {
  path="$1"
  shift
  bao kv put "secret/$path" "$@" > /dev/null
}

for service in $services; do
  kv_put "services/$service/database" dsn="$POSTGRES_DSN"
done
for service in $services; do
  case "$service" in
    ledgerwriter) dsn="$CLICKHOUSE_LEDGER_DSN" ;;
    controlplane) dsn="$CLICKHOUSE_ANALYTICS_DSN" ;;
    feedback) dsn="$CLICKHOUSE_FEEDBACK_DSN" ;;
    *) dsn="$CLICKHOUSE_DSN" ;;
  esac
  kv_put "services/$service/clickhouse" dsn="$dsn"
done

kv_put services/platform/forwarding \
  arc_private_key_pem="$ARC_PRIVATE_KEY_PEM" \
  dsn_private_key_pem="$DSN_PRIVATE_KEY_PEM" \
  srs_primary="$SRS_PRIMARY"
kv_put services/platform/relay-grants primary="$RELAY_GRANT_PRIMARY"
kv_put services/platform/signing \
  raw_message="$SIGNING_RAW_MESSAGE" \
  feedback="$SIGNING_FEEDBACK"
kv_put services/controlplane/oidc/dex secret="$DEX_CLIENT_SECRET"
kv_put services/controlplane/connected_apps key="$CONNECTED_APPS_KEY"
kv_put services/smtp-mta/tls \
  certificate_pem="$SMTP_MTA_CERT" private_key_pem="$SMTP_MTA_KEY"
kv_put services/smtp-submission/tls \
  certificate_pem="$SMTP_SUBMISSION_CERT" private_key_pem="$SMTP_SUBMISSION_KEY"

echo "OPENBAO BOOTSTRAP DONE"
