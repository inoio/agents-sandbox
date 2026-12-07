#!/usr/bin/env bash
#
# with-msb-lock.sh - serialize msb suite runs through one lock per checkout.
#
# Usage:
#   with-msb-lock.sh [--print-lock] [--] <command> [args...]
#
# The lock lives inside the git common directory, the one path every worktree of
# a checkout shares - and the one path the host's worktrees and the sandbox's
# bind mount both see: a plain checkout binds the checkout root (the lock is then
# `<repo>/.git/.msb-run.lock`), a bare layout binds the common directory itself,
# and an outside linked worktree mounts its shared git dir at its host path. A
# host run and an in-sandbox run therefore contend on the same directory instead
# of silently oversubscribing KVM and memory.
#
# The lock is a directory holding an `owner` line (with an `id` token) and a
# `heartbeat.<id>` file (epoch seconds). A run that finds it held exits 75 and
# names the owner; a lock whose heartbeat has aged past
# MSB_RUN_LOCK_STALE_SECONDS is taken over, so a killed run cannot wedge every
# later one. Takeover and release each rename the lock directory to a unique
# aside name first and then judge the directory they actually hold, so a check of
# one lock can never delete another. The heartbeat loop writes only its own
# token's file and stops once the directory no longer names it.
#
# Environment:
#   MSB_RUN_LOCK                     absolute lock path override (default:
#                                    <git-common-dir>/.msb-run.lock)
#   MSB_RUN_LOCK_STALE_SECONDS       heartbeat age after which a lock is stale
#                                    (default 600)
#   MSB_RUN_LOCK_HEARTBEAT_SECONDS   heartbeat refresh interval (default 30)
#   MSB_RUN_LOCK_TERM_GRACE_SECONDS  time the command tree gets to exit after
#                                    TERM before it is killed (default 10)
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
  root=$common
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
term_grace_seconds=${MSB_RUN_LOCK_TERM_GRACE_SECONDS:-10}

# owner_id prints the `id` token of an owner line, or nothing when it has none.
owner_id() {
  local line=$1 rest
  case "$line" in
    *" id="*)
      rest=${line##* id=}
      printf '%s' "${rest%% *}"
      ;;
  esac
}

lock_owner_id() {
  owner_id "$(cat "$1/owner" 2>/dev/null || true)"
}

# write_heartbeat stamps this process's heartbeat file in the lock directory.
# The file name carries the owner token, so a former owner that still beats
# cannot refresh a successor's heartbeat. The temp file is created exclusively
# and renamed over the target, so neither a pre-created file nor a symlink at
# the lock path can redirect the write.
write_heartbeat() {
  local dir=$1 token=$2 tmp="$1/.heartbeat.$2.tmp"
  rm -f "$tmp" 2>/dev/null || true
  if (set -C; date +%s > "$tmp") 2>/dev/null; then
    mv -f "$tmp" "$dir/heartbeat.$token" 2>/dev/null || rm -f "$tmp" 2>/dev/null || true
  fi
}

# heartbeat_age prints the lock directory's heartbeat age in seconds, or nothing
# when the owner token or its heartbeat is unreadable (a lock acquired
# microseconds ago, or a crash between mkdir and the first write).
heartbeat_age() {
  local dir=$1 token beat now
  token=$(lock_owner_id "$dir")
  [ -n "$token" ] || return 0
  beat=$(cat "$dir/heartbeat.$token" 2>/dev/null || true)
  case "$beat" in
    '' | *[!0-9]*) return 0 ;;
  esac
  # Epoch seconds are 10-11 digits for the foreseeable future; anything longer is
  # not a timestamp, and arithmetic on it would overflow (or, worse, evaluate a
  # guest-writable value as an expression). Treat it as unreadable.
  [ "${#beat}" -le 12 ] || return 0
  now=$(date +%s)
  echo $((now - beat))
}

