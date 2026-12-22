#!/usr/bin/env bash
#
# pr-review-state.sh - one complete, file-backed snapshot of a pull request's
# review state, so a briefing never comes from a truncated terminal table.
#
# Usage:
#   pr-review-state.sh <PR>... [--attention] [--no-gate]
#   pr-review-state.sh --mine [--attention]
#   pr-review-state.sh --search <QUERY> [--attention]
#
# Snapshot mode prints a compact table (PR, head, GitHub's review decision, the
# review gate's verdict, merge state, checks, latest CodeRabbit review-body
# summary, unresolved-thread count, queue position/state, and stack) and writes
# the full JSON snapshot to a temporary file, then prints that path. The JSON
# carries every unresolved review thread (id, path, line, title, author), every
# check with its derived bucket, and `review_body`: the latest non-empty
# CodeRabbit review body or reviewed summary issue comment (at-head review
# first, then at-head summary, then older review, then older summary) with its
# full text, parsed `findings` and `failed_pre_merge_checks`, and `at_head`
# (whether the review's covered commit is the snapshot head). A review object
# parses its prompt block, falling back to rendered failed pre-merge check rows;
# a summary comment parses its Architecture findings and Retained concerns
# bullets and rendered failed pre-merge check rows.
#
# The two review columns answer different questions. DECISION is GitHub's own
# `reviewDecision`, which this repository leaves NONE: CodeRabbit is advisory and
# no approval rule applies, so it says nothing about whether the review gate
# passes. GATE is what scripts/pr-review-gate.sh reports - the clause that decides
# whether the PR may be enqueued - and it is read for the named PRs only, because
# it costs a gate run per PR and a discovery query would turn a briefing into one.
# The gate is asked about the head the row's metadata reports, so its verdict
# certifies that revision; a push between the two reads re-reads the whole row
# (bounded) rather than printing one revision beside another's verdict.
# A discovered row shows `-`; `--no-gate` asks for the same for named PRs, and is
# what the gate itself passes when it reads this script's snapshot.
#
# The snapshot's reads go through `gh api graphql`: the pull request metadata
# (with its latest 50 reviews), the statusCheckRollup contexts, older review
# history pages when the latest 50 hold no non-empty CodeRabbit body, and the
# reviewThreads pages, plus the issue comments through `gh api` because a
# CodeRabbit summary is edited in place there when no review object carries it;
# the cheap head re-read in `pr_head` uses `gh pr view`. The checks and thread
# connections page to completion, and the review history pages backward until a
# non-empty CodeRabbit body is found or no earlier page remains; a failed page
# read or aggregation aborts the run rather than producing a shorter snapshot. A
# PR with no checks has an empty rollup and a PR with no threads has an empty
# connection, so neither is a read failure.
#
# The `checks` array is GitHub's full statusCheckRollup set with one of the
# buckets pass, skipping, pending, fail, or unknown. It does not classify
# checks as required or advisory; `scripts/enqueue-pr.sh` is the merge
# preflight that reads the ruleset's required checks.
#
# The PRs to snapshot come from explicit numbers, from --mine (`gh pr list
# --author @me --state open`), or from --search <QUERY> (`gh pr list --search
# <QUERY> --state open`). Numbers and a discovery flag are mutually exclusive,
# as are --mine and --search. Discovered numbers are sorted and deduped, and a
# discovery that reaches the list limit is refused rather than truncated.
#
# --attention prints only the rows that need action: a check whose bucket is
# neither pass nor skipping, a review decision other than APPROVED or NONE (NONE
# is this repository's resting state, not a signal), a merge state of DIRTY,
# BLOCKED, or CONFLICTING, an unresolved thread, a review body with a finding or
# failed pre-merge check, a merge-queue entry that is UNMERGEABLE, or a GATE
# verdict of `fail` or `error` (a gate that printed no verdict says nothing
# about the PR). It ends the table with
# `attention: <n> of <m> pull requests` and filters the table only, so the JSON
# snapshot always carries every requested PR.
#
# Thread replies and resolution live in pr-review-resolve.sh.
#
# Exit status: 0 on success, 1 when a read fails, a page is malformed, a page
# aggregation fails, or a discovery hits its limit, 2 on a usage error
# (including mixing numbers with a discovery flag, --search without a query, and
# a discovery that resolves no PR).

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
discovery_limit=1000
# How many times a row is re-read when a push moves the head under the gate: the
# printed row has to name one revision with its own verdict.
row_attempts=3
# The review gate the GATE column reports. It is a sibling script, overridable so
# a test can drive its verdicts without a GitHub read or a checkout.
PR_REVIEW_STATE_GATE="${PR_REVIEW_STATE_GATE:-$script_dir/pr-review-gate.sh}"
# The author login CodeRabbit posts its review summaries under.
coderabbit_author='^coderabbitai(\[bot\])?$'

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'pr-review-state: %s\n' "$1" >&2
  usage >&2
  exit 2
}

