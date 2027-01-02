# Contributing to agents-sandbox

Thanks for considering a contribution. This guide explains how to build, test, and submit changes.

## Project overview

The layout is a standard Go module:

- `cmd/agents-sandbox` — the CLI entry point
- `internal/` — packages for sandbox lifecycle, VM control, image building, pruning, config, and more
- `docs/` — user documentation

## Development environment

- **GNU Make** — `make check`/`make verify` delegate to `scripts/check.sh`, so they no longer need GNU
  Make's `-O` (output-sync). Install GNU Make with `brew install make` and call it as `gmake`, or add
  `$(brew --prefix make)/libexec/gnubin` to `PATH`, if a target requires it over macOS's system `make`
  (3.81).
- **Go** — version pinned in `.go-version`, managed via goenv
- **golangci-lint** — used by `make lint` and `make fmt`
- **Docker** — for building the runner image (`agents-sandbox build`)
- **zig** — only needed for cross-compiling release binaries (`make build-release`)

Run `make bootstrap` once to install the pinned Go, golangci-lint, and Zig. `gotestsum` is fetched on demand via
`go run` for `make coverage-junit`, so no separate install is needed.

### Bootstrap

`make bootstrap` requires [goenv](https://github.com/go-nv/goenv) (install via
[Homebrew](https://github.com/go-nv/goenv#installing) or [manually](https://github.com/go-nv/goenv/blob/master/INSTALL.md))
and installs:

- **Go**, at the version pinned in [`.go-version`](.go-version) — via goenv.
- **golangci-lint**, at the version pinned in the [`Makefile`](Makefile) — via goenv tools.
- **zig**, at the version pinned in the [`Makefile`](Makefile) — for cross-compiling release binaries
  (`make build-release-all`).

`make bootstrap` is idempotent: it skips a tool that is already installed at the pinned version. The `Makefile` is the
source of truth for the golangci-lint, Zig, and gotestsum versions; the Go version lives in `.go-version`. The
`.agents-sandbox/Dockerfile` carries its own matching versions for the runtime runner image, which is built separately.

#### Zig and `darwin` cross-compilation

Zig is installed under `~/.local` (`~/.local/zig-<arch>-<os>-<version>`) and `make bootstrap` symlinks it into
`~/.local/bin`, so no `sudo` is needed. It also keeps a stable `~/.local/zig` install-root symlink, and copies the macOS
linker stubs (`.github/stubs/*.tbd`) into that zig's `lib/libc/darwin`. zig ships the macOS headers but not these
framework/library stubs, so without them `make build-release` for `darwin/arm64` fails to link `CoreFoundation`,
`Security`, and `resolv`.

`~/.local/bin` is on `PATH` by default on most Linux distributions but **not** on macOS. If `zig` is not found after
bootstrapping, `make bootstrap` says so; the fix is to add `~/.local/bin` to your `PATH` and open a new shell.

`make bootstrap` only manages that zig. If `PATH` resolves `zig` to an installation elsewhere — a Homebrew or system
zig — bootstrap leaves it untouched and warns: once that it resolves outside the managed install, and again if it cannot
find the macOS cross-compile stubs under that zig. To let the managed install win instead, put `~/.local/bin` ahead of
the other zig on `PATH`. Bootstrap decides what to install from the managed zig on disk, so a managed install that is
not on your `PATH` is not re-downloaded.

## Common commands

Run these from the module root:

| Command              | Purpose                                                    |
|----------------------|------------------------------------------------------------|
| `make test`          | Run the test suite                                         |
| `make test-race`     | Run the test suite under the race detector                 |
| `make test-scrubbed` | Run the suite in a hermetic envelope (temp copy + scrubbed env + sentinel pass) |
| `make test-hermetic` | `test-scrubbed` plus a loopback-only network namespace (strict; Linux) |
| `make fuzz`          | Fuzz the parsers for `FUZZTIME` per target (default `30s`)  |
| `make vulncheck`     | Scan for reachable vulnerabilities (`govulncheck`)         |
| `make compile-all`   | Compile all code incl. `integration`-tagged test files      |
| `make lint`          | Run the linter                                             |
| `make fmt`           | Format all source files                                    |
| `make check`         | Format, lint, test, and the brain check — prints one line per target (runtime; CPU seconds and lane on failure or `CHECK_DETAIL=1`), a total, and failing logs (a live status line on a terminal); run before finalizing any change |
| `make check-docs`    | Finalize a docs/brain-only change: brain check and documentation links, without the Go-heavy targets |
| `make check-local-changes` | Fast inner loop: run only the checks the uncommitted working tree affects (lint scoped to the changed packages); skip it when `make check` follows soon and run `make changelog-presence` instead |
| `make check-branch-changes` | Fast inner loop: run only the checks the branch (since `origin/main`) affects (lint scoped to the changed packages); skip it when `make check` follows soon and run `make changelog-presence MODE=branch` instead (`BASE=<ref>` for another base) |
| `make verify`        | Read-only CI-parity check: format-check, lint, test, race, vulncheck, deadcode |
| `make build`         | Build the `agents-sandbox` binary                        |
| `make coverage`      | Run tests and print the coverage total                     |
| `make coverage-junit`| Run tests, write coverage + JUnit XML (`junit.xml`)        |
| `make coverage-patch` | Run tests and report uncovered added Go lines vs `BASE`; commit Go, `.codecov.yml`, and `go.mod` changes first (see `.operator-shared/specs/testing/test-coverage.md`) |
| `make check-base-merge` | Merge `BASE` into a temporary copy of HEAD, report conflicts, and compile the merged tree (run only in a trusted checkout and pass only a trusted base: Git honors repository-local config and the merged Makefile runs with your account's authority); a fresh base exits without compiling (`make compile-all` checks a fresh base) |
| `go mod tidy`        | Sync `go.mod` / `go.sum` after changing imports            |

## Writing code

- Prefer self-explanatory code to comments.
- Keep abstractions minimal. Prefer small, focused files with one clear responsibility.
- Follow Go conventions: idiomatic error handling, no globals where avoidable.

### Formatting

Use `make fmt` (which runs `golangci-lint fmt`). Do not hand-format or use plain `go fmt`.
The formatters are `gofumpt`, `gci`, and `golines` (120-column): imports are grouped into standard
library, third-party, and this module (in that order) by `gci`, and `goimports`/`gofmt` are not used
(their behavior is fully covered by `gofumpt` + `gci`). CI enforces this with `make validate-fmt`.

### Linting

Use `make lint` (`golangci-lint run --build-tags 'integration msb microsandbox_ffi_path' ./...`), which includes `vet`
and covers the build-tagged `integration`/`msb`/`microsandbox_ffi_path` files.

## Testing

This project defaults to **test-driven development**:

1. Write a failing test first.
2. Confirm it compiles and fails for the expected reason.
3. Implement the change.
4. Confirm the test passes.

- Every new or changed CLI command or flag should be covered in `cmd/agents-sandbox/cli_*_test.go`.
- Add focused unit tests for internal functionality with each implementation.
- Do manual tests and run the full suite with `make check` before submitting.
- `make verify` is the CI-parity check and additionally runs `make test-race` (race detector) and `make vulncheck`
  (`govulncheck` against the Go vulnerability database; needs network on first run). CI runs each as its own job, so run
  `make verify` when a change touches concurrency or dependencies.
- `make test-scrubbed` and `make test-hermetic` run the default suite decoupled from the execution environment: a module
  copy outside any git checkout, a scrubbed environment, and the host-figure sentinel pass. `test-scrubbed` is the floor
  (it also runs on macOS); the strict `test-hermetic` (Linux) adds a loopback-only network namespace and so runs as uid 0
  — a permission-denial fixture must induce the failure through a package seam, never `chmod`. The suite must stay green
  under both. The `hermetic` CI job is required on a pull request and on a release tag (`release.needs`), so a red
  envelope refuses to publish; promotion to the default `make test` follows a measured runtime budget, not a date.
  See `specs/testing/hermetic-envelope.md`.
- `make deadcode` fails when production code cannot be reached from any `main` package — code only tests call. It
  analyses the default, `integration`, `msb`, and `integration msb` configurations and unions the findings, so a function
  only a tagged build reaches still fails. When unreachable code is deliberate (a test seam, an internal extension
  point), record the reason where it lives with `//deadcode:ignore reason="..."`: in the declaration's doc comment (or as
  a trailing comment on it), or in the comment block above its `package` clause to excuse a whole file. The reason is
  required, and a marker that excuses nothing fails the gate, so markers cannot rot. `PKG=./cmd/...` narrows the analysis
  for inspection and skips the stale-marker pass; the analysis needs cgo. It is a required merge check, but deliberately
  not a release prerequisite, and `make check` runs only the gate's own script test (`make deadcode-test`).
- `make fuzz` drives the fuzz targets for a bounded `FUZZTIME` per target (`FUZZPKG` narrows it to one package,
  `FUZZTARGET` to one target). The seed corpus
  and any committed crasher run under `make test`, so a crasher is a regression test first; the `fuzz` workflow explores
  the targets nightly and on manual dispatch, and nothing is gated on it, so a red run reports a crasher instead of
  blocking a merge. A crasher it finds comes back as a build artifact to commit as a seed.
- `make mutation` runs [gomutants](https://github.com/gomutants/gomutants) on demand: it mutates the code and reports the
  mutants the tests do not notice. A surviving ("LIVED") mutant is either a missing assertion or a mutation that cannot
  change behaviour. By default it covers the whole module but only lines changed since the last release tag
  (`PKG=./internal/foo` narrows it to one package; `FULL=1` runs every line). `WORKERS` defaults to as many parallel workers as the
  machine's memory holds at the per-mutant memory cap `MEMORY_CAP` (gomutants' `2GiB` default; `off` disables it). It is **never** a gate — not in
  `make check`, `make verify`, or as a required CI check — and a package takes minutes. Triage each survivor you take
  on: strengthen the test so the mutant now fails, delete the redundant construct, or record the reason in the source next
  to the mutant with `// gomutants:disable <TYPE> reason="..."`. Handle your pull request's survivors before it is
  merged. A survivor left open is tracked debt, not a merge blocker. The `mutation` workflow is an advisory signal, not a
  check: it sweeps every PR that
  touches code automatically (docs-only PRs are filtered out; the sweep covers just that PR's changeset — lines changed
  since the merge base with its base branch), posting each survivor as an inline `::warning::` on the diff (GitHub shows
  at most ten), a sticky PR comment with the totals and the complete survivor list, and a `mutation-report` artifact.
  Because gomutants has no threshold, the job stays green on survivors; a red run means the sweep failed, and nothing is
  ever gated on it.
- The `integration`-tagged docker-build suite is excluded from `make test` (~10 minutes). It is a **required** check that
  runs for real on the merge queue and on releases, and is label-only on a PR: applying the persistent `run-integration`
  label pre-flights the cached build on the PR head after a queue failure (the label stays, so later pushes run it again;
  remove it once the queue passes). It is cached through a GHCR BuildKit cache (an image-affecting `main` push writes the
  `buildcache` tags and re-exports only changed layers; readers restore from it); an image-affecting code merge to `main`
  runs only the cache-writer job rather than re-running validation (a code-affecting non-image merge runs only `changes`).
  Run it locally with `make test-integration`. The nightly workflow runs the scheduled cold (uncached) build
  (`integration-fresh`) and the podman engine build off the merge path. The same suite also runs against rootless podman,
  kept opt-in behind the persistent `run-integration-podman` label and run on the nightly schedule: podman advertises only
  the classic builder, so it neither exercises the BuildKit path nor uses the cache, and it stays a tested engine without
  adding the build to every PR. Labels apply to drafts too: a label-triggered job may run on a draft while the label is
  present.
- The `msb`-tagged suites (`make test-msb`, `make test-msb-journeys`) start real microsandbox VMs, so they need a KVM
  host. `make compile-all` compiles them on every PR. A GitHub-hosted job
  (`.github/workflows/msb-suite.yml`, on x64 Linux only, as parallel smoke and two harness-group journeys shard jobs) runs them in two tiers:
  a nightly, manually dispatched best-effort acceptance run (`.github/workflows/msb.yml`), and a pull-request run
  (`.github/workflows/msb-pr.yml`)
  gated on the `harness` classification: smoke runs on a ready PR when a change can affect a harness start (an agent
  profile, the launcher run path, the runner image, the SDK adapter, the suite, or the module pin), and journeys are an
  opt-in preflight that runs on a PR when the persistent `run-msb-journeys` label is present (applied to a draft too).
  The journeys shard contexts must not be added to the ruleset, and smoke is not safe to require directly because a
  skipped reusable-workflow caller may not report its nested `… / msb (nested)` context; a required msb result needs a
  non-matrix fixed-name job with `if: always()` checking the suite jobs' results, with only that job required.
  The development VM is itself a nested-virt sandbox that opens `/dev/kvm`, so when the host supports nested
  virtualization the same `make test-msb` and `make test-msb-journeys` targets run there; the nested tuning comes from
  `AGENTS_SANDBOX_MSB_*` in its environment, not from a separate target. Every msb make target takes one per-checkout
  lock, so a host run and an in-sandbox run of the same checkout cannot contend; a direct `go test -tags msb` run is
  not locked. The launcher reads the values from its project config when it creates the VM — in the bare layout, the
  bare root's `.agents-sandbox/env` (a symlink to the `config` worktree's copy, not a worktree-local file). Put them
  there first, then recreate the dev VM, ending any other attached client first since the launcher then prompts and its
  default keeps the current VM; recreating while that file lacks them still boots with host defaults.

## Documentation

Keep user documentation current with any behavior change:

- `README.md` for anything visible at a glance (quick start, installation, badges).
- `docs/` for commands, configuration, sandbox lifecycle, and troubleshooting.

User-facing docs follow [`STYLEGUIDE.md`](STYLEGUIDE.md).

If you change a CLI command or flag, update the relevant docs in the same PR.

## Submitting a PR

1. Open an issue first if the change is non-trivial, so the approach can be discussed.
2. Create a focused branch with a descriptive name.
3. Make your changes, following the testing and formatting rules above.
4. Add a `changelog.d/` fragment for any change that touches production code (see [Changelog & versioning](#changelog--versioning)).
5. Run `make check` and make sure it passes. Before pushing a fix round, commit all changes intended for the push (including the changelog fragment), resolve the PR's base repository and branch once from `gh pr view <n> --json url,baseRefName` (the PR URL names the base repository, and for a stacked or release PR the branch is not `main`), match the `<owner>/<repo>` from the PR URL against a `git remote -v` URL, and fetch the branch into that remote's tracking ref with `scripts/fetch-base.sh <remote> <base-branch>` and pin the fetched commit: `base_ref="$(scripts/fetch-base.sh <remote> <base-branch>)"` then `base="$(git rev-parse "$base_ref^{commit}")"` (the fetch runs with hooks disabled and automatic maintenance suppressed), so both checks evaluate the same snapshot even if another fetch moves the tracking ref. Pass the pinned commit quoted to `make check-base-merge BASE="$base"`, and rerun it if `HEAD` changes. The scripts normalize an unprefixed `<base>` under `origin/<base>` and fetch `origin` (resolving a symbolic remote-tracking base such as `origin/HEAD` to its target branch and using the fully qualified tracking ref `fetch-base.sh` prints, so a colliding tag or local branch cannot shadow it), but use a full commit SHA or an explicit non-origin ref as given without fetching it, so fetch the base remote first. `BASE` is passed as literal data, including `$` and shell metacharacters. Run these checks only in a checkout whose working tree, Makefile, and Git configuration you trust: the Git commands honor repository-local configuration, and `make check-base-merge BASE="$base"` executes the merged tree's Makefile and build scripts with your host account's authority, so pass only a base ref you trust. When HEAD already contains the base it exits without compiling, so run `make compile-all` separately when you need a fresh-base compile check. A passing trial merge needs no branch merge: leave HEAD untouched and push; act only on a reported conflict or compile failure, since the merge queue integrates the base. When production Go changed, commit Go, `.codecov.yml`, and `go.mod` changes first, then run `make coverage-patch BASE="$base"`; see `.operator-shared/specs/testing/test-coverage.md`.
6. Run `make changelog-presence MODE=branch` (with `BASE="$base"` for a pinned base other than `origin/main`) so a production-code change without a committed fragment, or a fragment with the wrong slug fails here rather than in CI; the slug is checked against the branch's PR (auto-detected, or `PR=<n>`). An untracked `changelog.d/` file satisfies the local check but not CI. A "base ref unresolvable" message means nothing was checked — fetch and resolve the base, then rerun.
7. Open a pull request and fill out the template.
8. Address review feedback in separate commits, so reviewers see what changed. Before the PR is merged, regroup
   them into meaningful commits: `main` takes merge commits, so each commit of the branch lands.

### Merging

`main` and `release/*` branches merge through a **merge queue**. Once a PR is approved and its required checks (`lint`,
`test`, `race`, `deadcode`, `changelog`, `integration`, `hermetic`) pass, add it to the queue (a maintainer can, and
anyone with write access can in the PR's merge box). The queue builds your branch on top of the current base branch
**plus the PRs ahead of you**, re-runs the required checks on that combined tree, and merges it only if they pass. This is
what stops two independently-green PRs from breaking the branch together, without anyone hand-rebasing before merging.

If a required check fails on that combined build, the queue drops your PR and leaves the reason on the timeline; fix it
and re-add the PR. Applying the persistent `run-integration` label pre-flights the cached docker build on the PR head
before re-enqueueing; the label stays, so every later `synchronize` runs it again — remove it once the queue passes.
`run-msb-journeys` and `run-integration-podman` work the same way for the journeys shards and the podman suite. `race`,
`deadcode`, and `changelog` are required and run their job on every non-draft PR and merge-group event — a job-level skip
would report success without running, so a docs-only change runs them too. `changelog` runs its whole body; the four Go
jobs (`lint`, `test`, `race`, `deadcode`) skip only their heavy toolchain steps inside the job for an execution-inert
changeset, but the check itself still runs (`test`, `race`, and `deadcode` skip draft PRs wholesale). `integration` is
required and runs for real on the merge queue and on a `run-integration`-labeled PR; an unlabeled PR skips it (a skipped
required check reports success). `hermetic` is required and skipped on the queue (a skipped required check reports
success); the podman suite is not in the queue either.

## Changelog & versioning

- The project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Release tags are `vMAJOR.MINOR.PATCH`
  (e.g. `v0.1.0`); releases and the `version` command use the bare version (e.g. `0.1.0`).
- A fix that must also reach a shipped line carries the `needs-backport` label on its issue. That label is
  the only trigger: a fix without it is intentionally `main`-only. It is a permanent record — the audit, not the
  label, decides done-ness. `scripts/devtool.sh enqueue-pr` copies the label onto the PR when the fix enters the merge
  queue, and the nightly `backport-audit` workflow reports merged `needs-backport` PRs whose commits never reached
  `release/<major>.<minor>`, opening the missing backport PRs.
- Add a changelog **fragment**, don't edit `CHANGELOG.md`. For any user-visible change, create
  `changelog.d/<slug>.<type>.md`: `<slug>` is the PR number and `<type>` one of `added`, `changed`,
  `deprecated`, `docs`, `fixed`. The file holds one bullet's text, without the leading `- `, wrapped
  like the rest of the changelog; end that text with a `(#<number>)` reference — the PR number when no
  issue applies — so the release entry links to the change. The helper
  `./scripts/devtool.sh new-changelog-fragment <type> <description> [<number>]` writes the fragment and appends
  that reference; when the change closes an issue, put `(#<issue>)` at the end of the description
  yourself, otherwise the helper appends the PR number. Without `<number>` the helper numbers the
  fragment with the next issue/PR number — the two share one number space — which is a guess, so pass
  the real PR number once the PR exists; if the guessed number changes, rename the file and update the
  reference the command added, since the `changelog` check fails a PR whose fragment slug is not its own
  number. A change spanning two sections uses two files; several entries of the same type are numbered
  (`103.changed-1.md`, `103.changed-2.md`). The required `changelog` check enforces a fragment for
  production-code changes; a docs-only or test-only change needs none, and a Dependabot pull request is
  exempt because the bot cannot author one (the check still validates the naming of any fragment it adds). To catch a missing fragment
  before you push, commit it and run `make changelog-presence MODE=branch` (with `BASE=<ref>` when the
  branch is based on something other than `origin/main`, such as a stacked PR). Branch mode also checks
  the slug of each added fragment against the branch's PR (`PR=<n>` overrides the `gh` lookup). Editing a
  fragment already on the base is allowed but does not count as the change's own. Only committed files
  reach CI, so an untracked fragment passes locally and fails there, and an unresolvable base makes the
  check skip rather than fail — resolve it and rerun. `CHANGELOG.md` is assembled from the fragments at
  release time, so no two pull requests touch it. See `changelog.d/README.md`.

## Security

If you find a security vulnerability, do not open a public issue. Report it privately per `SECURITY.md` (or open a
private/confidential issue) so it can be addressed before disclosure.