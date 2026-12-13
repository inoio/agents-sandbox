---
description: Contract for the msb-tagged harness journeys (`test/msb/journeys`): learn mode, core sessions, provider browser login, MCP OAuth, the run report the job summary is rendered from, the shared untagged driver, startup smoke, the test-code gate scope, and the surface-sweep promotion flow.
read_if: Working on `test/msb/journeys`, `make test-msb-journeys`, the provider-login or MCP-OAuth journeys, the journeys run report (`scripts/journeys-summary.sh`, the run's job summary, the HTML report artifact), the shared `test/msb/driver` package, the startup smoke, the dead-code/ambient `test/` gate scope, the production-closure contract test, or wiring the release surface sweep to the journeys suite.
---

# Harness journeys (msb) — design

## Intent

Learn mode (#697) is implemented but under-verified: every harness profile declares the read-back and
provision capabilities, yet only opencode2's read-back was ever exercised (spike S1), and the whole
learn flow has never been driven end to end by a harness. The existing `msb`-tagged suite deliberately
stops at "the harness reached its TUI" (`specs/testing/harness-smoke-tests.md`), so it cannot catch a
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
  see `specs/ci/ci-pipeline.md`, "The hosted msb workflow").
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
opencode uses for side requests such as the session title, and the stub answers it with a different text: a title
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
  (`driver.SeedLauncherConfig`'s target→content map); for opencode2 it is one target, opencode's `.config/opencode/opencode.json`
  (the file opencode actually reads; `config.json < opencode.json < opencode.jsonc`), holding an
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
- **A proxied journey has its own project.** The proxy ends with its session, and a fresh home knows no earlier run, so
  on a shared project it attaches to a VM still pointing at the stopped proxy and every dial is refused.

#### Typing into a harness

A TUI can paint before it takes input: opencode answers its terminal-capability queries first and, on the host,
swallowed an early write whole. `StepSendPrompt` therefore types the prompt, waits for the harness to echo it (only
output printed after the write counts), and retypes on a missing echo before it presses Enter. A partly swallowed
write or a late echo could leave stray characters before the retyped prompt; a journey only needs the turn to be
sent, so it tolerates that. A prompt must be text a repaint does not print on its own, since the echo is a
substring match. The echo also comes from the terminal itself while no harness reads it, so the step is only
sound after a readiness marker that means the harness takes keys (see "Rules the harnesses taught").

### Isolation between journeys

By default all journeys of an agent drive the same project directory (`driver.ProjectDir(root, <agent>)`), so they
share one project slug and therefore one microsandbox VM and one home volume. The runner sweeps sandboxes only at
suite start and teardown, so a journey on the shared project must not rely on the shared volume being clean:
per-journey state it asserts must live in the journey's own isolated HOME (a fresh temp dir per subtest, threaded
by `driver.IsolatedEnv`). The shared VM also carries state between journeys: a later journey attaches to the VM an
earlier one started, with that run's network policy and any agent session still running in it. A journey that
needs its own VM starts with `StepOwnProject(<label>)`, which builds the agent's runner image in
`<agent>-<label>` and points the journey's project there; the teardown sweep covers it, since it removes every sandbox
in the suite's isolated home. The shared test-root contract in [`harness-smoke-tests.md`](harness-smoke-tests.md) keeps
these child project directories' identities distinct and rejects symlinks that could redirect them outside the suite.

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
- **Parallel harnesses, serial journeys.** The journeys run one after another; a journey's harnesses run in
  parallel, at most as many at once as `driver.HarnessConcurrency` allows (the startup smoke's limit, sized by
  memory and free CPUs) and only while the host's memory fits each VM (`driver.SlotPool`, which a cell holds for
  its whole life, its cleanup included), with spaced launches (`harness-smoke-tests.md`).
  A journey with `SerialHarnesses` runs each harness and its subtest cleanup before starting the next:
  `harness-login` needs this because several providers use port 1455, which their separate VMs isolate but
  their host callback forwarders cannot share.
  Parallel cells never share a VM (each harness has its own project). The journeys on a harness's shared
  project share its VM and its **home volume**, which outlives a journey (a host config one provisions is still
  there for the next), so their table order is part of what they assert. The one in-process global,
  the state-path swap of `StepSeedLearnSession`, is serialized by a lock.
- **Why journeys stay serial.** Parallel journeys were tried and rejected (#881). They took the suite, then seven
  journeys, from about 100 s to 75 s, and opencode2 failed all four full runs, mostly on a lost prompt. With the submit
  check added (see the readiness rule below), a learn exit prompt, a second client's echo, and a learn scope still timed
  out under load. VMs starting at the same time also contend for the runtime's database (#979; the launch spacing
  only makes that rarer). Two limits hold for any parallel run: `core-session` already runs its harnesses in
  parallel, so other journeys beside it only add load, and the journeys of a shared project keep their table order.
- **Few, long journeys.** A harness boot dominates a journey's runtime, so a new check extends an existing
  journey when it can run on the state that journey already reached; a new journey is for a different
  starting state (another first-run choice, network profile, or a clean VM).
