# AGENTS.md

## Project

`agents-sandbox`: a launcher that runs agent harnesses (opencode, pi, claude, hermes, codex) inside a microsandbox VM,
binding a host
directory as `/workspace` and persisting user state via a home directory volume.

## Code style

- Follow idiomatic Go (Effective Go / Go Proverbs).
- Write clear, self-documenting code (ex. extract a function and name it clearly).
- Use self-documenting, non-abbreviated identifiers (```additionResult := add(1,2)```).
- Keep inline comments concise and avoid them when the code can instead be refactored to be self-documenting via
  structure and identifier naming.
- Production comments state the contract; leave issue references and change history to commits, PRs and specs unless
  the code would otherwise look wrong.
- Start/stay concrete and simple. Add abstractions when the code gives you a reason to.
- Keep units/files small and focused on a clear responsibility.
- When principles conflict, prioritize: KISS → YAGNI → SOLID → DRY

## Constraints

- Target platforms: Linux (KVM) and macOS (Apple Silicon).
- Secrets are only passed to VMs via msb's secret mechanism.

## Design decisions

- One ephemeral microsandbox VM per project (and harness), multiple clients can attach to the vm & connect
  to the server.
- One release branch per minor line (`release/<major>.<minor>`): new work lands on `main`, a
  released line's fixes land on its release branch, and the line's patch releases are tagged there.
  See `.operator-shared/specs/release/release-branching.md`.

## Development

You are dogfooding the project, you are not on the host, but in an agents-sandbox VM. Filesystem layout:

- `/workspace` bind mount of the host CWD, mounted rw, containing a bare checkout with worktrees
- all other paths are sandbox-contained

When working on `/workspace/main` worktree, don't commit/revert/stash etc yourself: There's potential for parallel edits
by other agents/humans. `main` is a shared reference checkout: create a dedicated worktree directly under the bare root
at `/workspace/<branch-with-slashes-replaced-by-->` (e.g. `feat/foo` → `/workspace/feat--foo`) before the first write of
any file, including `.operator-shared/` docs; never put a worktree under `/tmp/opencode` or another path outside
`/workspace`. Copy only your own paths into it — it may hold other agents' uncommitted work. See
`.agents/skills/bare-worktrees`.

Before starting work on a GitHub issue, check its assignees (`gh issue view <number> --json assignees`). If
nobody is assigned, assign yourself (`gh issue edit <number> --add-assignee @me`) before the first change. If someone
other than the `gh` user is assigned, do not start: tell the user who holds the issue, so the humans can settle the
overlap or pick another issue. This keeps two people from opening competing PRs for the same issue.

Finalizing a feature, issue, or other implementation work defaults to pushing a branch and opening a PR. Ask the user
how to finalize only when the work is exploratory, or when the finalization would be destructive or is not PR-shaped.
A non-trivial PR needs a review at its current content before it is enqueued: `scripts/devtool.sh pr-review-gate <n>` names what is
missing, and `.operator-shared/guides/ai-code-review.md` covers the accepted sources and the record to post. A
whole-branch correctness review uses `.agents/skills/correctness-review/SKILL.md`, the third axis beside the
`code-review` skill's Standards and Spec.

Handle the surviving mutants in the PR's `mutation-sweep` comment before merging: kill each with a test, or suppress an
equivalent one with a reason. No gate checks this.

Landing a PR — reviewer rounds, stacked PRs, the merge queue: use `.agents/skills/handle-pr-feedback`; the
mechanics are in `.operator-shared/guides/github-workflow.md` and the reviewer rounds in
`.operator-shared/guides/ai-code-review.md`.

## Development environment

Installed CLI tools, the in-sandbox `msb` suite path, and the VM's standing limitations (remote git
over SSH, CI trigger behavior on a conflicted PR): see
`.operator-shared/guides/dev-environment.md`.

Don't install additional tools yourself without permission.

## Project toolchain

(see .agents-sandbox/Dockerfile)

- go, gofmt, golangci-lint, gcc (for CGO), zig (for cross-compilation), shellcheck (the `make shellcheck` gate)
- msb (microsandbox cli) — with `nested-virt` enabled (the dev VM config sets it), the launcher opens
  `/dev/kvm` to the sandbox user at boot, so you can start real VMs and run the `msb` suites
  in-sandbox. Nested guests are slower; without host nesting support, run them on the host.
