---
description: 'Contract for the msb-tagged harness journeys (`test/msb/journeys`): the suite''s intent and model, the shared driver and its rules, the run report, the promotion flow, and the failure modes.'
read_if: 'Working on `test/msb/journeys`, `make test-msb-journeys`, the shared `test/msb/driver`, the `test/` gate scope, or the journeys run report; per-harness adapters are in [msb-journeys-harnesses](msb-journeys-harnesses.md), learn journeys in [msb-journeys-learn](msb-journeys-learn.md).'
---

# Harness journeys (msb) — design

## Intent

Learn mode (#697) is implemented but under-verified: every harness profile declares the read-back and
provision capabilities, yet only opencode2's read-back was ever exercised (spike S1), and the whole
learn flow has never been driven end to end by a harness. The existing `msb`-tagged suite deliberately
stops at "the harness reached its TUI" (`specs/testing/msb/harness-smoke-tests.md`), so it cannot catch a
broken learn flow — only a harness that fails to start.

We want a **repeatable acceptance harness**: an automated blackbox tier that drives full journeys
through real harnesses in a real VM, plus an agent-run exploratory tier whose findings graduate into
the automated tier. When a harness's own layout changes and an automated journey fails, an agent
triages and adapts the test rather than treating the failure as a product regression.

## Goals

- A second `msb`-tagged suite that drives harnesses **beyond first start** — through a real user
  journey — without touching the minimal startup gate.
- v1 scope: **learn mode** (UC1, UC4, `config learn`).
- The exploratory tier (the release surface sweep) can invoke the automated tier as its spine, and
  the two share one isolation model.
- Findings management: exploratory findings become automated tests; automated failures are triaged by
  an agent against the harness's current layout.
- Keep the repo's isolation and gate guarantees intact while adding a shared test-support package.

## Non-goals

- Changing `make test-msb`'s contract (every registered harness reaches its TUI and exits cleanly).
- A PR gate: `msb`-tagged suites need KVM + docker + network, so they stay off the merge path
  (`make compile-all` still compiles them on every PR). A nightly, manually dispatched
  GitHub-hosted job runs them as a best-effort acceptance tier (`make test-msb-journeys`;
  see `specs/ci/hosted-msb-workflows.md`, "The hosted msb workflows").
- Real credentials or real egress. A journey uses a host-side stub provider; the assertion is about
  what the launcher observed, not about model output.
- A new generic acceptance framework; v1 is the learn-mode journeys + the machinery they need.

## Anti-goals

- A suite that only passes when a specific harness version is installed, or that pins harness versions.
- Duplicating the pty/isolation machinery (two drifting drivers).
- Letting the new tier's runtime leak into the default `make test` (it must not run a VM).
- Weakening the dead-code or ambient gates to add the driver.

## Constraints (repo)

- Go 1.27; TDD; `make fmt`, `make lint`, `make check`. A behavior change updates docs and adds a
  `changelog.d/<PR>.<type>.md` fragment. A tracked `scripts/*.sh` and a non-test `.go` file under `test/`
  count as production code for the fragment; docs-only and `_test.go`-only changes need none.
- `test-isolation.md`: every test package's `TestMain` installs its acyclic fail-fast mocks. The
  dead-code gate ignores findings under `test/`, so the untagged `driver` needs no
  `//deadcode:ignore` (its host calls keep their `//testenv:allow` markers); a **tagged-only** package
  is silently dropped by `go test ./...` (verified), so a package that must run in the default suite
  needs an untagged file.
- A host that cannot run the suite — no `/dev/kvm`, an unreachable docker daemon, or a platform other
  than Linux/darwin — skips, never fails; `driver.Preflight` owns the check and runs before anything
  is built.
- The build tag names the **runtime** (`msb` = KVM + docker + network), not the scope.
- `harness-smoke-tests.md`: the harness-table completeness test must run in the default suite, so a
  newly registered harness fails `make test` until covered.

## Approaches and decisions

### Suite placement

- **A — ride the existing tiers:** extend the startup smoke (`test/msb/startup`) toward a first turn and add a learn-mode
  journey to the surface sweep. Rejected: it violates "keep `test-msb` minimal".
- **B — a second `msb` suite + the surface sweep as the exploratory tier** (chosen). The automated
  half is a new suite; the exploratory half is the existing sweep.
- **C — drive from `test/scripts`:** wrong runtime (no VM) and no pty machinery.

**Decision:** a new suite, `test/msb/journeys`. The build tag stays `msb`; **scope lives in the
package and target name**, not the tag. This keeps `compile-all` and `lint` free (both glob `./...`
with `msb` already) and keeps the runtime tag honest.

### `test/` layout

```
test/
  scripts/           # unchanged — drives shell tools, no VM
  msb/
    driver/          # shared driving support (untagged)
    startup/         # the minimal startup smoke (msb-tagged)
    journeys/        # the full-journey suite (msb-tagged)
```

The startup smoke lives in `test/msb/startup`: "startup" pairs with "journeys" (a harness lifecycle
phase), where "smoke" would name a depth. Targets: `make test-msb` (startup) and `make test-msb-journeys`.
The `AGENTS_SANDBOX_SMOKE_ROOT` env var keeps its name (documented, CI-facing).

`driver` is **untagged** so its unit tests run in the default `make test` and never start a VM. The
**harness table** (`driver.Specs`, quit keys, seeds, readiness markers) lives in `driver` — both
suites need "how to start and quit harness X", and keeping the table untagged keeps its
completeness test running in the default suite (the tagged-only-package trap).

### Shared machinery: A1

- **A1 — extract a shared driver package** (chosen): pty session, `driver.IsolatedEnv`, root resolution +
  reuse lock, readiness matching, harness table, into `test/msb/driver`.
- **A2 — self-contained journeys suite:** rejected; two drivers that drift, and the pty
  `TCSANOW`/buffer quirks are exactly what must be fixed once.

The driver keeps the launcher-binary exec; the microsandbox SDK is never imported (the suite drives
the built binary, not the SDK).

### "Everything under `test/` is test code" (gate scope)

- **A (chosen):** teach the dead-code gate to ignore findings under `test/`, and extend the ambient
  and ambient-tool contract tests to scan **non-test `.go` files under `test/`** as well as `_test.go`.
  No `//deadcode:ignore` on `driver`; its host calls keep the `//testenv:allow` markers they carry
  today. The widening reaches the shared untagged driver's non-test files (they live under `test/`),
  which would otherwise escape the ambient scan because they are not `_test.go` files. The linter follows
  the same scope: a `^test/` path rule in `.golangci.yml` relaxes `exhaustruct`, `goconst`, `gosec`,
  `nonamedreturns`, and `reassign` there (the test-only subset of the `_test.go` rule), so non-test files
  under `test/` carry no `//exhaustruct:ignore` or `//nolint` markers for them.
- **B — marker-driven:** add the file-scope marker to `driver` and key the ambient scans on it.
  Rejected as fiddlier for no extra reach.
- **C — keep host-touching calls in `_test.go`, extract only pure helpers.** Rejected: it defeats
  sharing the pty session, the most valuable shared piece.

### Provider for a journey

A journey's model turns go to a **host-side stub** with a dummy provider seed, so no turn needs public egress.
The VM reaches it through the host gateway by default. The read-back journeys (config changes, static secrets,
managed-config write-back) need no observed turn; a journey about what the learn proxy observes uses the proxied route
(see "Route" below).

#### Stub provider

The stub is a host-side loopback HTTP listener (`test/msb/journeys/stub_provider.go`), started per journey and
closed by `tb.Cleanup`. It records every request it served (`StubProvider.Requests`) and answers a chat completion
with a numbered reply (`stub-reply-<n>`), streamed when the request asks for a stream, so a journey can assert that a turn
reached the stub and completed. The provider config declares a separate `small_model` (`stub/stub-title`), which
opencode2 uses for side requests such as the session title, and the stub answers it with a different text: a title
on screen cannot pass for the turn's reply, and a title request does not count as the turn.

- **Protocol: HTTP by default.** The default stub needs no CA, and the run needs no
  `network.observe.skip-upstream-verify`. A streamed chat completion ends with a usage chunk (no choices,
  token usage) before `[DONE]`, which a client that sends `stream_options.include_usage` requires
  (mistral-vibe) even though most tolerate its absence.
- **A TLS stub** (`StartTLSStubProvider`) serves real HTTPS on the host gateway with a
  fresh test CA (`CAPEM`). A successful TLS request proves transport only, not interception or substitution.
- **Auth evidence.** Each recorded request reports its actual TLS transport and supports exact credential
  checks for `Authorization` and `x-api-key` through `HasCredential`. Only digests are retained, never raw
  header values; missing, empty, or duplicate credentials cannot satisfy the check. Auth checks must name
  the expected credential explicitly: recording a request alone does not authenticate it.
- **Provider config.** The harness adapter's `Stub.HomeFiles(addr)` returns the VM-home-relative config manifest
  (`driver.SeedLauncherConfig`'s target→content map); for opencode2 it is one target, opencode2's `.config/opencode/opencode.json`
  (a file opencode2 reads, before `opencode.jsonc`), holding an
  OpenAI-compatible provider `stub` whose `options.baseURL` is `<advertised>/v1` plus the top-level
  `model: stub/stub`. `StepSeedStub` provisions it through the launcher's `home:` manifest. That path
  matters: seeding a launcher snippet under `XDG_CONFIG_HOME/agents-sandbox/<agent dir>` makes
  `firstrun.managedConfigPresent` count a managed layer and suppresses the menu, and seeding the isolated
  HOME's `~/.config/opencode` makes `firstrun.HostFiles` read it as host config; the `home:` manifest
  avoids both, so the first-run menu (and its "Learn by using it" choice) is still offered.
- **Route: the host gateway.** The listener binds `127.0.0.1:0`; the *advertised* origin defaults to
  `http://host.microsandbox.internal` (overridable through `AGENTS_SANDBOX_JOURNEYS_STUB_ORIGIN`; the port is
  always the listener's). A VM reaches it under a network profile that includes `host`, and microsandbox
  delivers the connection to the host's loopback listener. Verified on a KVM host: a plain `run` on opencode2
  completes turns against the stub (`TestHarnessJourneys/core-session/opencode2`).
- **The gateway route does not pass the observation proxy.** The runtime rewrites a gateway destination to the host's
  loopback and uses its outbound proxy only for a destination it did not rewrite; a name the policy denies or the guest
  cannot resolve is rejected before the proxy is consulted.
- **Route: proxied.** `StepSeedProxiedStub` serves the stub on one of the host's own interface addresses and advertises
  that address. The runtime counts it as the `host` profile (not `private`) and does not rewrite it, so the connection
  goes through the proxy, plain HTTP included: the CONNECT tunnel carries it and the proxy detects HTTP inside.
  The address is docker's default bridge, or else the first private IPv4 of an interface that is up and not a VPN.
  The bridge's address is not on the LAN; without it (macOS, for one) the stub listens on a LAN address for the
  journey's duration, serving canned replies to a dummy key. The advertised address must fall outside the guest pool
  the launcher passes (`network-profiles.md`): a nested guest otherwise takes the host's address for its own and the
  dial never leaves the machine. `proxy-observes-the-stub` fails exactly that way in the nested guest until the
  launcher avoids the host's addresses. Verified on a KVM host with msb 0.8.3 (`proxy-observes-the-stub` and
  `attribution-observed-pair`); verified in the nested guest with the host-avoiding pool.
- **Route: stand-in.** A journey about secret substitution needs TLS on port 443 to the secret's host, the only case
  the runtime substitutes. It serves the stub under the provider's name behind its own outbound proxy
  ([imported key upstream](msb-journeys-harnesses.md#imported-key-upstream-1454)).
- **A proxied journey has its own project.** The proxy ends with its session, and a fresh home knows no earlier run, so
  on a shared project it attaches to a VM still pointing at the stopped proxy and every dial is refused.

#### Typing into a harness

A TUI can paint before it takes input: opencode2 answers its terminal-capability queries first and, on the host,
swallowed an early write whole. `StepSendPrompt` therefore types the prompt, waits for the harness to echo it (only
output printed after the write counts), and retypes on a missing echo. It then pauses 500 ms, unscaled, before it
presses Enter: a TUI that gets text and Enter within milliseconds can drop the Enter. A partly swallowed
write or a late echo could leave stray characters before the retyped prompt; a journey only needs the turn to be
sent, so it tolerates that. A prompt must be text a repaint does not print on its own, since the echo is a
substring match. The echo also comes from the terminal itself while no harness reads it, so the step is only
sound after a readiness marker that means the harness takes keys (see "Rules the harnesses taught").

### Isolation between journeys

By default all journeys of an agent drive the same project directory (`driver.ProjectDir(root, <agent>)`), so they
share one project slug and therefore one microsandbox VM and one home volume. The runner sweeps sandboxes (and, on a
reused root, the volumes and state they leave behind; see
[harness-smoke-tests](harness-smoke-tests.md#reclaimed-root)) only at suite start and teardown, so a journey on
the shared project must not rely on the shared volume being clean:
per-journey state it asserts must live in the journey's own isolated HOME (a fresh temp dir per subtest, threaded
by `driver.IsolatedEnv`). The shared VM also carries state between journeys: a later journey attaches to the VM an
earlier one started, with that run's network policy and any agent session still running in it. A journey that
needs its own VM starts with `StepOwnProject(<label>)`, which builds the agent's runner image in
`<agent>-<label>` and points the journey's project there; the teardown sweep covers it, since it removes every sandbox
in the suite's isolated home, and on a fresh root the cell's cleanup removes the project's runner-image tag. The shared test-root contract in [`harness-smoke-tests.md`](harness-smoke-tests.md) keeps
these child project directories' identities distinct and rejects symlinks that could redirect them outside the suite.

A journey cell's `t.TempDir()` HOME is also its state: the launcher records the cell's home volume there, and the
directory is discarded with the cell. So the volumes a journeys run creates are unreferenced at teardown and the
volume sweep removes them — including the new volume a cell created for a project key the startup suite also uses.
That suite's older volume is named by `<root>/runs/<agent>/state` and is kept, so the next startup run reuses it
rather than creating yet another one. The same asymmetry is why the sweep keeps volumes by ownership and never by
age: the journey volume for a shared key is the newer one.

### Journey model: scenarios, steps, harnesses

A journey is a Go table entry (`test/msb/journeys/table.go`), not a `.feature` file: the table is the one
source of truth and its steps are type-checked. It reads as Gherkin anyway:

- **Keywords.** Every step carries `Given`/`When`/`Then`/`And` (the table test rejects one without) and a
  sentence name, so `Step.Text()` is a Gherkin line. The runner logs the whole scenario before it runs and one
  line per step with its duration, so the boot cost of a journey stays visible.
- **Actions and checks.** A step is an *action* (its failure ends the journey: later steps depend on it) or a
  *check* (`AsCheck`: its failure is recorded with `t.Errorf` and the journey goes on). The kind is about
  dependency, not the keyword: "Then the harness TUI comes up" is an action. Final assertions are checks, so
  one run reports every broken check that does not block the chain.
- **Parallel cells, ordered dependencies.** The runner flattens the journey table into cells in table order and runs
  every cell as soon as its predecessors finish; independent cells run concurrently, bounded by the slot pool
  (`driver.SlotPool`, whose limit is `driver.HarnessConcurrency`, sized by `AGENTS_SANDBOX_MSB_PARALLEL` or the host's
  memory and free CPUs, and whose memory check admits a VM only while the host's memory fits it; a cell holds its
  slot for its whole life, its cleanup included). The runner starts at most `driver.HarnessConcurrency` cells at once,
  preferring the earliest ready cell in table order, so a ready cell queued behind them waits in the runner rather
  than inside `SlotPool.Acquire` and does not start that fixed wait budget early. Cells are ordinary subtests and do
  not call `t.Parallel`, so they claim no `-parallel` token and `-parallel` does not bound them. A cell's predecessors
  are every earlier cell on the same project (the shared VM home volume, so a harness's shared-project journeys keep
  their table order) and every earlier host-callback cell: a `SerialHarnesses` journey such as `harness-login` (port
  1455) and any journey whose steps declare a login/OAuth callback (`mcp-oauth-login`) never overlap each other,
  because their separate VMs isolate the callback listener but their host callback forwarders cannot share it. The
  waiting happens in the runner before the cell takes a start place or enters `t.Run` (and so before a VM slot), so a
  waiting cell cannot starve its predecessor, and a `-run` selection that omits a predecessor leaves its cell's
  subtest returning without a body, which still releases its successors; an omitted cell also frees its start place.
  A cell with its own project (`StepOwnProject`, or `StepOwnProjectForProviderConfig` on a harness that writes its
  provider config in the VM) breaks the shared-project chain and runs independently. Cell names stay
  `TestHarnessJourneys/<journey>/<harness>`. Every process-global path-resolver swap in the driver and journeys — the
  learn-session state-path swap of `StepSeedLearnSession`, project-config approval writes, and the suite runtime
  home — shares one lock (`driver.UseConfigPaths`), and in-process readers resolve inside that swap, so overlapping
  cells cannot replace or restore each other's resolver or observe another cell's paths.
- **Why cells run in parallel now (measured).** Parallel journeys were rejected in #881, before the submit check and
  the readiness rules below fixed the lost prompt and timing failures. On a reused warm root with the CI profile
  (`AGENTS_SANDBOX_MSB_PARALLEL=2`, `..._VM_CPUS=2`, `..._TIMEOUT_FACTOR=3`, 2026-12-31) the origin/main suite's
  25m 13s wall had 24m 46s of cells and 1.52 of 2 busy slots (cell work 37m 45s, 79 passed, 1 opt-in skip); three runs
  with independent cells parallel took 19m 32s, 19m 20s, and 19m 16s wall with 18m 57s, 18m 54s, and 18m 49s of
  cells at 1.93, 1.98, and 1.94 busy slots (cell work 36m 33s, 37m 20s, 36m 33s), each passing 79 cells with one
  opt-in skip and no failures. VMs starting together still contend for the runtime's write transactions (#979),
  which the pinned runtime serializes at `BEGIN IMMEDIATE` (`specs/volumes/home-volume-recovery.md`), and the shared
  projects and host callback ports keep the ordering above.
- **Few, long journeys.** A harness boot dominates a journey's runtime, so a new check extends an existing
  journey when it can run on the state that journey already reached; a new journey is for a different
  starting state (another first-run choice, network profile, or a clean VM).
- **Journey × harness.** A journey lists the harnesses it runs on and runs once per harness as
  `TestHarnessJourneys/<journey>/<harness>`; `make test-msb-journeys JOURNEY=<name> HARNESS=<agent>` selects
  one cell (either may be left out), `SHARD=<group>` narrows the suite to one `HarnessGroups` shard (empty runs
  every harness; a shard with none of the selected cells skips cleanly), and the suite then prebuilds only the
  images the selected cells drive (never the startup smoke's whole set). The two hosted shards and their
  exhaustive/disjoint partition contract live in `test/msb/journeys/shards.go` and are described in
  `specs/ci/hosted-msb-workflows.md`. `test/msb/journeys/JOURNEYS.md` is the generated scenario catalogue
  (`TestJourneyCatalogueIsCurrent` fails when it is stale; `-update-catalogue` regenerates it). The
  completeness contract is per pair: every (journey, registered agent) pair is driven or exempted with a
  recorded reason (`Exemptions`, derived per journey from one explicit `placedHarnesses` list, a fallback
  reason, and per-harness reasons), so a newly registered agent fails the default suite until it is placed, and a
  stale exemption for a driven pair fails too.
- **Seeds.** A journey starts from the startup smoke's seeds for the harness (`driver.Spec.Seeds`), so
  first-run state the smoke already settles (claude-code's `.claude.json`) is not restated per adapter:
  `StepSeedStub` applies the smoke's `home:` manifest with the adapter's `Stub.HomeFiles` added, and
  `StepConfigureLauncherEnv` the smoke's agent snippets with the adapter's on top (a snippet is a managed layer,
  and a learn journey needs the first-run menu). The smoke's host files are not seeded: the first-run menu reads
  host files as host setup, and a journey's host setup is its own (`StepSeedHostConfig`).
- **Harness adapter.** Everything a step needs to know about a harness beyond starting and quitting it
  (`driver.Spec`, shared with the startup smoke) lives in its `Harness` adapter (`Harnesses`). Its `Stub` group
  declares how the harness reaches the model stub (`HomeFiles` through the `home:` manifest, `Env` through the
  launcher env file, or `Snippets` merged into its config); `Drive` declares readiness and TUI behavior, the
  `ResumeArgs` that continue a session, and `ResumeHolder` (the 1-based client whose session a resume must pick,
  and so the one that sends a journey's final prompt and quits last; zero means the first client); `Secret`
  declares a stub setup that reads a secret env var, with its outgoing auth header; `Learn` declares the
  files and facts learn mode reads; `Login` declares a provider-browser flow and, where available, a login the
  shell can store; `MCP` declares a remote server and its OAuth command through a home file, config snippet, or
  project file. `Secret`, `Learn`, `Login`, and `MCP` are nil when no journey covers that capability. MCP home
  files are added to the `home:` manifest only in `mcp-oauth-login`, so a model journey does not inherit an MCP
  server.
  A learn journey (`LearnMode`) says only which evidence its path produces (`ScopeWant`: config keys, placeholder);
  the values come from `Learn`, and a placeholder is expected only where `ManagedConfigHoldsCredential` says the
  harness's managed config can hold one, and the completeness test requires `Learn` for every harness a learn
  journey lists. A step or journey carries no harness's path or format literal: the scope checks read every config
  dir of the agent, recursively (skipping `node_modules`), and the login-store check fails on the store's file name
  or its content under any name (so a store fixture holds no static value the host seed would rewrite). A command such
  as `config learn` selects its agent from the pending sessions in the isolated state, so the step names the journey's
  agent explicitly with `--agent` rather than relying on that discovery; it also sets `AGENTS_SANDBOX_AGENT` for the
  launcher-config fallback. The adapter grows a field only when a journey needs it.

The learn-mode journeys cover **opencode2, pi, oh-my-pi, and codex** (the exposed-login-key journeys cover codex and
claude-code); core-session covers opencode2, claude-code, codex,
pi, oh-my-pi, hermes, kimi-code, qwen-code, goose, grok-build, and mistral-vibe; `harness-login` covers codex, claude-code, opencode2, pi, and oh-my-pi; `mcp-oauth-login`
covers codex, claude-code, opencode2, pi, oh-my-pi, and hermes. Only codex and claude-code have the
provider-login journey's stored-login check. The rest of the #852 slice waits: on claude-code the read-back finds no
host-scoped credential to learn (the exemption reason in `table.go` names the blocker, #821). The rollout harnesses
are #794.

- **A shell beside the journey's run takes the launcher's reconfig prompt default.** A shell client (assertions,
  cleanup, diagnostics) launches without the run's learn overlay, so the launcher sees a policy change and asks whether
  to apply it. The shell steps answer the prompt with its default — keep the current VM — and then wait for the shell
  prompt; typing the command into the prompt only produced `invalid input` repeats and hid the harness diagnostics of a
  real failure.

### Rules the harnesses taught

Twelve core-session harnesses joined with an adapter each and no harness branch in shared code (the refactor hypothesis of
#851 held at every step). What they taught is now the rule:

- **A harness's natural config is often closed to the journey.** Its own config file is frequently the
  launcher's merged-config target or a reserved `home:` target, so the adapter has three routes to the stub:
  `Stub.HomeFiles` (the `home:` manifest), `Stub.Env` (the launcher env file), and `Stub.Snippets` (merged into
  its config). The env file and snippets are managed layers: they make core-session start configured, and they
  are unavailable to a learn journey, which needs the first-run menu.
- **A protocol is a stub handler, routed by path** (`/chat/completions`, `/messages`, `/responses`), not a
  harness setting. Numbered replies, the one-shot tool call, and the side-request split work for all.
- **A side request is one for the small model or without tools**; it gets `stubTitleReply`, no numbered reply,
  and is not a turn. A non-chat request (a model probe) is never a turn. An undecodable turn is answered 400 and
  recorded. A real tool-less turn would be misread; a journey driving one must refine the rule. A harness that
  titles a session with its main model while still declaring a `session_title` tool (grok-build) breaks the rule
  unless its adapter points `models.session_summary` at a `stub-title` model.
- **A turn failure prints the harness's own view when the adapter provides diagnostics.** `Diagnostics` is logged
  by `StepAssertStubServed` when no turn reaches the stub; `ReplyDiagnostics` is logged by `StepAssertReplyShown`
  when no reply arrives or appears in the TUI, before the sweep removes the VM. opencode2 prints sessions and
  messages from its API; qwen-code prints only current-workspace session metadata and transcript event metadata,
  without prompt or response content.
- **A readiness marker means the harness takes keys.** A marker printed before the input line reads the
  terminal lets a typed prompt lose its Enter, and the prompt step's echo check cannot notice, because the
  terminal's own echo satisfies it. `Drive.ReadyMarker` overrides the smoke's marker where the two differ.
- **A submit is confirmed at the stub.** Where the stub is reachable (core-session), each harness sends a
  completion request once it received a prompt (a turn or a title; a model probe is no evidence). With none
  after a generous scaled wait, the prompt step presses Enter again (an Enter lost before the input read keys)
  and then types the prompt again once (text lost too). It never resends after a request arrived; a harness
  whose Enter stops a turn (`Drive.EnterInterrupts`, hermes) gets no resend at all, since a slow first request after an accepted prompt
  would otherwise turn the resend into an interrupt or a duplicate prompt. The evidence counts every client's
  requests, so a background request can confirm a submit that was lost; an adapter therefore turns its harness's
  background requests off. Such a lost submit surfaces only at the reply check, and not even there if the prompted
  client's screen shows a reply to another request.
- **A timing-based negative check needs a positive counterpart.** "No sign-in screen after a settle", "no setup
  screen after a settle" can pass on a slow host; each is paired with positive evidence (a login status, the
  readiness marker in output written after the exit keys).
- **Resume semantics differ per harness** (last active vs. last saved session); a journey orders its steps so
  every harness resumes the same session, rather than adding an adapter field.
- **A learn journey leaves the launcher unconfigured,** so a harness's journey snippet cannot silence its own
  first-start screen there: `Drive.Setup` names the screen, and `StepExitHarnessSetup` leaves it as a user
  would, waiting for it or the readiness marker and distrusting a marker that was already in the buffer.

## The run report

A run's result surface is the **job summary on the GitHub Actions run page**
(`.github/workflows/msb-suite.yml`, one body shared by the nightly and the PR tiers). The
`test-msb-journeys` step runs through `gotestsum` and writes each attempt's test2json stream when
`JOURNEYS_JSON` names a file; its format is `testdox` on a terminal and `pkgname-and-test-fails`
otherwise. `devtool journeys-summary` (invoked through `./scripts/devtool.sh`) renders that stream as
markdown when stdout is a terminal or `--markdown` is passed (the CI step passes `--markdown` to append
it to `$GITHUB_STEP_SUMMARY`), as a compact plain-text summary otherwise, and with `--html` as one
self-contained HTML file, uploaded unarchived so the artifact URL serves the report itself and the
summary can link it. Unset `JOURNEYS_JSON` keeps a local run's output alone.

The renderer reads the suite's own subtests rather than a second result channel: a **cell** is
`TestHarnessJourneys/<journey>/<harness>`, its verdict the cell's last test2json event (a cell with
only its `run` event is a cell that stopped mid-way), its duration the runner's
`journey cell duration: <duration>` log line when present (measured after the cell holds its VM slot,
so it excludes the wait for a predecessor or slot) and that event's `Elapsed` otherwise for streams
recorded before it, and its detail the last `journey "<name>": <step>: <err>` line the runner logged
(`runner.go`). Only a failed cell is cut at the first `": "` to name its step; a skip reason is kept
whole, since a real one carries a colon of its own (the opt-in `secret-substitution-spike`). The
renderer also reads the suite root's build timing lines — the driver's per-image `launcher.go`
`prebuilt <agent> image for project <project> in <duration>` lines (logged only when the image's
build succeeded) and the suite's `first journey cell started <duration> after suite start` line —
into a **Build timings** section in the markdown, HTML and compact reports (the compact form is
what the workflow prints into the CI log), sorted by harness and project.

Three forms keep a run from reading better than it was, each driven by the package's or the root's own
events rather than by a cell:

- **Interrupted or timed out** — the run is incomplete when the package has no verdict, any cell has
  none, or `go test` failed at the package while the suite never reported its own verdict (a kill
  during the root test's cleanup, after its cells passed). The banner says the suite did not report a
  complete result, so a `-timeout` kill cannot leave the cells looking merely skipped and a
  cleanup kill cannot leave them looking green. A build failure is not this case: it explains itself
  and the block below it is the report.
- **Did not build** — a `build-output`/`build-fail` stream renders the compiler output in place of
  cells.
- **Failed outside its cells** — when the suite (or the package alone) failed while no cell failed and
  no compiler error explains it, the output the run logged **outside** the cells renders as its own
  block: everything that is not a cell, which is the suite root, the package, and a sibling test of
  the same package (the target runs the package's other tests too when
  no `JOURNEY`/`HARNESS` narrows it). A setup failure such as a leftover-sandbox sweep, a test binary
  killed during the in-root prebuild, and a stale generated catalogue beside the suite must all keep
  their diagnostic rather than reporting only "No journey cell ran". A cell failure wins: it is
  rendered in the failures block instead, and this block stays closed.

Every reporting step is **advisory** (`continue-on-error`): a rendering bug cannot redden an
acceptance run that passed, or hide why one failed — the verdict stays the suite's. A missing report
must not be silent, though: the render step warns when it has no stream, and the summarize step warns
when the render or the upload step's own outcome failed (it reads `steps.<id>.outcome`, since
`continue-on-error` reports the step as successful).

The report describes the run's only attempt: the journeys step writes a single stream
(`journeys.json`) and log, and a run whose target failed before writing that stream (a lock wrapper
killed, make never reaching the target) is warned about rather than presented as a green report. The
raw stream is uploaded beside the log on failure. Nothing here changes a caller's permissions; the
summary is the run's own.

The uploaded artifact is **one unarchived file**, so it is not a zip: `gh run download` refuses it
(`not a valid zip file`), while the REST endpoint
`repos/{owner}/{repo}/actions/artifacts/{id}/zip` returns the HTML itself (verified on a real run:
7547 bytes, `file` reports `HTML document`). Fetch the report through the browser URL the summary
links, or that endpoint.

The renderer is Go (`internal/devtool/journeys`), so the report path does not depend on the runner's
jq version.

The command syntax is `devtool journeys-summary [--markdown] [--html <path>] [--note <text>] [<stream>]`.
`<stream>` is a test2json file, or stdin when omitted; an unreadable stream prints
`journeys-summary: cannot read the stream: <path>` and exits 2. `-h`/`--help` prints help to stdout
and exits 0; a missing option value, unknown flag, or extra argument is a usage error on stderr
containing `usage:` with exit 2; a malformed JSON line or output write failure prints a diagnostic
and exits 1. `--html` writes the self-contained HTML report (inline CSS, no `<script>`, `<link>`, or
`src=` attributes, footer naming `devtool journeys-summary`) in addition to stdout, and `--note`
appears in all three formats. The command is not cancellation-aware. HTML escaping emits jq's exact
entities (`&amp;`, `&lt;`, `&gt;`, `&quot;`, `&apos;`); Markdown table cells escape `|` as `\|` and
newlines as spaces, with failure bodies in a quadruple-tilde fence.

Durations are `-` when null, rounded milliseconds under one second, rounded seconds under one minute,
floored minutes plus rounded remainder seconds under an hour, and floored hours plus floored minutes
otherwise. The cell body concatenates `error`/`error-continue` outputs when present, else the last
twelve log outputs, with Go file/line prefixes removed; the suite body does the same over all
non-cell events after the package action, suite action, or `none` is chosen. Wall time is the last
root suite pass/fail elapsed, else the last package pass/fail elapsed, else null.

`test/scripts/journeys_summary_test.go` drives `devtool journeys-summary` through `RunDevtool` and pins
the markdown, the compact non-terminal summary, and the HTML against recorded streams
(`test/scripts/testdata/journeys-summary`: a full run, an interrupted one, a `-timeout` kill, a cleanup
kill whose cells all passed, a package kill with no suite verdict, a build failure, a setup failure, and
a recorded single-cell run) — the count line, the full skip reason, the failure, banner and suite
blocks, the HTML escaping, and that a terminal's default stdout is the full markdown — and `make
journeys-summary-test` runs it alone.

## Exploratory tier and the promotion flow

The surface sweep (`specs/testing/release-surface-testing.md`) carries a learn-mode journey block and a
spine step that runs `make test-msb-journeys` once to warm the shared root. Journey agents then
hand-drive the same flows under the sweep's isolation.

**Shared-root interface (call).** The spine passes the sweep's root to the suite through
`AGENTS_SANDBOX_SMOKE_ROOT=<sweep>/smoke`, the env var `test/msb/driver` resolves; the suite's
image/data home, temp tree, and reuse lock all live inside that root. (`AGENTS_SANDBOX_MSB_TEST_HOME`
is the `internal/sandbox/msb` runtime's reuse home, which the journeys suite does not read.) No new
interface; the target's per-checkout run lock (`scripts/with-run-lock.sh`, see [run-lock](../run-lock.md)) and the
suite's root lock both serialize the spine's invocation against any other run. The `test-msb-journeys` target derives the var from its
`MSB_REUSE_ROOT` make variable, so the spine sets `MSB_REUSE_ROOT=<sweep>` when it invokes the target.

- Exploratory finding → new/extended automated journey test (recorded as an issue, then implemented).
- Automated failure → agent triages against the harness's current layout; if the harness changed, the
  test is adapted; if the product regressed, it is a real finding.
- One issue tracks **other areas to drive through harnesses** (notifications, worktrees, serve-only,
  docker-in-sandbox), added as journey blocks later.

## Failure modes the implementation must survive

- A tagged-only package is dropped by `go test ./...` — the table and completeness test must stay
  untagged (in `driver`).
- `make test-msb`'s explicit package list names `test/msb/startup`, so startup stays the quick gate.
- The driver's own `TestMain` must install its acyclic fail-fast mocks, like every test package.
- A journey under load must not become a host-dependent flake (no fixed wall-clock against a real
  VM; reuse the readiness/quit-tap pattern).
- A wait that fails on a reaped session drains the pty read loop first (`journeys/wait.go`'s
  `outputDrainGrace`): the reap can land before the reader has taken the output written just
  before the exit, and a drain-less exit report turns a printed marker into `the session exited
  before …` — the home-volume-offer settle wait's CI flake. The driver's marker waits drain
  identically.
- A learn quit timeout reports the last rendered screen in the step error and logs the VM's
  process list plus whether the harness binary still runs, so a swallowed quit key is
  distinguishable from a dead TUI or a launcher waiting after the harness left.
