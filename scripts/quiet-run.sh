#!/usr/bin/env bash
#
# quiet-run.sh - run one command, reporting only a summary line on success.
#
# Usage:
#   quiet-run.sh <label> <command> [args...]
#
# Without VERBOSE=1, the command's stdout+stderr are captured to a temp file.
# A zero exit prints `PASS <label> <n>s`; a non-zero exit prints
# `FAIL <label> <n>s`, replays the captured output, and exits with the
# command's status. VERBOSE=1 streams the command directly with no wrapper
# line. See .operator-shared/specs/ci/quality-gates.md.

set -euo pipefail

if [[ $# -lt 2 ]]; then
  printf 'usage: %s <label> <command> [args...]\n' "$(basename "$0")" >&2
  exit 2
fi

label="$1"
shift

if [[ "${VERBOSE:-0}" == 1 ]]; then
  exec "$@"
fi

log="$(mktemp "${TMPDIR:-/tmp}/quiet-run.XXXXXX")"
trap 'rm -f "$log"' EXIT

started=$SECONDS
status=0
"$@" >"$log" 2>&1 || status=$?
elapsed=$((SECONDS - started))

# Summary and replay are best-effort: a closed stdout must not replace the
# wrapped command's status.
if [[ "$status" -eq 0 ]]; then
  printf 'PASS %s %ss\n' "$label" "$elapsed" || :
else
  printf 'FAIL %s %ss\n' "$label" "$elapsed" || :
  cat "$log" || :
fi
exit "$status"
