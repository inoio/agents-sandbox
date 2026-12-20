#!/usr/bin/env bash
# Validate the changelog fragment convention.
#
# A fragment is changelog.d/<slug>.<type>.md, one file per change: slug is the
# PR number, and type is one of the changelog sections.
# A PR with several entries of the same type numbers them: <slug>.<type>-<n>.md.
# See .operator-shared/specs/ci/changelog-fragments.md.
#
# - Shape (always): every file in changelog.d/ is named <slug>.<type>.md (or
#   <slug>.<type>-<n>.md) with a known type; the ignored names are skipped. The
#   rule covers files inside the held/ subdirectory too, since a held fragment is
#   restored to the top level at a later release; held/ is the only subdirectory
#   changelog.d/ may carry.
# - Presence (--changed FILE or --changed-status FILE): when FILE lists changed
#   entries, a changeset that touches production code must include a
#   changelog.d/*.md fragment present in the tree (a fragment the changeset only
#   deleted does not count). --changed lists paths as `git diff --name-only`
#   emits them; --changed-status lists `<status>\t<path>` as
#   `git diff --name-status` emits them plus `??\t<path>` for untracked files,
#   and rejects a modified existing fragment (status M or T): a change adds its own
#   fragment instead of editing one already on the base. The code rule mirrors
#   .github/workflows/ci.yml's `changes` job, except that a test-only changeset
#   (`*_test.go`) needs none; keep the exempt prefix set in sync with the
#   `changes` job. A dependency-bot pull request is exempt because the bot cannot
#   author a fragment (CI passes its author with --author); the shape rule still
#   applies to any fragment it adds.
#
# Usage: ci/check-changelog.sh [ROOT] [--changed FILE | --changed-status FILE]
#                              [--pr NUMBER] [--author LOGIN]
#   ROOT defaults to the repository root; the test harness passes a fixture root.
#   --pr NUMBER, with a changed list, also requires each added or modified
#   fragment's slug to be the pull-request number (CI passes it for pull_request
#   events).
#   --author LOGIN, with a changed list, exempts a dependency-bot pull request
#   from the presence rule (CI passes the pull request's author).
#
# Exit status is non-zero when any violation is found.

set -euo pipefail

ROOT=""
CHANGED_FILE=""
CHANGED_STATUS=0
PR_NUMBER=""
PR_AUTHOR=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --changed)
      CHANGED_FILE="$2"
      CHANGED_STATUS=0
      shift 2
      ;;
    --changed-status)
      CHANGED_FILE="$2"
      CHANGED_STATUS=1
      shift 2
      ;;
    --pr)
      PR_NUMBER="$2"
      shift 2
      ;;
    --author)
      PR_AUTHOR="$2"
      shift 2
      ;;
    *)
      ROOT="$1"
      shift
      ;;
  esac
done
ROOT="${ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"

CHANGELOG_DIR="$ROOT/changelog.d"
TYPES='added|changed|deprecated|docs|fixed'
IGNORE='README.md README.rst README .gitignore .gitkeep .keep'

violations=0

report() {
  printf 'changelog: %s\n' "$1"
  violations=$((violations + 1))
}

holdDirName="held"

# check_fragment_names validates the fragment files directly inside DIR, naming
# each violation by its path relative to changelog.d/ so a held/ fragment is
# distinguishable from a top-level one.
check_fragment_names() {
  local dir="$1" file relative base
  [[ -d "$dir" ]] || return 0
  while IFS= read -r file; do
    base="$(basename "$file")"
    [[ " $IGNORE " == *" $base "* ]] && continue
    relative="${file#"$CHANGELOG_DIR"/}"
    if [[ ! "$base" =~ ^[0-9]+\.($TYPES)(-[0-9]+)?\.md$ ]]; then
      if [[ "$base" =~ ^[0-9]+\.([a-z]+)(-[0-9]+)?\.md$ ]]; then
        report "changelog.d/$relative: unknown type '${BASH_REMATCH[1]}'"
      else
        report "changelog.d/$relative: does not match <slug>.<type>[-<n>].md"
      fi
    fi
  done < <(find "$dir" -maxdepth 1 -type f | sort)
}

