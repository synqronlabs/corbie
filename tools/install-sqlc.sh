#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# install-sqlc.sh downloads the pinned sqlc release, which generates core/store/postgres/gen, and
# verifies it by SHA-256. `go run` cannot build sqlc at a version: its go.mod has replace
# directives.
#
# The binary lands in .cache/tools/sqlc-<version>/ and is reused when present. The checksums are
# the release assets' digests on GitHub.
set -euo pipefail

SQLC_VERSION="${SQLC_VERSION:-1.31.0}"

# Paths are relative to the core module, found from this script (see install-zig.sh).
core_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
install_root="${SQLC_INSTALL_ROOT:-$core_root/.cache/tools}"
target_dir="$install_root/sqlc-$SQLC_VERSION"

if [[ -x "$target_dir/sqlc" ]]; then
  echo "$target_dir/sqlc"
  exit 0
fi

os="$(uname -s)"
arch="$(uname -m)"
case "$os/$arch" in
  Linux/x86_64) platform="linux_amd64" sha="e35394ba3df5e62669e76627f45172d18c6cbb1479e4762c51b29b0eafc16dc0" ;;
  Linux/aarch64 | Linux/arm64) platform="linux_arm64" sha="86ff46e7b4be67720017b55a84b948ad60f32a0c02fd8e7175d9bfa8dcf972a8" ;;
  Darwin/x86_64) platform="darwin_amd64" sha="bc4a0f952d7260ee038d326d902e7571a03237eabf5c45d045f83f8c3d396e57" ;;
  Darwin/arm64) platform="darwin_arm64" sha="55322a83a913fcafef8659a0a583a79f86e9c7124a6bbc21317f3288c6004b06" ;;
  *)
    echo "install-sqlc: unsupported platform $os/$arch" >&2
    exit 1
    ;;
esac

if [[ "$SQLC_VERSION" != "1.31.0" ]]; then
  echo "install-sqlc: no pinned checksum for sqlc $SQLC_VERSION; update this script" >&2
  exit 1
fi

archive="sqlc_${SQLC_VERSION}_$platform.tar.gz"
url="https://github.com/sqlc-dev/sqlc/releases/download/v$SQLC_VERSION/$archive"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/install-sqlc.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT

echo "install-sqlc: downloading $url" >&2
curl --fail --silent --show-error --location --output "$work_dir/$archive" "$url"

actual="$(sha256sum "$work_dir/$archive" 2> /dev/null || shasum -a 256 "$work_dir/$archive")"
actual="${actual%% *}"
if [[ "$actual" != "$sha" ]]; then
  echo "install-sqlc: checksum mismatch for $archive: got $actual, want $sha" >&2
  exit 1
fi

tar -xzf "$work_dir/$archive" -C "$work_dir" sqlc
mkdir -p "$target_dir"
mv "$work_dir/sqlc" "$target_dir/sqlc"
echo "$target_dir/sqlc"
