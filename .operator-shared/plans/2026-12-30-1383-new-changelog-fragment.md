---
description: 'Implementation spec for #1383 slice 5: port scripts/new-changelog-fragment.sh to devtool new-changelog-fragment with race-safe no-clobber creation.'
read_if: 'Implementing #1383 or devtool new-changelog-fragment; changelog.d fragment creation, gh issue-number guess, atomic hard-link publication.'
---

# Port `new-changelog-fragment.sh` to `devtool new-changelog-fragment` (#1383, slice 5)

Part of [#1380](https://github.com/inoio/agents-sandbox/issues/1380). Self-contained; reuses the shared `gh` and `git`
runners and needs no new shared helper.

## Goal

Move changelog fragment creation into `devtool new-changelog-fragment`, preserving numbering, text normalization,
repository-root placement and race-safe refusal to overwrite an existing fragment.

## Contract

Command: `devtool new-changelog-fragment <type> <description> [<number>]`

- `<type>` is exactly `added`, `changed`, `deprecated`, `docs`, `fixed`. Wrong argument count or type prints usage to
  stderr containing `usage:` and the five types, exit 2.
- `-h`/`--help` prints help to stdout and exits 0. Missing extra arguments are usage errors; `--help` is only recognized
  by the normal wrapper handling, not as a description value.
- Without `<number>`: call the shared `gh.Runner` as
  `gh api 'repos/{owner}/{repo}/issues?state=all&sort=created&direction=desc&per_page=1' --jq 'if length == 0 then 0 else .[0].number end'`.
  The response must match `^[0-9]+$` (trailing newline stripped by the runner only); parse base 10 (leading zeros are
  accepted here), add one. `gh` failure writes `gh.Stderr` and returns `gh.ExitStatus`; unusable response prints
  `new-changelog-fragment: unusable API response: <quoted-response>` exit 1 and creates nothing.
- Explicit `<number>` must match `^[1-9][0-9]*$`; otherwise `new-changelog-fragment: number must be a positive integer:
  <number>` exit 2 and create nothing.
- `text = description`; if it does not end with `\(#[0-9]+\)$`, append ` (#<number>)`. Write `text + "\n"` with mode
  0644.
- Resolve repository root with `git rev-parse --show-toplevel` via the shared `git.Runner` in the current working
  directory. A git failure propagates captured stderr and git exit status (failing-git contract).
- Destination is `<root>/changelog.d/<number>.<type>.md`; print the destination path plus newline to stdout.
- No-clobber behavior:
  - if destination already exists (any entry), print `new-changelog-fragment: already exists: <destination>` exit 1
    before creating `changelog.d`;
  - create `changelog.d` (0755), create a unique temporary file in that directory named `.new-changelog-fragment.*`,
    write the text, chmod 0644, then publish with `os.Link(temp, destination)`; if link reports EEXIST print the same
    `already exists` diagnostic exit 1 and leave the existing destination untouched; other link/write errors report the
    error and exit 1;
  - always remove the temporary file on every failure path; never use rename-overwrite.
- Do not add the command to `cancellationAwareCommands`.

## Implementation shape

- Create `internal/devtool/changelog/`:
  - `fragment.go` with options and `Run(ctx, gitRunner git.Runner, ghRunner gh.Runner, options, stdout, stderr) int`
    (`git.DefaultRunner()`/`gh.Default()`/current working directory in production).
  - An unexported directory-creation seam (for example `var makeDirectory = os.MkdirAll`) called after the initial
    existence check and before temporary creation, so a test can plant the destination between the check and
    publication; publish via `os.Link` and classify EEXIST.
  - Tests with fake git/gh runners: next number (including leading-zero API response), empty-page 0, explicit number,
    existing reference preserved, all types, invalid type/number, unusable response, gh failure stderr/status, git root
    failure stderr/status, subdirectory root, existing destination refusal, concurrent-planted destination race, temp
    cleanup and mode 0644.
- Create `cmd/devtool/new_changelog_fragment.go` and register `new-changelog-fragment` in `cmd/devtool/main.go` (root
  help, missing-subcommand list, switch).

## Tests and parity

- Convert all cases in `test/scripts/new_changelog_fragment_test.go` from `RunScript` to `RunDevtool` using the existing
  fake `gh` (`NEW_CHANGELOG_FRAGMENT_FAKE_GH`/argv log) as the parity oracle; keep every assertion and add CLI help and
  missing-argument usage coverage.
- Replace the bash `mkdir`-override race test with the Go package seam test that plants the destination after the
  existence check and before link publication; assert exit 1, `already exists`, destination content unchanged and no
  temporary fragment left behind.
- Add the failing-git contract test via the package seam (stderr and exit status propagated).
- `RunDevtool` plus `trackDevtoolInputs` tracks the Go sources.

## Wiring and docs

- Delete `scripts/new-changelog-fragment.sh` after parity passes.
- Update `CONTRIBUTING.md`, `changelog.d/README.md`, `.operator-shared/guides/github-workflow.md`, and the
  `new-changelog-fragment.sh` command references in `.operator-shared/plans/2026-12-29-1605-shell-completion.md` to
  `./scripts/devtool.sh new-changelog-fragment`.
- `Makefile`: keep `new-changelog-fragment-test` through `RunDevtool`; update `internal/devtool/changed/changed.go` target
  mapping and `test/scripts/changed_targets_test.go`.
- Update `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md`,
  `.operator-shared/specs/ci/quality-gates.md`, `.operator-shared/specs/ci/changelog-fragments.md` and
  `.operator-shared/specs/testing/shell-script-harnesses.md` references.
- Add `changelog.d/<PR>.changed.md`.

## Acceptance

- `go test ./internal/devtool/changelog ./test/scripts -run 'TestNewChangelogFragment|TestChangedTargets'`
- `make new-changelog-fragment-test` and `make check`
- No tracked `scripts/new-changelog-fragment.sh`.

## Non-goals

- Numbered (`-1`) fragment creation, changing the fragment shape rules, or changing the `gh` query.
- Porting the bash base-SHA resolver (later ported in `devtool event-base`).
