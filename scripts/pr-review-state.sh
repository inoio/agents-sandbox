#!/usr/bin/env bash
#
# pr-review-state.sh - one complete, file-backed snapshot of a pull request's
# review state, so a briefing never comes from a truncated terminal table.
#
# Usage:
#   pr-review-state.sh <PR>...
#   pr-review-state.sh --resolve <PR> <THREAD_ID> --reply <TEXT>
#
# Snapshot mode prints a compact table (PR, head, review decision, merge state,
# required and advisory checks, unresolved-thread count, queue position/state,
# and stack) and writes the full JSON snapshot to a temporary file, then prints
# that path. The JSON carries every unresolved review thread (id, path, line,
# title, author) and every check state by name. It pages through reviewThreads
# on endCursor until hasNextPage is false, so a PR with more than 100 threads
# still gets a complete snapshot.
#
# Resolve mode posts the reply to the thread and resolves it through the
# GraphQL API, then prints the result.
#
# Exit status: 0 on success, 1 when a read fails, a review-thread page is
# malformed (hasNextPage without an endCursor), or the resolve mutation fails,
# 2 on a usage error.

set -euo pipefail

# The ruleset's required checks for main. Everything else GitHub reports (the
# advisory hermetic envelope, the msb suite, codecov, mutation) is labelled
# separately and must not be read as gating.
REQUIRED_CHECKS=(lint test race deadcode changelog "integration (docker build)")

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

resolve_usage_error() {
  printf 'pr-review-state: %s\n' "$1" >&2
  exit 2
}

