---
description: 'Contract for the auxiliary GitHub workflows that never gate a release: `codeql.yml` scanning, `fuzz.yml` target discovery and budgets, `scheduled-failure.yml`''s failure issues, and `backport-audit.yml`''s missing-backport detection.'
read_if: 'Changing `.github/workflows/scheduled-failure.yml` or `ci/report-scheduled-failure.sh`, or adding a `schedule:` trigger to any workflow. Changing `.github/workflows/codeql.yml`/`fuzz.yml`/`backport-audit.yml`, the CodeQL languages/path filter/default-setup state, the `make fuzz` target or its knobs, or `devtool backport-audit`/`open-backport-pr` (`internal/devtool/backport`) and the `[Tracker] Missing backports` issue.'
---

# Auxiliary workflows

These workflows run beside `ci.yml` and none of them gates a merge or a release.

## CodeQL scanning

Code scanning runs from the committed advanced-setup workflow `.github/workflows/codeql.yml`, not GitHub's default setup. The repository's default setup must remain `not-configured`: the two cannot coexist, and an advanced analysis whose SARIF is uploaded while default setup is enabled is rejected. State is readable/set with `gh api repos/inoio/agents-sandbox/code-scanning/default-setup` (`-X PATCH … -f state=not-configured`).

The scanned languages mirror what default setup covered: `actions`, `go`, and `ruby`. Each is a matrix entry with its own `build-mode` — `none` for the interpreted languages, `autobuild` for Go. Go's autobuild runs with `CGO_ENABLED=1`, matching the Makefile, because the module binds the microsandbox FFI through cgo. The `ruby` entry runs only on `schedule`/`workflow_dispatch`, not `pull_request`, because it scans only the Jekyll `Gemfile` and `docs/**` is ignored. The query suite is the default.

| Trigger | Notes |
|---|---|
| `pull_request` | filtered by `paths-ignore`; `actions` and `go` only; draft PRs skip `analyze` until `ready_for_review` |
| `schedule`, weekly (`27 4 * * 1`) | the depth/coverage run; all three languages |
| `workflow_dispatch` | a manual scan; ignores the paths filter; all three languages |

The `paths-ignore` list is the complement of `ci.yml`'s `changes` **`code`** set and matches `mutation.yml`'s: `**.md`, `docs/**`, `.operator-shared/**`, `Formula/**`, `.github/ISSUE_TEMPLATE/**`, `.agents-sandbox/**`, `.agents/**`, `.idea/**`, `opencode.jsonc`, `.coderabbit.yaml`, `.gitignore`. A change to the workflow files or any code is not ignored, so `codeql.yml` edits scan themselves. Because `docs/**` is ignored wholesale, the Jekyll Gemfile is scanned only by the schedule/dispatch runs. CodeQL is **not** a required branch check, so a skipped or failing scan never blocks a merge.

Invariants: default setup stays disabled while this workflow is the scanner (re-enabling it silently breaks the upload); a language dropped from the matrix is a coverage loss invisible to CI, so all three stay until deliberately retired; `on.pull_request.types` repeats the defaults and includes `ready_for_review`, and the `analyze` job carries the shared draft gate (`github.event_name != 'pull_request' || github.event.pull_request.draft != true`) so drafts skip the scan while `ready_for_review` re-triggers it; `ci/check-ci-guards.sh` pins the `types:` list, the draft gate, no `push` trigger, and the matrix line that omits `ruby` on `pull_request`.

## Fuzz workflow

`.github/workflows/fuzz.yml` explores every fuzz target discovered in the module — the persisted state files (`state.FuzzParseState`), size and `--worktree` specs (`options.FuzzParseOptions`), configured mount-target validation (`mounts.FuzzResolveMountTarget`), the project Dockerfile (`image.FuzzRenderDockerfile`), the `home:` manifest (`homeconfig.FuzzParseHomeSection`), `--older-than` durations (`viperconfig.FuzzParseHumanDuration`), and the naming package's round-trips (`naming.FuzzArtifactNameRoundTrip`, `naming.FuzzContentImageRefRoundTrip`, `naming.FuzzRunnerImageRefRoundTrip`) — on `ubuntu-latest`. These targets are pure Go: no KVM, no docker daemon, no network, so they run on a GitHub-hosted runner at all.

