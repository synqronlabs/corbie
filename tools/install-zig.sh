#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# install-zig.sh downloads the pinned zig toolchain that builds the routing
# script sandbox guest (core/routing/luabox/guest) and verifies it by SHA-256.
#
# The toolchain lands in .cache/tools/zig-<version>/ and is reused when present.
# Bumping ZIG_VERSION changes the guest's cache key, so the guest digest in
# core/routing/luabox/guest/digest.txt must be refreshed with it.
set -euo pipefail

ZIG_VERSION="${ZIG_VERSION:-0.15.2}"

# Paths are relative to the core module, found from this script (see luabox-wasm.sh).
core_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
install_root="${ZIG_INSTALL_ROOT:-$core_root/.cache/tools}"
target_dir="$install_root/zig-$ZIG_VERSION"

if [[ -x "$target_dir/zig" ]]; then
  echo "$target_dir/zig"
  exit 0
fi

os="$(uname -s)"
arch="$(uname -m)"
case "$os/$arch" in
  Linux/x86_64) platform="x86_64-linux" sha="02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239" ;;
  Linux/aarch64 | Linux/arm64) platform="aarch64-linux" sha="958ed7d1e00d0ea76590d27666efbf7a932281b3d7ba0c6b01b0ff26498f667f" ;;
  Darwin/x86_64) platform="x86_64-macos" sha="375b6909fc1495d16fc2c7db9538f707456bfc3373b14ee83fdd3e22b3d43f7f" ;;
  Darwin/arm64) platform="aarch64-macos" sha="3cc2bab367e185cdfb27501c4b30b1b0653c28d9f73df8dc91488e66ece5fa6b" ;;
  *)
    echo "install-zig: unsupported platform $os/$arch" >&2
    exit 1
    ;;
esac

if [[ "$ZIG_VERSION" != "0.15.2" ]]; then
  echo "install-zig: no pinned checksum for zig $ZIG_VERSION; update this script" >&2
  exit 1
fi

archive="zig-$platform-$ZIG_VERSION.tar.xz"
url="https://ziglang.org/download/$ZIG_VERSION/$archive"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/install-zig.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT

echo "install-zig: downloading $url" >&2
curl --fail --silent --show-error --location --output "$work_dir/$archive" "$url"

actual="$(sha256sum "$work_dir/$archive" 2> /dev/null || shasum -a 256 "$work_dir/$archive")"
actual="${actual%% *}"
if [[ "$actual" != "$sha" ]]; then
  echo "install-zig: checksum mismatch for $archive: got $actual, want $sha" >&2
  exit 1
fi

mkdir -p "$install_root"
tar -xJf "$work_dir/$archive" -C "$work_dir"
rm -rf "$target_dir"
mv "$work_dir/zig-$platform-$ZIG_VERSION" "$target_dir"
echo "$target_dir/zig"
