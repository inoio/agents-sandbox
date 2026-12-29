#!/usr/bin/env bash
#
# enqueue-pr.sh - put a pull request into the merge queue: wait for its required
# checks, then enqueue it. --stack lands a manual stack bottom-up, one PR at a
# time; --native-stack lands a GitHub stack through its top PR.
#
# `main` merges only through the merge queue and repo auto-merge is disabled, so
# `gh pr merge` is refused. The request goes through the REST async merge
# (`PUT /repos/{owner}/{repo}/pulls/<n>/merge-async`, `merge_action=merge_queue`,
# pinned to the PR's head SHA): unlike the GraphQL `enqueuePullRequest`
# mutation, it also accepts a PR that was stacked on another one. It fails until
# the required checks have passed, so the script waits for them first.
#
# A single PR is enqueued and the script returns; it does not wait for the queue
# to merge it. A manual stack is landed one PR at a time: each PR whose base is
# the previous PR's branch is retargeted to the default branch once that PR
# merged, enqueued, and waited for until it merges, so a still-open PR below it
# is never taken along. The stack stops at the first PR that fails, is closed, or
# is dropped from the queue.
#
# A native stack (GitHub's stacked pull requests) has no per-PR queue entry: the
# landing is requested through its top PR only, and that request pins only the
# top head. The stack, not the caller, owns membership: the PR given here is a
# handle, and the members come from GitHub. The script watches each pending
# member's required checks bottom-up and stops on the first failure, pins each
# head and re-reads it, re-reads each review decision, then requests the landing
# and waits for the pending members to merge. A member already merged is skipped,
# so a re-run after a partial landing continues from the pending members. The
# queue re-runs the members' checks on the ref it builds — `integration`,
# `hermetic` and the `msb` suite do not run there — so the per-member watches are
# the only place those pass. A push after the request is not covered, exactly as
# for a single PR.
#
# Usage:
#   enqueue-pr.sh [--force] <PR_NUMBER>
#   enqueue-pr.sh [--force] --stack <PR_NUMBER> <PR_NUMBER>...   (bottom first)
#   enqueue-pr.sh [--force] --native-stack <PR_NUMBER>           (any member of the stack)
#
# --force skips waiting for the required checks and submits the current head
# immediately (for a native stack, every pending member's current head). The
# conflict, CHANGES_REQUESTED, and review-gate preflights still run; the merge
# queue still runs the required checks on its merge ref and ejects a failure.
#
# A --stack list starts at its bottom PR, the one based on the default branch;
# the script cannot tell which PR a merged base branch belonged to.
#
# Exit status: 0 when every PR is merged or was enqueued (with --stack or
# --native-stack: merged), 1 when a PR's checks failed, a PR has merge conflicts,
# was closed, has a base outside the stack, was dropped from the queue, still has
# a CHANGES_REQUESTED review decision (or one that cannot be read), does not carry
# a review of its current content (or the review gate cannot read it), its head
# moved after its watch, or the enqueue request failed, 2 on a usage error.

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Polling interval while waiting for GitHub to register a freshly pushed PR's
# checks; overridable so a test or tight loop does not sleep.
ENQUEUE_PR_RETRY_SECONDS="${ENQUEUE_PR_RETRY_SECONDS:-10}"

# The REST API version the async merge is requested under.
ENQUEUE_PR_API_VERSION="2026-03-10"
# Polling interval while a stacked PR waits in the merge queue; overridable so a
# test does not sleep.
ENQUEUE_PR_POLL_SECONDS="${ENQUEUE_PR_POLL_SECONDS:-30}"
# Polls to wait for GitHub to admit an accepted merge. `merge-async` answers
# before the entry exists, and a stack can take minutes to appear; exhausting the
# budget is reported as an admission timeout, not as a drop, because no poll can
# show the request entered and then left the queue. Ten polls is ~5 minutes at the
# default interval; overridable so a test does not wait.
ENQUEUE_PR_ADMIT_POLLS="${ENQUEUE_PR_ADMIT_POLLS:-10}"
# How long a failed check watch waits before it re-reads the PR's head, so a
# push GitHub has not registered yet shows; overridable so a test does not sleep.
ENQUEUE_PR_SETTLE_SECONDS="${ENQUEUE_PR_SETTLE_SECONDS:-20}"
# The review preflight: `devtool pr-review-gate`, overridable so a test can
# drive its verdicts without a GitHub read or a checkout.
if [[ -n "${ENQUEUE_PR_REVIEW_GATE:-}" ]]; then
  review_gate_command=("$ENQUEUE_PR_REVIEW_GATE")