lock_is_stale() {
  local dir=$1 age
  age=$(heartbeat_age "$dir")
  if [ -z "$age" ]; then
    sleep 1
    age=$(heartbeat_age "$dir")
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

# acquire takes the lock, or returns 1 without touching a live owner's lock.
acquire() {
  if mkdir "$lock" 2>/dev/null; then
    return 0
  fi
  if ! lock_is_stale "$lock"; then
    return 1
  fi
  # Rename before re-checking: the directory inspected below is exactly the one
  # this process moved, and exactly one contender can win the rename. A
  # successor installed between the first check and the rename is judged fresh
  # and put back rather than deleted.
  local aside="$lock.stale.$$.$RANDOM"
  rm -rf "$aside" 2>/dev/null || true
  if ! mv "$lock" "$aside" 2>/dev/null; then
    return 1
  fi
  if ! lock_is_stale "$aside"; then
    if ! mv "$aside" "$lock" 2>/dev/null; then
      echo "warning: $aside was a live lock that a concurrent run already replaced; the lock is inconsistent" >&2
    fi
    return 1
  fi
  rm -rf "$aside"
  mkdir "$lock" 2>/dev/null || return 1
  return 0
}

if ! acquire; then
  report_held
  exit 75
fi

owner_pid=$$
token="$$.$(date +%s).$RANDOM"
owner_line=$(printf 'host=%s pid=%s started=%s id=%s' \
  "$(hostname 2>/dev/null || echo unknown)" "$$" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$token")
child=
heartbeat_pid=
released=false
published=false
stopping=false

# terminate_tree stops the command's whole process group, waits until it is gone,
# and escalates to SIGKILL after the bounded grace period.
# shellcheck disable=SC2329 # invoked by the trap-installed cleanup
terminate_tree() {
  [ -n "$child" ] || return 0
  if ! kill -TERM "-$child" 2>/dev/null; then
    kill -TERM "$child" 2>/dev/null || true
  fi
  local waited=0
  while kill -0 "-$child" 2>/dev/null; do
    if [ "$waited" -ge "$term_grace_seconds" ]; then
      kill -KILL "-$child" 2>/dev/null || true
      waited=0
      while kill -0 "-$child" 2>/dev/null && [ "$waited" -lt 5 ]; do
        sleep 1
        waited=$((waited + 1))
      done
      break
    fi
    sleep 1
    waited=$((waited + 1))
  done
  wait "$child" 2>/dev/null || true
}

# release removes only the lock directory this process created. The heartbeat
# stops first so it cannot recreate a file; the directory is renamed aside
# before its owner is checked, so the check and the removal act on the same
# directory even if a successor has taken the path.
# shellcheck disable=SC2329 # invoked by the trap-installed cleanup
release() {
  [ "$released" = false ] || return 0
  released=true
  if [ -n "$heartbeat_pid" ]; then
    kill "$heartbeat_pid" 2>/dev/null || true
  fi
  if [ "$published" = false ]; then
    # This process created the directory but the owner line may still be
    # unpublished or only just written. Remove it while it is provably still
    # ours; a takeover writes its own owner, which this leaves in place.
    local owner
    owner=$(cat "$lock/owner" 2>/dev/null || true)
    if [ -z "$owner" ] || [ "$owner" = "$owner_line" ]; then
      rm -rf "$lock"
    fi
    return 0
  fi
  [ "$(lock_owner_id "$lock")" = "$token" ] || return 0
  local aside="$lock.release.$$.$RANDOM"
  rm -rf "$aside" 2>/dev/null || true
  mv "$lock" "$aside" 2>/dev/null || return 0
  if [ "$(lock_owner_id "$aside")" = "$token" ]; then
    rm -rf "$aside"
  else
    mv "$aside" "$lock" 2>/dev/null ||
      echo "warning: $aside was a successor's lock and could not be restored" >&2
  fi
}

# shellcheck disable=SC2329 # invoked by the traps below
cleanup() {
  # Absorb further termination requests while the tree is torn down: a second
  # Ctrl-C must not kill the wrapper mid-cleanup and leave the lock behind.
  trap '' INT TERM HUP
  trap - EXIT
  if [ "$stopping" = true ]; then
    terminate_tree
  fi
  release
}
# Install the traps before the owner file exists: the owner is the readiness
# signal a caller (and the test) watches, so publishing it earlier lets a signal
# arrive before there is a trap to handle it, which would leave the lock behind.
trap cleanup EXIT
trap 'stopping=true; exit 130' INT TERM HUP

# Write the heartbeat before the owner so a contender never sees an owner
# without a heartbeat.
write_heartbeat "$lock" "$token"
# Publish the owner exclusively: a run whose lock was reclaimed between mkdir and
# this write must not overwrite the new owner's identity. The read-back pins the
# owner to this process; losing it means the directory is no longer ours.
if ! (set -C; printf '%s\n' "$owner_line" > "$lock/owner") 2>/dev/null; then
  echo "error: lost $lock while publishing its owner" >&2
  exit 75
fi
if [ "$(cat "$lock/owner" 2>/dev/null || true)" != "$owner_line" ]; then
  echo "error: another run claimed $lock during acquisition" >&2
  exit 75
fi
published=true

# The heartbeat must not outlive its owner or its ownership. A SIGKILL leaves
# this subshell orphaned, so it checks the owner is still alive before each
# beat; otherwise it would refresh the lock forever and wedge every later run.
# It also stops as soon as the lock directory no longer names this token, so a
# taken-over owner cannot refresh its successor's heartbeat. Its sleep runs as a
# child so the trap can kill it: a surviving `sleep` would keep the caller's
# output pipe open after the script exits.
(
  beat_pid=
  trap 'kill "$beat_pid" 2>/dev/null; exit 0' TERM INT
  while kill -0 "$owner_pid" 2>/dev/null; do
    [ "$(lock_owner_id "$lock")" = "$token" ] || exit 0
    write_heartbeat "$lock" "$token"
    sleep "$heartbeat_seconds" &
    beat_pid=$!
    wait "$beat_pid" 2>/dev/null || true
  done
) &
heartbeat_pid=$!

# Put the command in its own process group so a termination reaches its whole
# tree, not just the direct child. `set -m` is the portable way to do that in a
# non-interactive shell (setsid is absent on macOS).
set -m
"$@" &
child=$!
# Leave job control again: -m would put later background jobs (none remain, but
# the trap's helpers may fork) in groups of their own.
set +m
status=0
wait "$child" || status=$?
exit "$status"
