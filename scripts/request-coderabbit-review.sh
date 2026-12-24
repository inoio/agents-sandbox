#!/usr/bin/env bash
#
# request-coderabbit-review.sh - use a free CodeRabbit allowance slot for one head.
#
# Usage:
#   request-coderabbit-review.sh [--once] [--dry-run] [--list]
#
# Runs one pass over the open pull requests. It asks `devtool coderabbit-allowance`
# whether this account has a free slot in its hourly CodeRabbit allowance; when
# both slots are spent, the default mode idles until the reported reset time
# (re-checking the allowance after sleeping) and then runs its pass. --once
# returns immediately with a nothing line when both slots are spent, which is the
# mode for cron or a systemd timer. It then selects at most one open pull request
# that lacks a CodeRabbit review at its exact head commit and triggers it:
#
#   - an unlabelled pull request gets the `review-ready` label, so the label
#     path in .coderabbit.yaml keeps its base-branch and author filters;
#   - an already-labelled pull request gets a `@coderabbitai review` comment,
#     the explicit re-request after a push.
#
# Candidates are filtered like .coderabbit.yaml: drafts, pull requests not
# authored by the gh account, dependabot and github-actions authors (app/ or
# [bot] login), bases outside main or release/*, review-churn PRs,
# more than 100 changed files, trivial changes (ci/classify-changes.sh code=false),
# heads quieter than the settle window (REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS,
# default 900), a pending CodeRabbit check, and a trigger from this account newer
# than max(head, now-3600) are skipped. A CodeRabbit review counts at the exact
# head when its review body is non-empty or its state is APPROVED, or its summary
# comment carries a standalone summarize marker and, inside its risk block, a
# standalone final_review_risk_coverage marker line naming the head as reviewed,
# without an active rate-limit or skip notice.
#
# Selection prefers labelled candidates, then the oldest head commit, then the
# lowest PR number. --list prints every eligible pull request in that order, one
# would-label or would-comment line each, without checking the allowance or
# writing. The head is re-read before writing; a push in between prints a
# nothing line and exits 0. --dry-run prints the chosen action without writing
# and does not wait out a spent allowance. Each pass triggers at most one pull
# request, so when both slots are free a later pass uses the second.
# REQUEST_CODERABBIT_REVIEW_ALLOWANCE overrides the allowance command.
#
# Exit status: 0 when a trigger was written, dry-run printed, or nothing was
# needed; 1 on a read/write/allowance failure; 2 on a usage error.

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
allowance_override="${REQUEST_CODERABBIT_REVIEW_ALLOWANCE:-}"
devtool="$script_dir/devtool.sh"
classify_script="$script_dir/../ci/classify-changes.sh"
settle_seconds="${REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS:-900}"
inflight_seconds=3600
dry_run=false
list_eligible=false
wait_for_allowance=true

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'request-coderabbit-review: %s\n' "$1" >&2
  usage >&2
  exit 2
}

fail() {
  printf 'request-coderabbit-review: %s\n' "$1" >&2
  exit 1
}

run_allowance() {
  if [[ -n "$allowance_override" ]]; then
    "$allowance_override"
  else
    "$devtool" coderabbit-allowance
  fi
}

first_line() {
  sed -n '1p' "$1"
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) dry_run=true ;;
    --list) list_eligible=true ;;
    --once) wait_for_allowance=false ;;
    *) usage_error "unexpected argument: $1" ;;
  esac
  shift
done
if [[ ! "$settle_seconds" =~ ^[0-9]+$ ]]; then
  usage_error "REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS must be a non-negative integer: $settle_seconds"
fi
if ! command -v jq >/dev/null 2>&1; then
  fail "jq is required"
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/request-coderabbit-review.XXXXXX")" ||
  fail "could not create a temporary directory"
# shellcheck disable=SC2064 # the path is already concrete; expanding it now is the point
trap "rm -rf '$tmp'" EXIT

if ! login="$(gh api user --jq .login 2>"$tmp/gh.err")"; then
  fail "could not read the gh account: $(first_line "$tmp/gh.err")"