else
  review_gate_command=("$script_dir/devtool.sh" pr-review-gate)
fi

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

mode="pr"
force=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --stack) mode="stack"; shift ;;
    --native-stack) mode="native"; shift ;;
    --force) force=1; shift ;;
    *) break ;;
  esac
done
if [[ $# -eq 1 && ( "$1" == "-h" || "$1" == "--help" ) ]]; then
  usage
  exit 0
fi
if [[ $# -lt 1 || ( "$mode" != "stack" && $# -ne 1 ) ]]; then
  usage
  exit 2
fi
for pr in "$@"; do
  if [[ ! "$pr" =~ ^[1-9][0-9]*$ ]]; then
    printf 'enqueue-pr: expected a pull request number: %s\n' "$pr" >&2
    exit 2
  fi
done

# GitHub reports a merge conflict as `mergeable: CONFLICTING` / `mergeStateStatus:
# DIRTY`. A conflicted PR runs no checks and the merge queue ejects it, so refuse
# it here rather than waiting for checks that never arrive and reporting a queue
# entry that cannot merge.
refuse_if_conflicted() {
  local state
  state="$(gh pr view "$pr" --json mergeable,mergeStateStatus -q '.mergeable + " " + .mergeStateStatus' 2>/dev/null || true)"
  case "$state" in
    CONFLICTING*|*DIRTY)
      printf 'enqueue-pr: PR #%s has merge conflicts; rebase it before enqueueing\n' "$pr" >&2
      return 1
      ;;
  esac
}

# The merge queue refuses a PR whose review decision requests changes, and a
# refused or dropped entry costs a queue round-trip to learn. This is a
# preflight, not a guarantee the queue will not eject the PR: it stops
# submission on an observed CHANGES_REQUESTED decision, and on a decision it
# cannot read, but a decision changed after the read is not covered.
#
# It reads GitHub's aggregate reviewDecision, not the newest review: a newer
# COMMENTED review leaves an older CHANGES_REQUESTED standing. When that is the
# decision, name the authors whose latest effective (APPROVED or
# CHANGES_REQUESTED) review still requests changes, so the fix (resolve the
# addressed threads, request a re-review) is the next step. The secondary read
# is best effort — the decision itself is authoritative.
refuse_if_changes_requested() {
  local decision
  if ! decision="$(gh pr view "$pr" --json reviewDecision -q .reviewDecision 2>/dev/null)"; then
    printf 'enqueue-pr: PR #%s: could not read its review decision; not enqueueing\n' "$pr" >&2
    return 1
  fi
  if [[ "$decision" != "CHANGES_REQUESTED" ]]; then
    return 0
  fi
  local review
  review="$(gh pr view "$pr" --json reviews \
    -q '[.reviews[] | select(.state == "APPROVED" or .state == "CHANGES_REQUESTED")]
      | sort_by(.author.login)
      | group_by(.author.login)
      | map(sort_by(.submittedAt) | last | select(.state == "CHANGES_REQUESTED")
            | "\(.author.login) at \(.submittedAt)")
      | join(", ")' \
    2>/dev/null || true)"
  if [[ -n "$review" ]]; then
    printf 'enqueue-pr: PR #%s has a CHANGES_REQUESTED review from %s; resolve the addressed threads and request a re-review before enqueueing\n' "$pr" "$review" >&2
  else
    printf 'enqueue-pr: PR #%s has a CHANGES_REQUESTED review; resolve the addressed threads and request a re-review before enqueueing\n' "$pr" >&2
  fi
  return 1
}

# A non-trivial PR needs a review of its current content: CodeRabbit, Greptile,
# a delegated record, or a human. devtool pr-review-gate owns the clauses and
# names the one that fails; this only refuses on its verdict. Like the decision
# check above, it is a preflight, not a queue guarantee.
refuse_if_unreviewed() {
  local verdict status=0
  verdict="$("${review_gate_command[@]}" "$pr" 2>&1)" || status=$?
  if [[ "$status" == 0 ]]; then
    if [[ "$verdict" == *": warning: "* ]]; then
      printf '%s\n' "$verdict" >&2
    fi
    return 0
  fi
  printf '%s\n' "$verdict" >&2
  printf 'enqueue-pr: PR #%s: not enqueueing; the review gate names what is missing\n' "$pr" >&2
  return 1
}

# `gh pr checks` exits non-zero both when a check failed and when no checks are
# reported yet (a push GitHub has not registered). Wait the latter out so a
# freshly pushed PR is not mistaken for a failure; any other result returns at
# once, so a real failure still reaches the watch below. A conflict that appears
# while waiting aborts at once — its checks will never report.
#
# Every read is scoped with `--required`: the merge queue is gated by the
# ruleset's required checks, and an advisory red check (codecov/patch, mutation,
# hermetic) is not one of them, so it must not hold the enqueue back.
wait_for_checks() {
  local attempt result
  for ((attempt = 0; attempt < 30; attempt++)); do
    refuse_if_conflicted || return 1
    if result="$(gh pr checks "$pr" --required 2>&1)"; then return 0; fi
    [[ "$result" == *"no checks reported"* ]] || return 0
    sleep "$ENQUEUE_PR_RETRY_SECONDS"
  done
}

# head_commit prints the PR's head commit, or nothing when it cannot be read.
head_commit() {
  gh pr view "$pr" --json headRefOid -q .headRefOid 2>/dev/null || true
}

# `gh pr checks --watch` redraws the whole check table every few seconds and
# exits 8 while checks are still pending rather than 0. Keep that redraw out of
# the helper's output — it is meant to be read as a few lines — and classify the
# non-zero exit by the PR's state: a merged or closed PR will never report again.
#
# Right after a push, GitHub can still report the previous head commit's
# checks, green or red. So a watch counts only for the head it started on:
# after a pass the head is read again, and a moved head is watched anew; after
# a failure the script settles, watches anew when the head moved, and otherwise
# confirms the failure with a plain `gh pr checks --required` (exit 1 = a failed
# required check) before it stands. It sets watched_head to the commit whose
# checks passed, which the enqueue pins.
watch_checks() {
  refuse_if_conflicted || return 1
  wait_for_checks || return 1
  local status attempt head_before head_after
  watched_head=""
  for ((attempt = 0; attempt < 3; attempt++)); do
    head_before="$(head_commit)"
    status=0
    gh pr checks "$pr" --required --watch --fail-fast >/dev/null 2>&1 || status=$?
    if [[ "$status" == 8 ]]; then
      printf 'enqueue-pr: PR #%s is not ready: its checks are still pending\n' "$pr" >&2
      return 1
    fi
    if [[ "$status" != 0 ]]; then
      if [[ "$(pr_state)" == "CLOSED" ]]; then
        printf 'enqueue-pr: PR #%s was closed while waiting for its checks\n' "$pr" >&2
        return 1
      fi
      sleep "$ENQUEUE_PR_SETTLE_SECONDS"
    fi
    head_after="$(head_commit)"
    if [[ -n "$head_before" && "$head_after" == "$head_before" ]]; then
      if [[ "$status" == 0 ]]; then
        watched_head="$head_before"
        return 0
      fi
      status=0
      gh pr checks "$pr" --required >/dev/null 2>&1 || status=$?
      if [[ "$status" == 1 ]]; then
        printf 'enqueue-pr: PR #%s checks did not pass\n' "$pr" >&2
        return 1
      fi
      printf 'enqueue-pr: PR #%s: its checks changed after the watch; watching again\n' "$pr"
    else
      printf 'enqueue-pr: PR #%s: its head moved to %s; watching the new commit\n' "$pr" "${head_after:-?}"
    fi
    wait_for_checks || return 1
  done
  printf 'enqueue-pr: PR #%s: gave up after %s watches; its head or checks kept changing\n' "$pr" "$attempt" >&2
  return 1
}

# Sets pr_state. Prints why it cannot proceed and returns 1 for a state the
# queue will not accept, so a merged or closed PR never reaches the request.
load_pr() {
  pr_state="$(gh pr view "$pr" --json state -q .state)"

  case "$pr_state" in
    MERGED)
      printf 'enqueue-pr: PR #%s is already merged\n' "$pr"
      return 1
      ;;
    CLOSED)
      printf 'enqueue-pr: PR #%s is closed\n' "$pr" >&2
      return 1
      ;;
    OPEN) return 0 ;;
    *)
      printf 'enqueue-pr: PR #%s is in an unexpected state: %s\n' "$pr" "$pr_state" >&2
      return 1
      ;;
  esac
}

