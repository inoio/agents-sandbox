#!/usr/bin/env bash
#
# pr-review-gate.sh - decide whether a pull request may enter the merge queue,
# from the review it carries.
#
# Usage: pr-review-gate.sh <PR_NUMBER>
#
# Prints a verdict and, on a failure, the next action:
#
#   review-gate: PR #<n>: pass (<reason>)
#   review-gate: PR #<n>: fail (<clause>)
#   review-gate: PR #<n>: next: <action>
#
# Exit status: 0 pass, 1 fail, 2 usage.
#
# A pull request passes when one of these holds:
#
#   trivial  - ci/classify-changes.sh reports code=false for its changed files,
#              so the change cannot alter behaviour.
#   reviewed - it carries a review of its current content from an accepted
#              source: CodeRabbit, Greptile, a review whose body carries a
#              `review-record` marker, or a review by an account other than the
#              repository owner.
#
# The owner-account exclusion keeps the feedback loop from reviewing its own
# work: that account posts the threaded replies, so its unmarked COMMENTED
# reviews are not records.
#
# This is the preflight scripts/enqueue-pr.sh calls. It is read-only - it reads
# GitHub and the local object database and never posts, labels, pushes, or
# enqueues - and it is not a queue guarantee: a state change after the read is
# not covered.

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(dirname "$script_dir")"

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

# fail prints the verdict and the next action, then exits 1.
fail() {
  local clause="$1" next="$2"
  printf 'review-gate: PR #%s: fail (%s)\n' "$pr" "$clause"
  printf 'review-gate: PR #%s: next: %s\n' "$pr" "$next"
  exit 1
}

# pass prints the verdict, then exits 0.
pass() {
  printf 'review-gate: PR #%s: pass (%s)\n' "$pr" "$1"
  exit 0
}

# first_line prints a diagnostic file's first line, for a one-line message.
first_line() {
  head -n 1 "$1" 2>/dev/null || true
}

if [[ $# -eq 1 && ( "$1" == "-h" || "$1" == "--help" ) ]]; then
  usage
  exit 0
fi
if [[ $# -ne 1 || ! "$1" =~ ^[1-9][0-9]*$ ]]; then
  usage >&2
  exit 2
fi
pr="$1"

# The gate resolves the reviewed commit and compares diffs, so it must run in a
# checkout that holds the pull request's object database.
if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  fail review-read-failed "not a git checkout: the gate resolves the reviewed commit in the local object database; run it inside the pull request's worktree"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The changed-file list decides the trivial exemption, through the same
# classifier the CI gate and the changelog rule use: a fifth definition of "not
# code" is one that drifts.
if ! gh pr diff "$pr" --name-only >"$tmp/changed" 2>"$tmp/changed.err"; then
  fail review-read-failed "could not read the PR's changed files: $(first_line "$tmp/changed.err")"
fi
if ! classification="$("$repo_root/ci/classify-changes.sh" "$tmp/changed" 2>"$tmp/classify.err")"; then
  fail review-read-failed "could not classify the PR's changed files: $(first_line "$tmp/classify.err")"
fi
code="$(sed -n 's/^code=//p' <<<"$classification")"
case "$code" in
  false) pass "trivial: no code change" ;;
  true) ;;
  *) fail review-read-failed "ci/classify-changes.sh printed no code= line" ;;
esac

if ! owner="$(gh api "repos/{owner}/{repo}" --jq .owner.login 2>"$tmp/owner.err")"; then
  fail review-read-failed "could not read the repository owner: $(first_line "$tmp/owner.err")"
fi
if ! view="$(gh pr view "$pr" --json headRefOid,baseRefName \
  -q '.headRefOid + " " + .baseRefName' 2>"$tmp/view.err")"; then
  fail review-read-failed "could not read the PR's head and base: $(first_line "$tmp/view.err")"
fi
read -r head base <<<"$view"
if [[ -z "$head" || -z "$base" ]]; then
  fail review-read-failed "the PR's head or base is empty"
fi

# One paged read of the reviews, then a classification that keeps the rest of
# the gate in bash. `--slurp` wraps the pages in an array; the inner array is the
# review list of one page.
if ! gh api "repos/{owner}/{repo}/pulls/$pr/reviews" --paginate --slurp \
  >"$tmp/pages" 2>"$tmp/reviews.err"; then
  fail review-read-failed "could not read the PR's reviews: $(first_line "$tmp/reviews.err")"
fi
if ! jq '[.[][]]' "$tmp/pages" >"$tmp/reviews.json" 2>"$tmp/reviews.err"; then
  fail review-read-failed "could not read the PR's reviews: $(first_line "$tmp/reviews.err")"
fi
if ! jq -r --arg owner "$owner" '
  def source:
    (.body // "") as $body
    | if ($body | test("review-record[^>]*source=")) then
        ($body | capture("review-record[^>]*source=(?<name>[a-z]+)").name)
      elif .user.login == "coderabbitai[bot]" then "coderabbit"
      elif .user.login == "greptile-apps[bot]" then "greptile"
      elif (.user.login // "") != "" and (.user.login // "") != $owner then "human"
      else "none" end;
  .[] | [source, (.commit_id // "")] | @tsv
' "$tmp/reviews.json" >"$tmp/sources" 2>"$tmp/sources.err"; then
  fail review-read-failed "could not classify the PR's reviews: $(first_line "$tmp/sources.err")"
fi

at_head=""
while IFS=$'\t' read -r source sha; do
  if [[ "$source" != "none" && "$sha" == "$head" ]]; then
    at_head="$source"
    break
  fi
done <"$tmp/sources"

if [[ -z "$at_head" ]]; then
  if grep -qv $'^none\t' "$tmp/sources"; then
    fail review-not-at-head "a review exists but not at the current head ($head); request a review of the current head"
  fi
  fail no-review "request a review: add the review-ready label or comment @coderabbitai review (fall back to @greptileai when rate-limited), or post a delegated review record"
fi
pass "review at head from $at_head"