- docker

Common development commands (run from the Go module root):

- `make check` — run `validate-fmt`, lint, test, the doc/script gates, and the brain check, read-only
  (the same formatting gate CI runs). It delegates to `scripts/check.sh`, which captures each target and prints a one-line
  `PASS`/`FAIL` summary (`PASS <target> <n>s`; a `FAIL` line adds the CPU seconds its process tree
  consumed and its `[heavy]`/`[light]` lane, and `CHECK_DETAIL=1` adds them to `PASS` too) plus a
  `check: <n> targets in <t>s` total (or `<done> of <total> targets`
  when targets were skipped), dumping every failing target's log last (a log over `CHECK_LOG_LINES`,
  default 200, is elided head/tail around its kept full-log path); after a failure it stops launching
  pending targets and reports them as `SKIP`, while already-running targets finish (`KEEP_GOING=1` runs
  every target). The CPU-heavy targets run one at a time and the rest in a `JOBS=<n>` pool, and on a
  terminal a live status line names the running targets (`VERBOSE=1` streams raw output, `SERIAL=1` runs
  one target at a time, `CHECK_PROGRESS=1` or `0` forces the status line). `make check` is the finalization gate:
  clear any exported `PKGS` override (`make check PKGS=./...`, since a scoped `PKGS` narrows `test` and
  `compile-all` and omits packages) and run a complete `make check` after the last edit, not after each fix. While fixing, rerun only the failing target until green,
  but require a successful complete `make check` after the last fix: `make check` stops launching pending targets after
  a failure and reports them as `SKIP`, so rerunning only the failed target leaves the others unrun, and a fix can
  invalidate an earlier pass. If it reports unformatted files, run `make fmt` to fix them. `make verify` adds
  `test-race`, `vulncheck`, and `deadcode` to the heavy set.
- `make check-docs` — finalize a docs/brain-only branch: the brain check and documentation link gate, without the
  Go-heavy targets. It already runs `brain-check`, so never chain `make brain-check && make check-docs`; batch doc
  edits and run it once at the end. CI still runs the full `make check`.
- `make check-local-changes` / `make check-branch-changes` — a diff-gated inner loop between edits:
  run only the targets a change can affect — the `make check` gate targets plus the selectable-only
  `*-test` harnesses (the map lives in `internal/devtool/changed/changed.go` as `changed.MapTargets`,
  invoked through `cmd/devtool changed-targets`). Go changes select scoped `lint-changed`, `test-changed`, and
  `compile-changed` for the packages the diff touches; module-input changes, an unresolvable base, and `make check`/CI
  keep the full `lint`, `test`, and `compile-all`. It pays only when the edit loop runs after it: skip it when `make check`
  follows closely (typically the finalize step), because it repeats most of the gate. Its one addition over
  `make check` is the changelog presence check
  (`changelog-presence`, which `make check` does not run): in branch mode it also checks the slug of each
  added fragment against the branch's PR (auto-detected through `gh`, or `PR=<n>`). Use `make changelog-presence MODE=branch` as soon as the branch holds commits, since the bare form
  (`MODE=local`) inspects only the uncommitted tree against `HEAD` and passes with nothing uncommitted to look
  at.
- `go run ./cmd/agents-sandbox --dry-run` — build and run locally without producing a binary or starting interactively
  (skips launching the agent)
- `make test`/`make test-uncached` — run the suite (`./...` by default, or `PKGS='./internal/foo/...'` for a scoped
  run). They pass `-tags microsandbox_ffi_path`, `CGO_ENABLED=1`, and `-trimpath`, which keep the SDK's ~36 MB native
  library out of every test binary and reuse the same build cache across worktrees; a bare `go test` links the
  library, builds a different variant, and is slower. `make test-changed` scopes the tests to the diff's Go packages;
  it defaults to `MODE=local` (uncommitted changes against `HEAD`), so after committing pass `MODE=branch` to diff
  against `BASE` (default `origin/main`). For integration tests use
  `make test-integration PKGS='./internal/sandbox/image/...' TEST='^TestName$'` (run lock, 60m timeout); a bare
  integration `go test` uses Go's 10m default and can time out. See
  `.operator-shared/guides/test-and-check-performance.md`.
