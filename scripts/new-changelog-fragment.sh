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
# Write the whole fragment to a temporary file and publish it by hard-linking:
# link fails when the destination exists, so an intervening fragment stays
# intact, and an interrupted write leaves nothing at the final path to be
# mistaken for a complete fragment.
temporary="$(mktemp "$root/changelog.d/.new-changelog-fragment.XXXXXX")"
trap 'rm -f "$temporary"' EXIT
printf '%s\n' "$text" >"$temporary"
chmod 644 "$temporary"
if ! ln "$temporary" "$destination" 2>/dev/null; then
  printf '%s: already exists: %s\n' "$(basename "$0")" "$destination" >&2
  exit 1
fi
rm -f "$temporary"
trap - EXIT
printf '%s\n' "$destination"
