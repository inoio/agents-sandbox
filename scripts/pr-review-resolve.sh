#!/usr/bin/env bash
#
# pr-review-resolve.sh - reply to a pull request review thread and resolve it.
#
# Usage:
#   pr-review-resolve.sh <PR> <THREAD_ID> --reply <TEXT>
#
# The script reads the thread's pull request and repository first and refuses a
# thread that belongs to another pull request or repository, then posts the
# reply and resolves the thread through the GraphQL API.
#
# Exit status: 0 on success, 1 when a read fails, the thread belongs elsewhere,
# or a mutation fails, 2 on a usage error.

set -euo pipefail

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'pr-review-resolve: %s\n' "$1" >&2
  exit 2
}

# assert_thread_in_pr PR THREAD: read THREAD's pull request number and
# repository and fail when either belongs elsewhere. A resolve against the wrong
# pull request posts the reply and hides the thread on a stranger's PR.
assert_thread_in_pr() {
  local pr="$1" thread="$2" owner="" actual_number="" expected_repo
  local owner_json repo_json
  local thread_scope_dir
  thread_scope_dir="$(mktemp -d "${TMPDIR:-/tmp}/pr-review-resolve-thread.XXXXXX")"
  # shellcheck disable=SC2064 # expand the directory now, so the trap is not rewritten per call
  trap "rm -rf '$thread_scope_dir'" RETURN
  # shellcheck disable=SC2016 # the GraphQL variable `$id`, not a shell expansion.
  local query='query($id:ID!){node(id:$id){... on PullRequestReviewThread{pullRequest{number repository{nameWithOwner}}}}}'

  # The reads are parsed from files below: inside `$( … )` a backslash would also
  # pass a filter's escaped quotes, which newer bash warns about on stderr.
  owner_json="$thread_scope_dir/thread.json"
  repo_json="$thread_scope_dir/repo.json"
  if ! gh api graphql -f query="$query" -F id="$thread" >"$owner_json"; then
    printf 'pr-review-resolve: PR #%s: could not read thread %s to verify it belongs to this pull request\n' "$pr" "$thread" >&2
    return 1
  fi
  if ! gh repo view --json nameWithOwner --jq .nameWithOwner >"$repo_json"; then
    printf 'pr-review-resolve: could not read the repository to verify thread %s belongs to PR #%s\n' "$thread" "$pr" >&2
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
  printf 'pr-review-resolve: thread %s belongs to %s#%s, not %s#%s; refusing the resolve\n' \
    "$thread" "${owner:-an unknown repository}" "${actual_number:-an unknown pull request}" "$expected_repo" "$pr" >&2
  return 1
}

resolve_thread() {
  local pr="$1" thread="$2" reply="$3" reply_result resolve_result

  assert_thread_in_pr "$pr" "$thread" || return 1

  if ! reply_result="$(gh api graphql \
    -f query="mutation(\$threadId:ID!,\$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:\$threadId,body:\$body}){comment{id url}}}" \
    -F threadId="$thread" -f body="$reply")"; then
    printf 'pr-review-resolve: PR #%s: could not post the reply to thread %s\n' "$pr" "$thread" >&2
    return 1
  fi

  if ! resolve_result="$(gh api graphql \
    -f query="mutation(\$threadId:ID!){resolveReviewThread(input:{threadId:\$threadId}){thread{id isResolved}}}" \
    -F threadId="$thread")"; then
    printf 'pr-review-resolve: PR #%s: posted the reply but could not resolve thread %s\n' "$pr" "$thread" >&2
    return 1
  fi

  printf 'pr-review-resolve: PR #%s thread %s: reply posted and thread resolved\n' "$pr" "$thread"
  printf 'reply: %s\n' "$(jq -r '.data.addPullRequestReviewThreadReply.comment | "\(.id) \(.url // "")"' <<<"$reply_result" 2>/dev/null || printf '%s' "$reply_result")"
  printf 'resolve: %s\n' "$(jq -r '.data.resolveReviewThread.thread | "\(.id) resolved=\(.isResolved)"' <<<"$resolve_result" 2>/dev/null || printf '%s' "$resolve_result")"
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if ! command -v jq >/dev/null 2>&1; then
  printf 'pr-review-resolve: jq is required\n' >&2
  exit 1
fi

[[ $# -ge 2 ]] || usage_error "expected <PR> <THREAD_ID> --reply <TEXT>"
pr="$1"
thread="$2"
shift 2
[[ "${1:-}" == "--reply" ]] || usage_error "--reply is required"
shift
[[ $# -ge 1 ]] || usage_error "--reply needs a text"
reply="$1"
[[ "$pr" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a pull request number: $pr"
[[ -n "$thread" ]] || usage_error "thread id must not be empty"
resolve_thread "$pr" "$thread" "$reply"
exit $?