- **Journey × harness.** A journey lists the harnesses it runs on and runs once per harness as
  `TestHarnessJourneys/<journey>/<harness>`; `make test-msb-journeys JOURNEY=<name> HARNESS=<agent>` selects
  one cell (either may be left out), and the suite then prebuilds only the images the selected cells drive (never
  the startup smoke's whole set). `test/msb/journeys/JOURNEYS.md` is the generated scenario catalogue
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

The learn-mode journeys cover **opencode2 and oh-my-pi** (the exposed-login-key journeys cover codex and
claude-code); core-session covers opencode, opencode2, claude-code, codex,
pi, oh-my-pi, hermes, kimi-code, qwen-code, goose, grok-build, and mistral-vibe; `harness-login` covers codex, claude-code, opencode2, pi, and oh-my-pi; `mcp-oauth-login`
covers opencode, codex, claude-code, opencode2, pi, oh-my-pi, and hermes. Only codex and claude-code have the
provider-login journey's stored-login check. The rest of the #852 slice waits for the product: on claude-code and pi the
read-back finds no host-scoped credential to learn. codex's inline token is learned, but its journeys wait for a
codex key-path policy under #849's planned strict config transfer, and need codex `Learn` facts for its `env_key`
rewrite (the exemption reasons in `table.go` name each blocker: #821, #849/#873, #820/#849). The rollout harnesses are #794.
oh-my-pi's own exemption on UC4, the three seed journeys and `config learn` is not the rollout: those journeys'
evidence is the strict config transfer, which writes nothing on a harness with no reviewed transfer policy (#849).

**Pruning evidence is unit-only.** The per-slug write-back prunes a candidate's keys that a trusted higher project layer
already sets (`findings-and-apply.md`), but no journey seeds such a layer, so
`StepAssertManagedConfigExcludesKey` has no journey that could fire it; `analyser`'s `managed_config_test.go` carries
that evidence.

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

### Adapter facts per harness

- **kimi-code:** an OpenAI provider and model in a `config*.toml` snippet, `Write` with `path`, `--auto`
  for unattended tool approval, and `--continue`; the snippet disables automatic session titles, so
  observed model requests are main-model turns with tools. It reuses the smoke's workspace-trust seed.
- **opencode (v1):** the model stub comes from a `home:` provider file; remote MCP uses the merged `mcp` snippet
  and `opencode mcp auth <name>` from the VM shell. Core-session uses `write` with `filePath` and
  `--continue`; side requests use the small model. It has no provider-login or learn adapter and does
  not inherit opencode2's daemon diagnostics.
- **opencode2:** a provider file through `home:` (`opencode.json`), `write` with `path`, `--continue`; a
  `small_model` for side requests; the S1-verified learn profile (SQLite credential probe). A session
  created before the server has loaded the directory gets opencode2's built-in default model
  (`opencode/big-pickle`); the launcher loads the directory before the attach, best effort
  (`specs/agents/opencode2.md`, "Directory load before an attach"). The journeys enable only the stub provider, so
  a turn on that model still fails at once with "Model unavailable" in the diagnostics instead of retrying an
  unreachable provider.
- **claude-code:** the environment (`ANTHROPIC_BASE_URL`, a dummy auth token) through the env file, since
  `settings.json` is reserved; `--permission-mode acceptEdits`; `Write` with `file_path`; resumes the last saved
  session.
- **codex:** a Responses provider in a `config*.toml` snippet (it ignores `OPENAI_BASE_URL`, and `-c` switches it
  to embedded mode), a dummy `auth.json` past its sign-in screen; `exec_command` with a quoted shell line;
  `resume --last`; its title is a tool-less main-model request. Its logins are the login journey's (below).
- **pi:** a `models.json` provider through `home:`, `--model stub/stub`, `write` with `path`, `--continue`.
  A `settings-journeys.json` launcher snippet sets `radiusIntroShown`, so pi 1.9.1's one-time full-screen Pi → Radius
  intro does not take the keyboard on a fresh home and hide the stub's reply. Its screen is up before its startup ends, and a prompt submitted then gets "Startup is still in progress"
  with the text kept; `Drive.StartupBusyMarker` makes the prompt step press Enter again while the notice
  shows and no turn arrived, ending on a turn at the stub or a screen quiet for a few scaled rechecks. Its MCP
  OAuth server is in the user-level `mcp.json` and signs in through `pi mcp login`.
- **oh-my-pi:** pi's adapter with `models.yml`, plus a snippet that turns off the setup wizard, forked titles,
  and predictions (they would take numbered replies); `smol` on the stub's small model; its status line as the
  readiness marker. In learn journeys its wizard is turned off by a `home:`-provisioned overlay the run loads with a
  repeated `--config` (a launcher snippet would be a managed layer and suppress the first-run menu), so a fresh home
  keeps a model and reaches the stub; `Drive.Setup` stays as the fallback if the wizard shows anyway. Its key lives
  in `models.yml`, which the read-back reads but neither seed nor write-back copies
  (`Learn.ManagedConfigHoldsCredential` false,
  so UC4 covers the copy of a credential-free settings file and its dotenv fixture guards the store exclusion).
  Its MCP OAuth server is in the user-level `mcp.json` and signs in through `omp -p '/mcp reauth <name>'`.
- **goose:** the OpenAI provider configured entirely through the launcher env file, which outranks `config.yaml`:
  the startup smoke's goose snippet selects a local Ollama provider, so a provider of the journey's own in a snippet
  would lose `GOOSE_PROVIDER` to it. `GOOSE_MODE: auto` approves the `write` tool (path/content), session naming is
  off so the only request is the turn, and `session --resume` continues the most recently created session, so the
  adapter sets `ResumeHolder: 2`.
- **hermes:** a `custom` OpenAI-compatible provider in a `config*.yaml` snippet, `write_file` with `path`,
  `--continue`; the hint row under its input line as the readiness marker (its banner precedes input); it probes
  `GET /v1/models` and `POST /api/show` before its first turn. It dominates core-session's wall time. Its MCP OAuth
  server is in a `mcp_servers` YAML snippet and signs in through `hermes mcp login`.
- **grok-build:** a `config*.toml` snippet declares `[model.stub]` and `[model.stub-title]` at the stub, selects
  `stub` as `[models] default` and `stub-title` as `models.session_summary`, and sets
  `[ui] permission_mode = "always-approve"`; `--model stub` pins the selection, `write` takes `file_path`, and
  `--continue` resumes. Its title request declares the `session_title` tool, so only the summary-model setting keeps
  it a side request.
- **mistral-vibe:** an OpenAI-style provider in a `config*.toml` snippet whose `api_key_env_var` names a dummy key in
  the launcher env file, with that model active; `write_file` with `path`/`content`, `default_approval_policy:
  auto-approve`, and `--continue`. It requires a usage chunk in a streamed chat completion, which the stub now sends.
- **qwen-code:** an OpenAI model provider in a `settings*.json` snippet whose `envKey` names a dummy key in the
  launcher env file, with that provider selected; `write_file` with `file_path`, `--approval-mode yolo` for the
  write, and `--continue`. No title or model probe reaches the stub. Follow-up suggestions and managed memory are on by
  default and send tool-bearing background requests after a turn, so the snippet turns them off; otherwise each takes
  a numbered reply and counts as submit evidence.

### The core-session journey

`core-session` is the regression spine every harness is meant to pass: it chains the #783 promotion bar's
first run (A), real turn (C), second client (E), and persistence (D) over one project and two boots.

- **A:** the harness starts on a fresh home whose launcher env file is seeded (`StepConfigureLauncherEnv`), so
  the launcher counts it as configured and offers no first-run menu; the launcher prints the experimental notice
  exactly when the profile is experimental; the project gets no `.agents-sandbox` scaffolding. Core-session does
  **not** cover the first-run menu on any harness; the learn-mode journeys do.
- **C:** the stub answers the first turn with the harness's own write-file tool call (the adapter's
  `WriteFileCall`, e.g. opencode2's `write` with `path`/`content`), then with its text reply; the file
  appears in the project on the host, owned by the host user, and the reply shows. A stale fixture from
  a previous run cannot satisfy C: the current run must write it anew even on a reused suite root.
  Fixture cleanup is confined to the journey's project. The stub numbers its
  replies (`stub-reply-1`, …), and a reply check accepts only a reply sent after the client's last prompt and
  shown after it, so a repainted earlier reply cannot pass. Any reply sent since the prompt is accepted, because
  the numbering is shared by all clients and the newest reply may answer a background request, this client's or
  another's.
- **E:** a second `run` attaches to the same VM while the first runs; it gets no reconfig prompt, and both
  clients complete a turn.
- **D:** both clients quit and `agents-sandbox stop` stops the VM; the next run boots it again (asserted from
  the launcher's "started existing project VM"), and with the adapter's `ResumeArgs` (opencode2: `--continue`) it
  shows the last session's message, so the session survived in the home volume, not in a live server. The client
  the adapter's `ResumeHolder` names (the first by default) sends the last prompt and quits last, so the resume
  lands on the session holding it: opencode2 continues the last active session, claude-code the last saved one,
  and goose the most recently created one. The other clients quit before the holder, so quitting order never
  decides the session.

A wrong tool argument is a tool error the harness reports back to the model and the turn survives, so only
the file check notices it: the adapter's tool call is pinned by a unit test to the argument keys the
harness's tool schema names (read from a recorded request). The journey runs on its own project (`StepOwnProject`), because it restarts and attaches twice, and
under the `host` profile the stub route needs. Per-journey projects stay opt-in: the read-back learn journeys
run in seconds on the shared project and assert only state in their own HOME.

### Secret-substitution spike (#794)

`secret-substitution-spike` (opencode2) asks whether the host-gateway route can support promotion check B.
It is opt-in through `AGENTS_SANDBOX_JOURNEYS_SECRET_SPIKE=1`: the KVM-host probe on msb 0.8.3 completes a real HTTPS turn
and verifies the guest placeholder, but the stub receives that unchanged placeholder, not the key. Thus
the host-gateway route does not establish substitution; B needs an intercepted stub route. It runs on its
own project because secrets and interception are creation-time settings; it does not change core-session.

- The key is synthetic and lives only in the isolated host's `env.secret.yaml`, scoped to the gateway and
  `authorization`. The provider config reads an env var, not a plain key. An explicit placeholder makes
  the guest-side comparison independent of the runtime's default placeholder spelling.
- A startup hook combines the runtime interception CA and the stub's test CA before the harness starts.
  The test never disables certificate verification. Keeping both CAs avoids a false failure from replacing
  the runtime's trust with the stub's trust.
- A shell client compares the VM env var to the configured placeholder without printing its value or
  sending the key to the VM. The model turn must complete over HTTPS and the stub must receive the key,
  not the placeholder. Model probes, title requests, and a mixture of substituted and unsubstituted turns
  cannot satisfy that assertion. Neither a successful TLS connection nor a displayed reply alone proves B.

### The login journeys (#875)

Two journeys cover a harness's own logins through the sandbox without a real account; a real provider login
stays in the exploratory tier. Each runs on its own project, so the logins it stores stay out of the shared
home volume. The journey's launcher finds a fake host opener first on `PATH` (named like the opener's command:
`xdg-open`, `open` on macOS) that records links instead of opening them, so no run opens a real browser; each
login link must reach it unchanged and name a loopback `redirect_uri`.

**`harness-login`** (codex, claude-code, opencode2, pi, oh-my-pi; `Login` facts) runs without egress. Each adapter
asserts its authorization link reaches the fake browser unchanged, names a loopback callback, and returns to the
harness through the host forwarder. The stored-login persistence checks run for codex and claude-code, whose
adapters provide the shell command that stores a login, a status command, and a sign-in marker:

- **Invoke the CLI, not its TUI.** `Login.BrowserCommand` runs from `agents-sandbox shell`; neither the adapter's
  model-selection flags nor OpenCode's `AttachCommand` may prefix an auth subcommand. opencode2's shell login
  explicitly connects to the launcher's server on port 4096 instead of discovering a separate background service,
  once that server has loaded the directory (`opencode2OnLoadedServer`; the same for its MCP sign-in).
  oh-my-pi's ChatGPT subscription login uses its `openai-codex` OAuth provider.
- **Return leg.** The journey requests the provider login's callback on the host's loopback with the link's
  `state`, a dummy code, and any `Login.CallbackParameters` the provider expects (Pi's OpenAI flow requires an
  issued `client_id`, supplied as a dummy since there is no provider). The answer must be the harness's own page
  (`Login.CallbackMarker`, which the
  forwarder's own answers lack) behind the host boundary: a sandboxing CSP and no `Set-Cookie`. It does not
  complete a provider token exchange; the journey stops a manual-code fallback after this check where needed.
  Claude Code holds the response through the failed token exchange, so its expected marker is the provider's
  failure page, not its MCP success page. Page provenance is the assertion, not a successful provider login.
- **Login persistence.** A login stored from `agents-sandbox shell` (`Login.StoreLogin`) lands in the VM's
  home, outside the `home:` manifest, which would re-provision it and mask a loss. After `agents-sandbox stop`,
  the harness reports the login (`Login.Status`, exit 0) and starts without its sign-in screen
  (`Login.SignInMarker`). The conditional persistence steps retain their action/check kinds: a failed status check
  does not prevent the independent sign-in-screen check or the normal quit. Without the login both checks fail,
  which is how they were validated.
- **The stored login is the harness's own store.** codex stores it through `codex login --with-api-key`.
  claude-code has no shell command for it, so the journey writes what its Console `/login` leaves (verified on
  2.1.334 with a real account): an OAuth token profile under `~/.config/anthropic/` (`active_config`,
  `configs/default.json`, `credentials/default.json`) beside the onboarding state in `~/.claude.json`, not
  `primaryApiKey`. Offline, a synthetic unexpired token there makes `claude auth status` report `oauth_token` and
  the start screen drop "Not logged in"; without the profile files the token alone does not count.

**`mcp-oauth-login`** (opencode, codex, claude-code, opencode2, pi, oh-my-pi, hermes; `MCP` facts) runs under `host`, which admits only the host
gateway (disjoint from `public`), so no connection reaches a real provider (DNS queries still resolve upstream):

- **A full OAuth login.** A stub authorization server on the host (`StubOAuthServer`) guards a stub MCP server
  the harness's way declares (`MCP.HomeFiles`, `MCP.Snippets`, or `MCP.ProjectFiles`; claude-code reads its servers
  from the project's `.mcp.json`). The harness's sign-in runs the whole flow: the MCP endpoint's 401 names the
  protected-resource metadata, the harness registers a client, the opener hands the authorize link to the fake
  browser, which follows the server's redirect to the callback on the host loopback, the forwarder replays it
  into the VM, and the harness exchanges the code with its PKCE verifier (the stub issues a token only for a
  matching one, and refreshes only a refresh token it issued). The fake browser follows only a link on the
  stub's origin. The stub accepts only HTTP callback URIs with a loopback host and explicit port, rejecting
  other redirect targets before returning a code.
- **Every endpoint is on the host gateway's origin** (codex refuses an authorize endpoint on another origin); the
  opener takes that name for a remote host, and only the fake browser resolves it to the host loopback.
- **TLS where the harness insists.** claude-code, opencode2, and Pi send OAuth credentials only over HTTPS (loopback
  exempt), so for them (`MCP.TLS`) the stub serves HTTPS with a fresh test CA: the journey provisions the CA
  through the `home:` manifest and points `NODE_EXTRA_CA_CERTS` (Node and Bun) at it through the env file, and
  the fake browser trusts it too. The current OpenCode, Codex, oh-my-pi, and Hermes cells use the plain-HTTP
  stub.
- **Harness-specific declarations and commands.** OpenCode uses a merged config snippet; Pi and oh-my-pi use their
  user-level `mcp.json` files through `MCP.HomeFiles`; Hermes uses a YAML config snippet. `MCP.LoginArgs` invokes
  Codex's auth subcommand through `run`. `MCP.LoginCommand` invokes OpenCode v1, Claude Code, opencode2, Pi,
  oh-my-pi, and Hermes from `agents-sandbox shell`, where their commands are available without changing the attach
  command's arguments. opencode2 explicitly targets the launcher's server on port 4096. `stubSeeds` includes
  `MCP.HomeFiles` only when the OAuth server is present, so core-session
  does not inherit these MCP declarations.
- **Triggering a browser in headless Hermes.** Hermes checks for `DISPLAY`/`WAYLAND_DISPLAY` before it consults
  `BROWSER`. Its test login command supplies a dummy `DISPLAY`, so Python's browser opener reaches the runner's
  `BROWSER=xdg-open` spool shim. No display socket is mounted or contacted. This verifies the transport when
  Hermes attempts to open a browser, not automatic opening under its default headless behavior.
- **The token persists.** After `agents-sandbox stop` the next run calls the MCP server with a token the
  sign-in issued. The request history is cleared after the stop and before the next launch, so an earlier daemon
  request cannot satisfy the assertion; the next launch must also report that it restarted the existing VM.
  A harness that starts from its cached tool catalogue without a live connection declares `MCP.CallPrompt`:
  oh-my-pi runs `/mcp test` in its TUI after restart (print mode dispatches only `/mcp reauth`, not `/mcp test`).
  The positive token assertion still requires a
  live request from that harness, so a warm catalogue cannot hide a lost credential.

### Home provisioning and startup hooks (#791)

`home-hook` (opencode2) is the first of #791's sibling areas: it drives the launcher's `home:`
provisioning together with a `hook: startup` entry. `StepSeedHomeManifest` writes the manifest through
`driver.SeedLauncherConfig` and rewrites each named target into the mapping form with `hook: startup`.
The journey provisions two VM-home files and asserts the launcher-observable effect: the hook, running
before the agent session, reads the provisioned file and writes it plus a marker into the workspace the
host sees. The hook script's `set -eu` makes a failed `cat` skip the write, so one workspace file proves
both halves. The journey also checks that the launcher streamed the hook's own output into the session.
It runs on its own project, because a startup hook runs only when the VM boots, never on an attach to a
running one, and it clears the workspace file first, so a reused project cannot satisfy the assertion by
itself. The hook contract is harness-independent: the journey drives opencode2, and every other harness
carries an exemption saying so.

### Agent-config merge (#791, #794 G)

`agent-config-merge` (opencode2) drives the launcher's three config routes at once: a host drop-in
copied by the provision rules, a `home:`-manifest file, and a launcher agent-config snippet. It reads
each file back through a shell client (`StepAssertGuestFileContents`), so the assertions are on what
the VM holds, not on a host-side fixture. Two facts the run pinned:

- The snippet reaches the agent's merged config: the merged file holds the snippet's value.
- The launcher writes its merged config at the agent's config path (`ConfigMerger.VMConfigPath`), which
  is also the drop-in's destination, so a host drop-in file there does not survive: the merged file
  holds neither the drop-in's overridden value nor a key only the drop-in set. The drop-in copy itself
  does reach the VM — a second drop-in file is asserted by content — which is what tells the two apart.

The journey needs its own project because the VM must boot under its own provisioning. It drives
opencode2 as the suite's harness driver; the merge contract is harness-independent. Every provisioned
value carries a token unique to the suite run, so a previous run's files in the reused home volume
cannot satisfy an assertion for a run whose provisioning did nothing.

### Serve-only (#791)

`serve-only` (opencode2) drives `run --serve-only`: the launcher boots the project VM, starts the
agent's serve daemon, publishes its guest port on the host loopback, and prints the URL and the credential a
client connects with. The journey asserts the launcher-observable effect end to end:

- the printed message carries the daemon's own auth hint, and the URL answers from the host (any HTTP
  answer proves the port is published; a connection error is the failure);
- opencode2's guarded server-info route refuses a request without a credential (401) and accepts the
  credential the message names (200), so the message hands a client exactly what the daemon accepts;
- each documented stop leaves the launcher with exit 0 and no reap failure, sent while the run is still
  serving. Ctrl-C stops the launch that booted the VM, because the terminal delivers it to that launch's
  whole process group, where a runtime the launcher spawned would sit; Ctrl-D and SIGTERM stop
  relaunches. SIGTERM goes to the launcher alone, as a supervisor sends it.

`serveOnlyURL` reads the ANSI-stripped output rather than `driver.MarkerText`, which drops every whitespace
character and would run the URL into the line that follows it. The mode is launcher-level, so the journey
drives opencode2, the profile with a serve daemon, and every other harness carries that exemption.

### Worktree session (#791)

`worktree-session` (opencode2) drives `run --worktree <name>` on a project the journey makes a git checkout
with one commit (through go-git; no host `git` binary). It selects its own project, initializes the checkout,
and only then prebuilds its runner image, so the prebuild and subsequent `run --no-rebuild` resolve the same
checkout identity. The launcher-observable effects it asserts:

- the launcher reports the created worktree and its guest directory, and a relaunch with the same name
  reports reusing that same directory and works in it again;
- the host checkout's git dir registers the guest worktree, its `gitdir` pointing at the guest directory
  (the side effect `specs/worktrees/worktree-layout.md` documents);
- because the guest can write the shared checkout, the host inspection stays rooted at the checkout and trusts only
  regular `gitdir` metadata: it caps each file at 16 KiB and the scan at 1,024 registrations. After listing, it resolves
  registration children and their `gitdir` files only through pinned directory roots, refuses symlinks and non-directories
  as registrations, and rechecks each child against its pinned identity after reading its metadata. `.git/worktrees`
  and `gitdir` count as absent only if missing at their first lookup; a missing `gitdir` also requires the child to
  still match. If either path disappears between lookup and open, or a listed child disappears or changes identity,
  the check fails. The scan also fails closed on a directory listing error or if `.git/worktrees` disappears or changes
  identity before its final recheck. Before go-git opens an existing `.git`, the host rejects gitfiles, symlinks, and special
  files throughout that tree, refuses `.git/objects/info/alternates` case-insensitively, and caps the recursive scan at
  4,096 entries and the cumulative size of its regular files at 16 MiB. A bare repository at the project root is
  refused rather than wrapped in a new nested `.git` checkout.
  Only `plumbing.ErrReferenceNotFound` means the checkout has no HEAD commit; other HEAD errors are returned without
  seeding the project.
- the agent's tool write to a **relative** path lands in the guest worktree, read through a shell client,
  and not in the host project. The harness resolves a relative path against its working directory, so this
  is what shows the attach target is the worktree, not `/workspace`. The shell client is a check's aside:
  the journey's active client is restored after it;
- removing the worktree from a shell in the VM, the cleanup the docs direct, drops the host registration too.
- a worktree the user then adds on the host, nested in the checkout under `.worktrees` with relative paths, is driven
  from a subdirectory (the `/workspace` bind rule of `specs/worktrees/worktree-layout.md`): the agent's relative write
  lands on the host in that subdirectory, and a shell client launched there starts in
  `/workspace/.worktrees/<name>/<subdir>`, so `/workspace` is the checkout, and resolves the worktree with the guest's
  git (which needs git 2.48 or later, `specs/runner-image/image-composition.md`).

The guest has written the checkout by the time the host worktree is added, and host git follows what the checkout's
git dir and config say (a `commondir`, a promisor remote's lazy fetch, an environment `GIT_COMMON_DIR`). So the
journey runs no host git: it writes the layout `git worktree add --no-checkout --relative-paths --detach` writes
(the worktree's `.git` pointer, the registration's `commondir`, `gitdir` and `HEAD`, and
`extensions.relativeWorktrees` in `.git/config`) through an `os.Root` on the project, creating every file exclusively,
after the git-dir inspection the checkout seed runs. The cleanup removes it the same way; a cleanup that fails fails
the journey. The checkout seed removes a leftover extension; other leftovers of an interrupted run are not repaired.
An `integration`-tagged test (`steps_host_worktree_integration_test.go`) pins the layout to the one host git writes
for the same add, and has host git resolve and list the step's worktree.

The suite first tries a 10-minute `sandbox list -q` under the isolated home to warm the microsandbox runtime. A failed
warmup is logged and leaves runtime provisioning to the image prebuild; the best-effort sweep is followed by a short
fail-closed list check when warmup succeeded, and always by another sweep and check after prebuild. Fresh roots capture
the worktree project's runner-image tag after the checkout identity exists and register that immutable tag for cleanup
before the image build, so cleanup never rereads guest-writable `.git`; reused roots retain it. The worktree cleanup
callback is registered while waiting for the report. On a later failure it uses a guest shell to remove the worktree
and verifies the host registration is gone, recovering the complete directory from buffered launcher output if needed.
If no report was recorded, it queries `git -C /workspace worktree list --porcelain`
  through `head -c` with a 16 KiB cap and matches the generated worktree basename before shell-quoting the path. Output
  reaching the cap is treated as possibly truncated and fails closed; the bounded command preserves Git's exit status,
  and only newline-terminated porcelain records are accepted. Cleanup errors are logged without replacing the journey
  failure; if the cleanup shell cannot start, the host registration check still runs. The normal host unregistration
  assertion marks this cleanup complete.

The worktree name is generated per run, at the first launch, because the guest worktree lives in the reused
home volume; the name stays out of the step names, which the catalogue records. `--worktree` needs a
daemon-based agent, so the TUI-only profiles carry that exemption; opencode supports it too and is not
driven yet.

### Docker in the sandbox (#791)

`docker-in-sandbox` exercises the in-VM Docker path through an opencode2 bash tool call, not through a
host shell attach. Its own project builds and runs with `--docker`. The host prepares a guest script in
the bound project; that script builds a `FROM scratch` image from the guest's statically linked
`dockerd`, runs it, and only then writes a random per-run ID and Docker version into the workspace. The
host reads a regular marker file through the suite-rooted project handle with a 1 KiB bound and checks
both values, so a symlink, special file, oversized result, stale marker, or stub reply cannot pass for a
successful container run.
The image uses no registry, and the journey needs no real provider or registry credentials. The
launcher capability is harness-independent; opencode2 drives it, with the other profiles exempted.
Other host assertions of guest-written project files use the same suite-rooted, symlink-rejecting reader
with a 1 MiB bound; the Docker result uses its narrower limit.

### Notifications (#791)

`notify` (opencode2) drives `run --notify desktop` and asserts what the launcher asks the host to show. A
fake desktop notifier, named like the launcher's command (`notify-send`, `osascript` on macOS), is first on
each launcher's `PATH` and records title and body instead of showing them; each client gets its own, so a
check reads one client's notifications. A check matches the title from `specs/agents/notify.md` alone: the
body names the session once the watcher learned its title, and a new session's first done can come before
that. The journey runs with no `notify.*` key configured, so `--notify` alone must deliver every trigger.

- **done:** a plain turn's reply is followed by `agent done`; so is the answered question's turn below,
  which also drains that done before the error turn.
- **input:** the stub answers a turn with the adapter's `QuestionCall`. opencode2's `question` tool opens a
  form, `form.created` is an input event, and the launcher shows `input requested`. The journey answers in
  the TUI (Enter takes the first option), and the turn ends with a reply.
- **error:** the stub fails a turn with a 400 (`ScriptTurnFailure`). opencode2 does not retry a client
  error and ends the execution with `session.execution.failed`, so the launcher shows `session error`.
- **off:** a second client attaches without `--notify`, the first one quits, and the second sends a
  turn; its notifier shows nothing within a settle after the reply. The first client must quit first:
  every client of a project competes for one claim per event (`internal/notify` dedup), so a watcher
  still running there could win the claim and hide a notification the second client wrongly shows.

The probes behind these choices ran against opencode2 v2.4.5: its default permissions run a `shell` tool
call without asking, so a permission prompt would need a config change, while the `question` tool needs
none. opencode (v1) has an event stream too and is not driven yet; the other profiles have none.

### Production-closure gate

Add `internal/testutil/production_closure_contract_test.go`: run `go list -deps ./cmd/agents-sandbox`
(no `-test`, so it is the production closure) and fail if `testing` or any test-support package
appears. A sibling check, `TestDriverClosureLinksNoTesting`, runs the same scan over `./test/msb/driver`
— the shared untagged driver the suites import — so a production package leaked into the driver fails
there, where the cmd closure cannot see it. Together they convert the "nothing test-only ships"
convention into an enforced gate. Reuses `internal/testutil`'s existing `TestMain`.

## The run report

A run's result surface is the **job summary on the GitHub Actions run page**
(`.github/workflows/msb-suite.yml`, one body shared by the nightly and the PR tiers). The
`test-msb-journeys` step runs through `gotestsum` and writes each attempt's test2json stream when
`JOURNEYS_JSON` names a file; `scripts/journeys-summary.sh` renders that stream as markdown (appended
to `$GITHUB_STEP_SUMMARY`) and as one self-contained HTML file, uploaded unarchived so the artifact URL
serves the report itself and the summary can link it. Unset `JOURNEYS_JSON` keeps a local run's output
alone.

The renderer reads the suite's own subtests rather than a second result channel: a **cell** is
`TestHarnessJourneys/<journey>/<harness>`, its verdict the cell's last test2json event (a cell with
only its `run` event is a journey that stopped mid-way), its duration that event's `Elapsed`, and its
detail the last `journey "<name>": <step>: <err>` line the runner logged (`runner.go`). Only a failed
cell is cut at the first `": "` to name its step; a skip reason is kept whole, since a real one carries
a colon of its own (the opt-in `secret-substitution-spike`).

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
  block: everything that is not a cell, which is the suite root, a journey one segment below it, the
  package, and a sibling test of the same package (the target runs the package's other tests too when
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

The renderer runs on the **runner's jq**, which is older than a dev host's: ubuntu-24.04 ships jq 1.7,
where `A // B as $x | …` binds as `A // (B as $x | …)` and a bare comparison is not a valid object value
(`{a: x > 0}` is a syntax error). Both leave the run with no report, so a fallback binding is written
`((A) // B) as $x` and every comparison inside an object is parenthesized; `make
journeys-summary-jq-compat` renders the fixtures under the runner's jq to catch a construct the dev
host's jq accepts.

`test/scripts/journeys_summary_test.go` pins the markdown and the HTML against recorded streams
(`test/scripts/testdata/journeys-summary`: a full run, an interrupted one, a `-timeout` kill, a cleanup
kill whose cells all passed, a package kill with no suite verdict, a build failure, a setup failure, and
a recorded single-cell run) — the count line, the full skip reason, the failure, banner and suite
blocks, and the HTML escaping — and `make journeys-summary-test` runs it alone.

## Journey suite v1 (learn mode)

- **UC1** — fresh install, no host config: the menu offers "Learn by using it"; drive the stub
  provider, exit, assert the exit prompt ("Review and save / Save all / Not now"), accept, and assert
  the static credential lands scoped in `env.secret.yaml` under the per-slug user scope. It asserts no
  managed config: the provisioned provider file precedes `CaptureBaseline`, so the read-back reports
  nothing changed (see below).
- **UC4** — host config present: assert the menu offers "Learn from my host setup" and that
  `firstrun.SeedFromHost` pre-populates the per-slug scope (static secrets placeholdered, login stores
  dropped) before the session.
- **`config learn`** — replay a finished session (owning process gone) through the review path.
  **Call:** seed the `state.LearnSession` record and a real home volume (what the CLI tests already
  do) rather than abnormally killing a launcher mid-turn. Avoids an abnormal-kill path and a leaked
  VM the suite's clean-quit model would not cover; the journey exercises the analysis, which is the
  unit `config learn` owns. The CLI test's seams (`seedLearnState`, `stubLearnHomeVolume`) are
  unavailable to a blackbox suite that drives the real binary, and there is no `volume create` — the
  volume commands only replace an existing home volume — so the journey obtains the real volume from
  a **preliminary `run --learn`** that reaches the TUI, quits, and answers the exit prompt with
  "Not now": it creates the VM and home volume, provisions the stub provider into the home (where it
  persists for the replay's read-back), writes nothing, and clears its own session record. The
  journey then seeds the record and a scrubbed observation through `learn.RecordSession` and
  `channel.Save` under an isolated state root.

- **`learn-exposed-login-key`** (codex, claude-code) — a harness's own login left an API key in plain
  text in its store (`~/.codex/auth.json`, `~/.claude.json`). The journey overlays the key on the stub seeds
  through the `home:` manifest (claude-code's `.claude.json` keeps its onboarding state), runs `run --learn`
  to the TUI, quits with "Save all", and asserts the per-slug scope holds the key as an env secret for the
  provider's host. The store's source, provisioned from the generic user scope, names the key's env var only as
  its own field; the binding decision reads a moved store for substitution forms, so the move still applies.
  For codex it also asserts the keep-login `home:` entry and its placeholdered copy, and, through a shell client
  (which provisions the home on connecting), that the VM's `auth.json` now holds the
  `${OPENAI_API_KEY}` placeholder instead of the key: the learned per-slug entry outranks the journey's own
  generic seed per target. A synthetic renewing login must survive the next shell's provisioning. After
  `stop` and `volume reset --rm`, another shell must recover the placeholdered store from the same host scope.
  The reset step carries the GitHub token into its isolated env (`driver.WithGitHubToken`): `volume reset` seeds the
  new volume from a freshly resolved latest agent release, so on a shared CI host an anonymous `api.github.com`
  request fails `403` once the unauthenticated limit is exhausted. The token is host-side and reaches only
  `api.github.com`, matching the prebuild exception.
  These lifecycle checks apply only to codex, which has a provisioned store. The journey needs no turn and no `Learn` facts.
- **`learn-login-key-env-route`** (claude-code) — the other half for a harness that reads the moved key from its
  environment: after the same learn run and "Save all", the journey provisions `~/.claude.json` without
  `primaryApiKey` (what the follow-up's `/logout` leaves) and points claude-code at the stub through the env file
  with no credential of its own, and declares the stub's host in `secrets.common.allow-placeholder-for`. The learned
  secret is scoped to `api.anthropic.com`, and msb applies the secret policy on the gateway route too: without the
  passthrough it blocks the turn ("403 Request blocked by secret policy"). On the next `run` claude-code asks once
  whether to use the `ANTHROPIC_API_KEY` it found ("Detected a custom API key in your environment", "No"
  preselected); the journey accepts and requires every turn to carry the learned secret's placeholder
  `${ANTHROPIC_API_KEY}` in `x-api-key`. Only the turn shows that the key was taken: the start screen reads "API
  Usage Billing" even with no credential at all. It runs on its own project under `public,host`. The approval is
  remembered in `customApiKeyResponses` by the key's last 20 characters, so the constant placeholder is approved
  once per home volume; the journey cannot show that, because its `home:` seed rewrites `~/.claude.json` on every
  start.

**Assertion granularity (call).** A journey asserts the *semantic* effect, not a byte-for-byte
golden: the credential's env-var name appears in `env.secret.yaml` with its host scoping, the managed
config file contains the `${ENVVAR}` placeholder, and the expected config keys are present. This
keeps the "adapt the test when the harness's layout changes" triage cheap; a full-file golden would
recouple the test to every incidental byte of a harness's authored config.

Two of those three hold only as far as the product produces them. For a session that learns purely by
writing back, the managed-config assertion is bounded: `analyser.ManagedConfigFindings` covers only a
config file the session *changed* since the baseline manifest, and the launcher provisions the seeded
provider config (through the `home:` manifest) during `prepareSandbox`, **before** `CaptureBaseline` —
so a provisioned provider file is never "changed" and UC1 gets no `${ENVVAR}` placeholder or config-key
assertion. UC1 therefore asserts the static-secret write only.

UC4 is the journey that asserts the placeholder and keys from the host seed, and it does so without
the changed-config write-back: the host-seed choice runs `firstrun.SeedFromHost` before the session,
which writes the placeholdered managed config (and the login store it drops) ahead of the baseline, so
the assertion does not depend on the session editing anything. The `config learn` replay also asserts
the placeholder, but through the changed-config write-back: its seeded baseline is empty (the
journey cannot synthesize the run's real baseline, whose hashes live only in the volume), so every
read-back path is "changed" and the provisioned provider file reaches `ManagedConfigFindings` and is
written back placeholdered. The seeded baseline is therefore load-bearing — a future change that
records the real baseline would drop the replay's managed-config assertion.

**Attribution journey.** The attribution journey (`test/msb/journeys/attribution.go`) drives `run --learn` over the
proxied route and proves that the observation scopes the learned secret. It configures the stub's key as a host
secret allowed for the stub and leaves the same key in plain text in the harness's config, the state attribution needs.
After the session starts, it removes the host declaration the run loaded: the after-run decides a learned binding
against the host state at apply time and would reuse an identical declaration, so clearing it lets the applier write
the observed binding as a new secret. It checks the saved observation for that credential's real value at the stub's
host, then the learned secret's host **and** header. The host cannot tell the two sources apart, since the config
entry must name it for the turn to reach the stub; the header can, because an inline key names none. That observed
hosts *replace* the entry's is covered by the
analyser's unit tests only. Without the secrets' hand-over to the proxy both checks fail
(tried on both harnesses). It runs under `host` rather than the agent spec's default `none`, so the stub is a used
destination, and `StepAssertNetworkLockedToStub` checks the lock the analyser derives (`none` plus the stub).

This also absorbs #252's project-scaffolding check: `StepAssertNoProjectScaffolding` asserts the run
creates no `.agents-sandbox` directory in the project, which belongs to a journey, not to the minimal
startup gate. It does **not** assert #252's other first-run prompts (upgrade, migration offer,
config-fork warning). The first-turn round-trip half is likewise **not** covered by the automated tier:
a journey's scope assertion is read-back-driven
(`analyser.SessionFacts.secretFindings` iterates the read-back's static credentials and `credentialHosts`
uses real-value channel attribution when present and otherwise falls back to the config entry's hosts), so
UC1 and UC4 pass even if no request leaves the VM. The core-session journey asserts real turns outside learn mode, and
`proxy-observes-the-stub` and the attribution journey assert them through the learn proxy.

Non-interactive and dry-run behaviour are asserted per the repo's invariants (warn, never hang).

## Exploratory tier and the promotion flow

The surface sweep (`specs/testing/release-surface-testing.md`) carries a learn-mode journey block and a
spine step that runs `make test-msb-journeys` once to warm the shared root. Journey agents then
hand-drive the same flows under the sweep's isolation.

**Shared-root interface (call).** The spine passes the sweep's root to the suite through
`AGENTS_SANDBOX_SMOKE_ROOT=<sweep>/smoke`, the env var `test/msb/driver` resolves; the suite's
image/data home, temp tree, and reuse lock all live inside that root. (`AGENTS_SANDBOX_MSB_TEST_HOME`
is the `internal/sandbox/msb` runtime's reuse home, which the journeys suite does not read.) No new
interface; the target's per-checkout run lock (`scripts/with-run-lock.sh`, see [run-lock](run-lock.md)) and the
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
