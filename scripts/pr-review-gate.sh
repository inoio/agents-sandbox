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
# It decides clauses 2-4 of the landing gate; clause 1, no standing
# CHANGES_REQUESTED, is scripts/enqueue-pr.sh's own check.
#
#   2. it is trivial - ci/classify-changes.sh reports code=false for its changed
#      files, so the change cannot alter behaviour - or it carries a review of
#      its current content from an accepted source: CodeRabbit, Greptile, a
#      review whose body starts with a `review-record` marker naming a commit
#      the review is attached to, or a review by a non-bot account with write
#      access other than the account running this gate;
#   3. it is trivial, or every review thread on it is resolved; and
#   4. it is trivial, or its diff touches no high-risk path, or one of its
#      covering reviews is hosted (CodeRabbit, Greptile, or a human). A
#      delegated review counts for an ordinary change but not for a secrets,
#      network, trust-gate, mount, image-build, or state-locking one.
#
# "Current content" is the tree the merge queue would produce: the reviewed
# change, applied to the current base, against git's merge of the base and the
# head. A base-only merge and a content-preserving rebase keep a review valid
# while any commit that changes the pull request's content drops it.
#
# A marker and a human review are both the author's own claim, so only a trusted
# recorder may make one: a non-bot account with write access to the repository.
# An account that can only comment cannot claim a hosted source for a high-risk
# change, and a bot cannot either.
#
# A marker counts only as a complete HTML comment at the start of the body, with
# `source` greptile or delegated and a `sha` equal to the review's own commit: a
# reply that quotes the marker cannot become a record, and neither can an
# adoption posted after the head moved.
#
# The runner exclusion keeps the feedback loop from reviewing its own work:
# GitHub records a thread reply as a review by the account that posted it, and
# that account is the one running this gate, so its unmarked COMMENTED reviews
# are neither records nor human reviews.
#
# This is the preflight scripts/enqueue-pr.sh calls. It writes nothing to GitHub
# and does not change the working tree; it may fetch the reviewed commit into
# the local object database. It is not a queue guarantee: a state change after
# the read is not covered.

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

# review_at_content reports whether the review of commit still covers the head:
# 0 it does, 1 the content changed, 2 the reviewed commit cannot be resolved, 3
# the comparison could not be read.
#
# The compared property is the tree the merge queue would produce. The reviewed
# change - the commit's own diff from its merge base with the base branch - is
# applied to the current base, and that tree is compared with git's merge of the
# base and the head. Equal means the head carries exactly the change the reviewer
# read, on top of whatever the base has become: a base-only merge, a
# content-preserving rebase, a base change to the same file in another hunk, and
# a branch that has not merged the base yet all keep the review valid, while a
# commit that changes the pull request's own content drops it. That includes the
# same edit moved to an identical block elsewhere in the file, which a patch-text
# identity cannot tell apart from a base shift.
#
# The patch is read raw and with fixed prefixes, so a textconv driver, an
# external diff, or a diff.noprefix setting cannot change what is compared: the
# patch has to describe real content for git apply to reproduce it. merge-tree's
# --write-tree needs git 2.38 or newer.
review_at_content() {
  local commit="$1" merged predicted merge_tree_output
  local merge_tree_status=0 index="$tmp/predicted.index"
  if ! git cat-file -e "$commit^{commit}" 2>/dev/null; then
    # A fork PR's head or a commit a force-push replaced is not in this clone;
    # fetch that one commit by SHA rather than assume its diff is equal.
    if ! git fetch --quiet origin "$commit" 2>"$tmp/fetch.err"; then
      return 2
    fi
    if ! git cat-file -e "$commit^{commit}" 2>/dev/null; then
      return 2
    fi
  fi
  if ! git cat-file -e "$head^{commit}" 2>/dev/null; then
    printf "the PR's head %s is not in the local object database\n" "$head" >"$tmp/compare.err"
    return 3
  fi
  if ! merged="$(git merge-base "$base_ref" "$commit" 2>"$tmp/compare.err")"; then
    return 3
  fi
  rm -f "$index"
  if ! GIT_INDEX_FILE="$index" git read-tree "$base_ref^{tree}" 2>"$tmp/compare.err"; then
    return 3
  fi
  if ! git diff --binary --no-ext-diff --no-textconv --src-prefix=a/ --dst-prefix=b/ \
    "$merged" "$commit" >"$tmp/reviewed.patch" 2>"$tmp/compare.err"; then
    return 3
  fi
  if ! GIT_INDEX_FILE="$index" git apply --cached "$tmp/reviewed.patch" 2>>"$tmp/compare.err"; then
    return 1
  fi
  if ! predicted="$(GIT_INDEX_FILE="$index" git write-tree 2>"$tmp/compare.err")"; then
    return 3
  fi
  merge_tree_output="$(git merge-tree --write-tree "$base_ref" "$head" 2>"$tmp/compare.err")" ||
    merge_tree_status=$?
  case "$merge_tree_status" in
    0) ;;
    1)
      printf 'the head no longer merges cleanly with the base\n' >"$tmp/compare.err"
      return 1
      ;;
    *) return 3 ;;
  esac
  merged="$(head -n 1 <<<"$merge_tree_output")"
  if [[ -z "$predicted" || -z "$merged" ]]; then
    printf 'the comparison produced no tree\n' >"$tmp/compare.err"
    return 3
  fi
  if [[ "$predicted" == "$merged" ]]; then
    return 0
  fi
  return 1
}