# The PR's state, or UNKNOWN: the diagnostic a failed watch reaches for, and it
# must not mask that failure.
pr_state() {
  gh pr view "$pr" --json state -q .state 2>/dev/null || printf 'UNKNOWN'
}

# A fix that must also reach the shipped release line carries the marker on its
# GitHub issue (the maintainer sets it; a bug without it is intentionally
# main-only). The nightly backport audit reads the marker from the merged PR, so
# copy it across from any linked issue before the PR merges. Adding a label the
# PR already carries is a no-op in gh, so this is safe to repeat. The copy is
# convenience only — the issue label is the durable record — so a refused copy
# warns and continues rather than aborting the enqueue.
#
# It runs after the enqueue, not before the check watch: adding a label fires the
# `labeled` pull_request event, and ci.yml cancels an in-flight run for the same
# PR (`cancel-in-progress: true`), so labelling first would restart the very run
# being watched here (Docker `integration` job included).
carry_backport_marker() {
  local issue
  while read -r issue; do
    [[ -n "$issue" ]] || continue
    # No `-q`: it exits at the first match and `pipefail` then reads the
    # producer's SIGPIPE as a non-match.
    if gh issue view "$issue" --json labels -q '.labels[].name' 2>/dev/null | grep -x 'needs-backport' >/dev/null; then
      if gh pr edit "$pr" --add-label needs-backport >/dev/null; then
        printf 'enqueue-pr: PR #%s: marked needs-backport (a backport PR will be opened by the backport audit)\n' "$pr"
      else
        printf 'enqueue-pr: PR #%s: could not copy the marker; the issue label still governs the audit\n' "$pr" >&2
      fi
      return 0
    fi
  done < <(gh pr view "$pr" --json closingIssuesReferences -q '.closingIssuesReferences[].number' 2>/dev/null || true)
}

