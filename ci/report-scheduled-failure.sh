#!/usr/bin/env bash
# Report a failed scheduled workflow run on the workflow's tracking issue: comment
# on the open one, or open it when there is none. Called by
# .github/workflows/scheduled-failure.yml, which serializes runs per workflow.
#
# Environment: WORKFLOW_NAME, RUN_ID, RUN_ATTEMPT, RUN_URL, HEAD_SHA, GH_REPO
# (owner/name), and GH_TOKEN for gh.

set -euo pipefail

: "${WORKFLOW_NAME:?}" "${RUN_ID:?}" "${RUN_ATTEMPT:?}" "${RUN_URL:?}" "${HEAD_SHA:?}" "${GH_REPO:?}"

export ISSUE_TITLE="[Scheduled failure] ${WORKFLOW_NAME}"

# A failed lookup of the jobs must not lose the report itself.
if ! failed_jobs="$(gh api --paginate "repos/${GH_REPO}/actions/runs/${RUN_ID}/attempts/${RUN_ATTEMPT}/jobs" \
  --jq '.jobs[] | select(.conclusion == "failure" or .conclusion == "timed_out") | "- [\(.name)](\(.html_url))"')"; then
  failed_jobs="- the job list could not be read; see the run"
fi

body="$(mktemp "${TMPDIR:-/tmp}/scheduled-failure.XXXXXX")"
trap 'rm -f "$body"' EXIT
{
  printf 'Scheduled run of %s failed: %s/attempts/%s\n\n' "$WORKFLOW_NAME" "$RUN_URL" "$RUN_ATTEMPT"
  printf 'Commit: %s\n\n' "$HEAD_SHA"
  printf 'Failed jobs:\n\n%s\n' "${failed_jobs:-- none reported; see the run}"
} >"$body"

# Exact title and bot author: a title search tokenizes the brackets away, and an
# issue someone else opened under this title must not collect the reports. The
# list is read without search filters, so a just-created issue is not missed.
issue="$(gh issue list --state open --limit 5000 --json number,title,author \
  --jq '[.[] | select(.title == env.ISSUE_TITLE and .author.login == "app/github-actions")][0].number // empty')"

if [[ -n "$issue" ]]; then
  gh issue comment "$issue" --body-file "$body"
else
  gh issue create --title "$ISSUE_TITLE" --body-file "$body"
fi