| Trigger | Budget passed to `make fuzz` | Why |
|---|---|---|
| `schedule`, nightly at `17 3 * * *` | `15m` | where depth comes from, accumulating into the corpus |
| `workflow_dispatch`, `fuzztime` input | the input (default `15m`) | an explicit long run before a release |

The workflow has no `push` trigger: merges do not run fuzzing. **Target discovery** is derived, not hardcoded. A `discover` job walks every `*_test.go` under `internal/`, `cmd/`, and `test/` that declares a `func Fuzz…`, emitting one entry per target — `{name, path, target}` — and the `fuzz` job builds its matrix from `fromJSON(needs.discover.outputs.targets)`. Adding a `func Fuzz...` joins the matrix with no workflow edit. `name` is the package path with `/` flattened to `-` plus the target, unique across the matrix, keying both the per-target corpus cache and the concurrency group.

One matrix job per target, because `go test -fuzz` accepts exactly one target per run; the workflow passes `FUZZPKG=<path>` and `FUZZTARGET=<name>` to `make fuzz`, which runs that target alone with `-fuzz='^Name$'`. `fail-fast: false` keeps one target's failure from hiding another's. `timeout-minutes: 45` bounds a single target.

Invariants:

- **Never a gate.** Fuzzing is not a PR check, not a step in `make check`/`make verify`, and not in `ci.yml`'s `release.needs`. What makes a finding durable is the committed corpus, not the run.
- **Discovery can never yield an empty matrix.** The `discover` job exits non-zero when it finds no target, mirroring `make fuzz FUZZPKG`, so GitHub's "matrix must contain at least one value" error can never be reached.
- **A cancelled run is a wasted run.** The concurrency group is `fuzz-<name>` with `cancel-in-progress: false`, so a new run waits for the in-flight one. GitHub still drops a superseded *pending* job.
- **The corpus accumulates in `$GOCACHE/fuzz`, cached per target.** The job restores `~/.cache/go-build/fuzz` from an `actions/cache` entry keyed `fuzz-corpus-<name>-<run id>-<run attempt>` with a `fuzz-corpus-<name>-` restore prefix: a unique key always saves (GitHub caches are immutable), the prefix restores the newest entry. It must not rely on `setup-go`'s cache — that entry is keyed on `go.sum` and is never re-saved on an exact hit, so discoveries would be thrown away.
- **A crasher leaves the runner as an artifact.** Go writes a failing input to the package's `testdata/fuzz/<Target>/` and prints it; the failing job uploads it for its matrix entry. CI does not commit the seed (needs a push token the workflow lacks) — a maintainer or agent commits it, and it then runs under `make test`.
- **`FUZZPKG`/`FUZZTARGET` fail loudly.** An unknown package, or a target matching nowhere, exits non-zero — a typo cannot read as a green run over zero targets.
- A schedule runs only from the default branch's copy of the workflow, and always against the default branch: the workflow is inert until it merges and never fuzzes a PR branch.

## Backport audit

`.github/workflows/backport-audit.yml` reconciles the two places a fix lives: it reports a merged `needs-backport` pull request whose commits never reached the newest `release/<major>.<minor>` line, opens the missing backport pull requests, and keeps one `[Tracker] Missing backports` issue current — pinned to the top of the issue list while open and unpinned and closed when the debt clears.

| Trigger | Why |
|---|---|
| `schedule`, nightly at `23 4 * * *` | the cadence — a forgotten port is a human slip, not a per-merge verdict |
| `workflow_dispatch` | a manual reconcile |

It is **not a gate** and never a member of `release.needs`: a schedule runs only from the default branch's copy of the workflow, so it is inert until it merges, and a red run reports debt without blocking a merge or a release. The `audit` job raises `contents: write`, `issues: write`, and `pull-requests: write` (it pushes a backport branch, opens pull requests, and maintains the issue); the workflow-level block stays `contents: read`.

