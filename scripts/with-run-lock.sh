#!/usr/bin/env bash
#
# with-run-lock.sh - serialize resource-bound runs through one lock per checkout.
#
# Usage:
#   with-run-lock.sh [--print-lock] [--] <command> [args...]
#
# The make targets that start VMs (the msb suites), sweep mutants, or build
# docker images (integration) run through this wrapper. Those runs compete for
# the same host memory, CPUs, and daemons, so one lock keeps them sequential
# instead of letting two silently oversubscribe the host.
#
# The lock lives inside the git common directory, the one path every worktree of
# a checkout shares - and the one path the host's worktrees and the sandbox's
# bind mount both see: a plain checkout binds the checkout root (the lock is then
# `<repo>/.git/.run.lock`), a bare layout binds the bare git dir itself
# (`<repo>.git/.run.lock`) or the checkout root holding its `.git`
# (`<root>/.git/.run.lock`), and an outside linked worktree mounts its shared git
# dir at its host path. A
# host run and an in-sandbox run therefore contend on the same directory instead
# of silently oversubscribing KVM and memory.
#
# The lock path is resolved from the git common directory; when that cannot be
# resolved (for example a sandbox that cannot resolve the gitdir mount) the
# script refuses to run rather than fall back to the current directory, which
# would give the host and the VM different locks. RUN_LOCK overrides it.
#
# The lock is a directory holding an `owner` line (with an `id` token) and a
# `heartbeat.<id>` file (epoch seconds). A run that finds it held exits 75 and
# names the owner. A lock whose heartbeat has aged past
# RUN_LOCK_STALE_SECONDS is refused the same way, naming the manual recovery:
# it is never taken over automatically, because a crashed or suspended run may
# still have a VM or test process alive. Release renames the lock directory to a
# unique aside name before judging it, so it never deletes another run's lock.
# The heartbeat loop writes only its own token's file and stops once the
# directory no longer names it.
#
# Environment:
#   RUN_LOCK                       absolute lock path override (default:
#                                  <git-common-dir>/.run.lock). A relative
#                                  path is rejected: it would silently give
#                                  each working directory its own lock.
#   RUN_LOCK_WAIT_SECONDS          wait this many seconds for a held lock to
#                                  free before failing (default 0: fail at
#                                  once); a stale lock is still refused
#   RUN_LOCK_STALE_SECONDS         heartbeat age after which a lock is stale
#                                  (default 600); at or below the heartbeat
#                                  interval the script warns, because a
#                                  taken-over run stops its own command tree
#   RUN_LOCK_HEARTBEAT_SECONDS     heartbeat refresh interval (default 30)
#   RUN_LOCK_TERM_GRACE_SECONDS    time the command tree gets to exit after
#                                  TERM before it is killed (default 10, at
#                                  least 1). A zero grace is refused: it would
#                                  SIGKILL the command before tools such as
#                                  gomutants can stop the worker process groups
#                                  they started, releasing the lock while those
#                                  workers still run. A normal exit that leaves
#                                  a process group behind waits this long, then
#                                  TERMs and can wait it again, so cleanup can
#                                  take about 2x grace plus 5 s.
#
# The command runs in its own process group; on INT/TERM/HUP the wrapper stops
# the whole group and releases the lock only after it is gone, exiting 130, 143,
# or 129 respectively. A run whose lock is replaced (for example by a manual
# recovery) stops its own command tree the same way instead of continuing
# unlocked.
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

