---
description: 'Contract for per-PR changelog fragments in `changelog.d/`: the `<slug>.<type>.md` name, one-bullet content, `held/`, deterministic assembly at release, and the required shape/presence/slug check.'
read_if: 'Authoring a changelog fragment, changing `devtool check-changelog`, `internal/devtool/changelog`, or the `changelog` job, deciding a fragment''s type/slug/ordinal, assembling a release''s changelog, or diagnosing a missing, duplicated, or misnamed fragment.'
---

# Changelog fragment contract

A behavior change is recorded as a per-PR fragment file rather than an edit to `CHANGELOG.md`, so parallel pull requests cannot conflict.

## Changelog fragments

Every behavior change adds a bullet under `CHANGELOG.md`'s `## [Unreleased]`, so any two PRs that share only that anchor conflict when the merge queue builds them together. `CHANGELOG.md merge=union` cannot fix this: GitHub's server-side merge and merge-queue build ignore `.gitattributes` merge drivers (evidence in `../../research/github-merge-drivers.md`). The fix is to stop editing one shared file.

### The fragment contract

A fragment is one file in `changelog.d/` at the repository root:

- **Name**: `<slug>.<type>.md`.
  - `<type>` is one of `added`, `changed`, `deprecated`, `docs`, `fixed` — exactly the `CHANGELOG.md` section.
  - `<slug>` is the **PR number** (unique by construction, which removes the conflict). An issue number is not: two PRs that close the same issue collide. A descriptive slug is not used either. The bullet text ends with a `(#<number>)` reference — the PR number when no issue applies, otherwise the issue number — so the filename needs only uniqueness and the release entry links to the change.
  - Several entries of the same type from one PR number them: `<slug>.<type>-<n>.md`, `<n>` from `1`. A single entry omits the ordinal.
