#!/usr/bin/env bash
#
# pr-review-resolve.sh - reply to a pull request review thread and resolve it.
#
# Usage:
#   pr-review-resolve.sh <PR> <THREAD_ID> (--reply <TEXT> | --reply-file <PATH> | --print-fixing-commit)
#
# The script reads the thread's pull request and repository first and refuses a
# thread that belongs to another pull request or repository, then posts the
# reply and resolves the thread through the GraphQL API.
#
# --reply-file reads the reply from a file, so a multi-paragraph markdown reply
# needs no shell quoting. Use it in preference to --reply: `gh api -f body=@file`
# posts the literal path, and this flag is the shape that has no such trap.
#
# A reply belongs to a pull request review, and GitHub keeps one pending review
# per pull request. When the reply lands in a PENDING review it is invisible to
# everyone but its author until that review is submitted, so the script reads the
# review that owns the reply and submits it when it is still pending. A failed
# submit is reported rather than swallowed: the reply exists but stays hidden.
#
# After a successful resolve the script prints the thread's path and the last
# commit that touched it, so the reply can name the fixing commit rather than the
# branch head. That commit comes from the current work tree's history, anchored
# at its top so running from a subdirectory still matches the repository-relative
# path: run the script from the pull request's own worktree, or it names another
# checkout's commit. `--print-fixing-commit` is the read-only form: it verifies the
# thread belongs to the pull request and prints the same two lines without posting
# or resolving, so a reply can name the commit before it is posted.
#
# Exit status: 0 on success, 1 when a read fails, the thread belongs elsewhere,
# a mutation fails, or the owning review cannot be submitted, 2 on a usage error.

set -euo pipefail

# THREAD_PATH is the reviewed file the thread points at, read with the thread's
# ownership so the fixing-commit report needs no second read.
THREAD_PATH=""

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'pr-review-resolve: %s\n' "$1" >&2
  exit 2
}