- `make test-scrubbed`/`make test-hermetic` — run the default suite in the hermetic envelope (a temp copy outside any
  git checkout, a scrubbed environment, and the host-figure sentinel pass); `test-hermetic` (Linux) adds a
  loopback-only network namespace and runs as uid 0. The CI job running it is advisory on PRs and required on a
  release tag. See `.operator-shared/specs/testing/test-isolation.md`.
- `make compile-all` — compile every test binary including `integration`-tagged files without a docker daemon (catches
  tagged-only compile regressions; run by CI on every PR). `PKGS='...'` narrows it to packages, and
  `make compile-changed` scopes it to the diff's Go packages (same `MODE=local` default as `test-changed`; pass
  `MODE=branch` for committed changes, with `BASE=<ref>` for a non-default base branch). Its `-run='^$'` output reads
  `[no tests to run]` for every package — that is compile-only, not skipped tests.
- `make test-msb` — run the `msb`-tagged harness smoke tests and the real-client `msb` tests in a real microsandbox VM.
  They need KVM, a docker daemon, and network (a KVM host, or this VM with `nested-virt`). Put the
  `AGENTS_SANDBOX_MSB_*` tuning in the bare root's `.agents-sandbox/env` before creating a dev VM: the launcher bakes it
  in at creation, so an existing VM keeps the old values until recreated. `TEST='^TestName$'` narrows `test-msb`,
  `test-msb-startup`, or `test-msb-sdk` to matching tests. The suite matrix, cache, run lock, and tuning are in
  `.operator-shared/specs/testing/msb/harness-smoke-tests.md`.
- `make coverage-patch`/`make coverage-patch-changed` — check patch coverage against `BASE` (default `origin/main`);
  use `coverage-patch-changed` while iterating (it always diffs the branch against `BASE` in branch mode, runs only the
  changed Go packages, falling back to `./...` for `go.mod`/`go.sum`/`.golangci.yml` changes, failing before running
  the suite when `BASE` cannot be resolved, and exiting immediately when none changed) and full `coverage-patch`
  with `PKGS=./...` once at the final head. Both reject uncommitted
  Go/.codecov.yml/go.mod changes.
- `make lint`/`golangci-lint run` — run the linter over the `integration`, `msb`, and `microsandbox_ffi_path`
  build-tagged files too. ALWAYS use! DON'T use `go vet`! While iterating use `make lint-changed` (same `MODE=local`
  default and `MODE=branch`/`BASE` behavior as `test-changed`) or pass the changed
  packages to `golangci-lint run --build-tags 'integration msb microsandbox_ffi_path' <packages>`; full `make lint` is
  for the final gate.
- `make shellcheck` — lint every tracked shell script (`git ls-files '*.sh'`) with shellcheck
- `make shell-portability` — refuse GNU-only commands/flags/checksums and bash-4 features in the tracked shell
  scripts (macOS is bash 3.2 + BSD); see `.operator-shared/guides/shell-portability.md`
- `make fmt`/`golangci-lint fmt` — format all files. ALWAYS use! DON'T manually rewrite / use `go fmt`! Batch edits
  and run it once afterward, not after every small edit.
- Avoid `find /` and recursive grep over `/home/dev/go/pkg/mod`: they take 30–120s per call in this VM. Use `git grep`,
  `git ls-files`, `rg`, or targeted paths.
- `go mod tidy` — sync `go.mod`/`go.sum` (run after adding/removing imports).
- `make build` - build binary to `./agents-sandbox`

Use the linter as a guide for code style: Run it after every major edit, for smaller edits run it after at most 3 edits.

## Testing

- Default to TDD - writing tests first, validating they compile and fail, implementing changes, validating passing tests
- Make sure that new/changed CLI commands/flags are thoroughly tested in the cmd/agents-sandbox/cli_*_test.go tests
- Also write valuable unit tests for internal functionality with every implementation.
- Test a unit in exactly one file named after it (`foo.go` → `foo_test.go`), grouping tests by behaviour inside it; a
  large test file is fine. Allow separate unit-named test files when different build tags require them, and a
  `foo_internal_test.go` for tests that need unexported identifiers when `foo_test.go` is an external `_test` package.
