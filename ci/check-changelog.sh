#!/usr/bin/env bash
# Validate the changelog fragment convention.
#
# A fragment is changelog.d/<slug>.<type>.md, one file per change: slug is the
# PR number, and type is one of the changelog sections.
# A PR with several entries of the same type numbers them: <slug>.<type>-<n>.md.
# See .operator-shared/specs/ci/ci-pipeline.md.
#
# - Shape (always): every file in changelog.d/ is named <slug>.<type>.md (or
#   <slug>.<type>-<n>.md) with a known type; the ignored names are skipped.
# - Presence (--changed FILE): when FILE lists one changed path per line (as
#   `git diff --name-only` emits), a changeset that touches production code must
#   include a changelog.d/*.md fragment present in the tree (a fragment the
#   changeset only deleted does not count). The code rule mirrors
#   .github/workflows/ci.yml's `changes` job, except that a test-only changeset
#   (`*_test.go`) needs none; keep the exempt prefix set in sync with the
#   `changes` job. A dependency-bot change (Dependabot) is exempt from presence:
#   the bot cannot author the fragment the rule asks for. A path counts as a
#   dependency-bot path only when every commit that touches it is bot-authored,
#   so a human commit in the same changeset still requires a fragment; the shape
#   rule still applies to any fragment a changeset adds.
#
# Usage: ci/check-changelog.sh [ROOT] [--changed FILE] [--pr NUMBER] [--history FILE]
#   ROOT defaults to the repository root; the test harness passes a fixture root.
#   --pr NUMBER, with --changed, also requires each added fragment's slug to be
#   the pull-request number (CI passes it for pull_request events).
#   --history FILE, with --changed, names the `ci/changelog-history.sh BASE HEAD`
#   output that attributes each changed path to the commits that touched it (CI
#   passes it for every event whose base is resolvable).
#
# Exit status is non-zero when any violation is found.

set -euo pipefail

ROOT=""
CHANGED_FILE=""
PR_NUMBER=""
HISTORY_FILE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --changed)
      CHANGED_FILE="$2"
      shift 2
      ;;
    --pr)
      PR_NUMBER="$2"
      shift 2
      ;;
    --history)
      HISTORY_FILE="$2"
      shift 2
      ;;
    *)
      ROOT="$1"
      shift
      ;;
  esac
done
ROOT="${ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"

if [[ -n "$HISTORY_FILE" && -z "$CHANGED_FILE" ]]; then
  printf 'changelog: --history requires --changed\n' >&2
  exit 2
fi

CHANGELOG_DIR="$ROOT/changelog.d"
TYPES='added|changed|deprecated|docs|fixed'
IGNORE='README.md README.rst README .gitignore .gitkeep .keep'

violations=0

report() {
  printf 'changelog: %s\n' "$1"
  violations=$((violations + 1))
}

check_shape() {
  local file base
  [[ -d "$CHANGELOG_DIR" ]] || return 0
  while IFS= read -r file; do
    base="$(basename "$file")"
    [[ " $IGNORE " == *" $base "* ]] && continue
    if [[ ! "$base" =~ ^[0-9]+\.($TYPES)(-[0-9]+)?\.md$ ]]; then
      if [[ "$base" =~ ^[0-9]+\.([a-z]+)(-[0-9]+)?\.md$ ]]; then
        report "changelog.d/$base: unknown type '${BASH_REMATCH[1]}'"
      else
        report "changelog.d/$base: does not match <slug>.<type>[-<n>].md"
      fi
    fi
  done < <(find "$CHANGELOG_DIR" -maxdepth 1 -type f | sort)
}

check_shape

# A changeset that touches production code must carry a fragment. The exempt
# prefix set mirrors the `.changes` gate in .github/workflows/ci.yml (docs, the
# operator brain, the Homebrew formula, issue templates, the dev VM
# (.agents-sandbox), IDE project config (.idea), any *.md, and .gitignore); on
# top of that a test-only changeset needs no fragment, so `*_test.go` is exempt
# too.
# A dependency bot bumps manifests and workflow pins; it cannot author the
# fragment the presence rule asks for. The shape rule still applies to any
# fragment such a change does add.
is_dependency_bot() {
  case "$1" in
    "dependabot[bot]" | app/dependabot) return 0 ;;
  esac
  return 1
}

