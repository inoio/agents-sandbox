#!/usr/bin/env bash
#
# wait-for-checks.sh - wait for a pull request's checks, retrying the watch
# across a transient failure.
#
# Usage:
#   wait-for-checks.sh <PR> <HEAD_SHA> [--timeout <SECONDS>] [--interval <SECONDS>]
#
# `gh pr checks <PR> --watch` blocks until every check reports, but it can also
# exit mid-flight on a transient API failure while checks are still pending.
# This wrapper re-runs the watch a bounded number of times. After each watch it
# reads the checks once to reach the verdict itself: a `fail` or `cancel` bucket
# ends the wait as red, a non-empty set whose buckets are all `pass` or
# `skipping` ends it as pass, a pending check retries, and an empty array,
# unrecognized bucket, or failed read is an error that retries. `--interval` is
# both the polling interval passed to `gh` and the delay between failed attempts,
# capped by the time left before `--timeout`.
#
# HEAD_SHA is the pushed commit being checked. The PR head is compared with it
# before the first watch and after every watch-and-read, so a lagging headRefOid
# or a head that moves during the wait is refused rather than certified. The
# success line names the bound head.
#
# The timeout is checked between attempts, so one watch may run past it.
#
# Exit status: 0 when every check passes at HEAD_SHA; 1 when a check failed, the
# head could not be read or did not match HEAD_SHA, or the wait ran out of
# attempts or time; 2 on a usage error.

set -euo pipefail

max_attempts=5
timeout_seconds=3600
interval=30

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'wait-for-checks: %s\n' "$1" >&2
  usage >&2
  exit 2
}

