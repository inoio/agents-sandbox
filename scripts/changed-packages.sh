#!/usr/bin/env bash
#
# changed-packages.sh - print the Go package directories a diff touched.
#
# The package-level projection of `scripts/changed-files.sh` for the fast inner
# loop: `make lint-changed` lints only these directories instead of the whole
# module. A change to the module's own inputs (go.mod, go.sum, .golangci.yml)
# affects every package and prints `./...`; so does an unresolvable branch base,
# since the diff is then undecidable.
#
# A changed Go file whose directory no longer exists, or holds no *.go files, is
# skipped: a deletion does not select a package that is gone. The output is
# unique and sorted.
#
# Usage:
#   changed-packages.sh [options] <local|branch>
#
# Arguments:
#   local    The uncommitted working tree against HEAD, plus untracked files.
#   branch   The working tree against the merge base of --base and HEAD
#            (committed and uncommitted changes together), plus untracked files.
#
# Options:
#   --repo DIR   Repository worktree to inspect (default: the CWD).
#   --base REF   Branch-mode base ref to merge-base against (default: origin/main).
#                Ignored in local mode.
#   -h, --help   Show this help.
#
# Exit status: 0 on success (including an empty list); the diff comes from
# changed-files.sh, whose exit 3 (unresolvable base) becomes `./...` here while
# its other failures propagate; 2 on a usage error or a non-repository --repo.

set -euo pipefail

repo="$PWD"
base="origin/main"
mode=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo) repo="$2"; shift 2 ;;
    --base) base="$2"; shift 2 ;;
    -h|--help)
      sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    local|branch) mode="$1"; shift ;;
    *) printf 'changed-packages: unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
done

if [[ -z "$mode" ]]; then
  printf 'changed-packages: expected a mode: local or branch\n' >&2
  exit 2
fi

if ! git -C "$repo" rev-parse --git-dir >/dev/null 2>&1; then
  printf 'changed-packages: not a git repository: %s\n' "$repo" >&2
  exit 2
fi

files_script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/changed-files.sh"

changed_status=0
if [[ "$mode" == "branch" ]]; then
  files="$("$files_script" --repo "$repo" --base "$base" branch)" || changed_status=$?
else
  files="$("$files_script" --repo "$repo" local)" || changed_status=$?
fi
if [[ "$changed_status" -eq 3 ]]; then
  printf './...\n'
  exit 0
elif [[ "$changed_status" -ne 0 ]]; then
  exit "$changed_status"
fi

has_go_file() {
  local directory="$1" candidate
  for candidate in "$directory"/*.go; do
    [[ -e "$candidate" ]] && return 0
  done
  return 1
}

# A nested module has a go.mod below the repository root, so the root module's
# `go list`/lint does not own its packages; a change there must not select a
# directory the root-module lint cannot load.
in_nested_module() {
  local relative="$1"
  while [[ "$relative" != "." ]]; do
    [[ -e "$repo/$relative/go.mod" ]] && return 0
    relative="$(dirname "$relative")"
  done
  return 1
}

packages=""
while IFS= read -r path; do
  [[ -n "$path" ]] || continue
  case "$path" in
    go.mod|go.sum|.golangci.yml)
      printf './...\n'
      exit 0
      ;;
    *.go) ;;
    *) continue ;;
  esac
  directory="$(dirname "$path")"
  [[ -d "$repo/$directory" ]] || continue
  in_nested_module "$directory" && continue
  has_go_file "$repo/$directory" || continue
  packages="$packages./$directory"$'\n'
done <<<"$files"

if [[ -n "$packages" ]]; then
  printf '%s' "$packages" | LC_ALL=C sort -u
fi
exit 0
