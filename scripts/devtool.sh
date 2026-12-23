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
trap 'rm -rf "$work_dir"' EXIT
trap 'rm -rf "$work_dir"; exit 1' HUP INT TERM

goflags=-trimpath
if [ -n "${GOFLAGS:-}" ]; then
	goflags="-trimpath $GOFLAGS"
fi

binary=$work_dir/devtool
if ! (
	cd "$repo_root" &&
		env -u GOOS -u GOARCH CGO_ENABLED=0 GOFLAGS="$goflags" go build -o "$binary" ./cmd/devtool
); then
	echo "devtool: build cmd/devtool failed" >&2
	exit 1
fi

status=0
"$binary" "$@" || status=$?
exit "$status"