fi
[[ -n "$login" ]] || fail "the gh account login is empty"

if [[ "$list_eligible" != true ]]; then
  while :; do
    allowance_status=0
    allowance_output="$(run_allowance 2>"$tmp/allowance.err")" || allowance_status=$?
    if [[ "$allowance_status" -eq 0 ]]; then
      break
    fi
    if [[ "$allowance_status" -ne 3 ]]; then
      reason="$(first_line "$tmp/allowance.err")"
      [[ -n "$reason" ]] || reason="coderabbit allowance check failed (exit $allowance_status)"
      fail "$reason"
    fi
    spent_line="$(printf '%s\n' "$allowance_output" | sed -n '1p')"
    if [[ "$wait_for_allowance" != true || "$dry_run" == true ]]; then
      printf 'request-coderabbit-review: nothing - %s\n' "$spent_line"
      exit 0
    fi
    until_text="$(printf '%s\n' "$spent_line" | sed -n 's/.*spent until \([^ ]*\).*/\1/p')"
    [[ -n "$until_text" ]] || fail "could not parse the CodeRabbit allowance reset time: $spent_line"
    if ! until_epoch="$(jq -rn --arg at "$until_text" '$at | fromdateiso8601' 2>"$tmp/jq.err")"; then
      fail "could not parse the CodeRabbit allowance reset time: $(first_line "$tmp/jq.err")"
    fi
    [[ "$until_epoch" =~ ^[0-9]+$ ]] ||
      fail "the CodeRabbit allowance reset time is not a timestamp: $until_text"
    now="$(date +%s)"
    if ((until_epoch > now)); then
      printf 'request-coderabbit-review: waiting until %s for the CodeRabbit allowance\n' "$until_text"
      sleep $((until_epoch - now))
    fi
  done
fi

if ! gh pr list --state open --limit 1000 \
  --json number,isDraft,headRefOid,baseRefName,author,labels,changedFiles \
  >"$tmp/prs.json" 2>"$tmp/gh.err"; then
  fail "could not list open pull requests: $(first_line "$tmp/gh.err")"
fi
if ! count="$(jq 'length' "$tmp/prs.json" 2>"$tmp/jq.err")"; then
  fail "could not parse the open pull request list: $(first_line "$tmp/jq.err")"
fi
if [[ "$count" -ge 1000 ]]; then
  fail "open pull requests reach the 1000-row discovery limit"
