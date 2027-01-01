#!/usr/bin/env bash
#
# coverage-patch.sh - report uncovered added Go lines from a coverage profile.
#
# Computes patch coverage for the committed diff BASE...HEAD using a per-package
# Go coverage profile (no -coverpkg, matching CI). It excludes files matched by
# the ignore globs in .codecov.yml, omits lines outside statement blocks, and
# prints each uncovered added line sorted by path and line. It rejects
# uncommitted changes to Go files, .codecov.yml, and go.mod so the profile, the
# config read from the working tree, and the committed diff describe the same
# tree. Exit status is 1 when any coverable added line is uncovered, 0 when
# clean, 2 on a usage or input error.
#
# The diff is taken with plumbing `git diff-tree` between the merge-base and
# HEAD, so diff drivers, textconv or binary attributes, color or prefix
# settings, and diff.external cannot alter or hide added lines.
#
# An unprefixed --base branch name is resolved as origin/<BASE> when an origin
# remote exists. Any BASE under origin/ (normalized or explicit) is fetched
# first; explicit refs such as upstream/<branch>, refs/..., or a full commit
# SHA are used as given without fetching their remote. Set
# COVERAGE_PATCH_SKIP_FETCH=1 to compare against local refs.
#
# Run it after bringing the branch up to date with BASE so the local diff
# matches the tree Codecov evaluates. `make coverage-patch` writes coverage.out
# and runs this script; the script itself does not run the suite. Run only in a
# checkout whose Git configuration you trust; the Git commands honor the
# checkout's repository-local configuration.
#
# Usage:
#   coverage-patch.sh [options]
#
# Options:
#   --profile PATH   Coverage profile to read (default: coverage.out).
#   --base REF       Base ref, full commit SHA, or branch name for the diff
#                    BASE...HEAD (default: origin/main). An unprefixed branch
#                    name resolves under origin/.
#   --repo DIR       Repository worktree to inspect (default: the CWD).
#   --check-clean    Only verify the working tree has no uncommitted Go,
#                    .codecov.yml, or go.mod changes, then exit 0 or 2.
#   --resolve-base   Normalize and fetch the base as above, print its full
#                    commit SHA, and exit 0 or 2.
#   -h, --help       Show this help.
#
# Environment:
#   COVERAGE_PATCH_HELPER  path to a prebuilt coveragepatch helper to run
#                          instead of building it with go; test/scripts builds
#                          once per invocation and passes it for every case.

set -euo pipefail

unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
unset GIT_LITERAL_PATHSPECS GIT_NOGLOB_PATHSPECS GIT_GLOB_PATHSPECS GIT_ICASE_PATHSPECS

