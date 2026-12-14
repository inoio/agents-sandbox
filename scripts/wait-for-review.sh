#!/usr/bin/env bash
#
# wait-for-review.sh - wait, bounded, for the review gate to pass at one head.
#
# Usage: wait-for-review.sh <PR_NUMBER> <HEAD_SHA> [TIMEOUT_SECONDS]
#
# The feedback loop needs one event: `scripts/pr-review-gate.sh <PR> <HEAD_SHA>`
# passing for the head it asked about. The gate is given that head, not just the
# PR, so its verdict cannot describe a push this wait never read. Polling it
# behind `sleep` cannot tell a round that is still running from a head that moved
# under it, and it waits out a reviewer that has already answered with a
# rate-limit notice. This waits for the event:
#
#   - exit 0 as soon as the gate passes, printing the gate's verdict line;
#   - exit 1 on timeout, printing the gate's last verdict, when no confirmed pass
#     arrived within TIMEOUT_SECONDS (default 900, poll every
#     WAIT_FOR_REVIEW_POLL_SECONDS, default 20);
#   - exit 2 on a usage error;
#   - exit 3 when `gh pr view <PR> --json headRefOid` no longer reports
#     HEAD_SHA: the head moved, so a review of it is void and the new head needs
#     its own wait;
#   - exit 4 when CodeRabbit has answered this round with a rate-limit notice:
#     one of its own comments, from this round on, carrying its generated notice
#     marker (`This is an auto-generated comment: rate limited by coderabbit.ai`)
#     or the notice's own `Review limit reached` heading. Waiting longer spends
#     the window, so the notice is printed and the caller switches reviewer;
#   - exit 5 when waiting cannot fix the gate: it exited 2 (a usage error), or it
#     reported `review-read-failed` on three consecutive polls.
#
# "From this round" is the later of the head commit's own time and the newest
# comment asking for a review (`@coderabbitai review`, any author). The loop
# requests the review, waits out the checks, and only then waits, so the request
# is the event a notice answers and the waiter's start would be too late; when
# the request was the `review-ready` label no comment exists, and the head time
# is the anchor, so a failed read of it is retried before the anchor is left to
# the request alone. A comment counts when its latest update is at or after the
# anchor: CodeRabbit answers a round by editing its summary in place, so the
# notice keeps the summary's creation time and a stale notice left by an earlier
# round stays ignored. A summary that merely quotes the notice's wording is not a
# notice - its marker line is the summary's, and the notice's marker or heading
# appears as its own line.
#
# The head is read before the gate and again, with retries, before a pass is
# reported: a pass whose head cannot be re-read is not reported, and the wait
# continues. A read that fails is retried on the next poll: a transient error
# must not end a wait, while a gate that cannot read the PR ends it after three
# consecutive `review-read-failed` verdicts. A poll whose gate passes resets that
# count, because those verdicts are not consecutive read failures.
#
# The gate is WAIT_FOR_REVIEW_GATE (default: the sibling pr-review-gate.sh),
# overridable so a test drives verdicts without a GitHub read or a checkout. It
# writes nothing to GitHub; this script only reads.

set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
gate_script="${WAIT_FOR_REVIEW_GATE:-$script_dir/pr-review-gate.sh}"
poll_seconds="${WAIT_FOR_REVIEW_POLL_SECONDS:-20}"
default_timeout=900
# Reads of the head before a pass is reported, the reads of the head commit's
# time an anchor is worth, and how many consecutive polls that report
# `review-read-failed` end the wait.
confirm_attempts=3
head_time_attempts=3
read_failed_limit=3

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'wait-for-review: %s\n' "$1" >&2
  usage >&2
  exit 2
}

