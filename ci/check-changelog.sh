#!/usr/bin/env bash
# Validate the changelog fragment convention.
#
# A fragment is changelog.d/<slug>.<type>.md, one file per change: slug is the
# PR number, and type is one of the changelog sections.
# A PR with several entries of the same type numbers them: <slug>.<type>-<n>.md.
# See .operator-shared/specs/ci/changelog-fragments.md.
#
# - Shape (always): every file in changelog.d/ is named <slug>.<type>.md (or
#   <slug>.<type>-<n>.md) with a known type, and its text does not start with the
#   list marker `- `, which the release assembly adds; the ignored names are
#   skipped. The rule covers files inside the held/ subdirectory too, since a held fragment is
#   restored to the top level at a later release; held/ is the only subdirectory
#   changelog.d/ may carry.
# - Presence (--changed-status FILE): FILE lists the changed entries as
#   `<status>\t<path>`, as `git diff --name-status` emits them plus `??\t<path>`
#   for untracked files; a line without a status fails the check. A changeset that
#   touches production code must add a changelog.d/*.md fragment present in the
#   tree (status A or ??). Editing a fragment already on the base is always
#   allowed and does not count. The code rule mirrors
#   .github/workflows/ci.yml's `changes` job, except that a test-only changeset
#   (`*_test.go`) needs none; keep the exempt prefix set in sync with the
#   `changes` job. A dependency-bot pull request is exempt because the bot cannot
#   author a fragment (CI passes its author with --author); the shape rule still
#   applies to any fragment it adds.
#
# Usage: ci/check-changelog.sh [ROOT] [--changed-status FILE]
#                              [--pr NUMBER] [--author LOGIN]
#   ROOT defaults to the repository root; the test harness passes a fixture root.
#   --pr NUMBER, with a changed list, also requires each added fragment's slug to
#   be the pull-request number (CI passes it for pull_request events). An edited
#   fragment (status M or T) keeps its slug.
#   --author LOGIN, with a changed list, exempts a dependency-bot pull request
#   from the presence rule (CI passes the pull request's author).
#
# Exit status is non-zero when any violation is found.

set -euo pipefail

ROOT=""
CHANGED_FILE=""
PR_NUMBER=""
PR_AUTHOR=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --changed-status)
      CHANGED_FILE="$2"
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
  local dir="$1" file relative base first_line
  [[ -d "$dir" ]] || return 0
  while IFS= read -r file; do
    base="$(basename "$file")"
    [[ " $IGNORE " == *" $base "* ]] && continue
    relative="${file#"$CHANGELOG_DIR"/}"
    first_line=""
    IFS= read -r first_line <"$file" || true
    if [[ "$first_line" == "- "* ]]; then
      report "changelog.d/$relative: starts with '- '; write the entry text without the list marker"
    fi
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

# A line that does not carry a status cannot be told apart from an edit, so it
# fails the check.
check_status_lines() {
  local status path
  while IFS=$'\t' read -r status path; do
    [[ -z "$status" || -n "$path" ]] || report "'$status': changed-list line has no status"
  done <"$CHANGED_FILE"
}
[[ -n "$CHANGED_FILE" ]] && check_status_lines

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
# (.agents-sandbox), repo agent tooling (.agents), IDE project config (.idea),
# opencode.jsonc, the AI-reviewer config (.coderabbit.yaml), any *.md, and
# .gitignore); on top of that a test-only changeset needs no fragment, so
# `*_test.go` is exempt too.
check_presence() {
  local status line base code=0 fragment=0
  if [[ -n "$PR_AUTHOR" ]] && is_dependency_bot "$PR_AUTHOR"; then
    return 0
  fi
  while IFS=$'\t' read -r status line; do
    [[ -n "$line" ]] || continue
    if [[ ! "$line" =~ ^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.agents/|\.idea/) ]] \
      && [[ ! "$line" =~ \.md$ ]] \
      && [[ ! "$line" =~ _test\.go$ ]] \
      && [[ "$line" != ".gitignore" ]] \
      && [[ "$line" != "opencode.jsonc" ]] \
      && [[ "$line" != ".coderabbit.yaml" ]]; then
      code=1
    fi
    # Only an added, top-level, non-ignored fragment that exists in the tree
    # counts; an edited one, a nested path, the directory README, or a fragment
    # the changeset only deleted does not satisfy the rule.
    if [[ ( "$status" == "A" || "$status" == '??' ) && "$line" =~ ^changelog\.d/([^/]+)$ ]]; then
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

# When the PR number is known (CI passes it for pull_request events, the local
# branch-mode target auto-detects it), the slug of each fragment this changeset
# adds must equal it. An edited fragment (M, T) keeps the slug it has; any other
# status is held to the rule. The fragment is often authored before the PR
# exists, so its slug is a guess (the next number after the latest PR or issue;
# both share one number space); this check is what turns that guess into a gate.
# Only fragments present in the tree count: the release PR deletes every
# fragment, and a deleted path (status D) must not be
# compared to its number.
check_pr_slug() {
  local status line base slug
  [[ -n "$PR_NUMBER" ]] || return 0
  while IFS=$'\t' read -r status line; do
    [[ "$status" == "M" || "$status" == "T" ]] && continue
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
