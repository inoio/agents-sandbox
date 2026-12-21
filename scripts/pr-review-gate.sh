#!/usr/bin/env bash
#
# pr-review-gate.sh - decide whether a pull request may enter the merge queue,
# from the review it carries.
#
# Usage: pr-review-gate.sh <PR_NUMBER> [<EXPECTED_HEAD>]
#
# Prints a verdict and, on a failure, the next action:
#
#   review-gate: PR #<n>: pass (<reason>)
#   review-gate: PR #<n>: fail (<clause>)
#   review-gate: PR #<n>: next: <action>
#
# Exit status: 0 pass, 1 fail, 2 usage.
#
# EXPECTED_HEAD, a full 40-character commit, names the revision the caller read:
# a pass then certifies that revision, and a head the gate reads that differs is
# refused as a read failure (`review-read-failed`), so a caller that pairs its own
# read with the verdict never describes one revision with another's. A caller
# that only wants the current head, such as the enqueue preflight, omits it; an
# empty or malformed second argument is a usage error rather than that form.
#
# It decides clauses 2-4 of the landing gate; clause 1, no standing
# CHANGES_REQUESTED, is scripts/enqueue-pr.sh's own check.
#
#   2. it is trivial - ci/classify-changes.sh reports code=false for its changed
#      files, so the change cannot alter behaviour - or it carries a review of
#      its current content from an accepted source: CodeRabbit, Greptile, a
#      review whose body starts with a `review-record` marker naming a commit
#      the review is attached to, or a review by a non-bot account with write
#      permission, other than the account running this gate;
#   3. it is trivial, or every review thread on it is resolved; and
#   4. it is trivial, or its diff touches no high-risk path, or one of its
#      covering reviews is hosted (CodeRabbit, Greptile, or a human). A
#      delegated review counts for an ordinary change but not for a secrets,
#      network, trust-gate, mount, image-build, or state-locking one.
#
# "Current content" is what merging the PR gives: the tree git produces from the
# base commit GitHub reports for the pull request and the reviewed commit,
# against the tree it produces from that same base and the head. A base-only
# merge and a content-preserving rebase keep a review valid while any commit that
# changes the pull request's content drops it.
#
# A marker and a human review are both the author's own claim, so only a trusted
# recorder may make one: a non-bot account with write, maintain, or admin
# permission on the repository. Membership and outside-collaborator status are
# not enough - both can be read-only - so the permission is read from GitHub. An
# account that can only read cannot claim a hosted source for a high-risk change,
# and a bot cannot either.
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
# A CodeRabbit review counts when its review object carries a body or is an
# approval, or when its generated summary issue comment carries a
# final_review_risk_coverage marker with kind reviewed and a coveredCommitId
# matching the reviewed commit; rate-limit and skip notices do not count. Under
# auto-approvals, CodeRabbit posts its summary as an issue comment and submits an
# empty-bodied APPROVED review at the head, so an empty body alone is not a
# reply. An empty-bodied COMMENTED review is: CodeRabbit answers a resolved
# thread with one, and reading that as a review would let the gate pass while the
# round that covers the pushed content is still running.
#
# A merge driver can turn a conflict into a clean merge that keeps one side, or
# that unions both, which would make two different contents compare equal. The
# driver belongs to the checkout, not to the pull request, and git ships some
# (union, binary) that need no configuration, so the gate does not model which
# driver a path can reach: it accepts only the default. A path either merge reads
# whose merge attribute is set, a merge.default, or a configured driver named
# "unspecified" refuses the comparison. The paths come from the two merges, not
# from the pull request's changed files, because a path changed in the reviewed
# commit and reverted at the head still reaches the merge while the file list
# omits it. The exact-head fast path compares nothing, so a driver never blocks
# it.
#
# The verdict describes one revision: the head is read before the changed files
# and re-read before a pass, so the files, reviews, and threads cannot be mixed
# across two pushes. A changed-file list shorter than the pull request's own count
# is incomplete, which would make the trivial and high-risk clauses unsound, so it
# refuses the run too.
#
# This is the preflight scripts/enqueue-pr.sh calls. It writes nothing to GitHub
# and does not change the working tree; it may fetch the reviewed commit or the
# base commit into the local object database. It is not a queue guarantee: a
# state change after the read is not covered.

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

