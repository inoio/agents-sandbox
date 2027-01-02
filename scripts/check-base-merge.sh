#!/usr/bin/env bash
#
# check-base-merge.sh - verify HEAD merges with the base branch and compiles.
#
# If the base is already contained in HEAD, reports it fresh and exits 0
# without compiling. Otherwise it merges the base into a temporary detached
# worktree at HEAD: a textual conflict exits 1 before compiling, and a clean
# merge runs `make compile-all` on the merged tree so a break that merges
# cleanly but fails to compile is caught before pushing. The compile command
# runs on the merged tree with the invoking account's authority, and the Git
# commands honor the checkout's repository-local configuration, so only run it
# in a trusted checkout and pass a base revision you trust. Automatic
# maintenance is suppressed during the trial merge so it cannot prune worktree
# registrations. The temporary worktree is removed on exit; if removal fails,
# the worktree path and a targeted retry command are reported and the temporary
# directory is preserved.
#
# An unprefixed BASE branch name is resolved as origin/<BASE> when an origin
# remote exists. Any BASE under origin/ (normalized or explicit) is fetched
# first; explicit refs such as upstream/<branch>, refs/..., or a full commit
# SHA are used as given without fetching their remote. Set
# CHECK_BASE_MERGE_SKIP_FETCH=1 to compare against local refs. Override the
# compile command with
# CHECK_BASE_MERGE_COMPILE_CMD (default: make compile-all).
#
# Usage:
#   check-base-merge.sh [options] [BASE]
#
# Arguments:
#   BASE   Base ref, full commit SHA, or branch name to merge and compile
#          against (default: origin/main). An unprefixed branch name resolves
#          under origin/.
#
# Options:
#   -h, --help   Show this help.
#
# Exit status: 0 when the base is fresh or the merged tree compiles, 1 on a
# merge conflict, compile failure, or git/read error, 2 on a usage error.

set -euo pipefail

unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY

base="origin/main"

if [[ $# -gt 0 ]]; then
  case "$1" in
    -h|--help)
      sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    -*)
      printf 'check-base-merge: unknown option: %s\n' "$1" >&2
      exit 2
      ;;
  esac
  if [[ $# -gt 1 ]]; then
    printf 'check-base-merge: expected at most one base ref\n' >&2
    exit 2
  fi
  base="$1"
fi

repo="$PWD"
if ! git -C "$repo" rev-parse --git-dir >/dev/null 2>&1; then
  printf 'check-base-merge: not a git repository: %s\n' "$repo" >&2
  exit 1
fi

scratch="$(mktemp -d "${TMPDIR:-/tmp}/check-base-merge.XXXXXX")" || {
  printf 'check-base-merge: could not create a temporary directory\n' >&2
  exit 1
}
worktree="$scratch/tree"
worktree_created=false
hooks_dir="$scratch/hooks"

# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local exit_status=$?
  if [[ "$worktree_created" == true ]]; then
    if ! git -C "$repo" worktree remove --force "$worktree" >/dev/null 2>&1; then
      printf 'check-base-merge: failed to remove temporary worktree: %s\n' "$worktree" >&2
      printf 'check-base-merge: retry with: git -C %q worktree remove --force --force %q\n' \
        "$repo" "$worktree" >&2
      if [[ "$exit_status" -eq 0 ]]; then
        exit_status=1
      fi
      return "$exit_status"
    fi
  fi
  rm -rf "$scratch"
  return "$exit_status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir -p "$hooks_dir"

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
if [[ "${CHECK_BASE_MERGE_SKIP_FETCH:-0}" != 1 && "$base" == origin/* ]]; then
  remote_branch="${base#origin/}"
  if symbolic_target="$(git -C "$repo" symbolic-ref --quiet "refs/remotes/origin/$remote_branch" 2>/dev/null)"; then
    if [[ "$symbolic_target" == refs/remotes/origin/* ]]; then
      remote_branch="${symbolic_target#refs/remotes/origin/}"
    fi
  fi
  script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  if ! fetched_ref="$("$script_dir/devtool.sh" fetch-base --repo "$repo" origin "$remote_branch")"; then
    printf 'check-base-merge: git fetch origin %s failed (set CHECK_BASE_MERGE_SKIP_FETCH=1 to use local refs)\n' "$remote_branch" >&2
    exit 1
  fi
  base_ref="$fetched_ref"
fi

if ! base_tip="$(git -C "$repo" rev-parse --verify --quiet "${base_ref}^{commit}")"; then
  printf 'check-base-merge: cannot resolve base ref: %s\n' "$base" >&2
  exit 1
fi
if ! head_tip="$(git -C "$repo" rev-parse --verify --quiet 'HEAD^{commit}')"; then
  printf 'check-base-merge: cannot resolve HEAD\n' >&2
  exit 1
fi
if ! merge_base="$(git -C "$repo" merge-base "$head_tip" "$base_tip")"; then
  printf 'check-base-merge: no merge-base between HEAD and %s\n' "$base" >&2
  exit 1
fi

if [[ "$merge_base" == "$base_tip" ]]; then
  printf 'check-base-merge: base %s (%s) is fresh; HEAD %s already contains it\n' \
    "$base" "${base_tip:0:12}" "${head_tip:0:12}"
  exit 0
fi

if ! git -C "$repo" -c "core.hooksPath=$hooks_dir" \
  worktree add --quiet --detach "$worktree" "$head_tip"; then
  printf 'check-base-merge: could not create a temporary worktree at HEAD\n' >&2
  exit 1
fi
worktree_created=true

merge_output=""
merge_status=0
merge_output="$(git -C "$worktree" \
  -c user.name="agents-sandbox check-base-merge" \
  -c user.email="check-base-merge@localhost" \
  -c commit.gpgsign=false \
  -c "core.hooksPath=$hooks_dir" \
  -c maintenance.auto=false \
  merge --quiet --ff --no-edit --no-gpg-sign --no-verify "$base_tip" 2>&1)" || merge_status=$?
if [[ "$merge_status" -ne 0 ]]; then
  unmerged=""
  unmerged="$(git -C "$worktree" ls-files -u 2>/dev/null)" || unmerged=""
  if [[ -n "$unmerged" ]]; then
    printf 'check-base-merge: merge conflict between HEAD (%s) and %s (%s):\n' \
      "${head_tip:0:12}" "$base" "${base_tip:0:12}" >&2
  else
    printf 'check-base-merge: merge failed between HEAD (%s) and %s (%s):\n' \
      "${head_tip:0:12}" "$base" "${base_tip:0:12}" >&2
  fi
  if [[ -n "$merge_output" ]]; then
    printf '%s\n' "$merge_output" | sed 's/^/  /' >&2
  fi
  exit 1
fi

compile_command="${CHECK_BASE_MERGE_COMPILE_CMD:-make compile-all}"
compile_status=0
(cd "$worktree" && bash -c "$compile_command") || compile_status=$?
if [[ "$compile_status" -ne 0 ]]; then
  printf 'check-base-merge: compile failed on the merged tree (base %s %s merged into HEAD %s); command: %s\n' \
    "$base" "${base_tip:0:12}" "${head_tip:0:12}" "$compile_command" >&2
  exit 1
fi

printf 'check-base-merge: merged base %s (%s) into a temporary copy of HEAD (%s); %s passed\n' \
  "$base" "${base_tip:0:12}" "${head_tip:0:12}" "$compile_command"
exit 0