fi
if ! jq -r --arg login "$login" '
  def label_names: [.labels[]? | .name];
  .[]
  | select(.isDraft | not)
  | select((.author.login // "") == $login)
  | select((.author.login // "") | test("^(app/)?(dependabot|github-actions)(\\[bot\\])?$") | not)
  | select(.baseRefName == "main" or (.baseRefName | startswith("release/")))
  | select((label_names | index("review-churn")) | not)
  | select((.changedFiles // 0) <= 100)
  | [
      (.number | tostring),
      .headRefOid,
      (if (label_names | index("review-ready")) != null then "1" else "0" end),
      (.changedFiles // 0 | tostring)
    ]
  | @tsv
' "$tmp/prs.json" >"$tmp/candidates" 2>"$tmp/jq.err"; then
  fail "could not filter the open pull request list: $(first_line "$tmp/jq.err")"
fi

now="$(date +%s)"
: >"$tmp/eligible"
while IFS=$'\t' read -r pr head ready changed_files <&3; do
  [[ -n "$pr" ]] || continue

  if ! gh api "repos/{owner}/{repo}/commits/$head" >"$tmp/commit.json" 2>"$tmp/gh.err"; then
    fail "could not read head commit $head of PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  if ! head_epoch="$(jq -r '.commit.committer.date | fromdateiso8601' \
    "$tmp/commit.json" 2>"$tmp/jq.err")"; then
    fail "could not parse head commit $head of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  [[ "$head_epoch" =~ ^[0-9]+$ ]] || fail "head commit $head of PR #$pr has no timestamp"
  if ((now - head_epoch < settle_seconds)); then
    continue
  fi

  if ! gh api "repos/{owner}/{repo}/pulls/$pr/reviews" --paginate \
    >"$tmp/reviews.raw" 2>"$tmp/gh.err"; then
    fail "could not read reviews of PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  if ! reviewed="$(jq -s -r --arg head "$head" '
    (add // [])
    | any(.[]; .user.login == "coderabbitai[bot]"
        and (((.body // "") | test("\\S")) or (.state // "") == "APPROVED")
        and ((.commit_id // "") == $head))
  ' "$tmp/reviews.raw" 2>"$tmp/jq.err")"; then
    fail "could not classify reviews of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  [[ "$reviewed" == "false" ]] || continue

  if ! gh api "repos/{owner}/{repo}/issues/$pr/comments" --paginate \
    >"$tmp/comments.raw" 2>"$tmp/gh.err"; then
    fail "could not read comments of PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  if ! jq -s 'add // []' "$tmp/comments.raw" >"$tmp/comments.json" 2>"$tmp/jq.err"; then
    fail "could not parse comments of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  if ! summarized="$(jq -r -L "$script_dir" --arg commit "$head" '
    include "coderabbit-summary";
    any(.[];
      (.user.login // "") == "coderabbitai[bot]"
      and (((.body // "") | coderabbit_summary_commit) == $commit))
  ' "$tmp/comments.json" 2>"$tmp/jq.err")"; then
    fail "could not classify the summary of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  [[ "$summarized" == "false" ]] || continue

  if ! gh pr view "$pr" --json statusCheckRollup \
    >"$tmp/checks.json" 2>"$tmp/gh.err"; then
    fail "could not read checks of PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  if ! pending="$(jq -r '
    any(.statusCheckRollup[]?;
      ((.name // .context // "") == "CodeRabbit")
      and (
        ((.__typename // "") == "CheckRun" and ((.status // "") != "COMPLETED"))
        or ((.__typename // "") == "StatusContext"
            and (((.state // "") == "PENDING") or ((.state // "") == "EXPECTED")))
      ))
  ' "$tmp/checks.json" 2>"$tmp/jq.err")"; then
    fail "could not parse checks of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  [[ "$pending" == "false" ]] || continue

  if ! gh api "repos/{owner}/{repo}/issues/$pr/events" --paginate \
    >"$tmp/events.raw" 2>"$tmp/gh.err"; then
    fail "could not read events of PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  if ! jq -s 'add // []' "$tmp/events.raw" >"$tmp/events.json" 2>"$tmp/jq.err"; then
    fail "could not parse events of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  after="$head_epoch"
  if ((now - inflight_seconds > after)); then
    after=$((now - inflight_seconds))
  fi
  if ! recent="$(jq -n -r --arg login "$login" --argjson after "$after" \
    --slurpfile comments "$tmp/comments.json" --slurpfile events "$tmp/events.json" '
    def outside_code:
      reduce (split("\n")[]) as $line ({fence: null, kept: []};
        .fence as $fence
        | if $fence != null then
          (if ($line | test("^ {0,3}" + $fence)) then .fence = null else . end)
        elif ($line | test("^ {0,3}(```|~~~)")) then .fence = ($line | capture("^ {0,3}(?<mark>```|~~~)").mark)
        elif ($line | test("^(    |\t)")) then .
        else .kept += [$line] end)
      | .kept | join("\n") | gsub("`[^`]*`"; "");
    (($comments[0] // []) | any(.[];
      ((.user.login // "") == $login)
      and ((.body // "") | outside_code | test("@coderabbitai (full )?review"))
      and ((.created_at | fromdateiso8601) > $after)))
    or (($events[0] // []) | any(.[];
      .event == "labeled" and (.label.name // "") == "review-ready"
      and ((.actor.login // "") == $login)
      and ((.created_at | fromdateiso8601) > $after)))
  ' 2>"$tmp/jq.err")"; then
    fail "could not inspect activity of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  [[ "$recent" == "false" ]] || continue

  if ! gh api "repos/{owner}/{repo}/pulls/$pr/files" --paginate --slurp \
    >"$tmp/files.raw" 2>"$tmp/gh.err"; then
    fail "could not read changed files of PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  if ! listed="$(jq '[.[][]] | length' "$tmp/files.raw" 2>"$tmp/jq.err")"; then
    fail "could not parse changed files of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  if [[ "$listed" -lt "$changed_files" ]]; then
    fail "GitHub listed $listed of the changed files of PR #$pr"
  fi
  if ! jq -r '[.[][]] | .[] | .filename, (.previous_filename // empty)' \
    "$tmp/files.raw" >"$tmp/changed" 2>"$tmp/jq.err"; then
    fail "could not read changed file names of PR #$pr: $(first_line "$tmp/jq.err")"
  fi
  if ! classification="$("$classify_script" "$tmp/changed" 2>"$tmp/classify.err")"; then
    fail "could not classify PR #$pr: $(first_line "$tmp/classify.err")"
  fi
  code="$(printf '%s\n' "$classification" | sed -n 's/^code=//p')"
  case "$code" in
    false) continue ;;
    true) ;;
    *) fail "ci/classify-changes.sh printed no code= line for PR #$pr" ;;
  esac

  printf '%s\t%s\t%s\t%s\n' "$ready" "$head_epoch" "$pr" "$head" >>"$tmp/eligible"
done 3<"$tmp/candidates"

if [[ ! -s "$tmp/eligible" ]]; then
  printf 'request-coderabbit-review: nothing - no pull request needs a CodeRabbit review\n'
  exit 0
fi

tab="$(printf '\t')"
LC_ALL=C sort -t "$tab" -k1,1nr -k2,2n -k3,3n "$tmp/eligible" >"$tmp/sorted"
if [[ "$list_eligible" == true ]]; then
  while IFS=$'\t' read -r ready head_epoch pr selected_head <&3; do
    if [[ "$ready" == "1" ]]; then
      printf 'request-coderabbit-review: PR #%s - would comment @coderabbitai review\n' "$pr"
    else
      printf 'request-coderabbit-review: PR #%s - would label review-ready\n' "$pr"
    fi
  done 3<"$tmp/sorted"
  exit 0
fi
IFS=$'\t' read -r ready head_epoch pr selected_head <"$tmp/sorted"

if ! gh pr view "$pr" --json headRefOid >"$tmp/head.json" 2>"$tmp/gh.err"; then
  fail "could not re-read the head of PR #$pr: $(first_line "$tmp/gh.err")"
fi
if ! current_head="$(jq -r '.headRefOid // ""' "$tmp/head.json" 2>"$tmp/jq.err")"; then
  fail "could not parse the head of PR #$pr: $(first_line "$tmp/jq.err")"
fi
if [[ "$current_head" != "$selected_head" ]]; then
  printf 'request-coderabbit-review: nothing - PR #%s head moved before trigger\n' "$pr"
  exit 0
fi

if [[ "$ready" == "1" ]]; then
  if [[ "$dry_run" == true ]]; then
    printf 'request-coderabbit-review: PR #%s - would comment @coderabbitai review\n' "$pr"
    exit 0
  fi
  if ! gh pr comment "$pr" --body '@coderabbitai review' >/dev/null 2>"$tmp/gh.err"; then
    fail "could not comment on PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  printf 'request-coderabbit-review: PR #%s - commented @coderabbitai review\n' "$pr"
else
  if [[ "$dry_run" == true ]]; then
    printf 'request-coderabbit-review: PR #%s - would label review-ready\n' "$pr"
    exit 0
  fi
  if ! gh pr edit "$pr" --add-label review-ready >/dev/null 2>"$tmp/gh.err"; then
    fail "could not add review-ready to PR #$pr: $(first_line "$tmp/gh.err")"
  fi
  printf 'request-coderabbit-review: PR #%s - labelled review-ready\n' "$pr"
fi
