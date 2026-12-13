#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# luabox-wasm.sh builds the routing script sandbox guest and checks its digest.
#
#   core/tools/luabox-wasm.sh build    build core/routing/luabox/guest/dist/luabox.guest.wasm
#   core/tools/luabox-wasm.sh check    build, then require the digest to match guest/digest.txt
#   core/tools/luabox-wasm.sh update   build, then write the digest to guest/digest.txt
#
# The build is reproducible: the same vendored tree and pinned zig version
# produce the same bytes, so a digest mismatch is a failure, not a warning.
# The build cache key is the vendored guest tree, this script (which holds the
# compiler flags), and the toolchain version, never the artifact's mtime.
set -euo pipefail

mode="${1:-build}"
# Paths are relative to the core module, found from this script, so the script runs the same in
# the monorepo, in the public core repository, and in a container build without .git.
core_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
guest_dir="$core_root/routing/luabox/guest"
dist_dir="$guest_dir/dist"
artifact="$dist_dir/luabox.guest.wasm"
digest_file="$guest_dir/digest.txt"
key_file="$core_root/.cache/luabox-guest.key"

zig="${ZIG:-}"
if [[ -z "$zig" ]]; then
  zig="$("$core_root/tools/install-zig.sh")"
fi
zig_version="$("$zig" version)"

sha256() {
  if command -v sha256sum > /dev/null 2>&1; then
    sha256sum "$@"
  else
    shasum -a 256 "$@"
  fi
}

cache_key() {
  (
    cd "$guest_dir"
    printf 'zig %s\n' "$zig_version"
    sha256 "$core_root/tools/luabox-wasm.sh"
    find . -path ./dist -prune -o -type f \( -name '*.c' -o -name '*.h' -o -name '*.lua' \) -print |
      LC_ALL=C sort | while read -r file; do sha256 "$file"; done
  ) | sha256 | cut -d' ' -f1
}

build() {
  local key
  key="$(cache_key)"
  if [[ -f "$artifact" && -f "$key_file" && "$(cat "$key_file")" == "$key" ]]; then
    return 0
  fi
  mkdir -p "$dist_dir" "$(dirname "$key_file")"
  local sources=()
  while IFS= read -r file; do
    sources+=("$file")
  done < <(cd "$guest_dir" && find lua -name '*.c' | LC_ALL=C sort)
  (
    cd "$guest_dir"
    "$zig" cc \
      -target wasm32-wasi \
      -std=gnu2x \
      -O2 \
      -ffile-prefix-map="$guest_dir"=. \
      -DLUA_USER_H='"corbie_lua_user.h"' \
      -Icompat -I. -Ilua \
      -mexec-model=reactor \
      -Wl,-z,stack-size=524288 \
      -Wl,--max-memory=8388608 \
      -Wl,--strip-all \
      -o "$artifact.tmp" \
      shim.c "${sources[@]}"
  )
  mv "$artifact.tmp" "$artifact"
  printf '%s\n' "$key" > "$key_file"
}

digest() {
  sha256 "$artifact" | cut -d' ' -f1
}

case "$mode" in
  build)
    build
    echo "$artifact"
    ;;
  check)
    build
    want="$(tr -d '[:space:]' < "$digest_file")"
    got="$(digest)"
    if [[ "$got" != "$want" ]]; then
      echo "luabox-wasm: guest digest $got does not match $digest_file ($want)" >&2
      echo "luabox-wasm: run 'make luabox-wasm-update' after an intended guest change" >&2
      exit 1
    fi
    echo "luabox-wasm: digest ok ($got)"
    ;;
  update)
    build
    digest > "$digest_file"
    echo "luabox-wasm: wrote $(cat "$digest_file") to $digest_file"
    ;;
  *)
    echo "usage: $0 build|check|update" >&2
    exit 2
    ;;
esac