check_shape() {
  local dir name
  [[ -d "$CHANGELOG_DIR" ]] || return 0
  while IFS= read -r dir; do
    name="$(basename "$dir")"
    [[ "$name" == "$holdDirName" ]] && continue
    report "changelog.d/$name/: only $holdDirName/ may be a subdirectory"
  done < <(find "$CHANGELOG_DIR" -mindepth 1 -maxdepth 1 -type d | sort)
  while IFS= read -r dir; do
    name="$(basename "$dir")"
    report "changelog.d/$holdDirName/$name/: no subdirectory below $holdDirName/"
  done < <(find "$CHANGELOG_DIR/$holdDirName" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort)
  check_fragment_names "$CHANGELOG_DIR"
  check_fragment_names "$CHANGELOG_DIR/$holdDirName"
}

check_shape

# The changed list is path-only unless --changed-status supplied a
# `<status>\t<path>` list; status input is normalized to paths for the rules
# below, and an existing fragment modified from the base is rejected here.
CHANGED_PATHS="$CHANGED_FILE"
if [[ -n "$CHANGED_FILE" && "$CHANGED_STATUS" -eq 1 ]]; then
  changed_paths="$(mktemp "${TMPDIR:-/tmp}/check-changelog.XXXXXX")"
  trap 'rm -f "$changed_paths"' EXIT
  while IFS=$'\t' read -r status path; do
    [[ -n "$path" ]] || continue
    printf '%s\n' "$path" >>"$changed_paths"
    if [[ ( "$status" == "M" || "$status" == "T" ) && "$path" =~ ^changelog\.d/(held/)?([^/]+)$ ]]; then
      base="${BASH_REMATCH[2]}"
      [[ " $IGNORE " == *" $base "* ]] && continue
      [[ "$base" =~ \.md$ ]] || continue
      report "$path: modified an existing fragment; add a new fragment for this change instead"
    fi
  done <"$CHANGED_FILE"
  CHANGED_PATHS="$changed_paths"
fi

# A dependency bot's pull request bumps manifests and workflow pins; it cannot
# author the fragment the presence rule asks for. The shape rule still applies to
# any fragment such a pull request does add.
is_dependency_bot() {
  case "$1" in
    "dependabot[bot]" | app/dependabot) return 0 ;;
  esac
  return 1
}

# A changeset that touches production code must carry a fragment. The exempt
# prefix set mirrors the `.changes` gate in .github/workflows/ci.yml (docs, the
# operator brain, the Homebrew formula, issue templates, the dev VM
# (.agents-sandbox), IDE project config (.idea), the AI-reviewer config
# (.coderabbit.yaml), any *.md, and .gitignore); on top of that a test-only
# changeset needs no fragment, so `*_test.go` is exempt too.
check_presence() {
  local line base code=0 fragment=0
  if [[ -n "$PR_AUTHOR" ]] && is_dependency_bot "$PR_AUTHOR"; then
    return 0
  fi
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    if [[ ! "$line" =~ ^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.idea/) ]] \
      && [[ ! "$line" =~ \.md$ ]] \
      && [[ ! "$line" =~ _test\.go$ ]] \
      && [[ "$line" != ".gitignore" ]] \
      && [[ "$line" != ".coderabbit.yaml" ]]; then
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
  done <"$CHANGED_PATHS"
  if [[ "$code" -eq 1 && "$fragment" -eq 0 ]]; then
    report "code changed but no changelog.d/<slug>.<type>.md fragment was added"
  fi
}
[[ -n "$CHANGED_FILE" ]] && check_presence

# When the PR number is known (CI passes it for pull_request events, the local
# branch-mode target auto-detects it), the slug of each fragment this changeset
# adds or modifies must equal it. The fragment is often authored before the PR
# exists, so its slug is a guess (the next number after the latest PR or issue;
# both share one number space); this check is what turns that guess into a gate.
# Only fragments present in the tree count: the release PR deletes every
# fragment, and a deleted path (which `git diff --name-only` reports) must not be
# compared to its number.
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
  done <"$CHANGED_PATHS"
}
[[ -n "$CHANGED_FILE" ]] && check_pr_slug

if [[ "$violations" -gt 0 ]]; then
  printf 'changelog: %d violation(s) found\n' "$violations"
  exit 1
fi
exit 0