- **Content**: exactly the text of one `CHANGELOG.md` bullet, without the leading `- `, continuation lines indented two spaces. One fragment becomes one bullet; a change spanning two sections uses two fragments.
- The directory may carry a short `README.md` (rendered in GitHub's directory view, read by agents). The check ignores the towncrier-standard set — `README.md`, `README.rst`, `README`, `.gitignore`, `.gitkeep`, `.keep`.
- `held/` is the only permitted subdirectory, and it holds fragments only — never another directory. It holds a feature's fragments when the code is on `main` but the changelog entry waits for a later release (learn mode behind `experimental.learn-mode` held its fragments this way). Assembly reads the top level only, so a held fragment is invisible to it; the release that ships the feature restores the files to `changelog.d/` first. A held fragment follows the same name and content rules as a top-level one, and a pull request does not add new held fragments outside a release cut.

### Assembly contract

Fragments are assembled by the release process; there is no separate tool and no continuous writer to `main`. Between releases, `changelog.d/` is the live record.

- **Order**: sections in the fixed order `Added`, `Changed`, `Deprecated`, `Docs`, `Fixed`; within a section, fragments ordered by filename ascending, so assembly is deterministic.
- **Emission**: each fragment's first line is prefixed with `- ` and its remaining lines follow verbatim; the bullet is appended to its section's list.
- **Target**: at release the assembled content forms the new `## [X.Y.Z] - <date>` section, with any legacy `[Unreleased]` entries curated per the release process; the fragment files are deleted in the same change.
- The result keeps the Keep-a-Changelog shape and section headings. The vocabulary is closed: a new section is a deliberate change to this contract.

### Enforcement contract

Three rules, enforced by the dedicated `changelog` check (`devtool check-changelog`, backed by `internal/devtool/changelog`) that is a required status check. It runs on `pull_request` with all three rules and on `merge_group` with the shape rule only: presence and slug are pull-request gates, and branch protection without bypass actors means no change reaches `main` or `release/*` without that run. It decides the presence rule internally from the pull request's diff rather than gating its own execution on the changeset. The command takes `ROOT` (default `DEVTOOL_REPO_ROOT`, else the working directory), `--changed-status FILE`, `--pr NUMBER`, and `--author LOGIN`; shape violations and the summary print on stdout, and usage errors exit 2.

- **Shape** (every run): every file in `changelog.d/` matches `<slug>.<type>.md` (or `<slug>.<type>-<n>.md`) with a known type and does not start with `- `, except the ignored names; the same rule covers the files inside `held/`, which is the only subdirectory the directory may carry, and no directory may sit below it. A held fragment is validated where it stands so a malformed one cannot sit dormant until the release that restores it.
- **Presence** (from the pull request's changeset): a changeset that touches production code must add at least one top-level, non-ignored fragment (status `A`, or `??` for an untracked one locally); an edited fragment does not count. "Production code" is the complement of the shared `classify.IsInert` predicate — `docs/`, `.operator-shared/`, `Formula/`, `.github/ISSUE_TEMPLATE/`, `.agents-sandbox/`, `.agents/`, `.idea/`, `opencode.jsonc`, `.coderabbit.yaml`, any `*.md`, and `.gitignore` are exempt — minus a further exemption for test code (`*_test.go`): a test-only changeset needs no fragment. An ignored name or a nested path under `changelog.d/` does not count. A Dependabot pull request is exempt because the bot cannot author a fragment: the job passes `github.event.pull_request.user.login` as `--author`, and the checker waives presence for `dependabot[bot]`/`app/dependabot` while still validating the shape of any fragment it adds. Presence runs only on the pull request; the merge queue re-runs the shape rule because each constituent pull request already passed presence and slug.
- **Slug** (`pull_request` events, where the number is known): a fragment the changeset adds must be present in the tree and its `<slug>` must equal the pull-request number, turning the add-before-the-PR-exists guess into a gate. `devtool check-changelog` takes `--pr NUMBER` for this; the CI job passes `github.event.pull_request.number`. A deleted fragment (the release PR removes every fragment when assembling `CHANGELOG.md`) is skipped, so the release PR is not compared against old numbers. Locally, `make changelog-presence MODE=branch` applies the presence and slug rules (auto-detecting the branch's PR through `gh` unless `PR=<n>` is set).

A fragment already on the base (status `M` or `T`) may be edited by any changeset, whatever its slug. It satisfies neither rule, so the checker needs statuses: it takes the changed list as `git diff --name-status` emits it (`--changed-status`), and a line without a status fails the check. A status other than `M`, `T`, `A` or `??` is held to the slug and does not count as present.

Every pull request in a [stack](https://docs.github.com/en/pull-requests/reference/stacked-pull-requests) is evaluated as if it targets the stack base, and GitHub sets `GITHUB_BASE_REF` to that trunk; the job therefore passes the branch the pull request directly targets (`github.event.pull_request.base.ref`) as `GH_PR_BASE_REF` and diffs the pull request head (`github.event.pull_request.head.sha`), not the event's merge ref, so presence and slug read the pull request's own changeset rather than the whole stack's or the trunk's. GitHub Actions ignores attempts to override the default `GITHUB_SHA`, so the job passes the head as `PR_HEAD_SHA`, invokes `./scripts/devtool.sh event-base` as `GITHUB_SHA="$PR_HEAD_SHA" ./scripts/devtool.sh event-base`, and diffs against `"$PR_HEAD_SHA"`. Without the direct base a lower pull request's fragment appears in an upper pull request's diff and trips the slug gate; without the head SHA the native-stack merge ref still carries trunk changes merged under the stack base, so a fresh trunk fragment trips the same gate until the branch merges the trunk.

### Transition

Existing `## [Unreleased]` entries stay where they are and are consumed by the next release; they are frozen — from adoption on, no change edits `[Unreleased]` directly. After that first release the section is empty and `changelog.d/` is the only live record. Migrating the current entries into fragments is deliberately not done.

Non-goals: no change to the Keep-a-Changelog format or vocabulary beyond `changelog.d/`; no generation from commit messages/PR titles/labels; no bot or CI commit to `main`.
