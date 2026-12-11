#!/usr/bin/env bash
# Print the per-commit authorship the changelog presence rule reads.
#
# Each output block is one commit:
#
#   <RS><name>
#
#   <changed path>
#   ...
#
# <RS> is the ASCII record separator (0x1e), a byte Git quotes inside a path, so
# a path can never be read as an author record.
#
# `ci/check-changelog.sh --history FILE` reads this format to decide that a
# changed path is a dependency-bot path: every commit that touches the path must
# be bot-authored. See .operator-shared/specs/ci/ci-pipeline.md.
#
# Rename detection is disabled so a rename reports the same two paths here as
# `git diff --no-renames --name-only`, which the presence rule scans.
#
# A merge's own edit belongs to no parent commit, but a clean merge that combines
# independent edits to one file must not be attributed to the merger. Recompute
# Git's automatic merge result and report only the paths that differ from it, so
# a clean combination contributes nothing while a conflict resolution (or any
# other edit beyond the automatic result) is attributed to the merger.
#
# Usage: ci/changelog-history.sh BASE HEAD
# Exit status is non-zero when git fails; the caller must discard a partial
# history rather than let it exempt a path it never saw.

set -euo pipefail

base="${1:?usage: ci/changelog-history.sh BASE HEAD}"
head="${2:?usage: ci/changelog-history.sh BASE HEAD}"

# Attribution walks commits reachable from HEAD but not BASE. That is the whole
# changeset only when BASE is an ancestor of HEAD; a force-update's endpoint diff
# also reflects the history it dropped, so print nothing and let the presence
# rule run without the exemption.
if ! git merge-base --is-ancestor "$base" "$head"; then
  exit 0
fi

git log --no-merges --format='%x1e%an' --name-only --no-renames "${base}..${head}"

# report_merge_edits SHA: print SHA's author and the paths its merge result
# changed beyond Git's automatic merge of its parents.
report_merge_edits() {
  local sha="$1" author auto_output auto_tree paths
  local -a parents=()
  read -r -a parents <<<"$(git rev-list --parents -n1 "$sha")"
  sha="${parents[0]}"
  author="$(git log -1 --format='%an' "$sha")"

  if [[ "${#parents[@]}" -eq 3 ]]; then
    # A conflicted automatic merge exits non-zero but still writes a tree with
    # the conflict markers, which is exactly the comparison baseline wanted.
    auto_output="$(git merge-tree --write-tree "${parents[1]}" "${parents[2]}" 2>/dev/null || true)"
    auto_tree="${auto_output%%$'\n'*}"
    [[ -n "$auto_tree" ]] || return 0
    paths="$(git diff --no-renames --name-only "$auto_tree" "${sha}^{tree}")"
  else
    # An octopus merge has no merge-tree baseline; the combined diff is the
    # conservative fallback (it may include a clean same-file combination).
    paths="$(git show --cc --format= --name-only --no-renames "$sha")"
  fi

  [[ -n "$paths" ]] || return 0
  printf '\x1e%s\n\n%s\n' "$author" "$paths"
}

while IFS= read -r merge; do
  report_merge_edits "$merge"
done < <(git rev-list --merges "${base}..${head}")
