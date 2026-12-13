#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Publishes the simulation zone from the database and OpenBao into the authoritative CoreDNS
# ConfigMap, then restarts the server. It writes customer records (CNAMEs, DMARC, inbound TXT
# and MX) and the platform's DKIM TXT records, so a domain created through the API can be
# verified by the scheduler after running `make dev-dns`. The reverse zone carries the pool
# addresses so FCrDNS resolves through the cluster resolver.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
state="$root/deploy/local/.state"
namespace=corbie
zone=corbie.internal
# shellcheck disable=SC1091
source "$state/env"

zone_file="$state/db.$zone"
reverse_file="$state/db.2.0.192.in-addr.arpa"
tmp_key="$state/dns-publish.key"

dkim_txt() {
  local key_path="$1"
  local der
  der="$(openssl rsa -in "$key_path" -pubout -outform DER 2> /dev/null | base64 -w0)"
  python3 - "$der" << 'PY'
import sys, textwrap
value = "v=DKIM1; k=rsa; p=" + sys.argv[1]
chunks = textwrap.wrap(value, 255)
print(" ".join('"%s"' % chunk for chunk in chunks))
PY
}

{
  # shellcheck disable=SC2016
  printf '$ORIGIN %s.\n' "$zone"
  printf '@ 300 IN SOA ns1.%s. hostmaster.%s. 2026120101 7200 1800 86400 300\n' "$zone" "$zone"
  printf '@ 300 IN NS ns1.%s.\n' "$zone"
  printf '@ 300 IN A 10.43.0.53\n'
  printf 'ns1 300 IN A 10.43.0.53\n'
  printf 'smtp 300 IN A 10.43.0.53\n'
  printf 'mail 300 IN A 192.0.2.10\n'
  printf 'mail 300 IN A 192.0.2.11\n'
  printf 'mailpit 300 IN A 10.43.0.54\n'
  printf 'mailpit 300 IN MX 10 mailpit.%s.\n' "$zone"
  printf 'sink 300 IN A 10.43.0.56\n'
  printf 'negative 300 IN MX 10 sink.%s.\n' "$zone"
  printf '*.bounces 300 IN TXT "v=spf1 ip4:192.0.2.0/24 -all"\n'
  printf '*.bounces 300 IN MX 10 smtp.%s.\n' "$zone"

  while IFS=$'\t' read -r tenant_id domain_id domain_name verification_token dmarc_report; do
    [[ -n "$domain_id" ]] || continue
    printf 'bounces.%s. 300 IN CNAME %s.bounces.%s.\n' "$domain_name" "$verification_token" "$zone"
    printf 's1._domainkey.%s. 300 IN CNAME %s.s1._domainkey.dkim.%s.\n' "$domain_name" "$verification_token" "$zone"
    printf 's2._domainkey.%s. 300 IN CNAME %s.s2._domainkey.dkim.%s.\n' "$domain_name" "$verification_token" "$zone"
    dmarc="v=DMARC1; p=quarantine"
    if [[ -n "$dmarc_report" ]]; then
      dmarc="$dmarc; rua=mailto:$dmarc_report"
    fi
    printf '_dmarc.%s. 300 IN TXT "%s"\n' "$domain_name" "$dmarc"

    for selector in s1 s2; do
      kubectl -n "$namespace" exec deploy/openbao -- env BAO_ADDR=http://127.0.0.1:8200 BAO_TOKEN=root \
        bao kv get -format=json "secret/tenants/$tenant_id/domains/$domain_id/dkim" 2> /dev/null |
        jq -r --arg field "${selector}_private_key" '.data.data[$field] // empty' > "$tmp_key"
      if [[ -s "$tmp_key" ]]; then
        printf '%s.%s._domainkey.dkim.%s 300 IN TXT %s\n' "$verification_token" "$selector" "$zone" "$(dkim_txt "$tmp_key")"
      fi
    done
  done < <(PGPASSWORD="$PG_PASSWORD" kubectl -n "$namespace" exec -i deploy/postgres -- \
    psql -U corbie -d corbie -tA -F $'\t' -c \
    "SELECT tenant_id, id, domain_name, verification_token, COALESCE(dmarc_report_address, '') FROM domains ORDER BY domain_name")

  while IFS=$'\t' read -r domain_name token; do
    [[ -n "$domain_name" ]] || continue
    printf '_corbie-inbound.%s. 300 IN TXT "corbie-inbound=%s"\n' "$domain_name" "$token"
    printf '%s. 300 IN MX 10 smtp.%s.\n' "$domain_name" "$zone"
  done < <(PGPASSWORD="$PG_PASSWORD" kubectl -n "$namespace" exec -i deploy/postgres -- \
    psql -U corbie -d corbie -tA -F $'\t' -c \
    "SELECT domain_name, inbound_verification_token FROM inbound_routes ORDER BY domain_name")
} > "$zone_file"

cat > "$reverse_file" << REVERSE
\$ORIGIN 2.0.192.in-addr.arpa.
@ 300 IN SOA ns1.$zone. hostmaster.$zone. 2026120101 7200 1800 86400 300
@ 300 IN NS ns1.$zone.
10 300 IN PTR mail.$zone.
11 300 IN PTR mail.$zone.
REVERSE

python3 - "$zone_file" "$reverse_file" > "$state/dns-patch.json" << 'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as f:
    zone = f.read()
with open(sys.argv[2], encoding="utf-8") as f:
    reverse = f.read()
print(json.dumps({"data": {"db.corbie.internal": zone, "db.2.0.192.in-addr.arpa": reverse}}))
PY
kubectl -n "$namespace" patch configmap corbie-coredns --type=merge --patch-file "$state/dns-patch.json" > /dev/null
kubectl -n "$namespace" rollout restart deployment/corbie-coredns > /dev/null
kubectl -n "$namespace" rollout status deployment/corbie-coredns --timeout=180s > /dev/null
echo "published $zone and 2.0.192.in-addr.arpa"
