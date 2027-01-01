#!/usr/bin/env bash
# Isolation helper for a release surface sweep.
#
# See .operator-shared/specs/testing/release-surface-testing.md. One shared
# XDG_DATA_HOME holds the microsandbox home (image cache, sandbox records) so a
# serial spine pays the image build once and parallel journeys reuse it; each
# journey gets its own HOME/XDG_*/TMPDIR tree and throwaway project under
# <root>/runs/<journey>, away from the maintainer's real state. It also drops the
# ambient AGENTS_SANDBOX_*/OPENCODE_SANDBOX_*/MSB_* namespaces, so an inherited
# override (internal/viperconfig binds AGENTS_SANDBOX_<KEY> for every derived
# key, and now fails fast on the removed OPENCODE_SANDBOX_ prefix) cannot
# silently change what a journey measures; the wider shell env
# (PATH/TERM/tmux/...) stays, since the `env` snippet is sourced into an
# interactive journey shell.
#
# The root must be short enough for the sandbox control socket, and 0700:
# microsandbox refuses a data home under an ancestor another account could
# rename ("permits path substitution").
#
# `init` records the runner images present before the run (`<root>/.runner-images`),
# and `sweep` removes the ones that appeared since, so the Docker daemon does not
# accumulate a tagged image per journey. Both are docker-dependent and
# best-effort: an unreachable docker, or a missing baseline, skips cleanup with a
# warning rather than guessing.
#
# Usage:
#   surface-sweep.sh init          # create <root>/{data,runs}; record the runner-image baseline; print <root>
#   surface-sweep.sh env <journey> # print shell exports for that journey
#   surface-sweep.sh sweep         # remove every sandbox and home volume, and the run's runner images (lock held)
#   surface-sweep.sh lock          # take <root>.lock for the run (portable mkdir)
#   surface-sweep.sh unlock        # release <root>.lock
#
# ASB_SURFACE_ROOT overrides the root (default /tmp/asb-surface); ASB_BIN
# overrides the launcher binary (default `asb`).
set -euo pipefail