# requires_hosted_review reports whether any changed path is on the high-risk
# list: the subset of .coderabbit.yaml's merge_risk_instructions that a path can
# express. That file states the prose source and is broader - a RootState
# read-modify-write in another package is high risk there and is not detected
# here - so track it without claiming to be its image.
requires_hosted_review() {
  local changed="$1"
  local pattern='^(internal/sandbox/envsecret/|internal/sandbox/secretbinding/|internal/sandbox/network/|internal/projectguard/|internal/projecttrust/|internal/sandbox/mounts/|internal/sandbox/image/|internal/upgrade/|internal/atomicwrite/|internal/sandbox/state/)'
  grep -qE "$pattern" "$changed"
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

# The changed-file list decides the trivial exemption and the high-risk clause,
# through the same classifier the CI gate and the changelog rule use: a fifth
# definition of "not code" is one that drifts. Both sides of a rename are read:
# GitHub's file list reports only the destination in `filename`, so a
# code-to-markdown rename would read as documentation and a rename out of a
# high-risk directory as an ordinary change.
if ! gh api "repos/{owner}/{repo}/pulls/$pr/files" --paginate --slurp \
  >"$tmp/file-pages" 2>"$tmp/changed.err"; then
  fail review-read-failed "could not read the PR's changed files: $(first_line "$tmp/changed.err")"
fi
if ! jq -r '[.[][]] | .[] | .filename, (.previous_filename // empty)' "$tmp/file-pages" \
  >"$tmp/changed" 2>"$tmp/changed.err"; then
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

# GitHub records every thread reply as a review by the account that posted it, so
# the account running this gate has a review on almost any PR it has worked on.
# Its reviews are the loop's own writes, not a reading of the change, so they are
# not human reviews: the exclusion is by runner account, not by repository owner,
# because that is the account the replies are attributed to.
if ! runner="$(gh api user --jq .login 2>"$tmp/runner.err")"; then
  fail review-read-failed "could not read the account running the gate: $(first_line "$tmp/runner.err")"
fi
if [[ -z "$runner" ]]; then
  fail review-read-failed "the account running the gate is empty"
fi
if ! view="$(gh pr view "$pr" --json headRefOid,baseRefName \
  -q '.headRefOid + " " + .baseRefName' 2>"$tmp/view.err")"; then
  fail review-read-failed "could not read the PR's head and base: $(first_line "$tmp/view.err")"
fi
read -r head base <<<"$view"
if [[ -z "$head" || -z "$base" ]]; then
  fail review-read-failed "the PR's head or base is empty"
fi

# The base may be the default branch, a release line, or the branch of a lower
# PR in a stack; a local branch is as valid as a remote-tracking one.
base_ref=""
if git rev-parse --verify --quiet "refs/remotes/origin/$base" >/dev/null; then
  base_ref="refs/remotes/origin/$base"
elif git rev-parse --verify --quiet "$base" >/dev/null; then
  base_ref="$base"
else
  fail review-read-failed "could not resolve the PR's base branch $base in the local checkout; fetch it and re-run"
fi

# A remote-tracking base can be behind the commit the PR merged. Refresh it so a
# base-only merge reads as the same content; offline, the ref that is there is
# used and the comparison fails closed.
if [[ "$base_ref" == refs/remotes/origin/* ]]; then
  git fetch --quiet origin "+refs/heads/$base:refs/remotes/origin/$base" \
    2>"$tmp/base-fetch.err" || true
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
if ! jq -r --arg runner "$runner" '
  def marker:
    (.body // "") as $body
    | if ($body | test("^\\s*<!--\\s*review-record\\s+source=(greptile|delegated)\\s+sha=[0-9a-f]{40}\\s*-->")) then
        ($body | capture("^\\s*<!--\\s*review-record\\s+source=(?<source>greptile|delegated)\\s+sha=(?<sha>[0-9a-f]{40})\\s*-->"))
      else null end;
  def record:
    marker as $m
    | if ($m != null and $m.sha == (.commit_id // "")) then $m.source else null end;
  def is_bot:
    ((.user.type // "") == "Bot") or ((.user.login // "") | endswith("[bot]"));
  def trusted:
    (is_bot | not)
    and ((.author_association // "") | test("^(OWNER|MEMBER|COLLABORATOR)$"));
  def source:
    if (record) != null and trusted then record
    elif .user.login == "coderabbitai[bot]" then "coderabbit"
    elif .user.login == "greptile-apps[bot]" then "greptile"
    elif trusted and (.user.login // "") != "" and (.user.login // "") != $runner then "human"
    else "none" end;
  .[] | [source, (.commit_id // "")] | @tsv
' "$tmp/reviews.json" >"$tmp/sources" 2>"$tmp/sources.err"; then
  fail review-read-failed "could not classify the PR's reviews: $(first_line "$tmp/sources.err")"
fi

# The head may have been pushed from another checkout or the web UI. Fetch it
# once so a review at it can be compared; a review whose commit is the head still
# counts without the object, because the fast path needs only the commit id.
if ! git cat-file -e "$head^{commit}" 2>/dev/null; then
  git fetch --quiet origin "$head" 2>"$tmp/head-fetch.err" || true
fi

# A review the gate cannot compare is not a verdict yet: a later review may be at
# the head, and a head that was pushed elsewhere may be fetched by then. The
# failure is reported only when no review counted.
counting_source=""
counting_commit=""
hosted_source=""
unresolvable=""
unreadable=""
unreadable_reason=""
while IFS=$'\t' read -r source sha; do
  [[ "$source" == "none" ]] && continue
  if [[ "$sha" == "$head" ]] || review_at_content "$sha"; then
    if [[ -z "$counting_source" ]]; then
      counting_source="$source"
      counting_commit="$sha"
    fi
    if [[ -z "$hosted_source" && "$source" =~ ^(coderabbit|greptile|human)$ ]]; then
      hosted_source="$source"
    fi
  else
    status=$?
    case "$status" in
      2)
        if [[ -z "$unresolvable" ]]; then
          unresolvable="$sha"
        fi
        ;;
      3)
        if [[ -z "$unreadable" ]]; then
          unreadable="$sha"
          unreadable_reason="$(first_line "$tmp/compare.err")"
        fi
        ;;
    esac
  fi
done <"$tmp/sources"

if [[ -z "$counting_source" ]]; then
  if [[ -n "$unreadable" ]]; then
    fail review-read-failed "could not compare the review at $unreadable with the head $head: $unreadable_reason"
  fi
  if [[ -n "$unresolvable" ]]; then
    fail review-not-at-head "the review at $unresolvable cannot be resolved locally and could not be fetched: $(first_line "$tmp/fetch.err"); request a review of the current head"
  fi
  if grep -qv $'^none\t' "$tmp/sources"; then
    fail review-not-at-head "a review exists but not at the content of the current head ($head); request a review of the current head"
  fi
  fail no-review "request a review: add the review-ready label or comment @coderabbitai review (fall back to @greptileai when rate-limited), or post a delegated review record"
fi

# Unresolved threads still carry findings the review raised; the snapshot script
# pages them to completion and refuses a truncated read, so a zero here means
# none, never a partial read that looked empty.
if ! review_state="$("$repo_root/scripts/pr-review-state.sh" "$pr" 2>"$tmp/state.err")"; then
  fail review-read-failed "could not read the PR's review threads: $(first_line "$tmp/state.err")"
fi
snapshot_path="$(sed -n 's/^snapshot: //p' <<<"$review_state" | tail -n 1)"
if [[ -z "$snapshot_path" ]]; then
  fail review-read-failed "pr-review-state.sh printed no snapshot path: $(first_line "$tmp/state.err")"
fi
snapshot_dir="$(dirname "$snapshot_path")"
if ! unresolved_threads="$(jq -r '.pulls[0].unresolved_thread_count // empty' "$snapshot_path" 2>"$tmp/threads.err")"; then
  rm -rf "$snapshot_dir"
  fail review-read-failed "could not read the PR's unresolved threads: $(first_line "$tmp/threads.err")"
fi
rm -rf "$snapshot_dir"
if [[ -z "$unresolved_threads" ]]; then
  fail review-read-failed "the review snapshot carries no unresolved thread count"
fi
if [[ "$unresolved_threads" != "0" ]]; then
  fail unresolved-threads "$unresolved_threads review thread(s) are unresolved; reply with the fix, resolve them, and re-run"
fi

# A delegated review sees the diff, but it comes from the same model family as
# the author. A secrets, network, trust-gate, mount, image-build, or state-locking
# change needs a reviewer outside it; when neither hosted reviewer is reachable,
# such a PR waits rather than merging on the delegated record alone.
if [[ -z "$hosted_source" ]] && requires_hosted_review "$tmp/changed"; then
  fail hosted-review-required "this change touches a high-risk path and only a delegated review covers it; request a CodeRabbit, Greptile, or human review"
fi

# Name the source that carries the assurance when one does; a hosted review
# beside a delegated one is what lets a high-risk change land.
reporting_source="$counting_source"
if [[ -n "$hosted_source" ]]; then
  reporting_source="$hosted_source"
fi

if [[ "$counting_commit" == "$head" ]]; then
  pass "review at head from $reporting_source"
fi
pass "review at content from $reporting_source"
