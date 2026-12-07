#!/usr/bin/env bash
#
# with-msb-lock.sh - serialize msb suite runs through one lock per checkout.
#
# Usage:
#   with-msb-lock.sh [--print-lock] [--] <command> [args...]
#
# The lock lives in the git common directory, the one path every worktree of a
# checkout shares - and the one path the host's worktrees and the sandbox's
# /workspace bind mount both see. A host run and an in-sandbox run therefore
# contend on the same file instead of silently oversubscribing KVM and memory.
#
# The lock is a directory holding an `owner` and a `heartbeat` (epoch seconds).
# A run that finds it held exits 75 and names the owner; a lock whose heartbeat
# has aged past MSB_RUN_LOCK_STALE_SECONDS is taken over, so a killed run cannot
# wedge every later one.
#
# Environment:
#   MSB_RUN_LOCK                    absolute lock path override (default:
#                                   <git-common-dir>/../.msb-run.lock)
#   MSB_RUN_LOCK_STALE_SECONDS      heartbeat age after which a lock is stale
#                                   (default 600)
#   MSB_RUN_LOCK_HEARTBEAT_SECONDS  heartbeat refresh interval (default 30)
#
# --print-lock prints the resolved lock path and exits 0 without acquiring it.

set -euo pipefail

if [ "${1:-}" = "--print-lock" ]; then
  print_lock_only=true
  shift
else
  print_lock_only=false
fi
if [ "${1:-}" = "--" ]; then
  shift
fi

if common=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) && [ -n "$common" ]; then
  root=$(dirname "$common")
else
  root=$PWD
fi
lock=${MSB_RUN_LOCK:-"$root/.msb-run.lock"}

if [ "$print_lock_only" = true ]; then
  printf '%s\n' "$lock"
  exit 0
fi

if [ "$#" -eq 0 ]; then
  echo "usage: with-msb-lock.sh [--print-lock] [--] <command> [args...]" >&2
  exit 2
fi

stale_seconds=${MSB_RUN_LOCK_STALE_SECONDS:-600}
heartbeat_seconds=${MSB_RUN_LOCK_HEARTBEAT_SECONDS:-30}

# heartbeat_age prints the lock's heartbeat age in seconds, or nothing when the
# heartbeat is unreadable (a lock acquired microseconds ago, or a crash between
# mkdir and the first write).
heartbeat_age() {
  local beat
  beat=$(cat "$lock/heartbeat" 2>/dev/null || true)
  [ -n "$beat" ] || return 0
  echo $(($(date +%s) - beat))
}

lock_is_stale() {
  local age
  age=$(heartbeat_age)
  if [ -z "$age" ]; then
    sleep 1
    age=$(heartbeat_age)
  fi
  [ -n "$age" ] || return 0
  [ "$age" -gt "$stale_seconds" ]
}

report_held() {
  local owner
  owner=$(cat "$lock/owner" 2>/dev/null || true)
  echo "error: another msb run holds $lock" >&2
  if [ -n "$owner" ]; then
    echo "  owner: $owner" >&2
  fi
  echo "  wait for it to finish; if that run is gone, clear the lock with: rm -rf '$lock'" >&2
}

if ! mkdir "$lock" 2>/dev/null; then
  # Take over atomically: a rename succeeds for exactly one contender, so two
  # runs cannot both decide they won the stale lock.
  aside="$lock.stale.$$"
  if lock_is_stale && rm -rf "$aside" && mv "$lock" "$aside" 2>/dev/null; then
    rm -rf "$aside"
    if ! mkdir "$lock" 2>/dev/null; then
      report_held
      exit 75
    fi
  else
    report_held
    exit 75
  fi
fi

owner_pid=$$
owner_line=
child=
heartbeat_pid=
# shellcheck disable=SC2329 # invoked by the traps below
cleanup() {
  trap - EXIT
  if [ -n "$child" ]; then
    kill "$child" 2>/dev/null || true
  fi
  if [ -n "$heartbeat_pid" ]; then
    kill "$heartbeat_pid" 2>/dev/null || true
  fi
  # Release only the lock this process still owns: a run whose heartbeat went
  # stale can have been taken over, and its exit must not delete the new
  # owner's lock. An empty owner_line means this process created the lock but has
  # not published it yet; no contender can have taken it over that fast.
  if [ -z "$owner_line" ] || [ "$(cat "$lock/owner" 2>/dev/null || true)" = "$owner_line" ]; then
    rm -rf "$lock"
  fi
}
# Install the traps before the owner file exists: the owner is the readiness
# signal a caller (and the test) watches, so publishing it earlier lets a signal
# arrive before there is a trap to handle it, which would leave the lock behind.
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

# Write the heartbeat before the owner so a contender never sees an owner
# without a heartbeat.
date +%s > "$lock/heartbeat"
printf 'host=%s pid=%s started=%s\n' \
  "$(hostname 2>/dev/null || echo unknown)" "$$" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$lock/owner"
owner_line=$(cat "$lock/owner")

# The heartbeat must not outlive its owner. A SIGKILL leaves this subshell
# orphaned, so it checks the owner is still alive before each beat; otherwise it
# would refresh the lock forever and wedge every later run. Its sleep runs as a
# child so the trap can kill it: a surviving `sleep` would keep the caller's
# output pipe open after the script exits.
(
  beat_pid=
  trap 'kill "$beat_pid" 2>/dev/null; exit 0' TERM INT
  while kill -0 "$owner_pid" 2>/dev/null; do
    date +%s > "$lock/heartbeat" 2>/dev/null || exit 0
    sleep "$heartbeat_seconds" &
    beat_pid=$!
    wait "$beat_pid" 2>/dev/null || true
  done
) &
heartbeat_pid=$!

# Run the command in the background and wait for it, so INT/TERM interrupt the
# wait and reach the trap immediately; a foreground command defers the trap
# until it finishes, which invites an operator to escalate to SIGKILL.
"$@" &
child=$!
status=0
wait "$child" || status=$?
exit "$status"
