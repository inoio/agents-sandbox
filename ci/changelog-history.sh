#!/usr/bin/env bash
# Print the per-commit authorship the changelog presence rule reads.
#
# Each output block is one commit:
#
#   AUTHOR <name>
#
#   <changed path>
#   ...
#
# `ci/check-changelog.sh --history FILE` reads this format to decide that a
# changed path is a dependency-bot path: every commit that touches the path must
# be bot-authored. See .operator-shared/specs/ci/ci-pipeline.md.
#
# Rename detection is disabled so a rename reports the same two paths here as
# `git diff --no-renames --name-only`, which the presence rule scans.
#
# A merge's own conflict-resolution edit (an "evil merge") belongs to no parent
# commit. `--cc` lists only the paths that differ from every parent, so a clean
# merge contributes no path while a manual edit is attributed to the merger.
#
# Usage: ci/changelog-history.sh BASE HEAD
# Exit status is non-zero when git fails.

set -euo pipefail

base="${1:?usage: ci/changelog-history.sh BASE HEAD}"
head="${2:?usage: ci/changelog-history.sh BASE HEAD}"

git log --no-merges --format='AUTHOR %an' --name-only --no-renames "${base}..${head}"
git log --merges --format='AUTHOR %an' --name-only --no-renames --cc "${base}..${head}"
