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
# known checks and advisory checks, unresolved-thread count, queue position/
# state, and stack) and writes the full JSON snapshot to a temporary file, then
# prints that path. The JSON carries every unresolved review thread (id, path,
# line, title, author) and every check state by name, and names where its check
# split comes from. It pages through reviewThreads on endCursor until
# hasNextPage is false, so a PR with more than 100 threads still gets a complete
# snapshot.
#
# The `checks`/`advisory_checks` split is the repo's KNOWN gate list, used to
# label rows. It is not the ruleset's authoritative required set: the snapshot
# does not query the ruleset. `scripts/enqueue-pr.sh` is the preflight that
# reads GitHub's own required checks (`gh pr checks --required`).
#
# Resolve mode reads the thread's pull request and repository first and refuses
# a thread that belongs to another pull request, then posts the reply and
# resolves the thread through the GraphQL API, printing the result.
#
# Exit status: 0 on success, 1 when a read fails, a review-thread page is
# malformed (hasNextPage without an endCursor), the review-thread pages cannot
# be aggregated, the thread belongs to another pull request, or the resolve
# mutation fails, 2 on a usage error.

set -euo pipefail

# The repo's KNOWN required checks for main, for labelling only; `known_gate_list_source`
# says so in every snapshot. Everything else GitHub reports (the advisory
# hermetic envelope, the msb suite, codecov, mutation) is labelled separately.
# A live ruleset read would be authoritative, but the snapshot does not make one:
# enqueue-pr.sh's `gh pr checks --required` is the preflight that does.
REQUIRED_CHECKS=(lint test race deadcode changelog "integration (docker build)")
known_gate_list_note="known-gate-list, not authoritative; gh pr checks <PR> --required is the preflight"

# install_jq_aggregation_failure: make the review-thread aggregation fail, for
# the read-back harness only. JDK_BIN_DIR must name a directory holding the real
# jq binary; a `jq` function there shadows that binary for this script and
# refuses the aggregation's `jq -s <program> <pages…>` form while every other
# read runs the real tool. jq had already passed its local probe when the
# function is installed at the end of `snapshot`, so the script's own probes and
# the required-check argument list are untouched. With JDK_BIN_DIR unset nothing
# is installed, and the binary's path is shell-quoted into the body.
install_jq_aggregation_failure() {
  local hint="${JDK_BIN_DIR:-}"
  [[ -n "$hint" && -x "$hint/jq" ]] || return 0
  local real
  real="$(printf %q "$hint/jq")"
  eval "jq() {
  if [ \"\$#\" -ge 3 ] && [ \"\$1\" = -s ]; then return 1; fi
  command $real \"\$@\"
}"
}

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
    --argjson required "$required_json" \
    --arg known_gate_list_source "$known_gate_list_note" '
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
        known_gate_list_source: $known_gate_list_source,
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
  local checks checks_status=0 checks_error_file
  local cursor="" has_next page=0 page_file thread_args page_files=()
  checks_error_file="$(dirname "$checks_file")/checks-error-$pr.txt"

  # shellcheck disable=SC2016 # GraphQL variables `$owner`, not shell expansions.
  local meta_query='query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){number title state headRefOid reviewDecision mergeable mergeStateStatus baseRefName headRefName isInMergeQueue mergeQueueEntry{position state} stack{number size} stackEntry{position}}}}'
  # shellcheck disable=SC2016 # GraphQL variables `$owner`, not shell expansions.
  local thread_query='query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){reviewThreads(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{id isResolved path line comments(first:1){nodes{author{login} body}}}}}}}'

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
    # `snapshot_pr` runs in an OR-list, which disables errexit inside it, so a
    # failed read must be propagated here or an empty value would read as the
    # last page and the snapshot would silently carry only the pages fetched.
    if ! has_next="$(jq -r '.data.repository.pullRequest.reviewThreads.pageInfo.hasNextPage // false' "$page_file")"; then
      printf 'pr-review-state: PR #%s: could not read whether reviewThreads has another page; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    [[ "$has_next" == "true" ]] || break
    if ! cursor="$(jq -r '.data.repository.pullRequest.reviewThreads.pageInfo.endCursor // ""' "$page_file")"; then
      printf 'pr-review-state: PR #%s: could not read the reviewThreads cursor; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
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

  # The caller runs this function as `snapshot_pr … || exit 1`, which switches
  # errexit off inside it, so a failing aggregation would otherwise leave an
  # empty file that reads as zero unresolved threads. Propagate it explicitly.
  if ! jq -s '{data:{repository:{pullRequest:{reviewThreads:{pageInfo:{hasNextPage:false,endCursor:null}, nodes: [.[].data.repository.pullRequest.reviewThreads.nodes[]]}}}}}' \
    "${page_files[@]}" >"$threads_file"; then
    printf 'pr-review-state: PR #%s: could not aggregate its review-thread pages; refusing an incomplete snapshot\n' "$pr" >&2
    return 1
  fi

  # gh exits 1 with "no checks reported" for a PR whose head has no check
  # context; that is an empty set, not a failed read. Exit 8 is a pending or
  # failing required check (the lookup is already successful then). Any other
  # failure — auth, network, a bad argument — keeps failing the snapshot.
  checks="$(gh pr checks "$pr" --json name,state,bucket 2>"$checks_error_file")" || checks_status=$?
  if [[ "$checks_status" -eq 1 ]] && grep -qi 'no checks reported' "$checks_error_file"; then
    checks='[]'
  elif [[ "$checks_status" -ne 0 && "$checks_status" -ne 8 ]]; then
    local checks_error=""
    IFS= read -r checks_error <"$checks_error_file"
    printf 'pr-review-state: PR #%s: could not read its checks: %s\n' "$pr" "$checks_error" >&2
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

  # The footer names the check split's source once per table: the KNOWN gate list
  # labels rows, it does not carry the ruleset's authority.
  # shellcheck disable=SC2016 # jq variables, not shell expansions.
  jq -r '
    "PR\tHEAD\tREVIEW\tMERGE\tKNOWN_CHECKS\tADVISORY_CHECKS\tUNRESOLVED\tQUEUE\tSTACK",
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
       ] | @tsv),
    "checks: KNOWN_CHECKS is the repo gate list for labelling (non-authoritative; not the ruleset); gh pr checks <PR> --required is the preflight"
  ' "$snapshot"

  printf 'snapshot: %s\n' "$snapshot"
}