# enqueue_pr [retarget] resolves, waits for, and enqueues PR $pr. In manual
# stack mode it retargets the PR onto the default branch after the early
# no-write preflights but before the check watch and final review-gate read, so
# both validate the landing base; a refusal after retargeting restores the
# original base. It returns 0 when the PR was enqueued or is already merged
# (merged then set to 1), and 1 otherwise.
enqueue_pr() {
  local retarget="${1:-}"
  merged=0
  retargeted_from=""
  printf 'enqueue-pr: PR #%s: resolving\n' "$pr"
  if ! load_pr; then
    # A merged PR is the goal state, not a failure; a closed one is not.
    if [[ "${pr_state:-}" == "MERGED" ]]; then
      merged=1
      return 0
    fi
    return 1
  fi

  # Refuse an observed decision before paying for the check watch. The watch does
  # not write it, but it can change while the watch runs, so it is re-read below.
  refuse_if_changes_requested || return 1
  # The review gate is the second preflight: a non-trivial PR without a review of
  # its content is refused before the watch pays for the checks.
  refuse_if_unreviewed || return 1
  if [[ -n "$retarget" ]]; then
    retarget_onto_default || return 1
    if [[ -n "$retargeted_from" ]]; then
      if ! enqueue_after_retarget; then
        restore_retargeted_base || true
        return 1
      fi
      return 0
    fi
  fi
  enqueue_after_retarget
}

