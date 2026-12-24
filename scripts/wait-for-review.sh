#!/usr/bin/env bash
#
# wait-for-review.sh - wait, bounded, for a review at one head.
#
# Usage: wait-for-review.sh <PR_NUMBER> <HEAD_SHA> [TIMEOUT_SECONDS]
#
# The feedback loop needs one event: `scripts/devtool.sh pr-review-gate <PR> <HEAD_SHA>`
# reporting a review at the head it asked about. The gate is given that head, not
# just the PR, so its verdict cannot describe a push this wait never read. Polling
# it behind `sleep` cannot tell a round that is still running from a head that
# moved under it, and it waits out a reviewer that has already answered with a
# rate-limit notice. This waits for the event:
#
#   - exit 0 as soon as the gate reports a review at the head, printing the gate's
#     output: a `pass (...)`, or a `fail (...)` whose clause
#     (`unresolved-threads`, `hosted-review-required`) is reachable only after
#     clause 2 found a review of the content. A trivial pass - `pass (trivial:
#     no code change)`, which the gate prints before it reads any review - also
#     exits 0: such a PR needs no review. The verdict says whether the PR may be
#     enqueued; only a fail carries a `next:` line naming what remains;
#   - exit 1 on timeout, printing the gate's last verdict, when no confirmed
#     review arrived within TIMEOUT_SECONDS (default 900, poll every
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
#     reported `review-read-failed` on three consecutive polls;
#   - exit 6 when CodeRabbit has skipped this round because the pull request has
#     too many files: one of its own comments, from this round on, carrying a
#     `Too many files!` heading. Waiting cannot fix it, so the notice is printed
#     and the caller switches reviewer.
#
# "From this round" is the later of the head commit's own time and the newest
# event asking for a round: a comment (`@coderabbitai review` or
# `@coderabbitai full review`, any author) or an addition of the `review-ready`
# label. The loop requests the review, waits out the checks, and only then waits,
# so the request is the event a notice answers and the waiter's start would be
# too late. A comment counts when its latest update is at or after that anchor:
# CodeRabbit answers a round by editing its summary in place, so the notice keeps
# the summary's creation time, and a notice left by an earlier round on the same
# head stays ignored. The head time is retried when its read fails; with no
# anchor at all no comment counts as a notice, because a notice from an earlier
# round would be acted on. A summary that merely quotes the notice's wording is
# not a notice - its marker line is the summary's, and the notice's marker or
# heading appears as its own line.
#
# The wait has one deadline, set before its first read. Every child it runs - the
# head commit's time, the head, the gate, the notice read - and the poll sleep are
# bounded by what is left of it. A child that blocks is ended together with its
# whole process group, so a gate's `gh`, `git`, or state-script child cannot hold
# the wait either, and each of its streams goes to a file the wait owns, so a
# descendant that left the child's process group cannot hold the caller's read on
# a pipe; the timeout is then reported and the wait exits 1. A child that would
# start with nothing left still gets one second, the granularity of the deadline,
# so a poll that begins at the boundary can finish rather than being killed before
# it runs: a child can therefore take about two seconds past TIMEOUT_SECONDS - its
# one-second floor plus a one-second kill grace - and a last poll that ends in a
# review runs five children (the head, the gate, and three confirm-head reads), so
# the wait can run about ten seconds past it. The bound is bash's own: macOS ships
# no `timeout` command. A canceled wait takes the running child with it: TERM and
# INT to the wait's process group stop its watchdog, end the child's process
# group, and end the wait - killed by the signal as a supervisor sees it, or 143
# (TERM) and 130 (INT) in a shell's `$?` - so a gate cannot outlive the waiter
# that supervised it.
#
# The head is read before the gate and again, with retries, before a review is
# reported: a review whose head cannot be re-read is not reported, and the wait
# continues. A read that fails is retried on the next poll: a transient error
# must not end a wait, while a gate that cannot read the PR ends it after three
# consecutive `review-read-failed` verdicts. A poll whose gate reports a review
# resets that count, because those verdicts are not consecutive read failures.
#
# The gate is WAIT_FOR_REVIEW_GATE (default: scripts/devtool.sh pr-review-gate),
# overridable so a test drives verdicts without a GitHub read or a checkout. It
# writes nothing to GitHub; this script only reads.

