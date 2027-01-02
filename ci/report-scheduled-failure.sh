#!/usr/bin/env bash
# Report a failed scheduled workflow run: comment on the open issue for each
# failed/timed-out job, or open it when there is none. Falls back to the
# workflow-level issue when the job list is unreadable or has no failure row.
# Called by .github/workflows/scheduled-failure.yml, which serializes runs per
# workflow.
#
# Environment: WORKFLOW_NAME, RUN_ID, RUN_ATTEMPT, RUN_URL, HEAD_SHA, GH_REPO
# (owner/name), and GH_TOKEN for gh.

set -euo pipefail

: "${WORKFLOW_NAME:?}" "${RUN_ID:?}" "${RUN_ATTEMPT:?}" "${RUN_URL:?}" "${HEAD_SHA:?}" "${GH_REPO:?}"

body="$(mktemp "${TMPDIR:-/tmp}/scheduled-failure.XXXXXX")"
trap 'rm -f "$body"' EXIT

issue_for() { # $1 = exact issue title
  ISSUE_TITLE="$1" gh issue list --state open --limit 5000 --json number,title,author \
    --jq '[.[] | select(.title == env.ISSUE_TITLE and .author.login == "app/github-actions")][0].number // empty'
}

report_issue() { # $1 = title, $2 = body
  printf '%s\n' "$2" >"$body"
  local issue
  issue="$(issue_for "$1")"
  if [[ -n "$issue" ]]; then
    gh issue comment "$issue" --body-file "$body"
  else
    gh issue create --title "$1" --body-file "$body"
  fi
}

report_fallback() { # $1 = failed-jobs line
  report_issue "[Scheduled failure] ${WORKFLOW_NAME}" "$(printf 'Scheduled run of %s failed: %s/attempts/%s\n\nCommit: %s\n\nFailed jobs:\n\n%s' \
    "$WORKFLOW_NAME" "$RUN_URL" "$RUN_ATTEMPT" "$HEAD_SHA" "$1")"
}

if failed_jobs="$(gh api --paginate "repos/${GH_REPO}/actions/runs/${RUN_ID}/attempts/${RUN_ATTEMPT}/jobs" \
  --jq '.jobs[] | select(.conclusion == "failure" or .conclusion == "timed_out") | [.name, .html_url] | @tsv')"; then
  reported=0
  while IFS=$'\t' read -r job_name job_url; do
    [[ -n "$job_name" ]] || continue
    report_issue "[Scheduled failure] ${WORKFLOW_NAME}: ${job_name}" "$(printf 'Scheduled run of %s failed: %s/attempts/%s\n\nCommit: %s\n\nFailed job: %s (%s)' \
      "$WORKFLOW_NAME" "$RUN_URL" "$RUN_ATTEMPT" "$HEAD_SHA" "$job_name" "$job_url")"
    reported=$((reported + 1))
  done <<<"$failed_jobs"
  if [[ "$reported" -eq 0 ]]; then
    report_fallback "- none reported; see the run"
  fi
else
  report_fallback "- the job list could not be read; see the run"
fi