# pass re-reads the head and prints the verdict, then exits 0: a pass must not
# describe a revision the reads below never saw together.
pass() {
  verify_head_unchanged
  printf 'review-gate: PR #%s: pass (%s)\n' "$pr" "$1"
  exit 0
}

# verify_head_unchanged refuses a pass when the head moved while the gate was
# reading, so every read behind the verdict belongs to one revision.
verify_head_unchanged() {
  local current
  if ! current="$(gh pr view "$pr" --json headRefOid -q .headRefOid 2>"$tmp/verify.err")"; then
    fail review-read-failed "could not re-read the PR's head before passing: $(first_line "$tmp/verify.err")"
  fi
  if [[ "$current" != "$head" ]]; then
    fail review-read-failed "the PR's head moved from $head to $current while the gate was reading; re-run the gate"
  fi
}

# permission_of prints login's repository permission, reading GitHub once per
# login. An account that is not a collaborator has none; any other read failure
# returns 3, so a verdict is never built on a permission that could not be read.
permission_of() {
  local login="$1" cached permission
  if cached="$(awk -F'\t' -v login="$login" '$1 == login { print $2 }' "$tmp/permissions" 2>/dev/null)" &&
    [[ -n "$cached" ]]; then
    printf '%s' "$cached"
    return 0
  fi
  if ! permission="$(gh api "repos/{owner}/{repo}/collaborators/$login/permission" --jq .permission \
    2>"$tmp/permission.err")"; then
    if ! grep -q 'HTTP 404' "$tmp/permission.err"; then
      return 3
    fi
    permission="none"
  fi
  if [[ -z "$permission" ]]; then
    permission="none"
  fi
  printf '%s\t%s\n' "$login" "$permission" >>"$tmp/permissions"
  printf '%s' "$permission"
}

# first_line prints a diagnostic file's first line, for a one-line message.
first_line() {
  head -n 1 "$1" 2>/dev/null || true
}

# resolve_base pins the base commit to the SHA GitHub reports for the pull
# request's base branch, fetching it when the checkout lacks it, and keeps it for
# both merges: a remote-tracking ref can move under a concurrent fetch, and a
# local branch can be behind or ahead of what the server has. 3 means the base
# could not be verified, so a comparison that needs it refuses the run.
resolve_base() {
  if [[ -n "$base_commit" ]]; then
    return 0
  fi
  if ! git cat-file -e "$base_oid^{commit}" 2>/dev/null; then
    if ! git fetch --quiet origin "$base_oid" 2>"$tmp/base-fetch.err" ||
      ! git cat-file -e "$base_oid^{commit}" 2>/dev/null; then
      printf 'the base commit %s GitHub reports for %s is not in the local object database: %s\n' \
        "$base_oid" "$base" "$(first_line "$tmp/base-fetch.err")" >"$tmp/compare.err"
      return 3
    fi
  fi
  base_commit="$base_oid"
}

# merge_tree prints the tree git produces by merging the base commit with commit:
# 0 a clean merge, 1 a conflict, 3 a merge the gate could not run. Reading the
# tree needs git 2.38 or newer.
merge_tree() {
  local commit="$1" output status=0
  # Renormalization runs a clean filter over both sides before merging, which
  # can rewrite different content to the same tree; the merge queue does not
  # renormalize, so forcing it off is the faithful comparison.
  output="$(git -c merge.renormalize=false merge-tree --write-tree "$base_commit" "$commit" \
    2>"$tmp/compare.err")" || status=$?
  case "$status" in
    0) head -n 1 <<<"$output" ;;
    1) return 1 ;;
    *) return 3 ;;
  esac
}

