#!/usr/bin/env bash
#
# wait-for-checks.sh - wait for a pull request's checks, retrying transient API
# failures until the timeout.
#
# Usage:
#   wait-for-checks.sh <PR> <HEAD_SHA> [--required] [--timeout <SECONDS>] [--interval <SECONDS>]
#
# The script polls `gh pr checks` itself instead of wrapping `gh pr checks
# --watch`: the watch can exit mid-flight on a transient API failure while
# checks are still pending, and the fixed retry count such a wrapper needs
# exhausts during a burst of failures even with a long timeout. Pending checks
# retry at `--interval`; a failed or unreadable checks read retries with
# exponential backoff (starting at `--interval`, capped at 120 seconds, and
# overridable with WAIT_FOR_CHECKS_MAX_BACKOFF) until `--timeout`. Pending
# checks never consume a retry budget, only the deadline does.
#
# The verdict is scoped to the PR's required checks, like the merge preflight:
# a required `fail` or `cancel` bucket ends the wait as red, a pending check
# retries, and an advisory `fail` or `cancel` does not fail the wait. The latest
# check per name wins when GitHub reports a superseded run alongside its
# replacement; a check without startedAt is treated as newer than a dated one
# (a queued replacement can have no start time). With the default scope the wait
# also waits for advisory checks to settle and names any advisory failures on
# the success line; `--required` reads only the required checks, skipping
# advisory waits and output. An empty required set, unrecognized bucket, or
# failed read is an error that retries.
#
# HEAD_SHA is the pushed commit being checked. The PR head is compared with it
# before every checks read and again, with retries, before a pass or failure is
# reported, so a lagging headRefOid or a head that moves during the wait is
# refused rather than certified. The success line names the bound head.
#
# The timeout is checked between reads, so one `gh` read may run past it.
#
# Exit status: 0 when the required checks pass at HEAD_SHA; 1 when a required
# check failed, the head could not be read or did not match HEAD_SHA, or the wait
# ran out of time; 2 on a usage error.

set -euo pipefail

timeout_seconds=3600
interval=30
max_backoff=120
required_only=0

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
    --required)
      [[ "$required_only" -eq 0 ]] || usage_error "--required given more than once"
      required_only=1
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
if [[ -n "${WAIT_FOR_CHECKS_MAX_BACKOFF:-}" ]]; then
  [[ "$WAIT_FOR_CHECKS_MAX_BACKOFF" =~ ^[1-9][0-9]*$ ]] || {
    printf 'wait-for-checks: WAIT_FOR_CHECKS_MAX_BACKOFF must be a positive whole number of seconds\n' >&2
    exit 2
  }
  max_backoff="$WAIT_FOR_CHECKS_MAX_BACKOFF"
fi
if (( interval > max_backoff )); then
  max_backoff="$interval"
fi