if [[ $# -eq 1 && ( "$1" == "-h" || "$1" == "--help" ) ]]; then
  usage
  exit 0
fi
if [[ $# -lt 2 || $# -gt 3 ]]; then
  usage_error "expected a pull request number, a head commit, and an optional timeout"
fi
pr="$1"
sha="$2"
timeout="${3:-$default_timeout}"
if [[ ! "$pr" =~ ^[1-9][0-9]*$ ]]; then
  usage_error "expected a pull request number: $pr"
fi
if [[ ! "$sha" =~ ^[0-9a-f]{40}$ ]]; then
  usage_error "expected a full 40-character head commit: $sha"
fi
if [[ ! "$timeout" =~ ^[0-9]+$ ]]; then
  usage_error "expected a timeout in whole seconds: $timeout"
fi
# The expiration test is arithmetic, where a leading zero reads as octal: `08` is
# not a valid octal literal, so the test would fail on every poll and an ordinary
# no-review wait would never time out.
timeout=$((10#$timeout))
if [[ ! "$poll_seconds" =~ ^[0-9]+$ ]]; then
  printf 'wait-for-review: WAIT_FOR_REVIEW_POLL_SECONDS must be whole seconds: %s\n' "$poll_seconds" >&2
  exit 2
fi

# head_of prints the head GitHub reports, and fails when the read fails: a head
# that cannot be read is not a head that moved.
head_of() {
  gh pr view "$pr" --json headRefOid -q .headRefOid 2>/dev/null
}

# head_time is the head commit's own committer time: the anchor a rate-limit
# notice has to follow when the round was requested by label. A failed read is
# retried, so one transient error does not remove the only anchor such a round
# has; when every attempt fails it is left to the review request alone, and with
# neither no comment counts as a notice, because a notice from an earlier round
# would be acted on.
head_time=""
head_time_attempt=0
while [[ -z "$head_time" && "$head_time_attempt" -lt "$head_time_attempts" ]]; do
  head_time_attempt=$((head_time_attempt + 1))
  head_time="$(gh api "repos/{owner}/{repo}/commits/$sha" --jq .commit.committer.date 2>/dev/null)" ||
    head_time=""
done

# rate_limit_notice prints the newest comment that is a rate-limit notice for the
# round this wait follows, and succeeds whether or not there is one. The anchor
# is the later of the head's commit time and the newest review request, and a
# comment counts when its latest update is at or after it: CodeRabbit answers a
# round by editing its summary in place, so the notice keeps the summary's
# creation time. A notice must carry CodeRabbit's own marker or heading, so a
# summary that quotes the wording is not one. A read that fails is skipped this
# pass and retried on the next.
rate_limit_notice() {
  local comments=""
  comments="$(gh api "repos/{owner}/{repo}/issues/$pr/comments" --paginate --slurp 2>/dev/null)" || return 0
  jq -r --arg head_time "$head_time" '
    def summary: (.body // "") | test("summarize by coderabbit\\.ai"; "i");
    def request: (.body // "") | test("@coderabbitai review"; "i");
    def notice:
      ((.body // "") | test("(?m)^<!--\\s*This is an auto-generated comment: rate limited by coderabbit\\.ai\\s*-->$"))
      or ((.body // "") | test("(?m)^>\\s*## Review limit reached\\s*$"));
    ([.[][] | select(request and (summary | not)) | .created_at]
      | map(select(. != null and . != "")) | max) as $requested
    | ([$head_time, $requested] | map(select(. != null and . != "")) | max) as $since
    | if $since == null then empty
      else
        [.[][]
         | select(.user.login == "coderabbitai[bot]")
         | select(((.updated_at // .created_at) // "") >= $since)
         | select(notice)
         | .body]
        | (.[-1] // empty)
      end' <<<"$comments" 2>/dev/null
}

refuse_moved_head() {
  local current="$1"
  printf 'wait-for-review: PR #%s: the head moved from %s to %s; a review of the old head is void, so wait on the new one\n' \
    "$pr" "$sha" "$current"
  exit 3
}

# confirm_head re-reads the head before a pass is reported, retrying a failed
# read so a transient error does not decide the verdict: the head it could not
# read is not the head it was asked about. It exits 3 when the head moved, and
# returns 1 when every attempt failed.
confirm_head() {
  local attempt current
  for ((attempt = 1; attempt <= confirm_attempts; attempt++)); do
    if current="$(head_of)"; then
      if [[ "$current" != "$sha" ]]; then
        refuse_moved_head "$current"
      fi
      return 0
    fi
  done
  return 1
}

started="$SECONDS"
last_verdict=""
read_failed_polls=0
while :; do
  if current="$(head_of)" && [[ "$current" != "$sha" ]]; then
    refuse_moved_head "$current"
  fi
  status=0
  last_verdict="$("$gate_script" "$pr" "$sha" 2>&1)" || status=$?
  if [[ "$status" -eq 2 ]]; then
    printf 'wait-for-review: PR #%s: the gate exited 2 (a usage error); waiting cannot fix it:\n%s\n' \
      "$pr" "$last_verdict"
    exit 5
  fi
  if [[ "$status" -eq 0 ]]; then
    # A pass is the event this wait is for, whether or not its head can be
    # confirmed: the read failures before it were not consecutive.
    read_failed_polls=0
    if confirm_head; then
      printf '%s\n' "$last_verdict"
      exit 0
    fi
    printf 'wait-for-review: PR #%s: the head could not be re-read after %s attempts; not reporting the pass\n' \
      "$pr" "$confirm_attempts" >&2
  else
    if [[ "$last_verdict" == *"fail (review-read-failed)"* ]]; then
      read_failed_polls=$((read_failed_polls + 1))
    else
      read_failed_polls=0
    fi
    if (( read_failed_polls >= read_failed_limit )); then
      printf 'wait-for-review: PR #%s: the gate could not read the PR on %s consecutive polls; waiting cannot fix it:\n%s\n' \
        "$pr" "$read_failed_polls" "$last_verdict"
      exit 5
    fi
  fi
  notice="$(rate_limit_notice)"
  if [[ -n "$notice" ]]; then
    printf 'wait-for-review: PR #%s: CodeRabbit is rate-limited; request Greptile or a delegated round instead:\n%s\n' \
      "$pr" "$notice"
    exit 4
  fi
  if (( SECONDS - started >= timeout )); then
    printf 'wait-for-review: PR #%s: no confirmed review at %s after %ss; last verdict:\n' "$pr" "$sha" "$timeout"
    printf '%s\n' "${last_verdict:-the gate printed nothing}"
    exit 1
  fi
  sleep "$poll_seconds"
done