invocation_dir="$PWD"
profile="coverage.out"
base="origin/main"
repo="$invocation_dir"
check_clean=false
resolve_base=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile)
      [[ $# -ge 2 ]] || { printf 'coverage-patch: --profile requires a path\n' >&2; exit 2; }
      profile="$2"
      shift 2
      ;;
    --base)
      [[ $# -ge 2 ]] || { printf 'coverage-patch: --base requires a ref\n' >&2; exit 2; }
      base="$2"
      shift 2
      ;;
    --repo)
      [[ $# -ge 2 ]] || { printf 'coverage-patch: --repo requires a directory\n' >&2; exit 2; }
      repo="$2"
      shift 2
      ;;
    --check-clean)
      check_clean=true
      shift
      ;;
    --resolve-base)
      resolve_base=true
      shift
      ;;
    -h|--help)
      sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      printf 'coverage-patch: unknown argument: %s\n' "$1" >&2
      exit 2
      ;;
  esac
done

if ! resolved_repo="$(cd "$repo" 2>/dev/null && pwd)"; then
  printf 'coverage-patch: directory not found: %s\n' "$repo" >&2
  exit 2
fi
repo="$resolved_repo"
if ! git -C "$repo" rev-parse --git-dir >/dev/null 2>&1; then
  printf 'coverage-patch: not a git repository: %s\n' "$repo" >&2
  exit 2
fi
if ! repo_root="$(git -C "$repo" rev-parse --show-toplevel 2>/dev/null)"; then
  printf 'coverage-patch: not a worktree: %s\n' "$repo" >&2
  exit 2
fi
repo="$repo_root"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/coverage-patch.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT
hooks_dir="$work_dir/hooks"
mkdir -p "$hooks_dir"
status_error=0
status_output="$(GIT_OPTIONAL_LOCKS=0 git -C "$repo" -c "core.hooksPath=$hooks_dir" -c core.fsmonitor=false status --porcelain --untracked-files=all --ignored -- '*.go' '.codecov.yml' 'go.mod')" || status_error=$?
if [[ "$status_error" -ne 0 ]]; then
  printf 'coverage-patch: git status failed\n' >&2
  exit 2
fi
if [[ -n "$status_output" ]]; then
  printf 'coverage-patch: uncommitted changes to Go files, .codecov.yml, or go.mod; commit them before checking patch coverage\n' >&2
  exit 2
fi
if [[ "$check_clean" == true ]]; then
  exit 0
fi

if [[ "$resolve_base" != true ]]; then
  case "$profile" in
    /*) ;;
    *) profile="$invocation_dir/$profile" ;;
  esac
  if [[ ! -r "$profile" ]]; then
    printf 'coverage-patch: cannot read coverage profile: %s\n' "$profile" >&2
    exit 2
  fi
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
diff_file="$work_dir/diff"

is_commit_sha=false
if [[ "$base" =~ ^[0-9a-fA-F]{40}$ || "$base" =~ ^[0-9a-fA-F]{64}$ ]]; then
  is_commit_sha=true
fi
normalize_origin=false
if [[ "$is_commit_sha" != true && "$base" != refs/* ]] && git -C "$repo" remote get-url origin >/dev/null 2>&1; then
  normalize_origin=true
  while IFS= read -r remote; do
    if [[ -n "$remote" && "$base" == "$remote/"* ]]; then
      normalize_origin=false
    fi
  done < <(git -C "$repo" remote 2>/dev/null)
fi
if [[ "$normalize_origin" == true ]]; then
  base="origin/$base"
fi

base_ref="$base"
if [[ "${COVERAGE_PATCH_SKIP_FETCH:-0}" != 1 && "$base" == origin/* ]]; then
  remote_branch="${base#origin/}"
  if symbolic_target="$(git -C "$repo" symbolic-ref --quiet "refs/remotes/origin/$remote_branch" 2>/dev/null)"; then
    if [[ "$symbolic_target" == refs/remotes/origin/* ]]; then
      remote_branch="${symbolic_target#refs/remotes/origin/}"
    fi
  fi
  if ! fetched_ref="$("$script_dir/devtool.sh" fetch-base --repo "$repo" origin "$remote_branch")"; then
    printf 'coverage-patch: git fetch origin %s failed (set COVERAGE_PATCH_SKIP_FETCH=1 to use local refs)\n' "$remote_branch" >&2
    exit 2
  fi
  base_ref="$fetched_ref"
fi

if ! base_tip="$(git -C "$repo" rev-parse --verify --quiet "${base_ref}^{commit}")"; then
  printf 'coverage-patch: cannot resolve base ref: %s\n' "$base" >&2
  exit 2
fi
if [[ "$resolve_base" == true ]]; then
  printf '%s\n' "$base_tip"
  exit 0
fi

if ! merge_base="$(git -C "$repo" merge-base "$base_tip" HEAD)"; then
  printf 'coverage-patch: no merge-base between %s and HEAD\n' "$base" >&2
  exit 2
fi
if ! git -C "$repo" diff-tree -r -p -M --no-commit-id --unified=0 --text "$merge_base" HEAD >"$diff_file"; then
  printf 'coverage-patch: git diff-tree %s...HEAD failed\n' "$base" >&2
  exit 2
fi

script_root="$(cd "$script_dir/.." && pwd)"
if [[ -n "${COVERAGE_PATCH_HELPER:-}" ]]; then
  case "$COVERAGE_PATCH_HELPER" in
    */*) binary="$COVERAGE_PATCH_HELPER" ;;
    *) binary="./$COVERAGE_PATCH_HELPER" ;;
  esac
  if [[ ! -f "$binary" || ! -x "$binary" ]]; then
    printf 'coverage-patch: COVERAGE_PATCH_HELPER is not an executable file: %s\n' "$binary" >&2
    exit 2
  fi
else
  binary="$work_dir/coverage-patch"
  if ! (cd "$script_root" && go build -o "$binary" ./internal/coveragepatch/cmd/coveragepatch); then
    printf 'coverage-patch: could not build the coveragepatch helper\n' >&2
    exit 2
  fi
fi

status=0
"$binary" --repo "$repo" --profile "$profile" --diff "$diff_file" || status=$?
exit "$status"