# A changed path is a dependency-bot path only when every commit in the
# changeset that touches it is bot-authored. Any human touch, whatever its
# order, records the path as human. An author record starts with the ASCII record
# separator (0x1e), a byte Git quotes inside a path, so a path cannot be read as
# an author record. A path before any author record is unknown, so it stays
# subject to the rule. The author name is advisory — this is a lint gate, not an
# authorization boundary — but it is the only signal available on the merge-group
# and push events, which carry no pull-request author.
seen_paths_file=""
human_paths_file=""
load_history() {
  seen_paths_file="$(mktemp "${TMPDIR:-/tmp}/changelog-seen.XXXXXX")"
  human_paths_file="$(mktemp "${TMPDIR:-/tmp}/changelog-human.XXXXXX")"
  trap 'rm -f "$seen_paths_file" "$human_paths_file"' EXIT
  local line author=""
  while IFS= read -r line; do
    if [[ "$line" == $'\x1e'* ]]; then
      author="${line#$'\x1e'}"
    elif [[ -n "$line" ]]; then
      printf '%s\n' "$line" >>"$seen_paths_file"
      if ! is_dependency_bot "$author"; then
        printf '%s\n' "$line" >>"$human_paths_file"
      fi
    fi
  done <"$HISTORY_FILE"
}
[[ -n "$HISTORY_FILE" ]] && load_history

# path_is_dependency_bot PATH: succeed when the history saw PATH only in
# bot-authored commits. A path absent from the history is unknown, so it stays
# subject to the presence rule.
path_is_dependency_bot() {
  [[ -n "$seen_paths_file" ]] || return 1
  grep -Fxq -- "$1" "$seen_paths_file" || return 1
  ! grep -Fxq -- "$1" "$human_paths_file"
}

check_presence() {
  local line base code=0 fragment=0
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    if [[ ! "$line" =~ ^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.idea/) ]] \
      && [[ ! "$line" =~ \.md$ ]] \
      && [[ ! "$line" =~ _test\.go$ ]] \
      && [[ "$line" != ".gitignore" ]]; then
      # A path that exists only in bot-authored commits needs no fragment.
      if path_is_dependency_bot "$line"; then
        continue
      fi
      code=1
    fi
    # Only a top-level, non-ignored fragment that exists in the tree counts; a
    # nested path, the directory README, or a fragment the changeset only
    # deleted does not satisfy the rule.
    if [[ "$line" =~ ^changelog\.d/([^/]+)$ ]]; then
      base="${BASH_REMATCH[1]}"
      [[ " $IGNORE " == *" $base "* ]] && continue
      [[ "$base" =~ \.md$ && -f "$CHANGELOG_DIR/$base" ]] && fragment=1
    fi
  done <"$CHANGED_FILE"
  if [[ "$code" -eq 1 && "$fragment" -eq 0 ]]; then
    report "code changed but no changelog.d/<slug>.<type>.md fragment was added"
  fi
}
[[ -n "$CHANGED_FILE" ]] && check_presence

# When the PR number is known (CI passes it for pull_request events), the slug of
# each fragment this changeset adds must equal it. The fragment is often authored
# before the PR exists, so its slug is a guess (the next number after the latest
# PR or issue; both share one number space); this check is what turns that guess
# into a gate. Only fragments present in the tree count: the release PR deletes
# every fragment, and a deleted path (which `git diff --name-only` reports) must
# not be compared to its number.
check_pr_slug() {
  local line base slug
  [[ -n "$PR_NUMBER" ]] || return 0
  while IFS= read -r line; do
    [[ "$line" =~ ^changelog\.d/([^/]+)$ ]] || continue
    base="${BASH_REMATCH[1]}"
    [[ " $IGNORE " == *" $base "* ]] && continue
    [[ -f "$CHANGELOG_DIR/$base" ]] || continue
    if [[ "$base" =~ ^([0-9]+)\.($TYPES)(-[0-9]+)?\.md$ ]]; then
      slug="${BASH_REMATCH[1]}"
      [[ "$slug" == "$PR_NUMBER" ]] \
        || report "changelog.d/$base: slug '$slug' is not the pull-request number '$PR_NUMBER'"
    fi
  done <"$CHANGED_FILE"
}
[[ -n "$CHANGED_FILE" ]] && check_pr_slug

if [[ "$violations" -gt 0 ]]; then
  printf 'changelog: %d violation(s) found\n' "$violations"
  exit 1
fi
exit 0
