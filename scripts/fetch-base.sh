#!/usr/bin/env bash
#
# fetch-base.sh - fetch a base branch into its remote-tracking ref with hooks disabled.
#
# Fetches refs/heads/<branch> from <remote> into refs/remotes/<remote>/<branch>
# using an empty core.hooksPath so a repository-writable hook such as
# reference-transaction cannot run with the invoking account's authority,
# suppressing automatic maintenance so a fetch cannot prune worktree
# registrations, then prints the tracking ref. Run only in a checkout whose Git
# configuration you trust; the fetch honors the checkout's repository-local
# configuration.
#
# Usage:
#   fetch-base.sh [options] <remote> <branch>
#
# Options:
#   --repo DIR   Repository worktree to fetch in (default: the CWD).
#   -h, --help   Show this help.
#
# Exit status: 0 on success, 2 on a usage or fetch error.

set -euo pipefail

unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY

repo="$PWD"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo)
      [[ $# -ge 2 ]] || { printf 'fetch-base: --repo requires a directory\n' >&2; exit 2; }
      repo="$2"
      shift 2
      ;;
    -h|--help)
      sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    --)
      shift
      break
      ;;
    -?*)
      printf 'fetch-base: unknown option: %s\n' "$1" >&2
      exit 2
      ;;
    *)
      break
      ;;
  esac
done

if [[ $# -ne 2 ]]; then
  printf 'fetch-base: expected <remote> <branch>\n' >&2
  exit 2
fi
remote="$1"
branch="$2"
if [[ -z "$remote" || -z "$branch" ]]; then
  printf 'fetch-base: remote and branch must be non-empty\n' >&2
  exit 2
fi

if ! resolved_repo="$(cd "$repo" 2>/dev/null && pwd)"; then
  printf 'fetch-base: directory not found: %s\n' "$repo" >&2
  exit 2
fi
if ! git -C "$resolved_repo" rev-parse --git-dir >/dev/null 2>&1; then
  printf 'fetch-base: not a git repository: %s\n' "$resolved_repo" >&2
  exit 2
fi

scratch="$(mktemp -d "${TMPDIR:-/tmp}/fetch-base.XXXXXX")" || {
  printf 'fetch-base: could not create a temporary directory\n' >&2
  exit 2
}
trap 'rm -rf "$scratch"' EXIT
hooks_dir="$scratch/hooks"
mkdir -p "$hooks_dir"

if ! git -C "$resolved_repo" -c "core.hooksPath=$hooks_dir" \
  fetch --quiet --no-auto-maintenance -- "$remote" "+refs/heads/${branch}:refs/remotes/${remote}/${branch}"; then
  printf 'fetch-base: git fetch %s %s failed\n' "$remote" "$branch" >&2
  exit 2
fi
printf 'refs/remotes/%s/%s\n' "$remote" "$branch"