# enqueue_after_retarget watches and re-reads the preflights for $pr on its
# current base, then enqueues it.
enqueue_after_retarget() {
  local head status
  if ((force)); then
    printf 'enqueue-pr: PR #%s: skipping check wait (--force)\n' "$pr"
    head="$(head_commit)"
  else
    printf 'enqueue-pr: PR #%s: waiting for checks\n' "$pr"
    watch_checks || return 1
    head="$watched_head"
  fi

  # A conflict can appear while the checks run (another PR merged first); refuse
  # it before the request rather than enqueueing an entry the queue will eject.
  refuse_if_conflicted || return 1
  # Re-read after the watch: the decision can change while the checks run.
  refuse_if_changes_requested || return 1
  # A push during the watch moves the head, and a review at the old content no
  # longer covers it, so the gate is re-read against the head and landing base.
  refuse_if_unreviewed || return 1

  printf 'enqueue-pr: PR #%s: enqueueing\n' "$pr"
  # Called under `||`, so set -e does not apply here: every step checks itself.
  # The enqueue pins the watched head, or the current head under --force.
  if [[ -z "$head" ]]; then
    printf 'enqueue-pr: PR #%s: could not read its head commit\n' "$pr" >&2
    return 1
  fi
  if ! status="$(gh api -X PUT "repos/{owner}/{repo}/pulls/$pr/merge-async" \
    -H "X-GitHub-Api-Version: $ENQUEUE_PR_API_VERSION" \
    -f merge_action=merge_queue -f sha="$head" --jq .status)"; then
    printf 'enqueue-pr: PR #%s: enqueue request failed (its required checks must have passed)\n' "$pr" >&2
    return 1
  fi
  printf 'enqueue-pr: PR #%s: enqueued (%s)\n' "$pr" "${status:-queued}"

  # After the enqueue, so its `labeled` event cannot cancel the run the watch
  # above just observed. The issue label is the audit's durable record either way.
  carry_backport_marker || true
}

# restore_retargeted_base points a PR retargeted for enqueue back at its
# predecessor branch after a refusal, so the failed run leaves it unchanged.
restore_retargeted_base() {
  [[ -n "$retargeted_from" ]] || return 0
  if ! gh pr edit "$pr" --base "$retargeted_from" >/dev/null; then
    printf 'enqueue-pr: PR #%s: could not restore its base to %s; it remains on %s\n' \
      "$pr" "$retargeted_from" "$default_branch" >&2
    return 1
  fi
  printf 'enqueue-pr: PR #%s: restored its base to %s\n' "$pr" "$retargeted_from"
  retargeted_from=""
  return 0
}

# merge_queue_fields PR: print the PR's `<state>\t<isInMergeQueue>`. `gh pr view`
# has no isInMergeQueue field, so ask GraphQL; gh fills in the {owner} and
# {repo} placeholders from the current repository.
merge_queue_fields() {
  # shellcheck disable=SC2016 # the GraphQL variables are literal, not shell expansions
  gh api graphql -F owner='{owner}' -F name='{repo}' -F n="$1" \
    -f query='query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){state isInMergeQueue}}}' \
    --jq '.data.repository.pullRequest | [.state, .isInMergeQueue] | @tsv'
}