# review_at_content reports whether the review of commit still covers the head:
# 0 it does, 1 the content changed, 2 the reviewed commit cannot be resolved, 3
# the comparison could not be read.
#
# The compared property is what merging the PR gives: the tree git produces from
# the current base and the reviewed commit, against the tree it produces from the
# current base and the head. Equal means both versions of the branch merge into
# the same result, so a base-only merge, a content-preserving rebase, a base
# change to the same file in another hunk, and a head behind an advanced base all
# keep the review valid, while a commit that changes the pull request's own
# content drops it. That includes the same edit moved to an identical block
# elsewhere in the file, and a whitespace-only change.
#
# Two merges are compared instead of a patch being applied, because a patch is
# read through diff and apply configuration - a textconv driver, an external
# diff, a whitespace mode, the directory the gate runs in - each of which can
# hide or rewrite the change. merge-tree reads neither, and a conflict on either
# side is a content change, so a branch that no longer merges cleanly needs a new
# review.
review_at_content() {
  local commit="$1" reviewed_tree head_tree status=0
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
  resolve_base || return 3
  write_comparison_paths "$commit" || return 3
  refuse_merge_drivers || return 3
  reviewed_tree="$(merge_tree "$commit")" || status=$?
  case "$status" in
    0) ;;
    1)
      printf 'the reviewed commit no longer merges cleanly with the base\n' >"$tmp/compare.err"
      return 1
      ;;
    *) return 3 ;;
  esac
  status=0
  head_tree="$(merge_tree "$head")" || status=$?
  case "$status" in
    0) ;;
    1)
      printf 'the head no longer merges cleanly with the base\n' >"$tmp/compare.err"
      return 1
      ;;
    *) return 3 ;;
  esac
  if [[ -z "$reviewed_tree" || -z "$head_tree" ]]; then
    printf 'the comparison produced no tree\n' >"$tmp/compare.err"
    return 3
  fi
  if [[ "$reviewed_tree" == "$head_tree" ]]; then
    return 0
  fi
  return 1
}

# write_comparison_paths writes the paths either merge reads to $tmp/paths: the
# files that differ from the base in the reviewed commit or in the head. The pull
# request's changed files are not the same set, because a path changed in the
# reviewed commit and reverted at the head is absent from that list while both
# merges still read it. 3 means the paths could not be listed.
write_comparison_paths() {
  local commit="$1" root
  if ! root="$(git rev-parse --show-toplevel 2>/dev/null)"; then
    printf 'the comparison paths do not resolve to a checkout\n' >"$tmp/compare.err"
    return 3
  fi
  # The paths are read from the checkout root with relative output off, so the
  # spellings are the ones the attributes are resolved against: diff.relative
  # would otherwise print them relative to the gate's directory and drop every
  # path outside it, and a dropped path can carry the driver that is refused.
  if ! git -C "$root" diff --no-relative --no-renames --no-ext-diff --name-only \
    "$base_commit" "$commit" >"$tmp/paths-reviewed" 2>"$tmp/paths.err"; then
    return 3
  fi
  if ! git -C "$root" diff --no-relative --no-renames --no-ext-diff --name-only \
    "$base_commit" "$head" >>"$tmp/paths-reviewed" 2>>"$tmp/paths.err"; then
    return 3
  fi
  if ! sort -u "$tmp/paths-reviewed" -o "$tmp/paths" 2>"$tmp/paths.err"; then
    return 3
  fi
  comparison_root="$root"
}

