#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Checks a rendered overlay (on stdin) for the scheduler's DNS guarantee: it re-checks customers'
# DNS records without relying on cached negative answers (docs/concepts/domains/outbound-dns.md).
# The scheduler must name the unbound Service's pinned address as its first nameserver, and
# unbound must cache no negative answers. Usage: kustomize build <overlay> | check-scheduler-dns.sh <name>
set -euo pipefail

name="${1:?usage: check-scheduler-dns.sh <overlay name>}"
yq="${YQ:-yq}"
rendered="$(mktemp)"
trap 'rm -f "$rendered"' EXIT
cat > "$rendered"

fail() {
  echo "check-scheduler-dns: $name: $*" >&2
  exit 1
}

policy="$("$yq" 'select(.kind == "Deployment" and .metadata.name == "scheduler") | .spec.template.spec.dnsPolicy' "$rendered")"
[[ "$policy" == "None" ]] || fail "the scheduler's dnsPolicy is '$policy', want None"

nameserver="$("$yq" 'select(.kind == "Deployment" and .metadata.name == "scheduler") | .spec.template.spec.dnsConfig.nameservers[0]' "$rendered")"
unbound_ip="$("$yq" 'select(.kind == "Service" and .metadata.name == "unbound") | .spec.clusterIP' "$rendered")"
[[ -n "$unbound_ip" && "$unbound_ip" != "null" ]] || fail "the unbound Service has no pinned clusterIP"
[[ "$nameserver" == "$unbound_ip" ]] || fail "the scheduler's first nameserver is '$nameserver', want unbound at $unbound_ip"

config="$("$yq" 'select(.kind == "ConfigMap" and .metadata.name == "unbound-validator-config") | .data["unbound.conf"]' "$rendered")"
grep -Eq '^[[:space:]]*cache-max-negative-ttl:[[:space:]]*0[[:space:]]*$' <<< "$config" ||
  fail "unbound does not set cache-max-negative-ttl: 0"

echo "check-scheduler-dns: $name: scheduler resolves through unbound at $unbound_ip with no negative cache"