print_snapshot() {
  local meta_file="$1" checks_file="$2" threads_file="$3" out="$4"
  # shellcheck disable=SC2016 # jq variables, not shell expansions.
  jq -n \
    --slurpfile meta "$meta_file" \
    --slurpfile checks "$checks_file" \
    --slurpfile threads "$threads_file" \
    --argjson required "$required_json" '
    ($meta[0].data.repository.pullRequest) as $pr
    | ($checks[0] // []) as $checks
    | ($threads[0].data.repository.pullRequest.reviewThreads // {nodes: []}) as $reviewThreads
    | {
        number: $pr.number,
        title: $pr.title,
        state: $pr.state,
        headRefOid: $pr.headRefOid,
        reviewDecision: ($pr.reviewDecision // "NONE"),
        mergeable: $pr.mergeable,
        mergeStateStatus: $pr.mergeStateStatus,
        baseRefName: $pr.baseRefName,
        headRefName: $pr.headRefName,
        checks: ([$required[] as $name
                  | {key: $name, value: (($checks[] | select(.name == $name) | .bucket) // "missing")}]
                 | from_entries),
        advisory_checks: ([$checks[]
                           | select(.name as $name | ($required | index($name)) == null)
                           | {key: .name, value: .bucket}]
                          | from_entries),
        unresolved_thread_count: ([($reviewThreads.nodes // [])[] | select(.isResolved == false)] | length),
        unresolved_threads: [($reviewThreads.nodes // [])[]
                             | select(.isResolved == false)
                             | {
                                 id: .id,
                                 path: (.path // ""),
                                 line: (.line // 0),
                                 title: ((.comments.nodes[0].body // "")
                                         | split("\n")
                                         | map(select(test("^#+[[:space:]]")))
                                         | (.[0] // "")
                                         | sub("^#+[[:space:]]*"; "")
                                         | gsub("<[^>]*>"; "")),
                                 author: (.comments.nodes[0].author.login // "")
                               }],
        queue: {
          in_queue: ($pr.isInMergeQueue // false),
          position: ($pr.mergeQueueEntry.position // null),
          state: ($pr.mergeQueueEntry.state // null)
        },
        stack: (if $pr.stack == null then null
                else {number: $pr.stack.number, size: $pr.stack.size, position: ($pr.stackEntry.position // null)}
                end)
      }
  ' >"$out"
}

snapshot_pr() {
  local pr="$1" meta_file="$2" checks_file="$3" threads_file="$4"
  local meta_query thread_query checks checks_status=0
  local cursor="" has_next page=0 page_file thread_args page_files=()

  meta_query="query(\$owner:String!,\$name:String!,\$n:Int!){repository(owner:\$owner,name:\$name){pullRequest(number:\$n){number title state headRefOid reviewDecision mergeable mergeStateStatus baseRefName headRefName isInMergeQueue mergeQueueEntry{position state} stack{number size} stackEntry{position}}}}"
  thread_query="query(\$owner:String!,\$name:String!,\$n:Int!,\$cursor:String){repository(owner:\$owner,name:\$name){pullRequest(number:\$n){reviewThreads(first:100,after:\$cursor){pageInfo{hasNextPage endCursor} nodes{id isResolved path line comments(first:1){nodes{author{login} body}}}}}}}"

  if ! gh api graphql -F owner='{owner}' -F name='{repo}' -F n="$pr" \
    -f query="$meta_query" >"$meta_file"; then
    printf 'pr-review-state: PR #%s: could not read its metadata\n' "$pr" >&2
    return 1
  fi

  while :; do
    page_file="$threads_file.page.$page"
    thread_args=(-F owner='{owner}' -F name='{repo}' -F n="$pr" -f query="$thread_query")
    [[ -n "$cursor" ]] && thread_args+=(-f cursor="$cursor")
    if ! gh api graphql "${thread_args[@]}" >"$page_file"; then
      printf 'pr-review-state: PR #%s: could not read its review threads\n' "$pr" >&2
      return 1
    fi
    page_files+=("$page_file")
    has_next="$(jq -r '.data.repository.pullRequest.reviewThreads.pageInfo.hasNextPage // false' "$page_file")"
    [[ "$has_next" == "true" ]] || break
    cursor="$(jq -r '.data.repository.pullRequest.reviewThreads.pageInfo.endCursor // ""' "$page_file")"
    if [[ -z "$cursor" ]]; then
      printf 'pr-review-state: PR #%s: reviewThreads reports another page but no endCursor; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    page=$((page + 1))
    if [[ "$page" -ge 1000 ]]; then
      printf 'pr-review-state: PR #%s: reviewThreads did not finish after 1000 pages; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
  done

  jq -s '{data:{repository:{pullRequest:{reviewThreads:{pageInfo:{hasNextPage:false,endCursor:null}, nodes: [.[].data.repository.pullRequest.reviewThreads.nodes[]]}}}}}' \
    "${page_files[@]}" >"$threads_file"

  checks="$(gh pr checks "$pr" --json name,state,bucket 2>/dev/null)" || checks_status=$?
  if [[ "$checks_status" -ne 0 && "$checks_status" -ne 8 ]]; then
    printf 'pr-review-state: PR #%s: could not read its checks\n' "$pr" >&2
    return 1
  fi
  [[ -n "$checks" ]] || checks='[]'
  printf '%s\n' "$checks" >"$checks_file"
}

snapshot() {
  local pr
  for pr in "$@"; do
    if [[ ! "$pr" =~ ^[1-9][0-9]*$ ]]; then
      resolve_usage_error "expected a pull request number: $pr"
    fi
  done

  if ! command -v jq >/dev/null 2>&1; then
    printf 'pr-review-state: jq is required\n' >&2
    exit 1
  fi

  # shellcheck disable=SC2016 # jq variables, not shell expansions.
  required_json="$(printf '%s\n' "${REQUIRED_CHECKS[@]}" | jq -R . | jq -s .)"

  local snapshot_dir object_dir snapshot object_files=()
  snapshot_dir="$(mktemp -d "${TMPDIR:-/tmp}/pr-review-state.XXXXXX")"
  object_dir="$snapshot_dir/objects"
  mkdir -p "$object_dir"
  snapshot="$snapshot_dir/snapshot.json"

  local meta_file checks_file threads_file object_file
  for pr in "$@"; do
    meta_file="$snapshot_dir/meta-$pr.json"
    checks_file="$snapshot_dir/checks-$pr.json"
    threads_file="$snapshot_dir/threads-$pr.json"
    object_file="$object_dir/$pr.json"
    snapshot_pr "$pr" "$meta_file" "$checks_file" "$threads_file" || exit 1
    print_snapshot "$meta_file" "$checks_file" "$threads_file" "$object_file"
    object_files+=("$object_file")
  done

  jq -s --arg generated_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    '{generated_at: $generated_at, pulls: .}' "${object_files[@]}" >"$snapshot"

  # shellcheck disable=SC2016 # jq variables, not shell expansions.
  jq -r '
    "PR\tHEAD\tREVIEW\tMERGE\tREQUIRED_CHECKS\tADVISORY_CHECKS\tUNRESOLVED\tQUEUE\tSTACK",
    (.pulls[]
     | [ (.number | tostring),
         (.headRefOid[0:12]),
         .reviewDecision,
         (.mergeStateStatus // .mergeable // "?"),
         (.checks | to_entries | map("\(.key)=\(.value)") | join(" ")),
         ((.advisory_checks | to_entries | map("\(.key)=\(.value)") | join(" "))
          | (if . == "" then "-" else . end)),
         (.unresolved_thread_count | tostring),
         (if .queue.in_queue
          then "queued \(.queue.position // "?")/\(.queue.state // "?")"
          else "not-queued" end),
         (if .stack
          then "stack #\(.stack.number) \(.stack.position)/\(.stack.size)"
          else "-" end)
       ] | @tsv)
  ' "$snapshot"

  printf 'snapshot: %s\n' "$snapshot"
}

resolve_thread() {
  local pr="$1" thread="$2" reply="$3" reply_result resolve_result

  if ! reply_result="$(gh api graphql \
    -f query="mutation(\$threadId:ID!,\$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:\$threadId,body:\$body}){comment{id url}}}" \
    -F threadId="$thread" -f body="$reply")"; then
    printf 'pr-review-state: PR #%s: could not post the reply to thread %s\n' "$pr" "$thread" >&2
    return 1
  fi

  if ! resolve_result="$(gh api graphql \
    -f query="mutation(\$threadId:ID!){resolveReviewThread(input:{threadId:\$threadId}){thread{id isResolved}}}" \
    -F threadId="$thread")"; then
    printf 'pr-review-state: PR #%s: posted the reply but could not resolve thread %s\n' "$pr" "$thread" >&2
    return 1
  fi

  printf 'pr-review-state: PR #%s thread %s: reply posted and thread resolved\n' "$pr" "$thread"
  printf 'reply: %s\n' "$(jq -r '.data.addPullRequestReviewThreadReply.comment | "\(.id) \(.url // "")"' <<<"$reply_result" 2>/dev/null || printf '%s' "$reply_result")"
  printf 'resolve: %s\n' "$(jq -r '.data.resolveReviewThread.thread | "\(.id) resolved=\(.isResolved)"' <<<"$resolve_result" 2>/dev/null || printf '%s' "$resolve_result")"
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if [[ "${1:-}" == "--resolve" ]]; then
  shift
  [[ $# -ge 2 ]] || resolve_usage_error "--resolve needs <PR> <THREAD_ID> --reply <TEXT>"
  pr="$1"
  thread="$2"
  shift 2
  [[ "${1:-}" == "--reply" ]] || resolve_usage_error "--resolve needs --reply <TEXT>"
  shift
  [[ $# -ge 1 ]] || resolve_usage_error "--resolve needs a reply text"
  reply="$1"
  [[ "$pr" =~ ^[1-9][0-9]*$ ]] || resolve_usage_error "expected a pull request number: $pr"
  [[ -n "$thread" ]] || resolve_usage_error "thread id must not be empty"
  resolve_thread "$pr" "$thread" "$reply"
  exit $?
fi

if [[ $# -lt 1 ]]; then
  usage >&2
  exit 2
fi

snapshot "$@"
