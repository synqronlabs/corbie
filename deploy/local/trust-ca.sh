#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Fetches the local root CA and, with --system, installs it in the host trust store. Without
# --system it prints the file and the commands for a browser or the developer's language runtime.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
state="$root/deploy/local/.state"
ca="$state/ca.crt"
mkdir -p "$state"
kubectl -n corbie get secret corbie-root-ca -o jsonpath='{.data.ca\.crt}' | base64 -d > "$ca"
chmod 644 "$ca"

if [[ "${1:-}" != "--system" ]]; then
  cat << EOF
Local CA: $ca

Trust it explicitly:
  curl --cacert $ca https://api.corbie.localhost:8443/...
  SSL_CERT_FILE=$ca go test ./...
  REQUESTS_CA_BUNDLE=$ca python3 ...

Or install it for the host with:
  $0 --system
EOF
  exit 0
fi

case "$(uname -s)" in
  Darwin)
    sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain "$ca"
    ;;
  Linux)
    if command -v update-ca-certificates > /dev/null; then
      sudo install -m 0644 "$ca" /usr/local/share/ca-certificates/corbie-local.crt
      sudo update-ca-certificates
    elif command -v update-ca-trust > /dev/null; then
      sudo install -m 0644 "$ca" /etc/pki/ca-trust/source/anchors/corbie-local.crt
      sudo update-ca-trust
    else
      echo "trust-ca: no supported system trust command found" >&2
      exit 1
    fi
    ;;
  *)
    echo "trust-ca: unsupported platform $(uname -s)" >&2
    exit 1
    ;;
esac
echo "installed $ca"
