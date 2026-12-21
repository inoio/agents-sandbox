#!/usr/bin/env bash
#
# changed-targets.sh - map the changed files to the `make check` targets to run.
#
# Thin shim over cmd/devtool; run `changed-targets.sh --help` for usage.

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$script_dir/.." && pwd)"

if [[ -n "${DEVTOOL_BIN:-}" ]]; then
  DEVTOOL_REPO_ROOT="$root" exec "$DEVTOOL_BIN" changed-targets "$@"
fi

cache_dir="$root/.cache"
binary="$cache_dir/devtool"
stamp_file="$cache_dir/devtool.stamp"
stamp="$(
  cd "$root" &&
    {
      find cmd/devtool internal/devtool -name '*.go' -type f ! -name '*_test.go' -print
      printf '%s\n' go.mod go.sum
    } |
    LC_ALL=C sort |
    xargs cksum |
    cksum
)"
if [[ ! -x "$binary" || ! -f "$stamp_file" || "$(cat "$stamp_file")" != "$stamp" ]]; then
  mkdir -p "$cache_dir"
  temporary="$binary.tmp.$$.$RANDOM"
  if ! (cd "$root" && go build -o "$temporary" ./cmd/devtool); then
    rm -f "$temporary"
    printf 'devtool: could not build cmd/devtool\n' >&2
    exit 1
  fi
  mv -f "$temporary" "$binary"
  printf '%s\n' "$stamp" >"$stamp_file"
fi

DEVTOOL_REPO_ROOT="$root" exec "$binary" changed-targets "$@"