set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ -n "${WAIT_FOR_REVIEW_GATE:-}" ]]; then
  gate_command=("$WAIT_FOR_REVIEW_GATE")
else
  gate_command=("$script_dir/devtool.sh" pr-review-gate)
fi
poll_seconds="${WAIT_FOR_REVIEW_POLL_SECONDS:-20}"
default_timeout=900
# Reads of the head before a review is reported, the reads of the head commit's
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
if [[ ! "$poll_seconds" =~ ^[1-9][0-9]*$ ]]; then
  printf 'wait-for-review: WAIT_FOR_REVIEW_POLL_SECONDS must be a positive whole number of seconds: %s\n' "$poll_seconds" >&2
  exit 2
fi

# The wait has one deadline, set before its first read, so the anchor reads are
# inside the budget too.
started="$SECONDS"
deadline=$((started + timeout))
last_verdict=""

# The files run_bounded's child writes to, one per stream. Each stream goes to a
# file the wait owns rather than through the caller's pipe: a command substitution
# cannot return while any writer of its pipe lives, and a gate's `gh`, `git`, or
# state-script grandchild would outlive the shell the watchdog ends - and one that
# left the gate's process group outlives the watchdog too. The streams stay apart
# so a caller's `2>&1` and `2>/dev/null` keep their meaning, and run_bounded
# replays both once its child is gone. The trap goes in before either file exists,
# so a failure to create the second one still removes the first.
fail_without_temporary_file() {
  printf 'wait-for-review: could not create a temporary file\n' >&2
  exit 1
}

trap 'rm -f "${output_file:-}" "${error_file:-}"' EXIT
output_file="$(mktemp "${TMPDIR:-/tmp}/wait-for-review.XXXXXX")" || fail_without_temporary_file
error_file="$(mktemp "${TMPDIR:-/tmp}/wait-for-review.XXXXXX")" || fail_without_temporary_file

# print_timeout prints the timeout verdict and exits 1: the budget is spent, so
# no further read can change the outcome.
print_timeout() {
  printf 'wait-for-review: PR #%s: no confirmed review at %s after %ss; last verdict:\n' \
    "$pr" "$sha" "$timeout"
  printf '%s\n' "${last_verdict:-the gate printed nothing}"
  exit 1
}

# remaining_budget prints the seconds one child may take, never less than one:
# the deadline comes from SECONDS, whose granularity is a second, so a child that
# starts at the boundary is given that second rather than killed before it runs.
remaining_budget() {
  local remaining=$((deadline - SECONDS))
  if (( remaining < 1 )); then
    remaining=1
  fi
  printf '%d' "$remaining"
}

# end_group stops whatever is left of child's process group, escalating to SIGKILL
# after a one-second grace. The child is its group's leader, so the group reaches
# the gate's children, which is where its blocking work runs.
end_group() {
  local child="$1" waited=0
  kill -0 "-$child" 2>/dev/null || return 0
  kill -TERM "-$child" 2>/dev/null || kill -TERM "$child" 2>/dev/null || return 0
  while kill -0 "-$child" 2>/dev/null; do
    if (( waited >= 1 )); then
      kill -KILL "-$child" 2>/dev/null || kill -KILL "$child" 2>/dev/null
      return 0
    fi
    sleep 1
    waited=$((waited + 1))
  done
}

# watchdog ends child's process group when budget seconds of waiting have passed.
# It checks once a second and stops as soon as the group is gone, so it adds no
# wait of its own; its output is discarded so a caller's command substitution
# reads only the child.
watchdog() {
  local child="$1" budget="$2" waited=0
  while kill -0 "-$child" 2>/dev/null; do
    if (( waited >= budget )); then
      end_group "$child"
      return 0
    fi
    sleep 1
    waited=$((waited + 1))
  done
}

