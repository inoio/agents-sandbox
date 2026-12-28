#!/usr/bin/env bash
#
# hermetic-envelope.sh - run a command (default: the test suite) in a hermetic
# envelope: a copy of the module outside any git checkout, with a scrubbed
# environment.
#
# The command runs under `env -i` with an explicit allowlist, so no ambient
# variable reaches it, and (when a directory is copied) from a copy in a temp
# work dir, so nothing it writes touches the source tree. See
# specs/testing/test-isolation.md.
#
# Usage:
#   hermetic-envelope.sh [options] [-- COMMAND...]
#
# Options:
#   --source DIR    Directory to copy into the work dir (default: this repo's
#                   root).
#   --work-dir DIR  Work dir for the copy and the scrubbed HOME/TMPDIR
#                   (default: a fresh mktemp dir).
#   --netns         Run the command in a network namespace whose only interface
#                   is loopback, so everything else egresses nowhere (Linux
#                   only; needs unshare and ip). Fails loudly when unavailable
#                   rather than silently degrading to a scrubbed run.
#   --sentinel      Set the host-figure sentinel env var, so the fail-fast mocks
#                   pin the host-figure seams to non-host values and a test that
#                   still reads the real host figures fails. See
#                   specs/testing/test-isolation.md.
#   --keep          Keep the work dir on exit (default: remove it).
#   --print         Print the plan (work dir, environment, command) and exit
#                   without running anything.
#   -h, --help      Show this help.
#
# With no `-- COMMAND...`, the command is `make test`.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
source_dir="$(cd "$script_dir/.." && pwd -P)"
work_dir=""
keep=0
print_only=0
netns=0
sentinel=0
command=()

usage() {
  sed -n '3,33p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

while (( $# > 0 )); do
  case "$1" in
    --source)
      [[ $# -ge 2 ]] || { echo "test-envelope: --source needs a directory" >&2; exit 2; }
      source_dir="$2"; shift 2 ;;
    --work-dir)
      [[ $# -ge 2 ]] || { echo "test-envelope: --work-dir needs a directory" >&2; exit 2; }
      work_dir="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    --print) print_only=1; shift ;;
    --netns) netns=1; shift ;;
    --sentinel) sentinel=1; shift ;;
    --) shift; command=("$@"); break ;;
    -h|--help) usage; exit 0 ;;
    *) echo "test-envelope: unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if (( ${#command[@]} == 0 )); then
  command=(make test)
fi

source_dir="$(cd "$source_dir" && pwd -P)"

auto_work_dir=0
if [[ -z "$work_dir" ]]; then
  work_dir="$(mktemp -d "${TMPDIR:-/tmp}/test-envelope.XXXXXX")"
  auto_work_dir=1
