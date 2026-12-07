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
# The lock path is resolved from the git common directory; when that cannot be
# resolved (for example a sandbox that cannot resolve the gitdir mount) the
# script refuses to run rather than fall back to the current directory, which
# would give the host and the VM different locks. MSB_RUN_LOCK overrides it.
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
#                                    <git-common-dir>/.msb-run.lock). A relative
#                                    path is rejected: it would silently give
#                                    each working directory its own lock.
#   MSB_RUN_LOCK_STALE_SECONDS       heartbeat age after which a lock is stale
#                                    (default 600); at or below the heartbeat
#                                    interval the script warns, because a
#                                    taken-over run stops its own command tree
#   MSB_RUN_LOCK_HEARTBEAT_SECONDS   heartbeat refresh interval (default 30)
#   MSB_RUN_LOCK_TERM_GRACE_SECONDS  time the command tree gets to exit after
#                                    TERM before it is killed (default 10). A
#                                    normal exit that leaves a process group
#                                    behind waits this long, then TERMs and can
#                                    wait it again, so cleanup can take about
#                                    2x grace plus 5 s.
#
# The command runs in its own process group; on INT/TERM/HUP the wrapper stops
# the whole group and releases the lock only after it is gone, exiting 130, 143,
# or 129 respectively. A run that loses its lock to a takeover stops its own
# command tree the same way instead of continuing unlocked.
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