# cancel_bounded ends the running child's group and stops its watchdog when the
# wait itself is canceled - a supervisor signaling the waiter's group ends the
# waiter and the watchdog, but the separately grouped child survives - and then
# exits with the status the signal reports. It reads the child and watchdog that
# run_bounded declares local, which is why only that function's traps call it.
# Further signals are ignored, not cleared: the cleanup may spend the child's
# one-second kill grace, and a second TERM landing here would kill this shell
# with the watchdog already stopped, leaving the child's group with no deadline.
cancel_bounded() {
  local exit_status="$1"
  trap '' TERM INT
  if [[ -n "${child:-}" ]]; then
    end_group "$child"
  fi
  if [[ -n "${watcher:-}" ]]; then
    kill "$watcher" 2>/dev/null
  fi
  exit "$exit_status"
}

# run_bounded runs one child within the budget left, replaying its output and
# returning its status. The child runs in the background because bash has no other
# timer - macOS ships no `timeout` command - and in a process group of its own, so
# the watchdog ends the gate's whole tree: `set -m` is the portable way to do that
# in a non-interactive shell, since setsid is absent on macOS.
run_bounded() {
  local budget child watcher status=0
  budget="$(remaining_budget)"
  # The traps live no longer than this call: the child and watchdog they clean up
  # are its locals, and the next child must not inherit them.
  trap 'cancel_bounded 143' TERM
  trap 'cancel_bounded 130' INT
  set -m
  "$@" >"$output_file" 2>"$error_file" &
  child=$!
  set +m
  watchdog "$child" "$budget" >/dev/null 2>&1 &
  watcher=$!
  wait "$child" || status=$?
  kill "$watcher" 2>/dev/null
  end_group "$child"
  cat "$output_file"
  cat "$error_file" >&2
  trap - TERM INT
  return "$status"
}

# head_of prints the head GitHub reports, and fails when the read fails: a head
# that cannot be read is not a head that moved.
head_of() {
  run_bounded gh pr view "$pr" --json headRefOid -q .headRefOid 2>/dev/null
}

# head_time is the head commit's own committer time: one anchor a rate-limit
# notice has to follow. A failed read is retried, so one transient error does not
# remove it; when every attempt fails the anchor is left to the events that asked
# for the round, and with none no comment counts as a notice, because a notice
# from an earlier round would be acted on.
head_time=""
head_time_attempt=0
while [[ -z "$head_time" && "$head_time_attempt" -lt "$head_time_attempts" ]]; do
  head_time_attempt=$((head_time_attempt + 1))
  head_time="$(run_bounded gh api "repos/{owner}/{repo}/commits/$sha" --jq .commit.committer.date 2>/dev/null)" ||
    head_time=""
done