# assert_thread_in_pr PR THREAD: read THREAD's pull request number and
# repository and fail when either belongs elsewhere. A resolve against the wrong
# pull request posts the reply and hides the thread on a stranger's PR.
assert_thread_in_pr() {
  local pr="$1" thread="$2" owner="" actual_number="" expected_repo
  local owner_json repo_json
  local thread_scope_dir
  thread_scope_dir="$(mktemp -d "${TMPDIR:-/tmp}/pr-review-state-thread.XXXXXX")"
  # shellcheck disable=SC2064 # expand the directory now, so the trap is not rewritten per call
  trap "rm -rf '$thread_scope_dir'" RETURN
  # shellcheck disable=SC2016 # the GraphQL variable `$id`, not a shell expansion.
  local query='query($id:ID!){node(id:$id){... on PullRequestReviewThread{pullRequest{number repository{nameWithOwner}}}}}'

  # The reads are parsed from files below: inside `$( … )` a backslash would also
  # pass a filter's escaped quotes, which newer bash warns about on stderr.
  owner_json="$thread_scope_dir/thread.json"
  repo_json="$thread_scope_dir/repo.json"
  if ! gh api graphql -f query="$query" -F id="$thread" >"$owner_json"; then
    printf 'pr-review-state: PR #%s: could not read thread %s to verify it belongs to this pull request\n' "$pr" "$thread" >&2
    return 1
  fi
  if ! gh repo view --json nameWithOwner --jq .nameWithOwner >"$repo_json"; then
    printf 'pr-review-state: could not read the repository to verify thread %s belongs to PR #%s\n' "$thread" "$pr" >&2
    return 1
  fi
  owner="$(jq -r '(.data.node.pullRequest // {number: null, repository: {nameWithOwner: null}})
    | "\(.number // "") \(.repository.nameWithOwner // "")"' "$owner_json")"
  # `--jq .nameWithOwner` makes gh print the bare value, as in the metadata
  # reads above.
  IFS= read -r expected_repo <"$repo_json"
  # `<number> <owner/name>`, split on the last space: the number is never empty
  # and the repository has none.
  actual_number="${owner% *}"
  owner="${owner##* }"
  if [[ -n "$owner" && "$owner" == "$expected_repo" && "$actual_number" == "$pr" ]]; then
    return 0
  fi
  printf 'pr-review-state: thread %s belongs to %s#%s, not %s#%s; refusing the resolve\n' \
    "$thread" "${owner:-an unknown repository}" "${actual_number:-an unknown pull request}" "$expected_repo" "$pr" >&2
  return 1
}

resolve_thread() {
  local pr="$1" thread="$2" reply="$3" reply_result resolve_result

  assert_thread_in_pr "$pr" "$thread" || return 1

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

install_jq_aggregation_failure
snapshot "$@"