The detector and porter are the flat devtool subcommands **`devtool backport-audit`** and **`devtool open-backport-pr <n>`**, implemented in `internal/devtool/backport`; the release skill and Make targets launch them through `./scripts/devtool.sh`. They reuse `internal/devtool/release.LatestBranch` for the newest line and the shared patch-id/commit helpers in `internal/devtool/git`; `gh` responses are decoded as JSON in Go (no jq or TSV plumbing). `backport-audit.yml` installs Go with `actions/setup-go` pinned to `.go-version`, builds `./cmd/devtool` once into the runner temp directory outside the checkout, and invokes that binary directly. Building once matters because a successful port checks out a branch based on the release line: rebuilding from the checkout for the next debt entry could pick up an older tree without these commands (no committed binary is involved).

The workflow only sequences the two commands that own the logic — **`devtool backport-audit`** (the detector: exits `0` clean or no release branch, `1` on debt printing one `#<number>\t<title>\t<url>\tmissing:<n>\topen:<url>` line per debt PR, and `2` on a usage error, a truncated page, a merge commit absent from the local clone, or an unreadable per-PR commit/patch-id; other `gh`/git failures propagate stderr and exit status, never clean. The workflow threads that status — `0` is clean, `1` selects the debt lines into the file the later steps read, and anything else fails the detect step, so a transient failure neither reads as clean nor lets the tracker-close step run) and **`devtool open-backport-pr <n>`** (the porter: exits `0` when it creates and pushes the backport branch, opens the PR, and renames the carried changelog fragment for it, references the tracker as `Part of #<n>` when `BACKPORT_TRACKER_ISSUE` is set, `1` when it cannot port — a conflict, an unknown or unmerged PR, no commits, or no release branch — aborting without pushing, `2` on usage, `3` when every source commit is already on the line so nothing is pushed or opened, and `4` when the PR opened but the fragment rename did not land; raw `gh`/git failures propagate stderr and exit status, so exit `4` is ambiguous — it also covers a propagated `gh` failure such as an auth error before any PR exists. The workflow reports each status distinctly and logs a `1`, `4`, or an unexpected status as a failure that leaves the finding in the tracker, without failing the run; its status-4 message is deliberately noncommittal and directs operators to stderr and the actual PR state). The checkout uses `fetch-depth: 0` and fetches `release/*` into `refs/remotes/origin/release/*`, so the local release-line resolver sees every line.

The tracker is found with `gh issue list --state open` and an exact title match on `[Tracker] Missing backports` (GitHub tokenizes `[Tracker]` away, so a title search's first hit is not trustworthy), created when debt appears, and pinned with the `pinIssue` GraphQL mutation (`unpinIssue` before close); the porter gets its number as `BACKPORT_TRACKER_ISSUE`. Its body is rewritten from this run's audit output on every run while debt remains, and once the debt clears it is unpinned and closed, and a later run recreates it. It is the workflow's only notification surface.

A backport PR the workflow opens is authored by `GITHUB_TOKEN`, so its own workflow run parks at `action_required` until a maintainer approves it — expected, not a bug (see [github-workflow](../../guides/github-workflow.md)).

## Scheduled failure reports

`.github/workflows/scheduled-failure.yml` listens on `workflow_run` for every workflow that has a `schedule:` trigger (`msb`, `CodeQL`, `fuzz`, `backport-audit`, `nightly`) and runs `ci/report-scheduled-failure.sh`. A new scheduled workflow must be added to its list; `make scheduled-failure-test` fails otherwise. GitHub triggers it only from the default branch's copy.

- **Reported**: a run on `main` with event `schedule` and conclusion `failure`, `timed_out`, or `startup_failure`. Dispatches, pushes, and cancelled runs are not.
- **Issue**: one per failed/timed-out job, titled `[Scheduled failure] <workflow>: <job name>`, matched by exact title and the `github-actions` author. The first failure opens it; later ones comment with the run attempt, commit, and job link. A failure with no job-level entry (for example `startup_failure`, an unreadable job list, or a run with no failed/timed-out jobs) falls back to the workflow-level `[Scheduled failure] <workflow>` issue so an error never reports silently.
- **Closing**: manual. A later green run leaves it open so an intermittent failure stays visible.
- **Duplicates**: a per-workflow concurrency group serializes scheduled non-green runs; all other completions get their own group so they cannot displace a pending report.
- **Permissions**: `actions: read`, `contents: read`, `issues: write` on the one job. Run values reach the script through `env`, never interpolated into `run:`.