pr=""
head_sha=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --timeout)
      shift
      [[ $# -ge 1 ]] || usage_error "--timeout needs a number of seconds"
      timeout_seconds="$1"
      ;;
    --interval)
      shift
      [[ $# -ge 1 ]] || usage_error "--interval needs a number of seconds"
      interval="$1"
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    -*)
      usage_error "unknown option $1"
      ;;
    *)
      if [[ -z "$pr" ]]; then
        pr="$1"
      elif [[ -z "$head_sha" ]]; then
        head_sha="$1"
      else
        usage_error "expected a pull request number and head SHA"
      fi
      ;;
  esac
  shift
done

[[ "$pr" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a pull request number, not '$pr'"
[[ "$head_sha" =~ ^[0-9a-fA-F]{40}$ ]] || usage_error "expected a 40-character hex head SHA, not '$head_sha'"
head_sha="$(printf '%s' "$head_sha" | tr '[:upper:]' '[:lower:]')"
[[ "$timeout_seconds" =~ ^[1-9][0-9]*$ ]] || usage_error "--timeout must be a positive number of seconds"
[[ "$interval" =~ ^[1-9][0-9]*$ ]] || usage_error "--interval must be a positive number of seconds"
if ! command -v jq >/dev/null 2>&1; then
  printf 'wait-for-checks: jq is required\n' >&2
  exit 1
fi

# checks_verdict prints pass, fail, pending, or error for the checks a plain read
# reports. `pass` needs a non-empty array of recognized buckets, all `pass` or
# `skipping`; `cancel` is red like `fail`; a pending bucket retries; anything
# else is `error`.
checks_verdict() {
  local read_out=""
  if ! read_out="$(gh pr checks "$pr" --json name,bucket 2>/dev/null)"; then
    printf 'error'
    return 0
  fi
  if ! jq -e '
    type == "array"
    and all(.[];
      type == "object"
      and (.bucket == "pass" or .bucket == "fail" or .bucket == "pending"
        or .bucket == "skipping" or .bucket == "cancel"))
  ' >/dev/null 2>&1 <<<"$read_out"; then
    printf 'error'
    return 0
  fi
  if jq -e 'any(.[]; .bucket == "fail" or .bucket == "cancel")' >/dev/null 2>&1 <<<"$read_out"; then
    printf 'fail'
    return 0
  fi
  if jq -e 'any(.[]; .bucket == "pending")' >/dev/null 2>&1 <<<"$read_out"; then
    printf 'pending'
    return 0
  fi
  if jq -e 'length > 0' >/dev/null 2>&1 <<<"$read_out"; then
    printf 'pass'
    return 0
  fi
  printf 'error'
}

expected_head="$head_sha"
head_before=""
if ! head_before="$(gh pr view "$pr" --json headRefOid --jq .headRefOid 2>/dev/null)"; then
  printf 'wait-for-checks: could not read the head of PR #%s\n' "$pr" >&2
  exit 1
fi
head_before="${head_before//[$'\r\n']/}"
if [[ -z "$head_before" ]]; then
  printf 'wait-for-checks: could not read the head of PR #%s\n' "$pr" >&2
  exit 1
fi
if [[ "$head_before" != "$expected_head" ]]; then
  printf 'wait-for-checks: PR #%s head is %s, not %s; wait for the push to be visible\n' \
    "$pr" "$head_before" "$expected_head" >&2
  exit 1
fi

started="$(date +%s)"
attempt=1
while [[ "$attempt" -le "$max_attempts" ]]; do
  if [[ "$attempt" -gt 1 ]]; then
    elapsed=$(( $(date +%s) - started ))
    if [[ "$elapsed" -ge "$timeout_seconds" ]]; then
      printf 'wait-for-checks: timed out after %ss before every check settled\n' "$timeout_seconds" >&2
      exit 1
    fi
  fi
  watch_ok=0
  if gh pr checks "$pr" --watch --interval "$interval"; then
    watch_ok=1
  fi
  verdict="$(checks_verdict)"
  head_after_watch=""
  if ! head_after_watch="$(gh pr view "$pr" --json headRefOid --jq .headRefOid 2>/dev/null)"; then
    printf 'wait-for-checks: could not read the head of PR #%s after the watch\n' "$pr" >&2
    exit 1
  fi
  head_after_watch="${head_after_watch//[$'\r\n']/}"
  if [[ -z "$head_after_watch" ]]; then
    printf 'wait-for-checks: could not read the head of PR #%s after the watch\n' "$pr" >&2
    exit 1
  fi
  if [[ "$head_after_watch" != "$expected_head" ]]; then
    printf 'wait-for-checks: PR #%s head moved from %s to %s during the wait; rerun for the new head\n' \
      "$pr" "$expected_head" "$head_after_watch" >&2
    exit 1
  fi
  case "$verdict" in
    pass)
      if (( watch_ok )); then
        printf 'checks: all pass at %s\n' "$expected_head"
      else
        printf 'checks: all pass at %s (the watch ended without a verdict; the checks report none pending, canceled, or failed)\n' "$expected_head"
      fi
      exit 0
      ;;
    fail)
      printf 'wait-for-checks: a check failed at %s\n' "$expected_head" >&2
      exit 1
      ;;
  esac
  elapsed=$(( $(date +%s) - started ))
  if [[ "$attempt" -ge "$max_attempts" ]]; then
    if [[ "$elapsed" -ge "$timeout_seconds" ]]; then
      printf 'wait-for-checks: timed out after %ss before every check settled\n' "$timeout_seconds" >&2
      exit 1
    fi
    break
  fi
  remaining=$(( timeout_seconds - elapsed ))
  if [[ "$remaining" -le 0 ]]; then
    printf 'wait-for-checks: timed out after %ss before every check settled\n' "$timeout_seconds" >&2
    exit 1
  fi
  if (( watch_ok )); then
    printf 'wait-for-checks: the watch reported success but the checks report %s; retrying\n' "$verdict" >&2
  else
    printf 'wait-for-checks: attempt %d/%d did not settle (checks %s); retrying\n' \
      "$attempt" "$max_attempts" "$verdict" >&2
  fi
  retry_delay="$interval"
  if [[ "$interval" -gt "$remaining" ]]; then
    retry_delay="$remaining"
  fi
  sleep "$retry_delay"
  attempt=$((attempt + 1))
done

printf 'wait-for-checks: gave up after %d attempts; checks did not settle\n' "$max_attempts" >&2
exit 1
