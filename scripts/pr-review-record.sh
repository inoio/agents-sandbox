#!/usr/bin/env bash
#
# pr-review-record.sh - post a review record at the current head.
#
# Usage:
#   pr-review-record.sh <PR> <SOURCE> <SHA> --body-file <FILE>
#
# Post <FILE> as a COMMENTED review whose first line is the record marker
# `<!-- review-record source=<SOURCE> sha=<SHA> -->`, so the review gate counts
# it as a record at SHA. SOURCE is `delegated` or `greptile`; SHA is the full
# 40-character commit the review covers.
#
# The record is only ever posted for the head GitHub reports: a SHA that is not
# the PR's current `headRefOid` is refused, naming both commits. A PENDING review
# by the account running the script is refused too, because GitHub keeps one
# pending review per pull request; while it exists the record cannot be posted
# and the account's replies in it stay hidden.
#
# Exit status: 0 posted, 1 when a read fails, the head moved, a PENDING review is
# in the way, or the post fails, 2 on a usage error.

set -euo pipefail

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'pr-review-record: %s\n' "$1" >&2
  exit 2
}

fail() {
  printf 'pr-review-record: %s\n' "$1" >&2
  exit 1
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if ! command -v jq >/dev/null 2>&1; then
  fail "jq is required"
fi

[[ $# -ge 3 ]] || usage_error "expected <PR> <SOURCE> <SHA> --body-file <FILE>"
pr="$1"
source="$2"
sha="$3"
shift 3
[[ "${1:-}" == "--body-file" ]] || usage_error "--body-file is required"
shift
[[ $# -ge 1 ]] || usage_error "--body-file needs a file"
body_file="$1"
shift
[[ $# -eq 0 ]] || usage_error "unexpected arguments: $*"

[[ "$pr" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a pull request number: $pr"
case "$source" in
  delegated | greptile) ;;
  *) usage_error "expected a source of delegated or greptile: $source" ;;
esac
[[ "$sha" =~ ^[0-9a-fA-F]{40}$ ]] || usage_error "expected a 40-character commit sha: $sha"
sha="$(printf '%s' "$sha" | tr '[:upper:]' '[:lower:]')"
[[ -f "$body_file" ]] || usage_error "body file does not exist: $body_file"
[[ -s "$body_file" ]] || usage_error "body file is empty: $body_file"

work="$(mktemp -d "${TMPDIR:-/tmp}/pr-review-record.XXXXXX")" || fail "could not create a temporary directory"
body_tmp="$(mktemp "${TMPDIR:-/tmp}/pr-review-record-body.XXXXXX")" ||
  { rm -rf "$work"; fail "could not create a temporary body file"; }
# shellcheck disable=SC2064 # the paths are already concrete; expanding them now is the point
trap "rm -rf '$work' '$body_tmp'" EXIT

if ! head="$(gh pr view "$pr" --json headRefOid --jq .headRefOid)"; then
  fail "could not read the head of PR #$pr"
fi
head="${head//[$'\r\n']/}"
if [[ "$head" != "$sha" ]]; then
  fail "PR #$pr is at head $head, not $sha; refusing to record a review for another commit"
fi

if ! login="$(gh api user --jq .login)"; then
  fail "could not read the account running this script"
fi
login="${login//[$'\r\n']/}"

if ! gh api "repos/{owner}/{repo}/pulls/$pr/reviews" --paginate --slurp \
  >"$work/pages" 2>"$work/reviews.err"; then
  fail "could not read the reviews on PR #$pr: $(head -n 1 "$work/reviews.err")"
fi
if ! jq '[.[][]]' "$work/pages" >"$work/reviews.json" 2>/dev/null; then
  fail "could not read the reviews on PR #$pr"
fi
if ! pending="$(jq -r --arg login "$login" \
  '[.[] | select(.user.login == $login and .state == "PENDING")] | .[0].id // ""' \
  "$work/reviews.json")"; then
  fail "could not read the reviews on PR #$pr"
fi
if [[ -n "$pending" ]]; then
  printf 'pr-review-record: PR #%s has a PENDING review by %s (id %s); submit it before posting a record:\n' \
    "$pr" "$login" "$pending" >&2
  # The REST submit-review endpoint takes the numeric review id printed above;
  # GraphQL's `pullRequestReviewId` would need the review's node id instead.
  printf '  gh api --method POST repos/{owner}/{repo}/pulls/%s/reviews/%s/events -f event=COMMENT\n' \
    "$pr" "$pending" >&2
  exit 1
fi

{
  printf '<!-- review-record source=%s sha=%s -->\n' "$source" "$sha"
  cat "$body_file"
} >"$body_tmp"

if ! gh pr review "$pr" --comment --body-file "$body_tmp"; then
  fail "could not post the record to PR #$pr"
fi

printf 'pr-review-record: PR #%s: posted %s record at %s\n' "$pr" "$source" "$sha"