else
  # Keep the path as given (do not resolve symlinks: the child must see the
  # same PWD the caller asked for, which matters on hosts where TMPDIR lives
  # under a symlink, e.g. macOS /var -> /private/var).
  case "$work_dir" in
    /*) : ;;
    *) work_dir="$PWD/$work_dir" ;;
  esac
  # The work dir is removed on exit, so never point it at the source (the copy
  # would nest) or at an existing directory whose contents would be lost.
  case "$work_dir" in
    "$source_dir"|"$source_dir"/*)
      echo "test-envelope: --work-dir must be outside --source ($source_dir)" >&2
      exit 2 ;;
  esac
  if (( keep == 0 )) && [[ -d "$work_dir" ]] && [[ -n "$(ls -A "$work_dir" 2>/dev/null)" ]]; then
    echo "test-envelope: --work-dir $work_dir exists and is not empty; pass --keep to reuse it" >&2
    exit 2
  fi
  mkdir -p "$work_dir"
fi

# Resolve the work dir physically and refuse one inside the source tree: a
# symlinked parent or a `..` component slips past the textual check above, and
# the mktemp default lands inside the source when TMPDIR points there. Either
# would let the copy reach into its own destination, nesting without bound, so
# this guards both branches before anything is copied. Only a directory we
# created ourselves is safe to remove here.
work_dir_phys="$(cd "$work_dir" && pwd -P)"
case "$work_dir_phys" in
  "$source_dir"|"$source_dir"/*)
    echo "test-envelope: --work-dir resolves inside --source ($source_dir)" >&2
    if (( auto_work_dir )); then rm -rf "$work_dir"; fi
    exit 2 ;;
esac

cleanup() {
  if (( keep == 0 )); then
    rm -rf "$work_dir"
  fi
}
trap cleanup EXIT

# The environment the child sees, and no other. PWD is set explicitly so the
# child's working directory is deterministic on every host rather than derived
# from the machine's real path. The module lives in a `module/` subdirectory so
# HOME and TMPDIR are siblings of it, not descendants of the copied tree: a
# suite that walks the module (the isolation contract tests do) must not trip
# over the envelope's own scratch.
env_args=(
  "PATH=$PATH"
  "HOME=$work_dir/home"
  "TMPDIR=$work_dir/tmp"
  "PWD=$work_dir/module"
  "GOCACHE=${GOCACHE:-$(go env GOCACHE)}"
  "GOMODCACHE=${GOMODCACHE:-$(go env GOMODCACHE)}"
  "GOFLAGS=${GOFLAGS:+$GOFLAGS }-count=1"
  "CGO_ENABLED=${CGO_ENABLED:-0}"
  "GOTOOLCHAIN=local"
  "LANG=${LANG:-C.UTF-8}"
  "TZ=${TZ:-UTC}"
)

# The sentinel pass pins the host-figure seams to non-host values, so a test that
# still reads the real host figures fails. The var is not passed otherwise, so a
# scrubbed/normal run reads whatever TestMain pinned.
if (( sentinel )); then
  env_args+=("AGENTS_SANDBOX_HERMETIC_SENTINEL=1")
fi

run_command=("${command[@]}")
if (( netns )); then
  if [[ "$(uname -s)" != "Linux" ]]; then
    echo "test-envelope: --netns needs Linux (host is $(uname -s))" >&2
    exit 2
  fi
  command -v unshare >/dev/null || { echo "test-envelope: --netns needs 'unshare' on PATH" >&2; exit 2; }
  command -v ip >/dev/null || { echo "test-envelope: --netns needs 'ip' on PATH" >&2; exit 2; }
  map_root=()
  (( EUID == 0 )) || map_root=(--map-root-user)
  run_command=(unshare --net "${map_root[@]}" bash -c 'ip link set lo up && exec "$@"' bash "${command[@]}")
fi

if (( print_only )); then
  printf 'source_dir=%s\n' "$source_dir"
  printf 'work_dir=%s\n' "$work_dir"
  for key_value in "${env_args[@]}"; do
    printf 'env %s\n' "$key_value"
  done
  if (( netns )); then printf 'netns: yes\n'; else printf 'netns: no\n'; fi
  printf 'command: %s\n' "${run_command[*]}"
  exit 0
fi

mkdir -p "$work_dir/home" "$work_dir/tmp" "$work_dir/module"
rsync -a --exclude=.git --exclude=.gomutants-cache.json "$source_dir"/ "$work_dir/module"/

status=0
( cd "$work_dir/module" && env -i "${env_args[@]}" "${run_command[@]}" ) || status=$?
if [[ "$status" -ne 0 ]]; then
  netns_text=no
  if (( netns )); then netns_text=yes; fi
  sentinel_text=no
  if (( sentinel )); then sentinel_text=yes; fi
  work_text=""
  if (( keep )); then work_text=", work_dir $work_dir"; fi
  # escape_newlines keeps the diagnostic to one line.
  escape_newlines() {
    local text="$1"
    printf '%s' "${text//$'\n'/\\n}"
  }
  printf 'test-envelope: command failed: %s (source %s, netns=%s, sentinel=%s%s)\n' \
    "$(escape_newlines "${run_command[*]}")" "$(escape_newlines "$source_dir")" \
    "$(escape_newlines "$netns_text")" "$(escape_newlines "$sentinel_text")" \
    "$(escape_newlines "$work_text")" >&2 || :
  exit "$status"
fi
