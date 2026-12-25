#!/usr/bin/env bash
#
# coderabbit-allowance.sh - report whether this account may request a CodeRabbit
# review now, or should request Greptile / run a delegated round instead.
#
# Usage:
#   coderabbit-allowance.sh
#
# CodeRabbit allows two reviews per developer per hour in this repository,
# counted from the request. The script reads this account's CodeRabbit triggers
# of the last hour on any pull request - an `@coderabbitai review` or `full
# review` comment outside code (fenced or indented blocks and inline spans, which
# CodeRabbit ignores), or a `review-ready` label add - and prints one line:
#
#   coderabbit-allowance: free - request CodeRabbit
#   coderabbit-allowance: spent until <UTC time> (<trigger url>) - request Greptile with @greptileai or run a delegated round
#
# When both slots are spent, it names the trigger whose expiry frees the next
# slot (the older of the two most recent). It pages the repository's issue
# comments and issue events, newest first, until a page reaches past the hour.
#
# Exit status: 0 when a slot is free, 3 when both are spent, 1 when a read fails,
# 2 on a usage error.

set -euo pipefail

if [[ $# -ne 0 ]]; then
  printf 'usage: %s\n' "$(basename "$0")" >&2
  exit 2
fi

fail() {
  printf 'coderabbit-allowance: %s\n' "$1" >&2
  exit 1
}

# The records of a newest-first listing from page 1 through the first page that
# is short or reaches past the cutoff, as one JSON array.
read_recent() {
  local listing=$1 separator='?' records='[]' page=1 batch
  [[ $listing == *\?* ]] && separator='&'
  while :; do
    batch=$(gh api "$listing${separator}per_page=100&page=$page") || return 1
    records=$(printf '%s\n%s\n' "$records" "$batch" | jq -s 'add') || return 1
    printf '%s\n' "$batch" |
      jq -e --argjson cutoff "$cutoff" 'length == 100 and (map(.created_at | fromdate) | min) >= $cutoff' \
        >/dev/null || break
    page=$((page + 1))
  done
  printf '%s\n' "$records"
}

login=$(gh api user --jq .login) || fail "cannot read the gh account"
cutoff=$(($(date +%s) - 3600))
comments=$(read_recent "repos/{owner}/{repo}/issues/comments?sort=created&direction=desc") ||
  fail "cannot read the issue comments"
events=$(read_recent "repos/{owner}/{repo}/issues/events") || fail "cannot read the issue events"

# The trigger whose expiry frees the next slot, as "<created epoch> <url>", or
# nothing while fewer than two triggers stand in the last hour.
blocking=$(printf '%s\n%s\n' "$comments" "$events" | jq -rs --arg login "$login" --argjson cutoff "$cutoff" '
  def outside_code:
    reduce (split("\n")[]) as $line ({fence: null, kept: []};
      .fence as $fence
      | if $fence != null then
        (if ($line | test("^ {0,3}" + $fence)) then .fence = null else . end)
      elif ($line | test("^ {0,3}(```|~~~)")) then .fence = ($line | capture("^ {0,3}(?<mark>```|~~~)").mark)
      elif ($line | test("^(    |\t)")) then .
      else .kept += [$line] end)
    | .kept | join("\n") | gsub("`[^`]*`"; "");
  .[0] as $comments | .[1] as $events
  | [
    ($comments[]
      | select(.user.login == $login and (.html_url | test("/pull/[0-9]+"))
        and (.body | outside_code | test("@coderabbitai (full )?review")))
      | {at: (.created_at | fromdate), url: .html_url}),
    ($events[]
      | select(.event == "labeled" and .label.name == "review-ready" and .actor.login == $login
        and .issue.pull_request != null)
      | {at: (.created_at | fromdate), url: .issue.html_url})
  ]
  | map(select(.at > $cutoff))
  | sort_by(.at)
  | if length < 2 then empty else .[-2] | "\(.at) \(.url)" end
') || fail "cannot parse the comments and events"

if [[ -z $blocking ]]; then
  printf 'coderabbit-allowance: free - request CodeRabbit\n'
  exit 0
fi
until=$(jq -rn --argjson at "${blocking%% *}" '$at + 3600 | todate')
printf 'coderabbit-allowance: spent until %s (%s) - request Greptile with @greptileai or run a delegated round\n' "$until" "${blocking#* }"
exit 3