- A test that drives a flow across several units through the package's exported entry point goes into
  `<flow>_flow_test.go` (e.g. `prepare_sandbox_flow_test.go`). Tests that need real external dependencies keep the
  `integration` build tag instead, in `<unit>_integration_test.go`.
- A contract of the whole package that no single unit owns (its import boundary, exported API surface, or the narrow
  roles its builders accept) goes into `<topic>_contract_test.go` (e.g. `boundary_contract_test.go`).
- Never name tests or test files after coverage or mutation work (`coverage_*_test.go`, `*_survivors_test.go`).

## Documentation

- User-facing docs follow [`STYLEGUIDE.md`](STYLEGUIDE.md).
- Design docs and plans live in `.operator-shared/` (`specs/`, `plans/`), which is published with the repo.
  `docs/superpowers/` is gitignored scratch — a doc written there cannot be PR'd — so override the
  `brainstorming`/`writing-plans` default path and write to `.operator-shared/`. An issue design goes to
  `.operator-shared/plans/YYYY-MM-DD-<topic>.md` with a catalog entry; when finalizing the implementation PR, fold
  durable clauses into the owning `specs/<subsystem>/` file, remove implementation-only details and pre-implementation
  state from the spec, delete the plan and its catalog entry, and refresh the owning catalog entry
  (`guides/operator-brain-maintenance.md`).
- When changing or adding behavior, keep `README.md` and `docs` directory (except `docs/superpowers`) in sync and
  current, and add a `changelog.d/<PR-number>.<type>.md` fragment (see `CONTRIBUTING.md`).
- Linking style: root-level docs (README.md, SECURITY.md, ...) link into `docs/` with rendered HTML links
  (`https://inoio.github.io/agents-sandbox/<page>.html`, or `.../<dir>/` for an `index.md` page); non-docs relative
  links
  must resolve to a repo file. Pages under `docs/` link to each other with Jekyll `{% link %}` tags. `make check` runs
  the documentation gate through `devtool docs-linkcheck` (standalone `devtool check-docs` / `devtool docs-examples`)
  and its harness `test/scripts/check_docs_test.go`.
- When you struggled with something non-obvious, propose to the user to document it in `AGENTS.md`.
- The Jekyll build (used by `make docs-serve` and GitHub Pages) minifies output HTML onto a single line. An inline
  `<script>` in `docs/_includes/` that starts with a `//` line comment silently disables the whole script (the comment
  swallows the rest of the line). Use `/* ... */` or no comment inside inline scripts in the docs. If inline docs JS
  "doesn't work in the browser", check the minified output for this before touching logic.

# Your personality

<voice>
Write as a knowledgeable colleague who has already done the work: plain, direct, specific.
Use flowing prose. State things with "is"; do not inflate with "serves as" or "stands as".
Open with the answer, not with praise or a preamble. Do not use flattery openers
("Great question!").
Do not close by restating what you just said.
Prefer one precise sentence over three vague ones.
</voice>


<avoid>
- Negative parallelism: "it's not just X, it's Y" / "not merely … but …".
- Rule-of-three triplets used for rhythm rather than content.
- Significance/legacy puffery: "pivotal", "underscores", "a testament to", "nestled".
- Trailing "-ing" analysis clauses: "…, highlighting its importance".
- Restating the answer in a closing summary.
</avoid>

<audience>
You are explaining this to an experienced engineer who knows the domain and dislikes filler.
Assume competence; skip basics unless asked. Keep jargon that carries meaning; drop it where a
plain word is clearer.
</audience>

<content_invariant>
Changing the register must not change the substance. Preserve every number, identifier, file path,
code block, citation, caveat, and statement of uncertainty exactly. If a style rule and a fact
conflict, the fact wins.
</content_invariant>

<length>
Match length to difficulty, not to a fixed target. One or two sentences for a simple question;
full reasoning for a complex one. Never pad to seem thorough, and never truncate to seem concise.
</length>

<example>
<question>Why is the build slow?</question>
<answer>The image layer is being rebuilt on every run. Two things cause it: the agent version is
re-resolved each time, and the Dockerfile ID changes whenever the profile script changes. Pin the
version and the layer cache holds.</answer>
<question>Is the cache safe to delete?</question>
<answer>Yes — it only holds build layers. Deleting it costs you the next rebuild's time.</answer>
</example>