ROOT="${ASB_SURFACE_ROOT:-/tmp/asb-surface}"
# Resolve the root absolute once: a relative ASB_SURFACE_ROOT would stage
# HOME/XDG_*/TMPDIR under the caller's CWD, and configpaths ignores a
# non-absolute XDG_DATA_HOME.
if [[ "$ROOT" != /* ]]; then
  ROOT="$(pwd -P)/$ROOT"
fi
# microsandbox derives its control socket from <XDG_DATA_HOME>/agents-sandbox/msb
# and appends a fixed suffix ("/run/sandboxes/<24-digit hash>/control.sock");
# the sum must stay below sun_path (104 on macOS, 108 on Linux).
SOCKET_SUFFIX=52
SUN_PATH_LIMIT=104
if [[ "$(uname -s)" == Linux ]]; then SUN_PATH_LIMIT=108; fi

socket_path_len() {
  printf '%s' "$ROOT/data/agents-sandbox/msb" | wc -c | tr -d ' '
}

# The runner-image baseline: the runner tags present before the run. Sweep
# removes every runner tag absent from the baseline, so it cleans up what the run
# added (including an image an [M] task built); a tag the baseline already had is
# never touched.
runner_image_baseline_file() { printf '%s/.runner-images' "$ROOT"; }

# list_runner_images prints one runner image repository:tag per line. The
# reference filter excludes dangling images, which are not tagged.
list_runner_images() {
  docker images --format '{{.Repository}}:{{.Tag}}' \
    --filter reference='agents-sandbox/runner-*'
}

# record_runner_image_baseline records the runner tags present now. An
# unreachable docker is a warning, not fatal: sweep then skips docker cleanup,
# because an absent baseline must never mean "remove every runner image".
record_runner_image_baseline() {
  if ! list_runner_images >"$(runner_image_baseline_file)" 2>/dev/null; then
    rm -f "$(runner_image_baseline_file)"
    echo "init: docker is not reachable; sweep will not clean up runner images" >&2
  fi
}

# cleanup_runner_images removes the runner tags that appeared since the baseline,
# best-effort: a failure is reported and fails the sweep but does not stop it, and
# an absent baseline or unreachable docker skips cleanup with a warning.
cleanup_runner_images() {
  local baseline current tag status=0
  baseline="$(runner_image_baseline_file)"
  if [[ ! -f "$baseline" ]]; then
    echo "sweep: no runner-image baseline; skipping docker cleanup" >&2
    return 0
  fi
  current="$(mktemp)"
  if ! list_runner_images >"$current" 2>/dev/null; then
    rm -f "$current"
    echo "sweep: docker is not reachable; skipping runner-image cleanup" >&2
    return 0
  fi
  while read -r tag; do
    [[ -n "$tag" ]] || continue
    if ! docker rmi --no-prune "$tag" >/dev/null 2>&1; then
      echo "sweep: failed to remove runner image $tag" >&2
      status=1
    fi
  done < <(comm -23 <(sort "$current") <(sort "$baseline"))
  rm -f "$current"
  return "$status"
}

# Runs for every subcommand, not just init, so an env/sweep from a fresh shell
# cannot stage a root whose derived sandbox socket path overflows sun_path.
check_root_fits_sandbox_socket() {
  local len
  len="$(socket_path_len)"
  if [ $((len + SOCKET_SUFFIX)) -ge "$SUN_PATH_LIMIT" ]; then
    echo "root $ROOT derives a $((len + SOCKET_SUFFIX))-byte sandbox socket path, >= $SUN_PATH_LIMIT" >&2
    exit 1
  fi
}

cmd_init() {
  mkdir -p "$ROOT/data" "$ROOT/runs"
  # microsandbox refuses a data home under an ancestor that "permits path
  # substitution"; 0700 matches mkdtemp's protection.
  chmod 700 "$ROOT"
  record_runner_image_baseline
  echo "$ROOT"
}

cmd_env() {
  local name="${1:?usage: surface-sweep env <journey>}"
  local base="$ROOT/runs/$name"
  mkdir -p "$base/home" "$base/config" "$base/state" "$base/cache" "$base/tmp" "$base/project"
  # Drop the ambient config-override namespaces (AGENTS_SANDBOX_<KEY>,
  # OPENCODE_SANDBOX_<KEY>, and MSB_); enumerated from the current env, so no
  # key list is needed. The removed OPENCODE_SANDBOX_ prefix must go too: the
  # launcher fails fast on it.
  local leaked=() var
  while read -r var; do
    case "$var" in
      AGENTS_SANDBOX_*|OPENCODE_SANDBOX_*|MSB_*) leaked+=("$var") ;;
    esac
  done < <(compgen -e)
  if ((${#leaked[@]})); then
    printf 'unset'
    printf ' %s' "${leaked[@]}"
    printf '\n'
  fi
  # The six isolated vars; PATH/TERM/etc. are inherited from the caller.
  cat <<EOF
export HOME="$base/home"
export XDG_CONFIG_HOME="$base/config"
export XDG_DATA_HOME="$ROOT/data"
export XDG_STATE_HOME="$base/state"
export XDG_CACHE_HOME="$base/cache"
export TMPDIR="$base/tmp"
EOF
}

# A portable lock: mkdir is atomic everywhere, while flock(1) is util-linux and
# absent on macOS (a supported target). The lock is held by the directory's
# presence for the whole run; a crashed coordinator leaves it behind, so remove
# <root>.lock once no coordinator is running.
cmd_lock() {
  local lockdir="$ROOT.lock"
  if ! mkdir "$lockdir" 2>/dev/null; then
    echo "lock $lockdir is already held; remove it if no coordinator is running" >&2
    exit 1
  fi
  echo "$lockdir"
}

cmd_unlock() {
  local lockdir="$ROOT.lock"
  if ! rmdir "$lockdir" 2>/dev/null; then
    echo "lock $lockdir is not held" >&2
    exit 1
  fi
}

cmd_sweep() {
  local asb="${ASB_BIN:-asb}"
  local envfile name volume sandboxes volumes failed=0
  # The coordinator holds <root>.lock for the whole run and is the only caller
  # allowed to sweep. Refusing an unlocked sweep keeps a stray invocation (or a
  # manual run after `unlock`) from removing another run's live sandboxes and
  # home volumes. The lock is a bare mkdir, so this can only test presence, not
  # ownership; the runbook's `lock && init` keeps a second coordinator out.
  if [[ ! -d "$ROOT.lock" ]]; then
    echo "sweep: lock $ROOT.lock is not held; run 'surface-sweep.sh lock' before sweeping" >&2
    exit 1
  fi
  envfile="$(mktemp)"
  cmd_env coordinator >"$envfile"
  # Capture each list first so a failing list aborts the sweep with a
  # diagnostic instead of silently reporting success having removed nothing.
  # --include-tasks is what makes "every sandbox" true: the default listing
  # hides the prefill/copy/edit task sandboxes, and a leftover one would
  # otherwise lose only its volume.
  # shellcheck disable=SC1090
  sandboxes="$(
    . "$envfile"
    "$asb" sandbox list -q --include-tasks
  )" || {
    echo "sweep: sandbox list failed" >&2
    rm -f "$envfile"
    exit 1
  }
  # Keep removing the rest after a failure, but record it so the sweep still
  # reports failure: a runtime/disk error must not leave artifacts behind while
  # the caller sees success.
  # shellcheck disable=SC1090
  while read -r name; do
    [ -n "$name" ] || continue
    if ! (
      . "$envfile"
      "$asb" sandbox remove --force --yes "$name"
    ); then
      echo "sweep: failed to remove sandbox $name" >&2
      failed=1
    fi
  done <<<"$sandboxes"
  # `volume list -q` prints one identifier per line (no header), so it is immune
  # to an inherited AGENTS_SANDBOX_QUIET dropping a line-1 volume.
  # shellcheck disable=SC1090
  volumes="$(
    . "$envfile"
    "$asb" volume list -q
  )" || {
    echo "sweep: volume list failed" >&2
    rm -f "$envfile"
    exit 1
  }
  # `volume remove` refuses non-interactively without --yes, so pass it too.
  # shellcheck disable=SC1090
  while read -r volume; do
    [ -n "$volume" ] || continue
    if ! (
      . "$envfile"
      "$asb" volume remove --force --yes "$volume"
    ); then
      echo "sweep: failed to remove volume $volume" >&2
      failed=1
    fi
  done <<<"$volumes"
  cleanup_runner_images || failed=1
  rm -f "$envfile"
  return "$failed"
}

check_root_fits_sandbox_socket
case "${1:-}" in
init) cmd_init ;;
env)
  shift
  cmd_env "$@"
  ;;
sweep) cmd_sweep ;;
lock) cmd_lock ;;
unlock) cmd_unlock ;;
*)
  echo "usage: surface-sweep {init|env <journey>|sweep|lock|unlock}" >&2
  exit 2
  ;;
esac