# checks_verdict prints pass, pass:<advisory>, fail:<names>, pending, or error.
# `pass` means every required check is pass or skipping; the default scope also
# waits for every advisory check to settle and names any failed or canceled
# advisory checks in the `pass:<advisory>` suffix. `--required` reads only the
# required set. The latest check per name wins, so a canceled run superseded by
# a newer check is not red. A pending check retries; an empty required set,
# unrecognized bucket, or failed read is `error`.
checks_verdict() {
  local all_out="" required_out="" verdict="" scope_args=()
  if [[ "$required_only" -eq 1 ]]; then
    scope_args=(--required)
  fi
  if ! all_out="$(gh pr checks "$pr" ${scope_args[@]+"${scope_args[@]}"} --json name,bucket,startedAt 2>/dev/null)"; then
    printf 'error'
    return 0
  fi
  if [[ "$required_only" -eq 1 ]]; then
    required_out="$all_out"
  elif ! required_out="$(gh pr checks "$pr" --required --json name,bucket,startedAt 2>/dev/null)"; then
    printf 'error'
    return 0
  fi
  if ! verdict="$(jq -rn --argjson all "$all_out" --argjson required "$required_out" --argjson required_only "$required_only" '
    def valid_checks:
      type == "array"
      and all(.[];
        type == "object"
        and (.name | type == "string")
        and (.bucket == "pass" or .bucket == "fail" or .bucket == "pending"
          or .bucket == "skipping" or .bucket == "cancel"));
    def latest:
      group_by(.name)
      | map(sort_by(if (.startedAt // "") == "" then "\uffff" else .startedAt end) | last);
    if (($all | valid_checks) and ($required | valid_checks)) then
      ($all | latest) as $all_latest
      | ($required | latest) as $required_latest
      | ($required_latest | map(.name)) as $required_names
      | if ($required_latest | length) == 0 then
          "error"
        elif any($required_latest[]; .bucket == "fail" or .bucket == "cancel") then
          "fail:" + ([$required_latest[] | select(.bucket == "fail" or .bucket == "cancel") | .name] | join(","))
        elif (any($all_latest[]; .bucket == "pending")
              or any($required_latest[]; .bucket == "pending")) then
          "pending"
        else
          ([$all_latest[]
            | select((.bucket == "fail" or .bucket == "cancel")
              and ((.name as $name | $required_names | index($name)) == null))
            | "\(.name)=\(.bucket)"] | join(",")) as $advisory
          | if $required_only == 1 then
              "pass"
            elif $advisory != "" then
              "pass:" + $advisory
            else
              "pass"
            end
        end
    else
      error("unrecognized checks payload")
    end
  ' 2>/dev/null)"; then
    printf 'error'
    return 0
  fi
  printf '%s' "$verdict"
}

# read_head prints the PR head GitHub reports, and fails when the read fails or
# is empty: a head that cannot be read is not a head that moved.
read_head() {
  local value
  if ! value="$(gh pr view "$pr" --json headRefOid --jq .headRefOid 2>/dev/null)"; then
    return 1
  fi
  value="${value//[$'\r\n']/}"
  [[ -n "$value" ]] || return 1
  printf '%s' "$value"
}

started="$(date +%s)"

# sleep_bounded waits delay seconds, clamped to the time left; it prints the
# timeout verdict and exits 1 when the deadline has already passed.
sleep_bounded() {
  local delay="$1" elapsed remaining
  elapsed=$(( $(date +%s) - started ))
  remaining=$(( timeout_seconds - elapsed ))
  if (( remaining <= 0 )); then
    printf 'wait-for-checks: timed out after %ss before every check settled\n' "$timeout_seconds" >&2
    exit 1
  fi
  if (( delay > remaining )); then
    delay="$remaining"
  fi
  sleep "$delay"
}

backoff="$interval"
while :; do
  if ! head="$(read_head)"; then
    printf 'wait-for-checks: could not read the head of PR #%s; retrying in %ss\n' "$pr" "$backoff" >&2
    sleep_bounded "$backoff"
    backoff=$((backoff * 2))
    if (( backoff > max_backoff )); then backoff="$max_backoff"; fi
    continue
  fi
  if [[ "$head" != "$head_sha" ]]; then
    printf 'wait-for-checks: PR #%s head is %s, not %s; wait for the push to be visible\n' \
      "$pr" "$head" "$head_sha" >&2
    exit 1
  fi
  verdict="$(checks_verdict)"
  case "$verdict" in
    pass | pass:* | fail:*)
      if ! head_after="$(read_head)"; then
        printf 'wait-for-checks: could not read the head of PR #%s after reading checks; retrying in %ss\n' \
          "$pr" "$backoff" >&2
        sleep_bounded "$backoff"
        backoff=$((backoff * 2))
        if (( backoff > max_backoff )); then backoff="$max_backoff"; fi
        continue
      fi
      if [[ "$head_after" != "$head_sha" ]]; then
        printf 'wait-for-checks: PR #%s head moved from %s to %s during the wait; rerun for the new head\n' \
          "$pr" "$head_sha" "$head_after" >&2
        exit 1
      fi
      case "$verdict" in
        pass)
          if [[ "$required_only" -eq 1 ]]; then
            printf 'checks: required checks pass at %s\n' "$head_sha"
          else
            printf 'checks: all pass at %s\n' "$head_sha"
          fi
          exit 0
          ;;
        pass:*)
          advisory="${verdict#pass:}"
          printf 'checks: required checks pass at %s; advisory: %s\n' "$head_sha" "$advisory"
          exit 0
          ;;
        fail:*)
          failed_checks="${verdict#fail:}"
          printf 'wait-for-checks: a check failed at %s: %s\n' "$head_sha" "$failed_checks" >&2
          exit 1
          ;;
      esac
      ;;
    pending)
      backoff="$interval"
      printf 'wait-for-checks: checks pending; retrying in %ss\n' "$interval" >&2
      sleep_bounded "$interval"
      ;;
    *)
      delay="$backoff"
      printf 'wait-for-checks: checks read failed (checks error); retrying in %ss\n' "$delay" >&2
      sleep_bounded "$delay"
      backoff=$((backoff * 2))
      if (( backoff > max_backoff )); then backoff="$max_backoff"; fi
      ;;
  esac
done
