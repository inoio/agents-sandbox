#!/usr/bin/env bash
#
# changed-targets.sh - map the changed files to the `make check` targets to run.
#
# Prints, one per line and sorted, the targets a change can affect: the
# `make check` gate targets plus the selectable-only `*-test` harnesses (a full
# `make check` covers those through `test`, but a scripting change selects one on
# its own). Whole targets are selected or skipped, except `lint-changed`, which
# lints only the packages the diff touches; `lint` stays the full-module gate
# and drops `lint-changed` when both would run. An unrecognized path selects the
# full `make check` set (fail safe), as does an
# unresolvable base ref; that set is printed by make's `print-check-targets`
# (the accumulated `CHECK_TARGETS`) so the fail-safe cannot drift from what
# `make check` actually runs.
#
# This backs `make check-local-changes` and `make check-branch-changes`, the
# fast inner loop while iterating. It is not a gate: run `make check` before
# finalizing.
#
# Usage:
#   changed-targets.sh [options] <local|branch>
#
# Arguments:
#   local    Diff the uncommitted working tree against HEAD.
#   branch   Diff the working tree against the merge base of --base and HEAD
#            (committed and uncommitted changes together).
#
# Options:
#   --repo DIR   Repository worktree to inspect (default: the CWD).
#   --base REF   Branch-mode base ref to merge-base against (default: origin/main).
#                Ignored in local mode.
#   -h, --help   Show this help.
#
# Exit status: 0 on success (including an empty selection), 2 on a usage error
# or a non-repository --repo; a git failure propagates git's non-zero status.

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
    *) printf 'changed-targets: unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
done

if [[ -z "$mode" ]]; then
  printf 'changed-targets: expected a mode: local or branch\n' >&2
  exit 2
fi

if ! git -C "$repo" rev-parse --git-dir >/dev/null 2>&1; then
  printf 'changed-targets: not a git repository: %s\n' "$repo" >&2
  exit 2
fi

files_script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/changed-files.sh"

# The full `make check` target set, printed by make so the fail-safe below can
# never drift from what `make check` actually runs. Also the fail-safe selection
# for an unknown path or an undecidable base.
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
all_targets_line="$(MAKEFLAGS='' "${MAKE:-make}" -s --no-print-directory -C "$repo_root" print-check-targets 2>/dev/null)" || all_targets_line=""
if [[ -z "$all_targets_line" ]]; then
  printf 'changed-targets: cannot read CHECK_TARGETS from %s\n' "$repo_root/Makefile" >&2
  exit 2
fi
read -r -a all_targets <<<"$all_targets_line"

selected=""
add_targets() { local t; for t in "$@"; do selected="$selected$t"$'\n'; done; }
select_all() { add_targets "${all_targets[@]}"; }

# An unresolvable base (changed-files.sh exit 3) means we cannot know what
# changed, so fall back to the full set rather than passing silently; every
# other failure (a git error) propagates and aborts the script. A local mode
# with no HEAD (an unborn branch) is equally undecidable.
if [[ "$mode" == "local" ]] && ! git -C "$repo" rev-parse --verify --quiet HEAD >/dev/null; then
  select_all
fi

if [[ -z "$selected" ]]; then
  if [[ "$mode" == "branch" ]]; then
    changed_status=0
    files="$("$files_script" --repo "$repo" --base "$base" branch)" || changed_status=$?
    if [[ "$changed_status" -eq 3 ]]; then
      select_all
    elif [[ "$changed_status" -ne 0 ]]; then
      exit "$changed_status"
    fi
  else
    files="$("$files_script" --repo "$repo" local)"
  fi
fi

