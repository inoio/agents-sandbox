#!/usr/bin/env bash
#
# wait-for-greptile.sh - wait for Greptile's summary comment at one head, print
# its score and findings, and write the adoption body for pr-review-record.
#
# Usage:
#   wait-for-greptile.sh <PR> <SHA> [TIMEOUT_SECONDS] [--body-file <FILE>] [--record] [--poll <SECONDS>]
#
# Greptile answers a re-request by editing its existing `<!-- greptile_summary -->`
# issue comment in place, so a new comment never appears: this polls the PR's
# issue comments for the summary posted by Greptile's bot whose footer names SHA
# and returns as soon as it is present, never matching a summary of an earlier
# head or a comment by another author. It prints the
# adoption body on stdout - the confidence score, the full 40-character reviewed
# commit, and the comment with its marker removed - and a one-line status on
# stderr. `--body-file` writes the same body to FILE. `--record` posts it through
# devtool pr-review-record as a greptile record (using a temporary body file
# when --body-file is absent).
#
# Comments are re-read every `--poll` seconds (default 20, or
# WAIT_FOR_GREPTILE_POLL_SECONDS); a failed read is retried on the next poll.
# The single deadline TIMEOUT_SECONDS (default 900) is checked between reads,
# so one synchronous `gh` read may run past it.
#
# WAIT_FOR_GREPTILE_RECORD overrides the record command, so a test drives it
# without GitHub.
#
# Exit status: 0 found (and recorded when --record is given), 1 on timeout, a
# failed read, or a failed record, 2 on a usage error.

set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
record_script="${WAIT_FOR_GREPTILE_RECORD:-}"
default_timeout=900
poll_seconds="${WAIT_FOR_GREPTILE_POLL_SECONDS:-20}"
timeout_seconds=""
body_file=""
record=0
body_tmp=""

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

usage_error() {
  printf 'wait-for-greptile: %s\n' "$1" >&2
  usage >&2
  exit 2
}

if ! command -v jq >/dev/null 2>&1; then
  printf 'wait-for-greptile: jq is required\n' >&2
  exit 1
fi

pr=""
sha=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --body-file)
      shift
      [[ $# -ge 1 ]] || usage_error "--body-file needs a file"
      body_file="$1"
      ;;
    --record)
      record=1
      ;;
    --poll)
      shift
      [[ $# -ge 1 ]] || usage_error "--poll needs a number of seconds"
      poll_seconds="$1"
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    -*)
      usage_error "unknown option $1"
      ;;
    *)
      if [[ -z "$pr" ]]; then
        pr="$1"
      elif [[ -z "$sha" ]]; then
        sha="$1"
      elif [[ -z "$timeout_seconds" ]]; then
        timeout_seconds="$1"
      else
        usage_error "unexpected argument $1"
      fi
      ;;
  esac
  shift
done

[[ -n "$pr" ]] || usage_error "expected a pull request number"
[[ "$pr" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a pull request number: $pr"
[[ -n "$sha" ]] || usage_error "expected a 40-character commit sha"
[[ "$sha" =~ ^[0-9a-fA-F]{40}$ ]] || usage_error "expected a 40-character commit sha: $sha"
sha="$(printf '%s' "$sha" | tr '[:upper:]' '[:lower:]')"
timeout_seconds="${timeout_seconds:-$default_timeout}"
[[ "$timeout_seconds" =~ ^[0-9]+$ ]] || usage_error "expected a timeout in whole seconds: $timeout_seconds"
timeout_seconds=$((10#$timeout_seconds))
[[ "$poll_seconds" =~ ^[1-9][0-9]*$ ]] || usage_error "expected a positive poll interval in seconds: $poll_seconds"

started="$(date +%s)"
summary=""
while :; do
  read_status=0
  comments="$(gh api "repos/{owner}/{repo}/issues/$pr/comments" --paginate --slurp 2>/dev/null)" || read_status=$?
  if (( read_status == 0 )); then
    if ! summary="$(printf '%s\n' "$comments" | jq -r --arg sha "$sha" '
      [.[][]?
       | select((.user.login // "") == "greptile-apps[bot]")
       | select((.body // "") | test("^\\s*<!--\\s*greptile_summary\\s*-->"))
       | select((((.body // "") | ascii_downcase) | test("last reviewed commit[^\\n]*" + $sha)))
       | {body: .body, at: ((.updated_at // .created_at) // "")}]
      | if length == 0 then empty else (max_by(.at) | .body) end
    ' 2>/dev/null)"; then
      summary=""
    fi
    if [[ -n "$summary" ]]; then
      break
    fi
  else
    printf 'wait-for-greptile: could not read the issue comments on PR #%s; retrying\n' "$pr" >&2
  fi
  elapsed=$(( $(date +%s) - started ))
  remaining=$(( timeout_seconds - elapsed ))
  if (( remaining <= 0 )); then
    printf 'wait-for-greptile: PR #%s: timed out after %ss: no Greptile summary for %s\n' \
      "$pr" "$timeout_seconds" "$sha" >&2
    exit 1
  fi
  delay="$poll_seconds"
  if (( delay > remaining )); then
    delay="$remaining"
  fi
  sleep "$delay"
done

score="$(printf '%s\n' "$summary" | jq -Rsr '
  (try (capture("Confidence Score: (?<score>[0-9]+(?:\\.[0-9]+)?/[0-9]+)") | .score) catch empty)
  // (try (capture("greptile_confidence_score:(?<score>[0-9]+(?:\\.[0-9]+)?)") | .score) catch empty)
  // "unknown"
')"
if [[ -z "$score" ]]; then
  score="unknown"
fi

body="$(printf '%s\n' "$summary" | jq -Rsr --arg sha "$sha" --arg score "$score" '
  "## Greptile review\n\n- Confidence score: \($score)\n- Reviewed commit: \($sha)\n\n"
  + sub("^\\s*<!--\\s*greptile_summary\\s*-->\\s*"; "")
')"

write_body_file() {
  local path="$1"
  if ! printf '%s\n' "$body" >"$path"; then
    printf 'wait-for-greptile: could not write body file %s\n' "$path" >&2
    exit 1
  fi
}

printf 'wait-for-greptile: PR #%s: Greptile summary for %s (confidence %s)\n' "$pr" "$sha" "$score" >&2
printf '%s\n' "$body"
if [[ -n "$body_file" ]]; then
  write_body_file "$body_file"
fi

if (( record == 1 )); then
  record_body="$body_file"
  if [[ -z "$record_body" ]]; then
    body_tmp="$(mktemp "${TMPDIR:-/tmp}/wait-for-greptile.XXXXXX")" || {
      printf 'wait-for-greptile: could not create a temporary body file\n' >&2
      exit 1
    }
    trap 'rm -f "${body_tmp:-}"' EXIT
    write_body_file "$body_tmp"
    record_body="$body_tmp"
  fi
  record_command=("${record_script:-$script_dir/devtool.sh}")
  if [[ -z "$record_script" ]]; then
    record_command+=("pr-review-record")
  fi
  if ! record_output="$("${record_command[@]}" "$pr" greptile "$sha" --body-file "$record_body" 2>&1)"; then
    printf 'wait-for-greptile: could not record the Greptile review: %s\n' "$record_output" >&2
    exit 1
  fi
  printf '%s\n' "$record_output"
fi