print_snapshot() {
  local meta_file="$1" checks_file="$2" threads_file="$3" comments_file="$4" out="$5" gate="$6"
  # shellcheck disable=SC2016 # jq variables, not shell expansions.
  jq -n -L "$script_dir" \
    --arg gate "$gate" \
    --arg coderabbit_author "$coderabbit_author" \
    --slurpfile meta "$meta_file" \
    --slurpfile checks "$checks_file" \
    --slurpfile threads "$threads_file" \
    --slurpfile comments "$comments_file" '
    include "coderabbit-summary";
    def bucket:
      if .__typename == "CheckRun" then
        if .status != "COMPLETED" then "pending"
        elif .conclusion == "SUCCESS" then "pass"
        elif (.conclusion == "SKIPPED" or .conclusion == "NEUTRAL") then "skipping"
        elif (.conclusion == "FAILURE" or .conclusion == "CANCELLED" or .conclusion == "TIMED_OUT"
              or .conclusion == "ACTION_REQUIRED" or .conclusion == "STARTUP_FAILURE" or .conclusion == "STALE")
          then "fail"
        else "unknown" end
      elif .__typename == "StatusContext" then
        if .state == "SUCCESS" then "pass"
        elif (.state == "PENDING" or .state == "EXPECTED") then "pending"
        elif (.state == "FAILURE" or .state == "ERROR") then "fail"
        else "unknown" end
      else "unknown" end;

    def trim: gsub("^\\s+|\\s+$"; "");
    def section_heading:
      test("^[[:space:]]*#+[[:space:]]") or test("^---")
      or test("^[A-Za-z][^:]*:[[:space:]]*$");
    def prompt_block($body):
      ($body | split("\n")) as $lines
      | ([range(0; $lines | length) | select($lines[.] | contains("Prompt to fix all issues"))] | .[0]) as $index
      | if $index == null then "" else
          (($lines[($index + 1):] | join("\n") | split("```")) | .[1] // "" | trim)
        end;
    def prompt_findings($prompt):
      reduce ($prompt | split("\n")[]) as $line (
        {in_findings: false, current: null, findings: []};
        if ($line | test("^[A-Za-z][^:]* (findings|comments):\\s*$"; "i")) then
          .in_findings = true
        elif (.in_findings and ($line | test("^Review comments at "; "i"))) then
          .findings = (if .current != null then .findings + [.current] else .findings end)
          | .current = null
        elif (.in_findings and ($line | section_heading)) then
          .in_findings = false
          | (if .current != null then .findings += [.current] | .current = null else . end)
        elif (.in_findings and ($line | test("^- "))) then
          .findings = (if .current != null then .findings + [.current] else .findings end)
          | .current = ($line | sub("^- "; ""))
        elif (.in_findings and (.current != null) and (($line | trim) != "")) then
          .current = (.current + " " + ($line | trim))
        else .
        end
      ) | if .current != null then .findings + [.current] else .findings end;
    def summary_findings($body):
      reduce ($body | split("\n")[]) as $line (
        {inside: false, current: null, findings: []};
        if ($line | test("^\\*\\*(Architecture findings|Retained concerns)\\*\\*[[:space:]]*$")) then
          .inside = true
        elif (.inside and ((($line | trim) == "") or ($line | test("^(\\*\\*|<)")))) then
          .findings = (if .current != null then .findings + [.current] else .findings end)
          | .current = null
          | .inside = false
        elif (.inside and ($line | test("^[[:space:]]*- "))) then
          .findings = (if .current != null then .findings + [.current] else .findings end)
          | .current = ($line | sub("^[[:space:]]*- "; "") | trim)
        elif (.inside and (.current != null)) then
          .current = (.current + " " + ($line | trim))
        else .
        end
      ) | if .current != null then .findings + [.current] else .findings end;
    def failed_pre_merge_checks($body; $prompt):
      (reduce ($prompt | split("\n")[]) as $line (
        {inside: false, checks: []};
        if ($line | test("^Failed pre-merge checks:\\s*$"; "i")) then
          .inside = true
        elif (.inside and ($line | section_heading)) then
          .inside = false
        elif (.inside and ($line | test("^-\\s*[^:\\n]+:"))) then
          .checks += [($line | capture("^-\\s*(?<name>[^:\\n]+):").name | trim)]
        else .
        end
      ) | .checks) as $from_prompt
      | if ($from_prompt | length) > 0 then $from_prompt else
          [ $body | split("\n")[]
            | select(test("pre-merge-checks-(warning|failed)"))
            | if test("^[[:space:]]*\\|") then
                if test("pre-merge-checks-(warning|failed)[^)]*\\)&nbsp;") then
                  capture("pre-merge-checks-(?:warning|failed)[^)]*\\)&nbsp;(?<name>[^|]+?)[[:space:]]*\\|").name
                else
                  capture("^[[:space:]]*\\|(?<name>[^|]+)\\|").name
                end
              else
                capture("<strong>(?<name>[^<]+)</strong>").name
              end
            | gsub("<[^>]*>"; "") | trim ]
        end;
    def coderabbit_summary_comment:
      (.user.login // "") as $login
      | (.body // "") as $body
      | select($login | test($coderabbit_author))
      | ($body | coderabbit_summary_commit) as $commit
      | select($commit != null)
      | {
          author: $login,
          state: "COMMENTED",
          commit_id: $commit,
          submitted_at: (.updated_at // .created_at // ""),
          body: $body,
          from_review: false
        };
    def review_body($pr; $comments):
      ( (($pr.reviews.nodes // [])
          | map(select((.author.login // "") | test($coderabbit_author)))
          | map(select((.body // "") | test("\\S")))
          | map({
              author: (.author.login // ""),
              state: (.state // ""),
              commit_id: (.commit.oid // ""),
              submitted_at: (.submittedAt // ""),
              body: (.body // ""),
              from_review: true
            }))
        + (($comments // [])
          | map(coderabbit_summary_comment))
      ) as $candidates
      | ($pr.headRefOid // "") as $target
      | (([$candidates[] | select(.commit_id == $target and .from_review)] | sort_by(.submitted_at // "") | last)
        // ([$candidates[] | select(.commit_id == $target)] | sort_by(.submitted_at // "") | last)
        // ([$candidates[] | select(.from_review)] | sort_by(.submitted_at // "") | last)
        // ($candidates | sort_by(.submitted_at // "") | last))
      | if . == null then null else
          . as $review
          | ($review.body // "") as $body
          | (prompt_block($body)) as $prompt
          | (prompt_findings($prompt)) as $prompt_findings
          | {
              author: $review.author,
              state: $review.state,
              commit_id: $review.commit_id,
              submitted_at: $review.submitted_at,
              at_head: ($review.commit_id == ($pr.headRefOid // "")),
              body: $body,
              findings: (if ($prompt_findings | length) > 0 then $prompt_findings
                         elif ($review.from_review | not) then summary_findings($body)
                         else [] end),
              failed_pre_merge_checks: failed_pre_merge_checks($body; $prompt)
            }
        end;

    ($meta[0].data.repository.pullRequest) as $pr
    | ($checks[0].nodes // []) as $checks
    | ($threads[0].nodes // []) as $threads
    | ($comments[0] // []) as $comments
    | {
        number: $pr.number,
        title: $pr.title,
        state: $pr.state,
        headRefOid: $pr.headRefOid,
        reviewDecision: ($pr.reviewDecision // "NONE"),
        gate: (if $gate == "" then null else $gate end),
        mergeable: $pr.mergeable,
        mergeStateStatus: $pr.mergeStateStatus,
        merge_state: (if $pr.mergeable == "CONFLICTING" then "CONFLICTING"
                      else ($pr.mergeStateStatus // $pr.mergeable // "UNKNOWN") end),
        baseRefName: $pr.baseRefName,
        headRefName: $pr.headRefName,
        checks: [ $checks[] | . as $check
                  | {name: ($check.name // $check.context // "?"), bucket: ($check | bucket)} ],
        review_body: review_body($pr; $comments),
        unresolved_thread_count: ([$threads[] | select(.isResolved == false)] | length),
        unresolved_threads: [ $threads[]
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
                               } ],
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
  local pr="$1" meta_file="$2" checks_file="$3" threads_file="$4" comments_file="$5"
  local page=0 page_file cursor has_next page_files=()
  local checks_page checks_cursor="" checks_has_next checks_pages=() checks_error_file
  checks_error_file="$(dirname "$checks_file")/checks-error-$pr.txt"

  # shellcheck disable=SC2016 # GraphQL variables `$owner`, not shell expansions.
  local meta_query='query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){number title state headRefOid reviewDecision mergeable mergeStateStatus baseRefName headRefName isInMergeQueue mergeQueueEntry{position state} stack{number size} stackEntry{position} reviews(last:50){pageInfo{hasPreviousPage startCursor} nodes{author{login} state body commit{oid} submittedAt}}}}}'
  # shellcheck disable=SC2016 # GraphQL variables `$owner`, not shell expansions.
  local checks_query='query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){statusCheckRollup{contexts(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{__typename ... on CheckRun{name status conclusion} ... on StatusContext{context state}}}}}}}'
  # shellcheck disable=SC2016 # GraphQL variables `$owner`, not shell expansions.
  local thread_query='query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){reviewThreads(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{id isResolved path line comments(first:1){nodes{author{login} body}}}}}}}'

  if ! gh api graphql -F owner='{owner}' -F name='{repo}' -F n="$pr" \
    -f query="$meta_query" >"$meta_file"; then
    printf 'pr-review-state: PR #%s: could not read its metadata\n' "$pr" >&2
    return 1
  fi

  local reviews_file reviews_query reviews_page reviews_source reviews_cursor reviews_has_prev
  local reviews_page_index=0
  reviews_file="$(dirname "$meta_file")/reviews-$pr.json"
  if ! jq '.data.repository.pullRequest.reviews.nodes // []' "$meta_file" >"$reviews_file"; then
    printf 'pr-review-state: PR #%s: could not read its reviews\n' "$pr" >&2
    return 1
  fi
  # shellcheck disable=SC2016 # GraphQL variable `$cursor`, not a shell expansion.
  reviews_query='query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){reviews(last:50,before:$cursor){pageInfo{hasPreviousPage startCursor} nodes{author{login} state body commit{oid} submittedAt}}}}}'
  reviews_source="$meta_file"
  if ! reviews_has_prev="$(jq -r '.data.repository.pullRequest.reviews.pageInfo.hasPreviousPage // false' "$meta_file")"; then
    printf 'pr-review-state: PR #%s: could not read whether reviews have another page; refusing an incomplete snapshot\n' "$pr" >&2
    return 1
  fi
  while [[ "$reviews_has_prev" == "true" ]]; do
    if jq -e --arg coderabbit_author "$coderabbit_author" \
      'any(.[]; ((.author.login // "") | test($coderabbit_author)) and ((.body // "") | test("\\S")))' \
      "$reviews_file" >/dev/null 2>&1; then
      break
    fi
    if ! reviews_cursor="$(jq -r '.data.repository.pullRequest.reviews.pageInfo.startCursor // ""' "$reviews_source")"; then
      printf 'pr-review-state: PR #%s: could not read the reviews cursor; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    if [[ -z "$reviews_cursor" ]]; then
      printf 'pr-review-state: PR #%s: reviews report another page but no startCursor; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    reviews_page="$(dirname "$meta_file")/reviews-$pr.page.$reviews_page_index.json"
    if ! gh api graphql -F owner='{owner}' -F name='{repo}' -F n="$pr" \
      -f query="$reviews_query" -f cursor="$reviews_cursor" >"$reviews_page"; then
      printf 'pr-review-state: PR #%s: could not read its older reviews\n' "$pr" >&2
      return 1
    fi
    if ! jq -s '(.[1].data.repository.pullRequest.reviews.nodes // []) + .[0]' "$reviews_file" "$reviews_page" >"$reviews_file.next"; then
      printf 'pr-review-state: PR #%s: could not aggregate its review pages; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    mv "$reviews_file.next" "$reviews_file"
    if ! reviews_has_prev="$(jq -r '.data.repository.pullRequest.reviews.pageInfo.hasPreviousPage // false' "$reviews_page")"; then
      printf 'pr-review-state: PR #%s: could not read whether reviews have another page; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    reviews_source="$reviews_page"
    reviews_page_index=$((reviews_page_index + 1))
    if [[ "$reviews_page_index" -ge 1000 ]]; then
      printf 'pr-review-state: PR #%s: reviews did not finish after 1000 pages; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
  done
  if [[ "$reviews_page_index" -gt 0 ]]; then
    if ! jq --slurpfile reviews "$reviews_file" \
      '.data.repository.pullRequest.reviews.nodes = $reviews[0]' "$meta_file" >"$meta_file.next"; then
      printf 'pr-review-state: PR #%s: could not attach its older reviews; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    mv "$meta_file.next" "$meta_file"
  fi

  local comments_pages comments_error_file
  comments_pages="$(dirname "$meta_file")/comments-$pr.pages.json"
  comments_error_file="$(dirname "$meta_file")/comments-$pr.err"
  if ! gh api "repos/{owner}/{repo}/issues/$pr/comments" --paginate --slurp \
    >"$comments_pages" 2>"$comments_error_file"; then
    local comments_error=""
    IFS= read -r comments_error <"$comments_error_file"
    printf 'pr-review-state: PR #%s: could not read its issue comments: %s\n' \
      "$pr" "${comments_error:-gh api failed}" >&2
    return 1
  fi
  if ! jq '[.[][]]' "$comments_pages" >"$comments_file" 2>"$comments_error_file"; then
    local comments_parse_error=""
    IFS= read -r comments_parse_error <"$comments_error_file"
    printf 'pr-review-state: PR #%s: could not read its issue comments: %s\n' \
      "$pr" "${comments_parse_error:-invalid JSON}" >&2
    return 1
  fi

  while :; do
    checks_page="$checks_file.page.$page"
    local checks_args=(-F owner='{owner}' -F name='{repo}' -F n="$pr" -f query="$checks_query")
    [[ -n "$checks_cursor" ]] && checks_args+=(-f cursor="$checks_cursor")
    if ! gh api graphql "${checks_args[@]}" >"$checks_page" 2>"$checks_error_file"; then
      local checks_error=""
      IFS= read -r checks_error <"$checks_error_file"
      printf 'pr-review-state: PR #%s: could not read its checks: %s\n' \
        "$pr" "${checks_error:-gh api graphql failed}" >&2
      return 1
    fi
    checks_pages+=("$checks_page")
    # `snapshot_pr` runs in an OR-list, which disables errexit inside it, so a
    # failed read must be propagated here or an empty value would read as the
    # last page and the snapshot would silently carry only the pages fetched.
    if ! checks_has_next="$(jq -r '.data.repository.pullRequest.statusCheckRollup.contexts.pageInfo.hasNextPage // false' "$checks_page")"; then
      printf 'pr-review-state: PR #%s: could not read whether statusCheckRollup has another page; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    [[ "$checks_has_next" == "true" ]] || break
    if ! checks_cursor="$(jq -r '.data.repository.pullRequest.statusCheckRollup.contexts.pageInfo.endCursor // ""' "$checks_page")"; then
      printf 'pr-review-state: PR #%s: could not read the statusCheckRollup cursor; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    if [[ -z "$checks_cursor" ]]; then
      printf 'pr-review-state: PR #%s: statusCheckRollup reports another page but no endCursor; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
    page=$((page + 1))
    if [[ "$page" -ge 1000 ]]; then
      printf 'pr-review-state: PR #%s: statusCheckRollup did not finish after 1000 pages; refusing an incomplete snapshot\n' "$pr" >&2
      return 1
    fi
  done

  # The caller runs this function as `snapshot_pr … || exit 1`, which switches
  # errexit off inside it, so a failing aggregation would otherwise leave an
  # empty file that reads as no checks. Propagate it explicitly.
  if ! jq -s '{nodes: [.[] | ((.data.repository.pullRequest.statusCheckRollup.contexts.nodes) // []) | .[]]}' \
    "${checks_pages[@]}" >"$checks_file"; then
    printf 'pr-review-state: PR #%s: could not aggregate its check pages; refusing an incomplete snapshot\n' "$pr" >&2
    return 1
  fi

  page=0
  cursor=""
  page_files=()
  while :; do
    page_file="$threads_file.page.$page"
    local thread_args=(-F owner='{owner}' -F name='{repo}' -F n="$pr" -f query="$thread_query")
    [[ -n "$cursor" ]] && thread_args+=(-f cursor="$cursor")
    if ! gh api graphql "${thread_args[@]}" >"$page_file"; then
      printf 'pr-review-state: PR #%s: could not read its review threads\n' "$pr" >&2
      return 1
    fi
    page_files+=("$page_file")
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

  if ! jq -s '{nodes: [.[] | ((.data.repository.pullRequest.reviewThreads.nodes) // []) | .[]]}' \
    "${page_files[@]}" >"$threads_file"; then
    printf 'pr-review-state: PR #%s: could not aggregate its review-thread pages; refusing an incomplete snapshot\n' "$pr" >&2
    return 1
  fi
}

# gate_verdict prints the GATE cell for pr at the head the snapshot read: the
# gate's verdict as `pass(<reason>)` or `fail(<clause>)`, or `error` when it
# printed neither or when there is no head to ask about. Asking about that head
# makes the verdict certify the revision the row prints; a head the gate no
# longer sees refuses as `fail(review-read-failed)`, which the caller answers by
# re-reading the row. The split is bash's rather than sed's: a BSD sed reads a
# BRE alternation differently, and the first line is read on its own so no
# producer feeds a reader that exits early.
gate_verdict() {
  local pr="$1" head="$2" output="" line="" rest="" verdict=""
  if [[ -z "$head" ]]; then
    printf 'error'
    return 0
  fi
  output="$("$PR_REVIEW_STATE_GATE" "$pr" "$head" 2>/dev/null)" || true
  line="$(head -n 1 <<<"$output")"
  rest="${line#"review-gate: PR #$pr: "}"
  case "$rest" in
    "pass ("*")") verdict="pass(${rest#* (}" ;;
    "fail ("*")") verdict="fail(${rest#* (}" ;;
  esac
  printf '%s' "${verdict:-error}"
}

# pr_head prints the head GitHub reports for pr: the cheap read that tells a gate
# refusal caused by a push apart from one that would refuse again.
pr_head() {
  gh pr view "$1" --json headRefOid -q .headRefOid 2>/dev/null
}

snapshot() {
  local attention="$1" computing_gate="$2" pr
  shift 2
  for pr in "$@"; do
    if [[ ! "$pr" =~ ^[1-9][0-9]*$ ]]; then
      usage_error "expected a pull request number: $pr"
    fi
  done

  local snapshot_dir object_dir snapshot object_files=()
  snapshot_dir="$(mktemp -d "${TMPDIR:-/tmp}/pr-review-state.XXXXXX")"
  object_dir="$snapshot_dir/objects"
  mkdir -p "$object_dir"
  snapshot="$snapshot_dir/snapshot.json"

  local meta_file checks_file threads_file comments_file object_file verdict head current_head attempt
  for pr in "$@"; do
    meta_file="$snapshot_dir/meta-$pr.json"
    checks_file="$snapshot_dir/checks-$pr.json"
    threads_file="$snapshot_dir/threads-$pr.json"
    comments_file="$snapshot_dir/comments-$pr.json"
    object_file="$object_dir/$pr.json"
    # A gate refusal that names a read failure is worth one more read when the
    # head moved under it: the verdict then describes a revision the row does not
    # print. A refusal with another cause (no checkout, a merge driver, an
    # unreadable permission) refuses again, so the row keeps its first verdict
    # instead of paying for the whole snapshot twice. The attempts are bounded so
    # a head that keeps moving cannot stall a briefing.
    for ((attempt = 1; attempt <= row_attempts; attempt++)); do
      snapshot_pr "$pr" "$meta_file" "$checks_file" "$threads_file" "$comments_file" || exit 1
      if ! head="$(jq -r '.data.repository.pullRequest.headRefOid // ""' "$meta_file")"; then
        printf 'pr-review-state: PR #%s: could not read the head its metadata reports\n' "$pr" >&2
        exit 1
      fi
      verdict=""
      if [[ "$computing_gate" -eq 1 ]]; then
        verdict="$(gate_verdict "$pr" "$head")"
      fi
      if [[ "$verdict" != "fail(review-read-failed)" ]]; then
        break
      fi
      if ! current_head="$(pr_head "$pr")" || [[ "$current_head" == "$head" ]]; then
        break
      fi
    done
    print_snapshot "$meta_file" "$checks_file" "$threads_file" "$comments_file" "$object_file" "$verdict"
    object_files+=("$object_file")
  done

  jq -s --arg generated_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    '{generated_at: $generated_at, pulls: .}' "${object_files[@]}" >"$snapshot"

  print_table "$snapshot" "$attention"
  printf 'snapshot: %s\n' "$snapshot"
}

print_table() {
  local snapshot="$1" attention="$2"
  jq -r --argjson attention "$attention" -f "$script_dir/pr-review-state.jq" "$snapshot"
}

# discover_pull_requests prints the numbers `gh pr list` reports for the given
# arguments, ascending and deduped. A discovery that finds nothing is empty, not
# an error; a discovery that reaches the limit is an error, because the list
# would be silently shorter than the open set.
discover_pull_requests() {
  local listed count numbers
  if ! listed="$(gh pr list "$@" --state open --limit "$discovery_limit" --json number)"; then
    printf 'pr-review-state: gh pr list %s failed\n' "$*" >&2
    return 1
  fi
  if ! count="$(jq 'length' <<<"${listed:-[]}")"; then
    printf 'pr-review-state: could not read the gh pr list response\n' >&2
    return 1
  fi
  if [[ "$count" -ge "$discovery_limit" ]]; then
    printf 'pr-review-state: gh pr list %s returned %s pull requests, the discovery limit; refusing a possibly truncated set (pass explicit numbers instead)\n' \
      "$*" "$count" >&2
    return 1
  fi
  if ! numbers="$(jq -r '.[].number | tostring' <<<"${listed:-[]}" | sort -n -u)"; then
    printf 'pr-review-state: could not read the PR numbers from gh pr list %s\n' "$*" >&2
    return 1
  fi
  printf '%s\n' "$numbers"
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if ! command -v jq >/dev/null 2>&1; then
  printf 'pr-review-state: jq is required\n' >&2
  exit 1
fi

attention=0
mine=0
no_gate=0
search_query=""
pr_numbers=()
while [[ $# -ge 1 ]]; do
  case "$1" in
    --attention)
      attention=1
      shift
      ;;
    --no-gate)
      [[ "$no_gate" -eq 0 ]] || usage_error "--no-gate given more than once"
      no_gate=1
      shift
      ;;
    --mine)
      [[ "$mine" -eq 0 ]] || usage_error "--mine given more than once"
      mine=1
      shift
      ;;
    --search)
      [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || usage_error "--search needs a query"
      [[ -z "$search_query" ]] || usage_error "--search given more than once"
      search_query="$2"
      shift 2
      ;;
    *)
      if [[ ! "$1" =~ ^[1-9][0-9]*$ ]]; then
        usage_error "expected a pull request number or a discovery flag, got: $1"
      fi
      pr_numbers+=("$1")
      shift
      ;;
  esac
done

if [[ "$mine" -eq 1 && -n "$search_query" ]]; then
  usage_error "--mine and --search are mutually exclusive"
fi

discovering=0
[[ "$mine" -eq 1 || -n "$search_query" ]] && discovering=1

# The GATE column costs a gate run per PR, so it is read only for the PRs the
# user named; a discovery query would multiply the price of a briefing.
computing_gate=1
[[ "$discovering" -eq 1 || "$no_gate" -eq 1 ]] && computing_gate=0

if [[ "$discovering" -eq 1 && ${#pr_numbers[@]} -gt 0 ]]; then
  usage_error "pull request numbers are not allowed with --mine or --search"
fi
if [[ "$discovering" -eq 0 && ${#pr_numbers[@]} -eq 0 ]]; then
  usage >&2
  exit 2
fi

if [[ "$discovering" -eq 1 ]]; then
  if [[ "$mine" -eq 1 ]]; then
    discovery_args=(--author @me)
  else
    discovery_args=(--search "$search_query")
  fi
  if ! discovered="$(discover_pull_requests "${discovery_args[@]}")"; then
    exit 1
  fi
  pr_numbers=()
  while IFS= read -r line; do
    [[ -n "$line" ]] && pr_numbers+=("$line")
  done <<<"$discovered"
  if [[ ${#pr_numbers[@]} -eq 0 ]]; then
    printf 'pr-review-state: no pull requests found for gh pr list %s\n' "${discovery_args[*]}" >&2
    usage >&2
    exit 2
  fi
fi

snapshot "$attention" "$computing_gate" "${pr_numbers[@]}"