# wait_merged_all PR... waits for every PR to merge. `merge-async` accepts the
# request before GitHub admits the entry, and admission can take minutes, so a
# run of polls with nothing queued is not a drop until the entry was seen queued
# once, or until ENQUEUE_PR_ADMIT_POLLS polls have passed since the request. A
# member of a native stack may never hold the entry itself: GitHub reports
# `isInMergeQueue` per PR, so only the absence of an entry anywhere in the stack
# counts.
wait_merged_all() {
  local -a members=("$@")
  # Indexed by member position, not an associative array keyed by PR number:
  # macOS ships bash 3.2, which has no `declare -A`.
  local -a last_state=()
  local member state queued fields queued_any moved merged stalled=0 polls=0 admitted=0
  local member_index
  local admit_after="$ENQUEUE_PR_ADMIT_POLLS"
  printf 'enqueue-pr: waiting for the merge queue\n'
  while :; do
    polls=$((polls + 1))
    queued_any=0
    moved=0
    merged=0
    for ((member_index = 0; member_index < ${#members[@]}; member_index++)); do
      member="${members[member_index]}"
      if ! fields="$(merge_queue_fields "$member")"; then
        printf 'enqueue-pr: PR #%s: could not read its state while it waits in the queue\n' "$member" >&2
        return 1
      fi
      IFS=$'\t' read -r state queued <<<"$fields"
      case "$state" in
        MERGED) merged=$((merged + 1)) ;;
        CLOSED)
          printf 'enqueue-pr: PR #%s was closed while it waited in the merge queue\n' "$member" >&2
          return 1
          ;;
      esac
      if [[ "$queued" == "true" ]]; then queued_any=1; fi
      if [[ "${last_state[member_index]:-}" != "$state" ]]; then moved=1; fi
      last_state[member_index]="$state"
    done
    if ((merged == ${#members[@]})); then
      if ((${#members[@]} == 1)); then
        printf 'enqueue-pr: PR #%s: merged\n' "${members[0]}"
      else
        printf 'enqueue-pr: stack: merged\n'
      fi
      return 0
    fi
    if ((queued_any)); then admitted=1; fi
    if ((admitted)); then
      # Admitted once, now absent from the queue and not merged: dropped.
      if ((queued_any || moved)); then stalled=0; else stalled=$((stalled + 1)); fi
      if ((stalled >= 3)); then
        if ((${#members[@]} == 1)); then
          printf 'enqueue-pr: PR #%s was dropped from the merge queue\n' "${members[0]}" >&2
        else
          printf 'enqueue-pr: the stack was dropped from the merge queue\n' >&2
        fi
        return 1
      fi
    elif ((polls > admit_after)); then
      # Never queued and never merged: the request was accepted, not admitted.
      # That is not a drop, and calling it one claims a fact no poll shows.
      if ((${#members[@]} == 1)); then
        printf 'enqueue-pr: PR #%s: the merge queue did not admit it within %s polls; re-run once it is queued\n' \
          "${members[0]}" "$admit_after" >&2
      else
        printf 'enqueue-pr: the merge queue did not admit the stack within %s polls; re-run once it is queued\n' \
          "$admit_after" >&2
      fi
      return 1
    fi
    sleep "$ENQUEUE_PR_POLL_SECONDS"
  done
}

# retarget_onto_default points PR $pr at the default branch when its base is
# the branch of the stack's previous PR ($previous_head), which has merged. A
# base that is neither is an unmerged PR outside the stack: refuse it, since
# enqueueing would take that PR along.
retarget_onto_default() {
  local base
  retargeted_from=""
  if ! base="$(gh pr view "$pr" --json baseRefName -q .baseRefName)" || [[ -z "$base" ]]; then
    printf 'enqueue-pr: PR #%s: could not read its base branch\n' "$pr" >&2
    return 1
  fi
  [[ "$base" == "$default_branch" ]] && return 0
  if [[ -n "$previous_head" && "$base" == "$previous_head" ]]; then
    printf 'enqueue-pr: PR #%s: retargeting from %s to %s\n' "$pr" "$base" "$default_branch"
    if ! gh pr edit "$pr" --base "$default_branch" >/dev/null; then
      printf 'enqueue-pr: PR #%s: retargeting to %s failed; not enqueueing it on %s\n' \
        "$pr" "$default_branch" "$base" >&2
      return 1
    fi
    retargeted_from="$base"
    return 0
  fi
  printf 'enqueue-pr: PR #%s is based on %s, which is not the previous PR in the stack; land that first\n' \
    "$pr" "$base" >&2
  return 1
}

# native_stack_number is the stack the handle PR belongs to; native_head the head
# commit a pending member's watched checks passed on, indexed by the member's
# position in the bottom-up member list (an indexed array, not an associative
# one: macOS ships bash 3.2).

# native_stack_members STACK: print the stack's members bottom-up as
# `<number>\t<state>\t<merged_at>`. The stack, not the caller, owns membership:
# GitHub lands the whole stack from one request, so a member left out of a
# caller's list would land without its watch.
native_stack_members() {
  gh api "repos/{owner}/{repo}/stacks/$1" \
    --jq '.pull_requests[] | [.number, .state, (.merged_at // "")] | @tsv'
}

# watch_native_members watches every pending member bottom-up and records the
# head its checks passed on. It stops at the first member that fails, conflicts,
# or requests changes, so a broken member never reaches the landing request.
watch_native_members() {
  local member
  local member_index=0
  for member in "$@"; do
    pr="$member"
    printf 'enqueue-pr: PR #%s: resolving\n' "$pr"
    load_pr || return 1
    refuse_if_changes_requested || return 1
    refuse_if_unreviewed || return 1
    if ((force)); then
      printf 'enqueue-pr: PR #%s: skipping check wait (--force)\n' "$pr"
      watched_head="$(head_commit)"
    else
      printf 'enqueue-pr: PR #%s: waiting for checks\n' "$pr"
      watch_checks || return 1
    fi
    refuse_if_conflicted || return 1
    refuse_if_changes_requested || return 1
    if [[ -z "$watched_head" ]]; then
      printf 'enqueue-pr: PR #%s: could not read its head commit\n' "$pr" >&2
      return 1
    fi
    native_head[member_index]="$watched_head"
    member_index=$((member_index + 1))
  done
}

# verify_native_members re-reads every member's head and review decision after
# all the watches: the landing request pins only the top head, and a member
# pushed or blocked while the other members' checks ran would otherwise land
# unwatched. This is a preflight, not an atomic pin of every member.
verify_native_members() {
  local member head
  local member_index=0
  for member in "$@"; do
    pr="$member"
    head="$(head_commit)"
    if [[ -z "$head" ]]; then
      printf 'enqueue-pr: PR #%s: could not read its head commit\n' "$pr" >&2
      return 1
    fi
    if [[ "$head" != "${native_head[member_index]}" ]]; then
      printf 'enqueue-pr: PR #%s: its head moved to %s after its watch; run the landing again\n' \
        "$pr" "$head" >&2
      return 1
    fi
    refuse_if_changes_requested || return 1
    refuse_if_unreviewed || return 1
    member_index=$((member_index + 1))
  done
}

# land_native_stack PR requests its stack's landing through the stack's top
# pending member and waits for the pending members to merge.
land_native_stack() {
  local pr_number="$1" number state merged_at status top
  local -a members=()
  local -a native_head=()
  local members_records
  if ! native_stack_number="$(gh api "repos/{owner}/{repo}/pulls/$pr_number" --jq '.stack.number // empty')"; then
    printf 'enqueue-pr: PR #%s: could not read its stack\n' "$pr_number" >&2
    return 1
  fi
  if [[ -z "$native_stack_number" ]]; then
    printf 'enqueue-pr: PR #%s is not part of a native stack; use --stack for a manual stack\n' "$pr_number" >&2
    return 1
  fi
  if ! members_records="$(native_stack_members "$native_stack_number")"; then
    printf 'enqueue-pr: stack %s: could not read its members\n' "$native_stack_number" >&2
    return 1
  fi
  while IFS=$'\t' read -r number state merged_at; do
    [[ -n "$number" ]] || continue
    if [[ "$state" == "closed" && -z "$merged_at" ]]; then
      printf 'enqueue-pr: PR #%s was closed without merging; the stack cannot land\n' "$number" >&2
      return 1
    fi
    if [[ -n "$merged_at" ]]; then
      continue
    fi
    members+=("$number")
  done <<<"$members_records"
  if ((${#members[@]} == 0)); then
    printf 'enqueue-pr: stack %s is already landed\n' "$native_stack_number"
    return 0
  fi
  top="${members[$((${#members[@]} - 1))]}"
  printf 'enqueue-pr: stack %s: landing %s\n' "$native_stack_number" "${members[*]}"

  watch_native_members "${members[@]}" || return 1
  verify_native_members "${members[@]}" || return 1

  printf 'enqueue-pr: PR #%s: stack landing request\n' "$top"
  if ! status="$(gh api -X PUT "repos/{owner}/{repo}/pulls/$top/merge-async" \
    -H "X-GitHub-Api-Version: $ENQUEUE_PR_API_VERSION" \
    -f merge_action=merge_queue -f sha="${native_head[$((${#members[@]} - 1))]}" --jq .status)"; then
    printf 'enqueue-pr: PR #%s: stack landing request failed (its required checks must have passed)\n' "$top" >&2
    return 1
  fi
  printf 'enqueue-pr: PR #%s: stack landing accepted (%s)\n' "$top" "${status:-queued}"

  wait_merged_all "${members[@]}" || return 1
  printf 'enqueue-pr: stack landed: %s\n' "${members[*]}"
}

if [[ "$mode" == "pr" ]]; then
  enqueue_pr
  exit $?
fi

if [[ "$mode" == "native" ]]; then
  land_native_stack "$@"
  exit $?
fi

default_branch="$(gh repo view --json defaultBranchRef -q .defaultBranchRef.name)"
previous_head=""
for pr in "$@"; do
  head_branch="$(gh pr view "$pr" --json headRefName -q .headRefName)" || exit 1
  enqueue_pr retarget || exit 1
  if [[ "$merged" == 0 ]]; then
    wait_merged_all "$pr" || exit 1
  fi
  previous_head="$head_branch"
done
printf 'enqueue-pr: stack landed: %s\n' "$*"
