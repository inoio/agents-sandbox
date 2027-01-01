---
description: 'Design for porting ci/check-changelog.sh to devtool check-changelog over internal/devtool/changelog, with the shared classify exempt set.'
read_if: 'Changing devtool check-changelog or changelog fragment validation: shape, presence, slug, --changed-status, dependency-bot exemption, or ci-guards exempt-set consolidation.'
---

# Port `ci/check-changelog.sh` to `devtool check-changelog`

Stacked on the check-deadcode port (#1766). The changelog gate moves into
`internal/devtool/changelog` behind `devtool check-changelog`, and its presence rule reuses the
classifier's inert-path predicate instead of keeping a fourth copy of the exempt list.

## Goal

Preserve the fragment shape, presence, and slug rules, diagnostics, ignored names, `held/`
handling, dependency-bot exemption, changed-list status handling, and exit statuses (0 clean,
1 violations or an unreadable changed list, 2 usage) while deleting `ci/check-changelog.sh` and
updating every caller and guard.

## Decisions

- **Command and package:** `devtool check-changelog` in `cmd/devtool/check_changelog.go` over the
  existing `internal/devtool/changelog` package, sharing its fragment types. `Check(CheckOptions, stdout, stderr) int`
  validates `ROOT/changelog.d`, shape always, and presence/slug only when a changed-status file is supplied.
- **Root and options:** positional `ROOT`, else `DEVTOOL_REPO_ROOT`, else the working directory.
  Options `--changed-status FILE`, `--pr NUMBER`, and `--author LOGIN` are accepted in any order;
  unknown flags, missing values, extra positionals, and working-directory errors exit 2. Reports
  and the `changelog: N violation(s) found` summary stay on stdout as the script wrote them; usage
  errors go to stderr.
- **Shared exempt set:** `internal/devtool/classify` exports `IsInert(path)` over its existing
  `InertPattern`. The changelog presence rule treats a path as exempt when `classify.IsInert(path)`
  or it ends in `_test.go`. The exempt list therefore has three homes — `classify/rules.go`
  (shared by the classifier and the changelog check), `mutation.yml`, and `codeql.yml`.
  `devtool ci-guards` drops the bash expression parser and its per-clause mutation tests, and pins
  the changelog helper line containing both `classify.IsInert(path)` and `strings.HasSuffix(path, "_test.go")`.
- **Behaviour:** preserve the script's sorting, relative `changelog.d/...` diagnostics, ignored
  names (`README.md`, `README.rst`, `README`, `.gitignore`, `.gitkeep`, `.keep`), unknown-type vs
  malformed-name split, `held/`-only subdirectory rule, first-line `- ` check, blank changed-list
  line skip, status-less changed-line failure, `A`/`??` presence rule, `M`/`T` slug skip, Dependabot
  (`dependabot[bot]`, `app/dependabot`) presence bypass that still validates shape, and PR slug
  comparison only for top-level fragments present in the tree.

## Wiring and docs

- Delete `ci/check-changelog.sh`; point `make changelog-check` and `make changelog-presence` at
  `./scripts/devtool.sh check-changelog`. `make changelog-checker-test` runs the pure
  `internal/devtool/changelog` package tests.
- CI's `changelog` job gains pinned `actions/setup-go`; its shape step calls
  `./scripts/devtool.sh check-changelog .`, and its pull-request step keeps the status/author/PR
  flags on the devtool invocation. `devtool ci-guards` pins the setup-go step and the new
  shape-step command.
- Convert `test/scripts/changelog_test.go` to `RunDevtool` and update
  `test/scripts/changelog_presence_test.go` to stop copying the deleted script.
- Update changed-target mappings and tests, `specs/ci/changelog-fragments.md`,
  `specs/ci/ci-pipeline.md`, `specs/ci/quality-gates.md`, `specs/testing/shell-script-harnesses.md`,
  the index/catalog entries, and the stale `ci/check-changelog.sh` references in active docs.
  Fold the durable clauses, delete this spec/plan and their catalog entry, and add a changelog
  fragment.

## Non-goals

- Changing fragment naming, content, assembly, held-fragment semantics, or diagnostics wording.
- Porting `ci/event-base.sh` (the next stacked PR).
- Keeping a compatibility environment or script path for the checker.

## Acceptance

- `internal/devtool/changelog` package tests, `cmd/devtool` CLI tests, the converted
  `test/scripts` harness, and `make changelog-check-test`/`changelog-checker-test` pass.
- `ci/check-changelog.sh` is deleted; CI, Makefile, `ci-guards`, and changed-targets refer only to
  `devtool check-changelog`; `make fmt`, `make lint`, `make brain-check`, and the focused gates pass.