lock=${RUN_LOCK:-}
if [ -z "$lock" ]; then
  # The default must be one path the host and the VM both see. A $PWD fallback
  # would silently give each side its own lock (e.g. when the sandbox cannot
  # resolve the gitdir), so refuse instead of running unserialized.
  if ! common=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || [ -z "$common" ]; then
    echo "error: cannot resolve this checkout's git common directory, so the shared run lock path is unknown; refusing to run without a lock" >&2
    echo "  if the VM cannot resolve the gitdir mount, fix the mount; to override deliberately, set RUN_LOCK to an absolute path" >&2
    exit 2
  fi
  case "$common" in
    /*) ;;
    *)
      echo "error: git returned a non-absolute common directory ('$common'); refusing to run without a shared lock" >&2
      exit 2
      ;;
  esac
  lock="$common/.run.lock"
fi
case "$lock" in
  /*) ;;
  *)
    echo "error: the run lock path must be absolute (got '$lock'); set RUN_LOCK to an absolute path" >&2
    exit 2
    ;;
esac

if [ "$print_lock_only" = true ]; then
  printf '%s\n' "$lock"
  exit 0
fi

if [ "$#" -eq 0 ]; then
  echo "usage: with-run-lock.sh [--print-lock] [--] <command> [args...]" >&2
  exit 2
fi

wait_seconds=${RUN_LOCK_WAIT_SECONDS:-0}
stale_seconds=${RUN_LOCK_STALE_SECONDS:-600}
heartbeat_seconds=${RUN_LOCK_HEARTBEAT_SECONDS:-30}
term_grace_seconds=${RUN_LOCK_TERM_GRACE_SECONDS:-10}
require_seconds() {
  case "$2" in
    '' | *[!0-9]*)
      echo "error: $1 must be a whole number of seconds (got '$2')" >&2
      exit 2
      ;;
  esac
}
require_seconds RUN_LOCK_WAIT_SECONDS "$wait_seconds"
require_seconds RUN_LOCK_STALE_SECONDS "$stale_seconds"
require_seconds RUN_LOCK_HEARTBEAT_SECONDS "$heartbeat_seconds"
require_seconds RUN_LOCK_TERM_GRACE_SECONDS "$term_grace_seconds"
if [ "$term_grace_seconds" -lt 1 ]; then
  # A zero grace escalates to SIGKILL the moment the direct child exits or a
  # signal arrives. A tool that puts its workers in separate process groups
  # (gomutants --memory-cap does) gets no chance to stop them, so the lock
  # would be released while those workers still run.
  echo "error: RUN_LOCK_TERM_GRACE_SECONDS must be at least 1 (got $term_grace_seconds); a zero grace can release the lock before the command's process groups have drained" >&2
  exit 2
fi
if [ "$stale_seconds" -le "$heartbeat_seconds" ]; then
  # A live run older than one heartbeat would be reported as stale, sending the
  # operator to clear a lock that a healthy run still holds.
  echo "warning: RUN_LOCK_STALE_SECONDS ($stale_seconds) is not greater than RUN_LOCK_HEARTBEAT_SECONDS ($heartbeat_seconds); a live run's lock will be reported as stale" >&2
fi

# read_bounded prints at most limit bytes of a regular file, or nothing. The
# lock directory is guest-writable, so every read of it must reject FIFOs and
# symlinks and cap the bytes: an unbounded read could block or exhaust the
# caller. A symlink is refused before the open so a link to a host file is never
# read at all; the regular-file test then keeps a FIFO (including a link that
# resolves to one) from being opened. The read-write open is deliberate: a
# read-only open blocks on a FIFO until a writer appears, and bash exposes
# neither O_NONBLOCK nor O_NOFOLLOW (macOS dd rejects iflag=nonblock, so dd
# cannot replace it there). What remains is a same-user race: a path swapped for
# a link between the check and the open can still create an empty target or read
# a host file, though the read stays capped at limit bytes.
read_bounded() {
  local path=$1 limit=$2
  if [ -L "$path" ]; then
    return 0
  fi
  [ -f "$path" ] || return 0
  if ! exec 3<>"$path" 2>/dev/null; then
    return 0
  fi
  if [ -f /dev/fd/3 ]; then
    head -c "$limit" <&3 2>/dev/null || true
  fi
  exec 3<&-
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

# lock_is_stale reports whether the lock directory's heartbeat has aged past the
# stale threshold. An unreadable heartbeat for an owner that is still there
# counts as stale: a crash between the mkdir and the first heartbeat write leaves
# exactly that, and an owner or heartbeat that is a FIFO, a symlink, or oversized
# is hostile rather than young. The second read gives a just-published heartbeat
# a moment to appear, but a directory that changed owner or vanished across that
# pause says nothing about the lock that was inspected, so it is not stale.
lock_is_stale() {
  local dir=$1 owner age
  owner=$(lock_owner_id "$dir")
  # An ownerless directory is a successor still publishing (or a release in
  # progress), not the lock this call was asked about.
  [ -n "$owner" ] || return 1
  age=$(heartbeat_age "$dir")
  if [ -z "$age" ]; then
    sleep 1
    if [ "$(lock_owner_id "$dir")" != "$owner" ] || ! lock_exists "$dir"; then
      return 1
    fi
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
  echo "error: another run holds $lock" >&2
  if [ -n "$owner" ]; then
    echo "  owner: $owner" >&2
  fi
  echo "  wait for it to finish (or set RUN_LOCK_WAIT_SECONDS to wait); if that run is gone, clear the lock with: rm -rf '$lock'" >&2
}

# report_stale refuses a stale lock and names the manual recovery. It is not
# taken over automatically: a crashed, suspended, or killed run may still have a
# VM or test process alive, so only an operator can decide it is safe to clear.
report_stale() {
  echo "error: the run lock $lock is stale (no live heartbeat)" >&2
  echo "  a crashed, suspended, or killed run may still have a VM or test process alive," >&2
  echo "  so it is not taken over automatically" >&2
  echo "  confirm no resource-bound run is using this checkout, then clear it with: rm -rf '$lock'" >&2
}

# restore_aside puts a live lock directory back after release moved it, or fails
# loudly. It never leaves the live lock nested inside another one: the
# rename is attempted directly (a pre-check could not be atomic), the nesting a
# rename produces is detected, and the aside is moved back out.
# shellcheck disable=SC2329 # invoked by the trap-installed cleanup via release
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

lock_stale=false

# lock_exists reports whether anything occupies the lock path. A dangling
# symlink counts too: mkdir refuses it, and clearing it is an operator's
# decision.
lock_exists() {
  [ -e "$1" ] || [ -L "$1" ]
}

# acquire takes the lock, or returns 1 without touching an existing one. A stale
# lock is still an existing lock: the caller refuses it for manual recovery.
#
# A failed mkdir does not prove a run holds the lock. The holder's release
# renames the directory aside, so the path can be gone by the time it is
# inspected; and a successor that has just created its directory has not written
# its owner and heartbeat yet, so both reads are empty too. Neither is evidence
# of a dead run: the first is a free path, and the second is retried until it
# publishes. Only a directory that names an owner whose heartbeat cannot be read
# (or has aged out) is judged stale.
#
# The retry for a path that vanished is bounded separately from the caller's
# wait: a persistent mkdir failure such as an unwritable or non-directory parent
# must report its real error instead of spinning.
acquire() {
  local mkdir_error gone_attempts=0 owner
  lock_stale=false
  while :; do
    if mkdir_error=$(mkdir "$lock" 2>&1); then
      return 0
    fi
    if ! lock_exists "$lock"; then
      if [ "$gone_attempts" -ge 2 ]; then
        echo "error: cannot create the run lock $lock: $mkdir_error" >&2
        echo "  set RUN_LOCK to a writable absolute path" >&2
        exit 2
      fi
      gone_attempts=$((gone_attempts + 1))
      sleep 1
      continue
    fi
    owner=$(lock_owner_id "$lock")
    if [ -z "$owner" ]; then
      if ! lock_exists "$lock"; then
        # Release renamed the directory aside between the existence check and
        # the owner read: the path is free, so try mkdir again.
        gone_attempts=$((gone_attempts + 1))
        if [ "$gone_attempts" -ge 3 ]; then
          return 1
        fi
        continue
      fi
      # An ownerless directory is a successor still publishing its first
      # heartbeat and owner. With no wait configured there is nothing to retry,
      # so it keeps the old refusal; with a wait, the caller retries until the
      # deadline, and one that stays ownerless past it is stale.
      if [ "$waited" -ge "$deadline_seconds" ]; then
        lock_stale=true
      fi
      return 1
    fi
    if lock_is_stale "$lock"; then
      lock_stale=true
    fi
    return 1
  done
}

deadline_seconds=$wait_seconds
waited=0
if ! acquire; then
  if [ "$lock_stale" = true ]; then
    report_stale
    exit 75
  fi
  if [ "$wait_seconds" -eq 0 ]; then
    report_held
    exit 75
  fi
  report_held
  acquired=false
  while [ "$waited" -lt "$wait_seconds" ]; do
    sleep 1
    waited=$((waited + 1))
    if acquire; then
      acquired=true
      break
    fi
    if [ "$lock_stale" = true ]; then
      report_stale
      exit 75
    fi
  done
  if [ "$acquired" = false ]; then
    echo "error: timed out after ${wait_seconds}s waiting for $lock" >&2
    exit 75
  fi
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
launching=false
pending_exit=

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

# on_signal records a termination request. A signal that arrives between the
# command's fork and the `child=$!` assignment is recorded instead of exiting,
# so the launched tree is torn down once its pid is known.
# shellcheck disable=SC2329 # invoked by the traps below
on_signal() {
  if [ "$launching" = true ]; then
    pending_exit=$1
    return 0
  fi
  stopping=true
  exit "$1"
}
# Install the traps before the owner file exists: the owner is the readiness
# signal a caller (and the test) watches, so publishing it earlier lets a signal
# arrive before there is a trap to handle it, which would leave the lock behind.
trap cleanup EXIT
trap 'on_signal 130' INT
trap 'on_signal 143' TERM
trap 'on_signal 129' HUP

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
      # Ownership is gone (a manual recovery replaced the lock): stop the run
      # rather than overlap with the new owner. The wrapper's TERM handler
      # terminates the command tree; release will not touch the replaced lock.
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
launching=true
"$@" &
child=$!
launching=false
if [ -n "$pending_exit" ]; then
  stopping=true
  exit "$pending_exit"
fi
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
