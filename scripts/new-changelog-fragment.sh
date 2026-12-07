#!/usr/bin/env bash
#
# new-changelog-fragment.sh - create a changelog fragment for this change.
#
# Usage:
#   new-changelog-fragment.sh <type> <description> [<number>]
#
# <type> is one of added, changed, deprecated, docs, fixed. <description> is the
# bullet text; the script appends the `(#<number>)` reference unless the
# description already ends with one. It writes `changelog.d/<number>.<type>.md`
# at the repository root and prints the created path.
#
# Without <number> it uses the next issue or pull-request number, which the two
# share; that is a guess, so pass the real number once the pull request exists
# (and rename the fragment, updating the `(#<number>)` reference it appended, if
# the guess was wrong).

set -euo pipefail

usage() {
  printf 'usage: %s <type> <description> [<number>]\n' "$(basename "$0")" >&2
  printf '  type: added, changed, deprecated, docs, fixed\n' >&2
  exit 2
}

[[ $# -ge 2 && $# -le 3 ]] || usage

type=$1
description=$2
number=${3:-}

case "$type" in
  added|changed|deprecated|docs|fixed) ;;
  *) usage ;;
esac

if [[ -z "$number" ]]; then
  latest="$(gh api 'repos/{owner}/{repo}/issues?state=all&sort=created&direction=desc&per_page=1' \
    --jq 'if length == 0 then 0 else .[0].number end')"
  [[ "$latest" =~ ^[0-9]+$ ]] || {
    printf '%s: unusable API response: %q\n' "$(basename "$0")" "$latest" >&2
    exit 1
  }
  number=$((10#$latest + 1))
fi
[[ "$number" =~ ^[1-9][0-9]*$ ]] || {
  printf '%s: number must be a positive integer: %s\n' "$(basename "$0")" "$number" >&2
  exit 2
}

text=$description
[[ "$text" =~ \(#[0-9]+\)$ ]] || text="$text (#$number)"

root="$(git rev-parse --show-toplevel)"
destination="$root/changelog.d/$number.$type.md"
if [[ -e "$destination" ]]; then
  printf '%s: already exists: %s\n' "$(basename "$0")" "$destination" >&2
  exit 1
fi

mkdir -p "$root/changelog.d"
# noclobber makes the redirect itself the final check: a fragment another
# invocation created after the existence check above stays intact, and this one
# exits non-zero instead of truncating it. Run the write in a fresh, minimal bash
# rather than a subshell of the inherited one: many bash builds (Debian's, and
# so CI's) did not inherit errexit there until 4.4, and the failure this guards
# must abort the script, not just the write.
# shellcheck disable=SC2016 # the bash -c body's $1 and $2 are that shell's positional arguments
if ! env -u BASH_ENV bash -c 'set -o noclobber && printf "%s\n" "$1" >"$2"' \
  new-changelog-fragment "$text" "$destination" 2>/dev/null; then
  printf '%s: already exists: %s\n' "$(basename "$0")" "$destination" >&2
  exit 1
fi
printf '%s\n' "$destination"
