#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Removes the local k3d cluster. Generated state stays in deploy/local/.state so a later
# dev-up reuses the same passwords and edge identity; pass --purge to remove it too.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cluster="${CORBIE_K3D_CLUSTER:-corbie-local}"
export DOCKER_HOST="${DOCKER_HOST:-unix://${XDG_RUNTIME_DIR}/podman/podman.sock}"
export DOCKER_SOCK="${DOCKER_SOCK:-${XDG_RUNTIME_DIR}/podman/podman.sock}"
k3d cluster delete "$cluster" > /dev/null 2>&1 || true
if [[ "${1:-}" == "--purge" || "${PURGE:-}" == "1" ]]; then
  rm -rf "$root/deploy/local/.state"
fi
echo "dev-down: $cluster removed"