if [[ -z "$selected" ]]; then
  while IFS= read -r path; do
    [[ -n "$path" ]] || continue
    known=0
    case "$path" in
      *.go) add_targets validate-fmt lint-changed test compile-all; known=1 ;;
      go.mod|go.sum|.golangci.yml) add_targets validate-fmt lint test compile-all; known=1 ;;
    esac
    case "$path" in
      cmd/*.go|internal/*.go) add_targets docs-linkcheck; known=1 ;;
    esac
    case "$path" in
      docs/*) add_targets docs-linkcheck; known=1 ;;
    esac
    case "$path" in
      */*) ;; # nested: the root-`*.md` rule below does not apply
      *.md) add_targets docs-linkcheck; known=1 ;;
    esac
    case "$path" in
      changelog.d/*) add_targets changelog-check; known=1 ;;
    esac
    case "$path" in
      ci/check-docs.sh|test/scripts/check_docs_test.go) add_targets docs-linkcheck docs-linkcheck-test; known=1 ;;
      ci/check-changelog.sh|test/scripts/changelog_test.go) add_targets changelog-check changelog-check-test ci-guards-check; known=1 ;;
      ci/check-ci-guards.sh|test/scripts/ci_guards_test.go) add_targets ci-guards-check ci-guards-check-test; known=1 ;;
      ci/check-shell-portability.sh|test/scripts/check_shell_portability_test.go) add_targets shell-portability shell-portability-test; known=1 ;;
      ci/event-base.sh|test/scripts/event_base_test.go) add_targets event-base-test ci-guards-check; known=1 ;;
      ci/classify-changes.sh|test/scripts/classify_changes_test.go) add_targets classify-changes-test ci-guards-check; known=1 ;;
      ci/check-deadcode.sh|test/scripts/deadcode_test.go|ci/deadcodecheck/*) add_targets deadcode-test; known=1 ;;
      .github/workflows/*) add_targets actionlint ci-guards-check; known=1 ;;
      scripts/changed-files.sh|test/scripts/changed_files_test.go) add_targets changed-files-test; known=1 ;;
      scripts/changed-packages.sh|test/scripts/changed_packages_test.go) add_targets changed-packages-test; known=1 ;;
      scripts/changed-targets.sh|test/scripts/changed_targets_test.go) add_targets changed-targets-test; known=1 ;;
      scripts/check.sh|test/scripts/check_test.go) add_targets check-test; known=1 ;;
      scripts/cleanup-merged-branches.sh|test/scripts/cleanup_merged_branches_test.go) add_targets cleanup-branches-test; known=1 ;;
      scripts/surface-sweep.sh|test/scripts/surface_sweep_test.go) add_targets surface-sweep-test; known=1 ;;
      scripts/journeys-summary.sh|test/scripts/journeys_summary_test.go) add_targets journeys-summary-test; known=1 ;;
      scripts/hermetic-envelope.sh|test/scripts/envelope_test.go) add_targets envelope-test; known=1 ;;
      scripts/upstream-drift.sh|test/scripts/upstream_drift_test.go) add_targets upstream-drift-test; known=1 ;;
      scripts/rebase-status.sh|test/scripts/rebase_status_test.go) add_targets rebase-status-test; known=1 ;;
      scripts/enqueue-pr.sh|test/scripts/enqueue_pr_test.go) add_targets enqueue-pr-test; known=1 ;;
      scripts/coderabbit-summary.jq) add_targets pr-review-gate-test pr-review-state-test request-coderabbit-review-test wait-for-review-test; known=1 ;;
      scripts/pr-review-gate.sh|test/scripts/pr_review_gate_test.go) add_targets pr-review-gate-test; known=1 ;;
      scripts/pr-review-state.sh|scripts/pr-review-state.jq|scripts/pr-review-resolve.sh|scripts/pr-review-record.sh|scripts/coderabbit-allowance.sh|test/scripts/pr_review_state_test.go|test/scripts/pr_review_resolve_test.go|test/scripts/pr_review_record_test.go|test/scripts/coderabbit_allowance_test.go) add_targets pr-review-state-test; known=1 ;;
      scripts/request-coderabbit.sh|test/scripts/request_coderabbit_test.go) add_targets request-coderabbit-test; known=1 ;;
      scripts/request-coderabbit-review.sh|test/scripts/request_coderabbit_review_test.go) add_targets request-coderabbit-review-test; known=1 ;;
      scripts/wait-for-review.sh|test/scripts/wait_for_review_test.go) add_targets wait-for-review-test; known=1 ;;
      scripts/wait-for-greptile.sh|test/scripts/wait_for_greptile_test.go) add_targets wait-for-greptile-test; known=1 ;;
      scripts/wait-for-checks.sh|test/scripts/wait_for_checks_test.go) add_targets wait-for-checks-test; known=1 ;;
      scripts/coverage-patch.sh|test/scripts/coverage_patch_test.go|internal/coveragepatch/*|.codecov.yml) add_targets coverage-patch-test; known=1 ;;
      scripts/check-base-merge.sh|test/scripts/check_base_merge_test.go) add_targets check-base-merge-test; known=1 ;;
      scripts/fetch-base.sh|test/scripts/fetch_base_test.go) add_targets fetch-base-test; known=1 ;;
      scripts/brain-check.sh|test/scripts/brain_check_test.go) add_targets brain-check brain-check-test; known=1 ;;
      scripts/backport-audit.sh|test/scripts/backport_audit_test.go) add_targets backport-audit-test; known=1 ;;
      scripts/open-backport-pr.sh|test/scripts/open_backport_pr_test.go) add_targets open-backport-pr-test; known=1 ;;
      scripts/new-changelog-fragment.sh|test/scripts/new_changelog_fragment_test.go) add_targets new-changelog-fragment-test; known=1 ;;
    esac
    # A changed shell script selects the lint gate. Two trees used to fall
    # through to the full-set fail-safe and would otherwise lose coverage: the
    # map script's own test, and the image-data shims, which are embedded and
    # asserted by `make test`.
    case "$path" in
      scripts/changed-targets.sh) add_targets changed-targets-test shellcheck shell-portability; known=1 ;;
      internal/sandbox/image/data/*.sh) add_targets validate-fmt lint test compile-all shellcheck shell-portability; known=1 ;;
      *.sh) add_targets shellcheck shell-portability; known=1 ;;
    esac
    case "$path" in
      */*.md) known=1 ;; # nested markdown: no `make check` target reads it
    esac
    case "$path" in
      .operator-shared/*) add_targets brain-check; known=1 ;;
      .agents-sandbox/*|.agents/*|opencode.jsonc|.coderabbit.yaml) known=1 ;;
    esac
    if [[ "$known" -eq 0 ]]; then
      select_all
      break
    fi
  done <<<"$files"
fi

if [[ -n "$selected" ]]; then
  selected="$(printf '%s' "$selected" | LC_ALL=C sort -u)"
  # A module input such as go.mod already selects the full `lint`, and
  # changed-packages.sh answers `./...` for that diff, so `lint-changed` would
  # repeat the same run.
  if grep -qx 'lint' <<<"$selected"; then
    selected="$(grep -vx 'lint-changed' <<<"$selected")"
  fi
  printf '%s\n' "$selected"
fi
exit 0