# assert_thread_in_pr PR THREAD: read THREAD's pull request number, repository,
# and path, and fail when the pull request or repository belongs elsewhere. A
# resolve against the wrong pull request posts the reply and hides the thread on
# a stranger's PR. The path lands in THREAD_PATH for the fixing-commit report.
assert_thread_in_pr() {
  local pr="$1" thread="$2" owner="" actual_number="" expected_repo
  local owner_json repo_json
  local thread_scope_dir
  thread_scope_dir="$(mktemp -d "${TMPDIR:-/tmp}/pr-review-resolve-thread.XXXXXX")"
  # shellcheck disable=SC2064 # expand the directory now, so the trap is not rewritten per call
  trap "rm -rf '$thread_scope_dir'" RETURN
  # shellcheck disable=SC2016 # the GraphQL variable `$id`, not a shell expansion.
  local query='query($id:ID!){node(id:$id){... on PullRequestReviewThread{pullRequest{number repository{nameWithOwner}} path}}}'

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
  if ! THREAD_PATH="$(jq -r '.data.node.path // ""' "$owner_json")"; then
    printf 'pr-review-resolve: PR #%s: could not read thread %s to find its path\n' "$pr" "$thread" >&2
    return 1
  fi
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

# print_fixing_commit reports the thread's path and the last commit that touched
# it, so a reply can name the commit that fixed the finding rather than the
# branch head. The lookup is a top-level literal pathspec, so a thread path with
# glob characters never matches a sibling file. Both lines are informational: a
# path outside the checkout, a directory that is not a git work tree, and a path
# with no commit all report `(none for …)` and leave the exit status alone. The
# last commit is a hint: check its diff contains the fix before quoting it.
print_fixing_commit() {
  local commit=""
  printf 'thread: %s\n' "${THREAD_PATH:-an unknown path}"
  if [[ -n "${THREAD_PATH:-}" ]] \
    && commit="$(git log -1 --format='%h %s' -- ":(top,literal)$THREAD_PATH" 2>/dev/null)" \
    && [[ -n "$commit" ]]; then
    printf 'fixing commit: %s\n' "$commit"
  else
    printf 'fixing commit: (none for %s)\n' "${THREAD_PATH:-an unknown path}"
  fi
}

resolve_thread() {
  local pr="$1" thread="$2" reply="$3" reply_id="" reply_result resolve_result resolve_failed=0
  local review_id="" review_result review_state=""

  assert_thread_in_pr "$pr" "$thread" || return 1

  if ! reply_result="$(gh api graphql \
    -f query="mutation(\$threadId:ID!,\$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:\$threadId,body:\$body}){comment{id url}}}" \
    -F threadId="$thread" -f body="$reply")"; then
    printf 'pr-review-resolve: PR #%s: could not post the reply to thread %s\n' "$pr" "$thread" >&2
    return 1
  fi

  reply_id="$(jq -r '.data.addPullRequestReviewThreadReply.comment.id // ""' <<<"$reply_result" 2>/dev/null || true)"
  if [[ -z "$reply_id" ]]; then
    printf 'pr-review-resolve: PR #%s thread %s: posted the reply but could not read its id to submit the review that owns it; the reply stays hidden while a pending review owns it\n' \
      "$pr" "$thread" >&2
    return 1
  fi

  # The reply belongs to a review, and GitHub keeps one pending review per pull
  # request: a reply posted into a PENDING review is invisible to everyone but
  # its author until that review is submitted, and a later review record cannot
  # be posted while it stays pending.
  # shellcheck disable=SC2016 # the GraphQL variable `$id`, not a shell expansion.
  if ! review_result="$(gh api graphql \
    -f query='query($id:ID!){node(id:$id){... on PullRequestReviewComment{pullRequestReview{id state}}}}' \
    -F id="$reply_id")"; then
    printf 'pr-review-resolve: PR #%s thread %s: posted the reply but could not read the review that owns it; the reply stays hidden while a pending review owns it\n' \
      "$pr" "$thread" >&2
    return 1
  fi
  review_id="$(jq -r '.data.node.pullRequestReview.id // ""' <<<"$review_result" 2>/dev/null || true)"
  review_state="$(jq -r '.data.node.pullRequestReview.state // ""' <<<"$review_result" 2>/dev/null || true)"
  if [[ -z "$review_id" ]]; then
    printf 'pr-review-resolve: PR #%s thread %s: posted the reply but could not read the review that owns it; the reply stays hidden while a pending review owns it\n' \
      "$pr" "$thread" >&2
    return 1
  fi

  if ! resolve_result="$(gh api graphql \
    -f query="mutation(\$threadId:ID!){resolveReviewThread(input:{threadId:\$threadId}){thread{id isResolved}}}" \
    -F threadId="$thread")"; then
    printf 'pr-review-resolve: PR #%s: posted the reply but could not resolve thread %s\n' "$pr" "$thread" >&2
    resolve_failed=1
  fi

  if [[ "$review_state" == "PENDING" ]]; then
    if ! gh api graphql \
      -f query="mutation(\$id:ID!){submitPullRequestReview(input:{pullRequestReviewId:\$id,event:COMMENT}){pullRequestReview{id state}}}" \
      -F id="$review_id" >/dev/null; then
      printf 'pr-review-resolve: PR #%s thread %s: posted the reply but could not submit review %s that owns it; the reply exists but is hidden until that pending review is submitted\n' \
        "$pr" "$thread" "$review_id" >&2
      return 1
    fi
    printf 'review: submitted %s\n' "$review_id"
  else
    printf 'review: %s %s\n' "$review_id" "$review_state"
  fi

  if (( resolve_failed )); then
    return 1
  fi

  printf 'pr-review-resolve: PR #%s thread %s: reply posted and thread resolved\n' "$pr" "$thread"
  printf 'reply: %s\n' "$(jq -r '.data.addPullRequestReviewThreadReply.comment | "\(.id) \(.url // "")"' <<<"$reply_result" 2>/dev/null || printf '%s' "$reply_result")"
  printf 'resolve: %s\n' "$(jq -r '.data.resolveReviewThread.thread | "\(.id) resolved=\(.isResolved)"' <<<"$resolve_result" 2>/dev/null || printf '%s' "$resolve_result")"
  print_fixing_commit
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if ! command -v jq >/dev/null 2>&1; then
  printf 'pr-review-resolve: jq is required\n' >&2
  exit 1
fi

[[ $# -ge 2 ]] || usage_error "expected <PR> <THREAD_ID> (--reply <TEXT> | --reply-file <PATH> | --print-fixing-commit)"
pr="$1"
thread="$2"
shift 2
mode="resolve"
case "${1:-}" in
  --reply)
    shift
    [[ $# -ge 1 ]] || usage_error "--reply needs a text"
    reply="$1"
    shift
    ;;
  --reply-file)
    shift
    [[ $# -ge 1 ]] || usage_error "--reply-file needs a path"
    reply_file="$1"
    shift
    [[ -f "$reply_file" && -r "$reply_file" ]] || usage_error "cannot read --reply-file $reply_file"
    if ! reply="$(cat <"$reply_file")"; then
      usage_error "cannot read --reply-file $reply_file"
    fi
    [[ -n "$reply" ]] || usage_error "--reply-file $reply_file is empty"
    ;;
  --print-fixing-commit)
    shift
    mode="print-fixing-commit"
    ;;
  "") usage_error "--reply, --reply-file, or --print-fixing-commit is required" ;;
  *) usage_error "unknown option $1; expected --reply, --reply-file, or --print-fixing-commit" ;;
esac
[[ $# -eq 0 ]] || usage_error "unexpected argument $1; pass only one of --reply, --reply-file, or --print-fixing-commit"
[[ "$pr" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a pull request number: $pr"
[[ -n "$thread" ]] || usage_error "thread id must not be empty"
if [[ "$mode" == "print-fixing-commit" ]]; then
  assert_thread_in_pr "$pr" "$thread" || exit 1
  print_fixing_commit
  exit 0
fi
resolve_thread "$pr" "$thread" "$reply"
exit $?
