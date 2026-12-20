#!/usr/bin/env bash
#
# request-coderabbit.sh - request a CodeRabbit review after the preflights that
# decide whether the request can produce a review at all.
#
# Usage:
#   request-coderabbit.sh <PR_NUMBER> [--comment]
#
# CodeRabbit limits a review to 100 changed files and this account to one review
# per hour. Before posting anything the script reads the pull request's
# changed-file count and refuses a pull request over the file limit, then runs
# `coderabbit-allowance.sh` and refuses while the hourly allowance is spent.
# Only when both pass does it request the review: the `review-ready` label by
# default, a `@coderabbitai review` comment when the label is already present
# (adding it again would not trigger another round) or when `--comment` asks for
# an explicit re-request (for example a release backport the label ignores).
#
# Exit status: 0 requested, 1 when a read or post fails or the allowance check
# cannot read, 2 on a usage error, 3 when the hourly allowance is spent, 4 when
# the pull request has more than 100 changed files.

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
allowance_script="${REQUEST_CODERABBIT_ALLOWANCE:-$script_dir/coderabbit-allowance.sh}"
changed_file_limit=100

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'request-coderabbit: %s\n' "$1" >&2
  usage >&2
  exit 2
}

if ! command -v jq >/dev/null 2>&1; then
  printf 'request-coderabbit: jq is required\n' >&2
  exit 1
fi

pr=""
force_comment=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --comment)
      force_comment=1
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    -*)
      usage_error "unknown option $1"
      ;;
    *)
      if [[ -n "$pr" ]]; then
        usage_error "unexpected argument $1"
      fi
      pr="$1"
      ;;
  esac
  shift
done

[[ -n "$pr" ]] || usage_error "expected a pull request number"
[[ "$pr" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a pull request number: $pr"

if ! pr_view="$(gh pr view "$pr" --json changedFiles,labels \
  --jq '[.changedFiles // 0, ([.labels[]?.name] | index("review-ready") != null)] | @tsv' 2>&1)"; then
  printf 'request-coderabbit: could not read PR #%s: %s\n' "$pr" "$pr_view" >&2
  exit 1
fi
IFS=$'\t' read -r changed_files has_label <<<"$pr_view"
if [[ ! "$changed_files" =~ ^[0-9]+$ ]]; then
  printf 'request-coderabbit: could not read the changed-file count of PR #%s\n' "$pr" >&2
  exit 1
fi
if (( changed_files > changed_file_limit )); then
  printf 'request-coderabbit: PR #%s has %s changed files (CodeRabbit limit: %s); request Greptile with @greptileai or run a delegated round instead\n' \
    "$pr" "$changed_files" "$changed_file_limit" >&2
  exit 4
fi

allowance_status=0
allowance_output="$("$allowance_script" 2>&1)" || allowance_status=$?
case "$allowance_status" in
  0) ;;
  3)
    printf '%s\n' "$allowance_output"
    exit 3
    ;;
  *)
    printf 'request-coderabbit: allowance check failed: %s\n' "$allowance_output" >&2
    exit 1
    ;;
esac

if (( force_comment == 1 )) || [[ "$has_label" == "true" ]]; then
  if ! post_output="$(gh pr comment "$pr" --body "@coderabbitai review" 2>&1)"; then
    printf 'request-coderabbit: could not comment on PR #%s: %s\n' "$pr" "$post_output" >&2
    exit 1
  fi
  printf 'request-coderabbit: PR #%s: requested a CodeRabbit review with a comment\n' "$pr"
else
  if ! post_output="$(gh pr edit "$pr" --add-label review-ready 2>&1)"; then
    printf 'request-coderabbit: could not add the review-ready label to PR #%s: %s\n' "$pr" "$post_output" >&2
    exit 1
  fi
  printf 'request-coderabbit: PR #%s: requested a CodeRabbit review with the review-ready label\n' "$pr"
fi
