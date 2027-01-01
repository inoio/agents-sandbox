#!/bin/sh
# Build and run the Go devtool from this checkout. An explicit DEVTOOL
# names an already-built executable instead.
set -eu

script_dir=$(CDPATH='' cd "$(dirname "$0")" && pwd -P)
repo_root=$(CDPATH='' cd "$script_dir/.." && pwd -P)

if [ -z "${DEVTOOL_REPO_ROOT:-}" ]; then
	DEVTOOL_REPO_ROOT=$repo_root
	export DEVTOOL_REPO_ROOT
fi

if [ -n "${DEVTOOL:-}" ]; then
	case "$DEVTOOL" in
	*/*) devtool_command=$DEVTOOL ;;
	*) devtool_command=./$DEVTOOL ;;
	esac
	if [ ! -f "$devtool_command" ] || [ ! -x "$devtool_command" ]; then
		echo "devtool: DEVTOOL=$DEVTOOL is not an executable file" >&2
		exit 1
	fi
	exec "$devtool_command" "$@"
fi

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/agents-sandbox-devtool.XXXXXX") || {
	echo "devtool: create temporary build directory failed" >&2
	exit 1
}
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
	rm -rf "$work_dir"
}

child_pid=
launching_child=0
deferred_signal_status=
deferred_signal_name=
# shellcheck disable=SC2329 # invoked by the HUP/INT/TERM traps
forward_signal() {
	exit_status=$1
	signal_name=$2
	# The child can report ready before child_pid=$! captures its pid; defer
	# forwarding until the launch path has assigned it.
	if [ -z "$child_pid" ] && [ "$launching_child" = 1 ]; then
		if [ -z "$deferred_signal_name" ]; then
			deferred_signal_status=$exit_status
			deferred_signal_name=$signal_name
		fi
		return 0
	fi
	if [ -n "$child_pid" ]; then
		kill -s "$signal_name" "$child_pid" 2>/dev/null || true
		wait "$child_pid" 2>/dev/null || true
	fi
	cleanup
	trap - EXIT
	exit "$exit_status"
}

trap cleanup EXIT
trap 'forward_signal 129 HUP' HUP
trap 'forward_signal 130 INT' INT
trap 'forward_signal 143 TERM' TERM

# Keep in sync with the cancellation-aware entries in cmd/devtool/registry.go. Commands
# outside this set stay in the foreground so Ctrl+C reaches their children
# normally instead of inheriting the ignored SIGINT of an async command.
honors_cancellation() {
	case "${1:-}" in
	backport-audit|open-backport-pr|pr-review-state|pr-review-record|pr-review-resolve|pr-review-gate|coderabbit-allowance|request-coderabbit|request-coderabbit-review|wait-for-checks|wait-for-review|wait-for-greptile|enqueue-pr|reviewed-releases|update-prs)
		return 0
		;;
	esac
	return 1
}

goflags=-trimpath
if [ -n "${GOFLAGS:-}" ]; then
	goflags="-trimpath $GOFLAGS"
fi

binary=$work_dir/devtool
if ! (
	cd "$repo_root" &&
		env -u GOOS -u GOARCH CGO_ENABLED=1 GOFLAGS="$goflags" go build -tags microsandbox_ffi_path -o "$binary" ./cmd/devtool
); then
	echo "devtool: build cmd/devtool failed" >&2
	exit 1
fi

status=0
if ! honors_cancellation "$@"; then
	"$binary" "$@" || status=$?
	exit "$status"
fi

child_pid=
# Async commands get /dev/null as stdin unless it is saved on another fd first.
exec 3<&0
launching_child=1
"$binary" "$@" <&3 3<&- &
child_pid=$!
launching_child=0
if [ -n "$deferred_signal_name" ]; then
	forward_signal "$deferred_signal_status" "$deferred_signal_name"
fi
exec 3<&-
wait "$child_pid" || status=$?
exit "$status"