# skip_notice prints the newest comment that is a rate-limit or too-many-files
# notice for the round this wait follows as "<kind>\n<body>", and succeeds
# whether or not there is one. The anchor is the later of the head's commit time
# and the newest event that asked for a round: a request comment, or an addition
# of the `review-ready` label. A comment counts when its latest update is at or
# after it: CodeRabbit answers a round by editing its summary in place, so the
# notice keeps the summary's creation time. A notice must carry CodeRabbit's own
# marker or heading, so a summary that quotes the wording is not one. A read that
# fails is skipped this pass and retried on the next, so no notice is acted on
# from an anchor this pass could not read.
skip_notice() {
  local comments="" timeline=""
  comments="$(run_bounded gh api "repos/{owner}/{repo}/issues/$pr/comments" --paginate --slurp 2>/dev/null)" || return 0
  timeline="$(run_bounded gh api "repos/{owner}/{repo}/issues/$pr/timeline" --paginate --slurp 2>/dev/null)" || return 0
  jq -r -L "$script_dir" --arg head_time "$head_time" --argjson timeline "$timeline" '
    include "coderabbit-summary";
    def summary: (.body // "") | test("summarize by coderabbit\\.ai"; "i");
    def request: (.body // "") | test("@coderabbitai (full )?review"; "i");
    def too_many_files:
      ((.body // "") | coderabbit_unquoted_lines
        | any(.[]; test("^>\\s*(?:#{1,6}\\s*)?(?:\\*\\*)?Too many files!(?:\\*\\*)?(?:\\s|$)")));
    def rate_limited:
      ((.body // "") | coderabbit_unquoted_lines
        | any(.[];
            test("^<!--\\s*This is an auto-generated comment: rate limited by coderabbit\\.ai\\s*-->$")
            or test("^>\\s*##\\s+Review limit reached\\s*$")));
    def notice_kind:
      if too_many_files then "too-many-files"
      elif rate_limited then "rate-limit"
      else null
      end;
    ([.[][] | select(request and (summary | not)) | .created_at]
      + [$timeline[][]
         | select(.event == "labeled" and (.label.name // "") == "review-ready")
         | .created_at]
      | map(select(. != null and . != "")) | max) as $asked
    | ([$head_time, $asked] | map(select(. != null and . != "")) | max) as $since
    | if $since == null then empty
      else
        [.[][]
         | select(.user.login == "coderabbitai[bot]")
         | select(((.updated_at // .created_at) // "") >= $since)
         | select(notice_kind != null)
         | {kind: notice_kind, body: .body}]
        | if length == 0 then empty
          else (.[-1] | .kind + "\n" + .body)
          end
      end' <<<"$comments" 2>/dev/null
}

refuse_moved_head() {
  local current="$1"
  printf 'wait-for-review: PR #%s: the head moved from %s to %s; a review of the old head is void, so wait on the new one\n' \
    "$pr" "$sha" "$current"
  exit 3
}

# confirm_head re-reads the head before a review is reported, retrying a failed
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

# review_reported_at_head reports whether the gate's failing verdict still names a
# review at the head: `unresolved-threads` and `hosted-review-required` are clauses
# 3 and 4, which the gate reaches only after clause 2 found a review of the
# content. The verdict names what remains, so the wait is over.
review_reported_at_head() {
  case "$last_verdict" in
    *"fail (unresolved-threads)"* | *"fail (hosted-review-required)"*) return 0 ;;
  esac
  return 1
}

read_failed_polls=0
while :; do
  if current="$(head_of)" && [[ "$current" != "$sha" ]]; then
    refuse_moved_head "$current"
  fi
  status=0
  last_verdict="$(run_bounded "${gate_command[@]}" "$pr" "$sha" 2>&1)" || status=$?
  if [[ "$status" -eq 2 ]]; then
    printf 'wait-for-review: PR #%s: the gate exited 2 (a usage error); waiting cannot fix it:\n%s\n' \
      "$pr" "$last_verdict"
    exit 5
  fi
  if [[ "$status" -eq 0 ]] || review_reported_at_head; then
    # A review is the event this wait is for, whether or not its head can be
    # confirmed: the read failures before it were not consecutive.
    read_failed_polls=0
    if confirm_head; then
      printf '%s\n' "$last_verdict"
      exit 0
    fi
    printf 'wait-for-review: PR #%s: the head could not be re-read after %s attempts; not reporting the review\n' \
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
  notice="$(skip_notice)"
  if [[ -n "$notice" ]]; then
    notice_kind="${notice%%$'\n'*}"
    notice_body="${notice#*$'\n'}"
    case "$notice_kind" in
      too-many-files)
        printf 'wait-for-review: PR #%s: CodeRabbit skipped the review because the PR has too many files; request Greptile or a delegated round instead:\n%s\n' \
          "$pr" "$notice_body"
        exit 6
        ;;
      rate-limit)
        printf 'wait-for-review: PR #%s: CodeRabbit is rate-limited; request Greptile or a delegated round instead:\n%s\n' \
          "$pr" "$notice_body"
        exit 4
        ;;
    esac
  fi
  if (( SECONDS - started >= timeout )); then
    print_timeout
  fi
  # Sleep only what the budget still allows: a poll that would outlast the
  # deadline ends the wait instead of sleeping past it.
  budget="$(remaining_budget)"
  if (( poll_seconds >= budget )); then
    sleep "$budget"
    print_timeout
  fi
  sleep "$poll_seconds"
done