lock=${MSB_RUN_LOCK:-}
if [ -z "$lock" ]; then
  # The default must be one path the host and the VM both see. A $PWD fallback
  # would silently give each side its own lock (e.g. when the sandbox cannot
  # resolve the gitdir), so refuse instead of running unserialized.
  if ! common=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || [ -z "$common" ]; then
    echo "error: cannot resolve this checkout's git common directory, so the shared msb lock path is unknown; refusing to run without a lock" >&2
    echo "  if the VM cannot resolve the gitdir mount, fix the mount; to override deliberately, set MSB_RUN_LOCK to an absolute path" >&2
    exit 2
  fi
  case "$common" in
    /*) ;;
    *)
      echo "error: git returned a non-absolute common directory ('$common'); refusing to run without a shared lock" >&2
      exit 2
      ;;
  esac
  lock="$common/.msb-run.lock"
fi
case "$lock" in
  /*) ;;
  *)
    echo "error: the msb run lock path must be absolute (got '$lock'); set MSB_RUN_LOCK to an absolute path" >&2
    exit 2
    ;;
esac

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
case "$stale_seconds:$heartbeat_seconds:$term_grace_seconds" in
  *[!0-9:]*)
    echo "error: the MSB_RUN_LOCK_*_SECONDS values must be whole numbers (stale=$stale_seconds heartbeat=$heartbeat_seconds grace=$term_grace_seconds)" >&2
    exit 2
    ;;
esac
if [ "$stale_seconds" -le "$heartbeat_seconds" ]; then
  # A live run is taken over once its heartbeat ages past the stale threshold,
  # and a taken-over run stops its own command tree: too small a threshold lets
  # a healthy run kill itself.
  echo "warning: MSB_RUN_LOCK_STALE_SECONDS ($stale_seconds) is not greater than MSB_RUN_LOCK_HEARTBEAT_SECONDS ($heartbeat_seconds); a live run can be taken over" >&2
fi

# read_bounded prints at most limit bytes of a regular file, or nothing. The
# lock directory is guest-writable, so every read of it must reject FIFOs and
# cap the bytes: an unbounded read could block or exhaust the caller.
read_bounded() {
  [ -f "$1" ] || return 0
  head -c "$2" "$1" 2>/dev/null || true
}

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
  owner_id "$(read_bounded "$1/owner" 512)"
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
  beat=$(read_bounded "$dir/heartbeat.$token" 32)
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
  local owner=
  # The owner line lives in a guest-writable directory: read a bounded regular
  # file and print only printable characters, so a huge file or a FIFO cannot
  # flood the terminal.
  owner=$(read_bounded "$lock/owner" 200 | LC_ALL=C tr -c '[:print:]' ' ' || true)
  echo "error: another msb run holds $lock" >&2
  if [ -n "$owner" ]; then
    echo "  owner: $owner" >&2
  fi
  echo "  wait for it to finish; if that run is gone, clear the lock with: rm -rf '$lock'" >&2
}

# restore_aside puts a live lock directory back after a takeover moved it, or
# fails loudly. It never leaves the live lock nested inside another one: the
# rename is attempted directly (a pre-check could not be atomic), the nesting a
# rename produces is detected, and the aside is moved back out.
restore_aside() {
  local aside=$1 nested
  # Rename unconditionally: a check-then-rename cannot be atomic, and a rename
  # onto an existing directory nests the aside inside it rather than failing,
  # which would leave two owners. Detect that and move the aside back out.
  if ! mv "$aside" "$lock" 2>/dev/null; then
    if [ -e "$lock" ] || [ -L "$lock" ]; then
      echo "warning: a live lock was moved aside to $aside while another run took $lock; that run must be stopped" >&2
    else
      echo "warning: $aside was a live lock that could not be restored; the lock is inconsistent" >&2
    fi
    return 0
  fi
  nested="$lock/$(basename "$aside")"
  if [ -d "$nested" ]; then
    if mv "$nested" "$aside" 2>/dev/null; then
      echo "warning: a live lock was moved aside to $aside while another run took $lock; that run must be stopped" >&2
    else
      echo "warning: $aside was a live lock that could not be restored; the lock is inconsistent" >&2
    fi
  fi
}

# acquire takes the lock, or returns 1 without touching a live owner's lock.
acquire() {
  local mkdir_error
  if mkdir_error=$(mkdir "$lock" 2>&1); then
    return 0
  fi
  if [ ! -e "$lock" ] && [ ! -L "$lock" ]; then
    echo "error: cannot create the msb run lock $lock: $mkdir_error" >&2
    echo "  set MSB_RUN_LOCK to a writable absolute path" >&2
    exit 2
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
  # Test seam: a positive value widens the window between the rename and its
  # re-check so the harness can reproduce a third contender deterministically.
  if [ -n "${MSB_RUN_LOCK_TEST_ASIDE_WINDOW_SECONDS:-}" ]; then
    sleep "$MSB_RUN_LOCK_TEST_ASIDE_WINDOW_SECONDS"
  fi
  if ! lock_is_stale "$aside"; then
    restore_aside "$aside"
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
  local aside="$lock.release.$$.$RANDOM" owner
  rm -rf "$aside" 2>/dev/null || true
  if [ "$published" = false ]; then
    # The owner line may still be unpublished, so the directory is ours while it
    # has no owner or carries our own line. Rename before judging it: a check and
    # a later `rm -rf` by pathname could otherwise delete a successor's owner.
    owner=$(read_bounded "$lock/owner" 512)
    if [ -n "$owner" ] && [ "$owner" != "$owner_line" ]; then
      return 0
    fi
    mv "$lock" "$aside" 2>/dev/null || return 0
    owner=$(read_bounded "$aside/owner" 512)
    if [ -z "$owner" ] || [ "$owner" = "$owner_line" ]; then
      rm -rf "$aside"
    else
      restore_aside "$aside"
    fi
    return 0
  fi
  [ "$(lock_owner_id "$lock")" = "$token" ] || return 0
  mv "$lock" "$aside" 2>/dev/null || return 0
  if [ "$(lock_owner_id "$aside")" = "$token" ]; then
    rm -rf "$aside"
  else
    restore_aside "$aside"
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
trap 'stopping=true; exit 130' INT
trap 'stopping=true; exit 143' TERM
trap 'stopping=true; exit 129' HUP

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
if [ "$(read_bounded "$lock/owner" 512)" != "$owner_line" ]; then
  echo "error: another run claimed $lock during acquisition" >&2
  exit 75
fi
published=true

# The heartbeat must not outlive its owner or its ownership. A SIGKILL leaves
# this subshell orphaned, so it checks the owner is still alive before each
# beat; otherwise it would refresh the lock forever and wedge every later run.
# It also stops as soon as the lock directory no longer names this token, so a
# taken-over owner cannot refresh its successor's heartbeat - and it terminates
# its own command tree instead of keeping it running without the lock. Its sleep
# runs as a child so the trap can kill it: a surviving `sleep` would keep the
# caller's output pipe open after the script exits.
(
  beat_pid=
  trap 'kill "$beat_pid" 2>/dev/null; exit 0' TERM INT
  while kill -0 "$owner_pid" 2>/dev/null; do
    if [ "$(lock_owner_id "$lock")" != "$token" ]; then
      # Ownership is gone (a takeover judged the heartbeat stale): stop the run
      # rather than overlap with the new owner. The wrapper's TERM handler
      # terminates the command tree; release will not touch the successor's lock.
      kill -TERM "$owner_pid" 2>/dev/null || true
      exit 0
    fi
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
# The direct child exiting does not mean its tree has: a test binary can leave
# grandchildren behind. Keep the lock until the group is gone, escalating after
# the bounded grace, so the next run never overlaps a straggler.
if [ -n "$child" ]; then
  waited=0
  while kill -0 "-$child" 2>/dev/null; do
    if [ "$waited" -ge "$term_grace_seconds" ]; then
      terminate_tree
      break
    fi
    sleep 1
    waited=$((waited + 1))
  done
fi
exit "$status"