# refuse_merge_drivers refuses the comparison when the checkout lets git run a
# merge driver on a path it reads. The merge queue uses git's plain three-way
# merge, so any other driver can make two different contents comparable. Rather
# than model which drivers git can reach, the gate accepts only the default: no
# merge attribute, and no merge.default. A driver named "unspecified" is refused
# through its configuration, because check-attr spells the attribute state the
# same way. 3 means the attributes or the configuration could not be read, which
# refuses the comparison too.
refuse_merge_drivers() {
  local attributes offenders setting value status
  if ! attributes="$(git -C "$comparison_root" check-attr merge --stdin <"$tmp/paths" \
    2>"$tmp/attributes.err")"; then
    printf 'could not read the merge attributes of the compared paths: %s\n' \
      "$(first_line "$tmp/attributes.err")" >"$tmp/compare.err"
    return 3
  fi
  offenders="$(grep -m 1 -v ': merge: unspecified$' <<<"$attributes")" || true
  if [[ -n "$offenders" ]]; then
    printf '%s; the merge queue applies no merge driver, and the gate does not distinguish a driver name from an attribute state - clear the attribute, or review the exact head and re-run\n' \
      "$offenders" >"$tmp/compare.err"
    return 3
  fi
  for setting in merge.default merge.unspecified.driver; do
    value="$(git -C "$comparison_root" config --get "$setting" 2>"$tmp/driver.err")"
    status=$?
    case "$status" in
      0)
        if [[ -n "$value" ]]; then
          printf 'the checkout sets %s=%s, which supplies a merge driver to paths in the comparison - unset it, or review the exact head and re-run\n' \
            "$setting" "$value" >"$tmp/compare.err"
        else
          # merge.default= names the empty driver, merge..driver, which git runs.
          printf 'the checkout sets %s to an empty value, which names the empty merge driver - unset it, or review the exact head and re-run\n' \
            "$setting" >"$tmp/compare.err"
        fi
        return 3
        ;;
      1) continue ;;
      *)
        printf 'could not read %s: %s\n' "$setting" "$(first_line "$tmp/driver.err")" >"$tmp/compare.err"
        return 3
        ;;
    esac
  done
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
if [[ $# -lt 1 || $# -gt 2 || ! "$1" =~ ^[1-9][0-9]*$ ]]; then
  usage >&2
  exit 2
fi
pr="$1"
expected_head="${2:-}"
# An explicitly empty second argument is a usage error, not the one-argument
# form: it would otherwise certify whatever head the gate reads.
if [[ $# -eq 2 && ! "$expected_head" =~ ^[0-9a-f]{40}$ ]]; then
  usage >&2
  exit 2
fi

# The gate resolves the reviewed commit and compares diffs, so it must run in a
# checkout that holds the pull request's object database.
if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  fail review-read-failed "not a git checkout: the gate resolves the reviewed commit in the local object database; run it inside the pull request's worktree"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The head and base are read first, so the revision and the base the rest of the
# gate works from are pinned before anything else is read; pass re-reads the head
# to confirm it did not move. baseRefOid is the base branch's tip as GitHub has
# it, which is what the merge queue will merge against - a local branch or a
# remote-tracking ref can be behind it.
if ! view="$(gh pr view "$pr" --json headRefOid,baseRefName,baseRefOid,changedFiles \
  -q '.headRefOid + " " + .baseRefName + " " + .baseRefOid + " " + (.changedFiles // 0 | tostring)' \
  2>"$tmp/view.err")"; then
  fail review-read-failed "could not read the PR's head and base: $(first_line "$tmp/view.err")"
fi
read -r head base base_oid changed_files <<<"$view"
if [[ -z "$head" || -z "$base" || -z "$base_oid" ]]; then
  fail review-read-failed "the PR's head, base, or base commit is empty"
fi
# A caller that names the revision it read gets a verdict about that revision or
# none: the head GitHub reports now is a different one, so the caller re-reads
# rather than pairing its row with a verdict on content it never saw.
if [[ -n "$expected_head" && "$head" != "$expected_head" ]]; then
  fail review-read-failed "the PR's head is $head, not the expected $expected_head; re-read the pull request and re-run"
fi
base_commit=""
comparison_root=""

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
if ! listed_files="$(jq '[.[][]] | length' "$tmp/file-pages" 2>"$tmp/changed.err")"; then
  fail review-read-failed "could not read the PR's changed files: $(first_line "$tmp/changed.err")"
fi
if [[ "$listed_files" -lt "$changed_files" ]]; then
  fail review-read-failed "GitHub listed $listed_files of the PR's $changed_files changed files, so the trivial and high-risk clauses cannot be decided from this list"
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
if ! gh api "repos/{owner}/{repo}/issues/$pr/comments" --paginate --slurp \
  >"$tmp/comment-pages" 2>"$tmp/comments.err"; then
  fail review-read-failed "could not read the PR's issue comments: $(first_line "$tmp/comments.err")"
fi
if ! jq '[.[][]]' "$tmp/comment-pages" >"$tmp/comments.json" 2>"$tmp/comments.err"; then
  fail review-read-failed "could not read the PR's issue comments: $(first_line "$tmp/comments.err")"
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
  def source:
    if (record) != null and (is_bot | not) then record
    elif .user.login == "coderabbitai[bot]" then
      if (((.body // "") | test("\\S")) or (.state // "") == "APPROVED") then "coderabbit" else "none" end
    elif .user.login == "greptile-apps[bot]" then "greptile"
    elif (.user.login // "") != "" and (.user.login // "") != $runner and (is_bot | not) then "human"
    else "none" end;
  .[] | [source, (.commit_id // ""), (.user.login // "")] | @tsv
' "$tmp/reviews.json" >"$tmp/sources" 2>"$tmp/sources.err"; then
  fail review-read-failed "could not classify the PR's reviews: $(first_line "$tmp/sources.err")"
fi
if ! jq -r '
  def summary_commit:
    (.body // "") as $body
    | select($body | test("summarize by coderabbit\\.ai"))
    | select(($body | test("rate limited by coderabbit\\.ai|skip review by coderabbit\\.ai")) | not)
    | (try ($body | capture("<!--\\s*final_review_risk_coverage:\\s*(?<coverage>\\{[^}]*\\})\\s*-->").coverage | fromjson) catch null) as $coverage
    | select($coverage != null and ($coverage.kind // "") == "reviewed")
    | ($coverage.coveredCommitId // "") as $sha
    | select($sha | test("^[0-9a-f]{40}$"))
    | $sha;
  .[] | select((.user.login // "") == "coderabbitai[bot]")
  | summary_commit as $sha
  | ["coderabbit", $sha, "coderabbitai[bot]"] | @tsv
' "$tmp/comments.json" >"$tmp/comment-sources" 2>"$tmp/sources.err"; then
  fail review-read-failed "could not classify the PR's issue comments: $(first_line "$tmp/sources.err")"
fi
cat "$tmp/comment-sources" >>"$tmp/sources"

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
hosted_commit=""
unresolvable=""
unresolvable_reason=""
unreadable=""
unreadable_reason=""
reviewed=0
while IFS=$'\t' read -r source sha login; do
  [[ "$source" == "none" ]] && continue
  # The two hosted bots are matched by login; any other author has to hold write
  # permission, or its review and its marker are a claim by an account that could
  # not have made the change: membership and outside-collaborator status can be
  # read-only.
  case "$login" in
    coderabbitai\[bot\] | greptile-apps\[bot\]) ;;
    *)
      permission="$(permission_of "$login")" && permission_status=0 || permission_status=$?
      if [[ "$permission_status" -ne 0 ]]; then
        if [[ -z "$unreadable" ]]; then
          unreadable="$sha"
          unreadable_reason="could not read the permission of $login: $(first_line "$tmp/permission.err")"
        fi
        continue
      fi
      case "$permission" in
        write | maintain | admin) ;;
        *) continue ;;
      esac
      ;;
  esac
  reviewed=$((reviewed + 1))
  if [[ "$sha" == "$head" ]] || review_at_content "$sha"; then
    if [[ -z "$counting_source" ]]; then
      counting_source="$source"
      counting_commit="$sha"
    fi
    if [[ -z "$hosted_source" && "$source" =~ ^(coderabbit|greptile|human)$ ]]; then
      hosted_source="$source"
      hosted_commit="$sha"
    fi
  else
    status=$?
    case "$status" in
      2)
        if [[ -z "$unresolvable" ]]; then
          unresolvable="$sha"
          unresolvable_reason="$(first_line "$tmp/fetch.err")"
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
    fail review-not-at-head "the review at $unresolvable cannot be resolved locally and could not be fetched: $unresolvable_reason; request a review of the current head"
  fi
  if [[ "$reviewed" -gt 0 ]]; then
    fail review-not-at-head "a review exists but not at the content of the current head ($head); request a review of the current head"
  fi
  fail no-review "request a review: add the review-ready label or comment @coderabbitai review (fall back to @greptileai when rate-limited), or post a delegated review record"
fi

# Unresolved threads still carry findings the review raised; the snapshot script
# pages them to completion and refuses a truncated read, so a zero here means
# none, never a partial read that looked empty. The state script reads the GATE
# column for a named PR by running this gate, so it is told to skip it here:
# this gate needs only the thread count, and the nested run would read the same
# snapshot again.
if ! review_state="$("$repo_root/scripts/pr-review-state.sh" "$pr" --no-gate 2>"$tmp/state.err")"; then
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
reporting_commit="$counting_commit"
if [[ -n "$hosted_source" ]]; then
  reporting_source="$hosted_source"
  reporting_commit="$hosted_commit"
fi

if [[ "$reporting_commit" == "$head" ]]; then
  pass "review at head from $reporting_source"
fi
pass "review at content from $reporting_source"
