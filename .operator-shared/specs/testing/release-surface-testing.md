---
description: 'The release surface sweep - an agent-executable, mostly-isolated runbook that exercises the user-facing journeys the automated tiers (cli_*_test.go, unit, integration, test-msb) do not, ordered by release-risk, plus the maintainer-run real-state section.'
read_if: 'Verifying a release before tagging; running the surface sweep; adding or changing a surface journey; building the sweep''s isolation helper.'
---

# Release surface testing

> **For agentic workers:** This is an executable runbook, not code. Tasks are journeys. Each step has a command (or a
> `tmux` interaction), an expected outcome, and an evidence command. Track progress with `- [ ]`. Execution method is
> **H**: a serial spine (Task 0 + Task 2) warms a shared image cache, then Tasks 3–15 are dispatched to parallel journey
> agents under one coordinator; Task 19 is the coordinator's consolidation; Tasks 1 and 16–18 are maintainer-run. Steps
> the coordinator and subagents run are labelled **[I]**; maintainer-run steps are **[M]**.
>
> **Execution notes (learned the hard way):**
> - Drive `tmux` on a **private socket** (`tmux -L <journey>`), never the default one: a `tmux kill-server` on the
>   default socket kills sibling journey agents mid-run.
> - The isolation root must be **`0700`** (the helper's `init` does this): microsandbox refuses a data home under an
>   ancestor another account could rename.
> - The final sweep removes **both sandboxes and home volumes**, and `volume remove` needs `--yes` (a bare `--force`
>   still prompts and aborts non-interactively).

**Goal:** Before tagging the next release, give the user-facing surface a release-confidence pass — cross-command
journeys, real end-to-end behaviour the doubles stand in for, and UX judgment — without mutating the maintainer's real
state (except the deliberate **[M]** section).

**Architecture:** Model A isolation. One shared, standing root under a short `/tmp/asb-*` base holds one microsandbox
data home (the image cache and every sandbox record) plus one `runs/<journey>/` tree per journey with its own
`HOME`/`XDG_CONFIG_HOME`/`XDG_STATE_HOME`/`XDG_CACHE_HOME`/`TMPDIR` and throwaway project dir. A serial spine pays the
image build/transfer once; parallel journey agents share the warm data home. The coordinator owns the root and sweeps
once at the end; no parallel agent sweeps.

**Tech Stack:** `asb` (installed HEAD) and `asb-dev` (`go run ./cmd/agents-sandbox`); `tmux` for driving and capturing
interactive screens; `script(1)` for a session typescript; `jq`/`yq`, `curl`/`nc`; `git`, `docker`.

## Global constraints

- **Candidate**: `main` HEAD, cut as the next minor. Delta base: the previous release tag (`git diff <prev-tag>..main`).
- **Binary under test**: `make install-head` for `asb`; `go run ./cmd/agents-sandbox` for `asb-dev`. Use `asb` for
  install/upgrade journeys, `asb-dev` for the rest unless a step says otherwise.
- **Isolation A**: every `[I]` step runs under the sweep env from Task 0. A step that would touch
  `~/.config/agents-sandbox`, `~/.local/{share,state}/agents-sandbox`, `~/.cache/agents-sandbox`, or `~/.microsandbox`
  is **not** an `[I]` step.
- **No credentials, no real egress for agent turns.** Agent/model wiring is verified against a loopback/dummy provider;
  a session must start and accept a prompt, not produce a real answer.
- **Anti-goal (fails the whole run):** mutating or deleting a real home volume, sandbox, config file, or root state.
- **Config-file shapes are owned by `docs/`**: each journey gives the minimal file and links its page; do not invent
  keys. `docs/commands.md` is the flag reference.
- **Evidence is required**: every check leaves captured pane text, command output, or a typescript under the run dir.

## Review focus

Failure modes the surface implies; each is pinned by a check in the task named.

1. **Non-TTY behaviour** — every interactive prompt (project-config trust, home-volume choice, reconfig keep/quit,
   `prune` confirm, upgrade offer) must fail fast or warn with a clear exit, never hang, when stdin is not a terminal.
   → Tasks 2, 3, 12, 13, 15, 16.
2. **Idempotence** — a second run must reuse the image, the home volume, and the VM, and must not re-ask an already
   approved project config or re-trigger a fingerprint recreate. → Tasks 3, 4, 5, 11.
3. **`--dry-run` contract** — no image build, volume, VM, state/config write, or network request; the report is the plan.
   → Tasks 2, 3, 15.
4. **Error surfacing** — a failure names the fix (doctor remedy + `Docs:` line, build-error troubleshooting hint,
   registry `unauthorized` pointer) instead of a bare error. → Tasks 2, 10.
5. **Terminal hygiene** — after any abnormal attach end no alternate screen or mouse mode is left on; piped `list`
   output degrades to plain text with no colour codes. → Tasks 11, 12.

---

## Sweep layout

- **Root**: a standing path, e.g. `/tmp/asb-surface` (must satisfy the microsandbox `sun_path` budget — see Task 0).
  Holds `data/` (the shared `XDG_DATA_HOME`) and `runs/<journey>/`.
- **Run env** (`<root>/runs/<journey>`): `home/`, `config/`, `state/`, `cache/`, `tmp/`, `project/`.
- **Findings**: `<run>/findings.md` per journey, one per finding; the coordinator copies them into the report.
- **Report**: `<root>/report.md`, throwaway, not committed.
- **Lock**: the coordinator holds `<root>.lock` for the whole run via `surface-sweep.sh lock` (an atomic `mkdir`, portable
  to macOS, where `flock(1)` is absent); `surface-sweep.sh unlock` releases it. A crashed coordinator leaves the
  directory behind — remove it once no coordinator is running.

## Task 0 [I]: Sweep scaffolding (isolation helper + spine root)

**Files:**
- `scripts/surface-sweep.sh` — the isolation helper (committed; follows `test/msb/driver`'s isolation intent —
  the `RootFitsSandboxSocket` budget check and dropping the ambient `HOME`/`XDG_*`/`AGENTS_SANDBOX_*`/
  `OPENCODE_SANDBOX_*`/`MSB_*` — but is sourced, not imported; that package is untagged test-support code under `test/`. Unlike
  `driver.IsolatedEnv`'s strict allow-list it keeps the caller's wider shell env (`PATH`/`TERM`/`tmux`/…), because its
  `env` snippet is sourced into an interactive journey shell).
- `test/scripts/surface_sweep_test.go` — its tests, runnable without a VM or a real `asb`.

**Interfaces:**
- `surface-sweep.sh init` → prints the root path, creating `<root>/{data,runs}`, `chmod 700`-ing the root, recording
  the runner images present before the run (`<root>/.runner-images`; an unreachable docker warns and records none),
  and
  validating the socket-path budget (`len("<root>/data/agents-sandbox/msb") + 52 < sun_path`, 104 on macOS and 108 on Linux); the budget is re-checked for
  every subcommand, and a relative `ASB_SURFACE_ROOT` is resolved absolute first.
- `surface-sweep.sh env <journey>` → creates `<root>/runs/<journey>/{home,config,state,cache,tmp,project}` and prints
  shell `export` lines for `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME` (the shared `data/`), `XDG_STATE_HOME`,
  `XDG_CACHE_HOME`, `TMPDIR`, prefixed by `unset`s of the ambient `AGENTS_SANDBOX_*`/`OPENCODE_SANDBOX_*`/`MSB_*`;
  `PATH`/`TERM`/etc. are inherited from the caller.
- `surface-sweep.sh sweep` → `sandbox list -q --include-tasks` / `sandbox remove --force --yes` and
  `volume list -q` / `volume remove --force --yes` over the shared data home, then removes the runner images that
  appeared since `init`'s baseline (best-effort; skips with a warning when the baseline or docker is absent, never
  touches the baseline images, and untags the leaf only — `docker rmi --no-prune` — so the docker layer cache
  survives). `--include-tasks` is what makes that pass complete: the default listing hides the prefill/copy/edit
  task sandboxes, whose volumes the sweep would otherwise be left to remove alone.
  Requires the lock (refuses otherwise) and exits non-zero if any removal
  fails, after still attempting the rest.
- `surface-sweep.sh lock` / `unlock` → take/release `<root>.lock` (an atomic `mkdir`/`rmdir`, portable to macOS where
  `flock(1)` is absent) for the whole run.

- [ ] **Step 1 [I]: Create the spine root and acquire the lock.**
  `bash scripts/surface-sweep.sh lock && bash scripts/surface-sweep.sh init`. Expected: prints the lock directory then
  `/tmp/asb-surface`. The `&&` is load-bearing: if `lock` fails because another coordinator already holds the root,
  **stop** — do not run `init`, do not dispatch a journey, do not sweep. The lock holds for the whole run, so a second
  coordinator sharing `/tmp/asb-surface` is excluded from sweeping the first's live sandboxes/volumes; `sweep` also
  refuses while the lock is not held. Record the root in every journey's environment.
- [ ] **Step 2 [I]: Enter a journey environment.** Source the helper's exports into the **current** shell before any
  `asb` command — a child process cannot change the caller's `HOME`/`XDG_*`, so `init` alone leaves the shell pointing
  at the maintainer's real state:

  ```bash
  eval "$(bash scripts/surface-sweep.sh env <J>)"   # <J>: spine, or the journey's name
  cd "$(dirname "$HOME")/project"                   # the throwaway project, sibling of this run's home/
  asb config paths                                  # every path resolves under the sweep root, not under ~
  printf 'HOME=%s\nXDG_DATA_HOME=%s\n' "$HOME" "$XDG_DATA_HOME"
  ```

  Expected: `HOME` and `XDG_DATA_HOME` are under the sweep root, `config paths` lists only isolated paths, and the CWD
  is the throwaway project. The spine runs this once before Task 2; **every** parallel journey agent re-runs it in its
  own fresh shell (a new agent shell starts un-isolated) before its first `asb` call.
- [ ] **Step 3 [I]: Warm the cache (spine).** Run Task 2 (core first run) first, serially, so the BuildKit build and the
  multi-GB image transfer are paid once in the shared `data/` home before Tasks 3–15 fan out.
- [ ] **Step 4 [I]: Run the journeys suite (spine).** Run the automated learn-mode journeys (Task 15's flow) once,
  serially: this is the spine's automated-tier pass, and it warms the BuildKit layer cache the manual run reuses. The
  `test-msb-journeys` target derives the suite's root from its `MSB_REUSE_ROOT` make variable, so point that at the
  sweep root — the target then sets `AGENTS_SANDBOX_SMOKE_ROOT=<root>/smoke`, the shared-root interface the journeys
  design names, so the suite's data home and reuse lock stay inside the sweep root:

  ```bash
  MSB_REUSE_ROOT=<root> make test-msb-journeys
  ```

  Expected: the suite's preflight passes on this KVM host, the launcher builds, the runner images prebuild into
  `<root>/smoke/data`, every journey in the table passes on every harness it lists (UC1, UC4, `config learn`, attribution, the learn proxy, and
  `core-session`, which drives real turns against the host-side stub over the host gateway on five harnesses).
  A host without `/dev/kvm` or a reachable docker daemon skips, never fails. Evidence: the `go test` output. The suite
  reuses and keeps `<root>/smoke` and sweeps its own sandboxes at teardown; the manual Task 15 run drives `asb-dev`
  under the sweep's separate `<root>/data` home, so the warmed BuildKit layer cache is what the two share.

## Task 1 [M]: Real-state section — safety net

- [ ] Back up the state path set before any Task 17/18 step, so the section is reversible:
  `tar -C ~ -czf /tmp/asb-realstate-backup.tgz .config/agents-sandbox .local/share/agents-sandbox
  .local/state/agents-sandbox .microsandbox`. Restore with `tar -C ~ -xzf …` after. (`~/.microsandbox` is only read by
  the migration journey, but include it: it is inside the no-mutation anti-goal.)

## Task 2 [I]: Read-only sweep and core first run (spine)

Proves the command surface drifts nothing, then the launcher's primary path and the `--dry-run` contract end to end.
Config shapes are owned by `docs/get-started.md`/`docs/sandboxes.md`.

- [ ] **Step 1: Read-only surface.** `asb --help`, `asb help run`, `asb tree`, `asb version`, `asb completion
  bash|zsh|fish|powershell`, `asb config paths`, `asb config agent opencode2`, `asb config home`, `asb list`,
  `asb image list`, `asb volume list`, `asb df`. Expected: every command exits 0 and its output matches `docs/commands.md`
  (flags, aliases, columns); a removed form (`--names`, `--age`, `--dind`) fails as an unknown flag.
- [ ] **Step 2: Doctor.** `asb doctor`. Expected: each prerequisite reported; on a healthy host all pass. Evidence:
  capture stdout.
- [ ] **Step 2: `--dry-run` writes nothing.** Snapshot **bytes and metadata** of every isolated root, run the command,
  and diff. A path-only listing misses an in-place rewrite (a rewritten `state.yaml` keeps its name) and omits the
  separate `config/`/`state/`/`cache/` trees, so hash the contents (name, mode, size, mtime included):

  ```bash
  snapshot() {
    tar -cf - -C / \
      "${HOME#/}" "${XDG_CONFIG_HOME#/}" "${XDG_STATE_HOME#/}" \
      "${XDG_CACHE_HOME#/}" "${XDG_DATA_HOME#/}" "${TMPDIR#/}" "${PWD#/}" \
      2>/dev/null | cksum
  }
  before="$(snapshot)"; asb --dry-run; after="$(snapshot)"
  [ "$before" = "$after" ] && echo "no write" || echo "DRY RUN WROTE SOMETHING"
  ```

  Confirm no state/config/volume/VM change and (via `strace -f -e trace=network` or a proxy check) no network request.
  Expected: the snapshot is unchanged, and the report names the agent version (or "resolves at build time"), whether the
  image builds or is reused, and whether the home volume is created or reused; nothing is created.
- [ ] **Step 3: First run.** Start a **fresh private server from this isolated shell** so its panes inherit the sweep
  env (`HOME`/`XDG_*`) and never the maintainer's default server: `tmux -L spine new-session -d -s run 'asb'`, then
  `tmux -L spine capture-pane -p -t run`. Expected: the BuildKit image build, VM creation, home-volume creation, then
  opencode2's TUI. Evidence: pane text.
- [ ] **Step 4: Reach and leave the TUI.** Confirm the interactive screen is up; `tmux -L spine send-keys -t run C-d`;
  confirm the process exits and the session ends, then `tmux -L spine kill-server` (safe: the private socket never
  touches the default server). Expected: clean exit; no daemon-timeout text in the pane.
- [ ] **Step 5: Second run reuses.** `asb` again. Expected: no rebuild, existing image/volume/VM reused, TUI within
  seconds. Evidence: pane text lacks a build log.
- [ ] **Step 6: `shell` and `shell --root`.** `asb shell` then `id`; `asb shell --root` then `id`. Expected: `dev` and
  `root` respectively; sandbox ready. Evidence: commands' output.
- [ ] **Step 7: `stop`.** `asb stop`; `asb list`. Expected: sandbox `stopped`; state kept.
- [ ] **Step 8: Home-volume choice.** Change `.agents-sandbox/Dockerfile` so the image digest changes; run. Expected: the
  `keep`/`reset`/`migrate` prompt is shown; non-interactively the existing volume is kept and the image change is
  reported (no hang) (Review focus 1). Acceptance executes the choice without updating the state file early.
- [ ] **Step 9: Findings** → `<run>/findings.md`.

## Task 3 [I]: Config and the project-config trust gate

Proves #604/#608/#229: a changed project config is shown, approved once, and enforced. Shapes: `docs/manage-config.md`,
`docs/configuration/launcher.md`, `docs/configuration/agent.md`.

- [ ] **Step 1: Seed a project.** In `<run>/project`, `git init`; write `.agents-sandbox/config.yaml` (e.g. `log-level:
  verbose`, `network.profile: [public]`), `.agents-sandbox/env` (`FOO=bar`), a `home:` entry, and an agent snippet.
- [ ] **Step 2: First run shows the change.** `asb --dry-run` and `asb`. Expected: the launcher shows what the project
  config sets and asks to approve it for this checkout before starting. Evidence: pane text.
- [ ] **Step 3: Refuse.** Answer no. Expected: the run stops or runs without the project layer, and `config paths` still
  shows the project file as present-but-unapproved.
- [ ] **Step 4: Approve.** Re-run and approve. Expected: the run proceeds; `config paths` and `config agent` reflect the
  approved layers.
- [ ] **Step 5: Re-run is a no-op.** Run again. Expected: **no** re-prompt (Review focus 2).
- [ ] **Step 6: Edit re-arms.** Append a byte to `.agents-sandbox/config.yaml`; run. Expected: the change is shown again
  and re-approval is required (#608).
- [ ] **Step 7: Non-TTY refusal.** `printf '' | asb 2>&1; echo "exit=$?"`. Expected: refuses to start, clear exit, no
  hang (Review focus 1). `--yes` must **not** approve: `asb --yes` non-interactively also refuses to use the changed
  project config.
- [ ] **Step 8: Per-slug user config.** Create `~/.config/agents-sandbox/<repo-slug>/config.yaml` (repo slug from
  `asb config paths`) with a distinguishing key; `asb config paths`. Expected: the per-slug layer merges between generic
  user and project config (#580).
- [ ] **Step 9: First-run onboarding and host-config provisioning (#775).** In a fresh isolated home with no managed
  config and no host agent config, a run offers the three-choice setup menu (Learn by using it / Learn from my host
  setup / Configure it myself) and records the decision, so the next run stays quiet. With a host agent config
  present, "Learn from my host setup" is offered and copies it as placeholders, never raw credentials.
  `provision-host-config` now defaults to **false**: a run copies no host config unless it is set true (the opt-in
  carries a warning). With provisioning off, a run on a home volume that may hold an earlier copy offers a new one. The learning-session choices are covered end to end by the `test/msb/journeys` learn-mode
  journeys.
- [ ] **Step 10: Findings.**

## Task 4 [I]: Secrets

Proves placeholder substitution, `hosts` scoping, `header_fields`, and the blanket placeholder passthrough. Shapes:
`docs/configuration/secrets.md`.

- [ ] **Step 1: Seed secrets.** In `.agents-sandbox/env.secret.yaml`: `DEMO_KEY: {value: sk-demo, host: example.com,
  header_fields: [authorization]}`; `ECHO_KEY: {value: sk-echo, host: httpbin.org, header_fields: [authorization]}`,
  whose allowed host is the endpoint Step 3 reads its headers back from; an entry with no hosts (expect a
  drop-with-warning).
- [ ] **Step 2: Placeholder in the VM, not the value.** `asb shell` then `env | grep DEMO_KEY`. Expected:
  `DEMO_KEY=$MSB_DEMO_KEY` (placeholder), never `sk-demo`.
- [ ] **Step 3: Substitution only for allowed hosts/headers.** From inside the VM, read the header each request delivers
  back from an endpoint that echoes it (`https://httpbin.org/headers`):

  ```bash
  # allowed host (ECHO_KEY allows httpbin.org), substituted header
  curl -sS https://httpbin.org/headers -H "authorization: $ECHO_KEY" | jq -r '.headers.Authorization'
  # same secret, header outside header_fields: forwarded unsubstituted
  curl -sS https://httpbin.org/headers -H "x-demo: $ECHO_KEY" | jq -r '.headers["X-Demo"]'
  # host outside Allow (DEMO_KEY allows example.com only): placeholder forwarded
  curl -sS https://httpbin.org/headers -H "authorization: $DEMO_KEY" | jq -r '.headers.Authorization'
  ```

  Expected, in order: `sk-echo`, the literal `$MSB_ECHO_KEY`, and the literal `$MSB_DEMO_KEY`. Do not judge by status
  code: a `401` cannot tell a forwarded marker from a forwarded real value, and a public endpoint answers `200` either
  way. The echoed value is the evidence. Evidence: the three `curl` outputs from the VM.
- [ ] **Step 4: Dropped entry warns.** Expected: the no-hosts entry is dropped with a warning naming the key (#576).
- [ ] **Step 5: `header_fields` fingerprint recreate.** Change `header_fields`; run. Expected: the VM is recreated once
  (#499).
- [ ] **Step 6: the retired `allow-placeholder-for` key warns and changes nothing.** Set
  `secrets.common.allow-placeholder-for: [model.example.com]`; run. Expected: the deprecation warning once per run, no
  VM recreate (the passthrough is already `*`).
- [ ] **Step 7: Findings.**

## Task 5 [I]: Network profiles, TLS interception, and the outbound proxy

Proves profile composition, `profile: none` DNS, the TLS-interception controls, and the outbound proxy. Shapes:
`docs/configuration/networking.md`; semantics in
[interception-and-proxy](../network-and-secrets/interception-and-proxy.md).

- [ ] **Step 1: Default `public`.** `asb --dry-run` then `asb --network public`; in `asb shell`, `curl -sS
  https://example.com` succeeds. Expected: public egress.
- [ ] **Step 2: `none` denies and NXDOMAINs.** `asb --network none`; in the shell, `getent hosts example.com` returns
  nothing (`NXDOMAIN`) and `curl -sS https://example.com` fails at resolution, while a literal-IP target
  (`curl https://1.1.1.1`) is refused — deny-by-default both ways (#480).
- [ ] **Step 3: `egress-allow` opens one host.** Set `network.profile: none` + `egress-allow: [example.com]`; run;
  verify `example.com` resolves and connects while another name does not. Note the strict-hostname limit: under
  `none` a hostname allow admits a TLS connection only when it is intercepted, so without a secret also set
  `network.intercept-tls: on` (see Step 8) or the allowed host is denied.
- [ ] **Step 4: profile change recreates once.** Change `--network`; run. Expected: one recreate, then stable.
- [ ] **Step 5: `--dns`.** `asb --dns 1.1.1.1`; `asb config paths` unaffected; verify resolution still works. Invalid
  `--dns` is rejected at config-load.
- [ ] **Step 6: `--network` keeps the config-file lists (#720).** Set `network.egress-allow`, `network.egress-deny`,
  and `network.tls-bypass` in the project config, then run with `--network public`. Expected: the flag overrides only
  `profile`; the three lists survive (check the recreate diff or observed behaviour). Before the fix they were
  silently dropped.
- [ ] **Step 7: Outbound proxy (#721).** Run a local proxy; configure `network.proxy: {protocol: http-connect, address:
  <host>:<port>}` (or `--proxy http-connect://…`). Expected: the VM's egress arrives at the proxy (its CONNECT log)
  and the proxy address needs **no** `egress-allow` entry. Switch to `socks5` with `username` + `password-env` and
  confirm the credentials arrive (a SOCKS5 proxy that logs the RFC 1929 auth is enough). `socks4` with credentials is
  rejected at config load, naming the protocol; an invalid `--proxy` is rejected. A `proxy.*` change recreates the VM
  once, then stable.
- [ ] **Step 8: TLS interception (#720).** With a secret configured, `network.intercept-tls: off` is rejected with an
  error naming the limitation; `off` without a secret is accepted. With `intercept-tls: on`, an in-VM
  `openssl s_client -connect example.com:443 -showcerts </dev/null` shows the microsandbox CA as issuer. Set a host
  both `tls-bypass` and `egress-allow`: it is **denied** under the default strict mode and **reachable** with
  `network.disable-strict: true`.
- [ ] **Step 9: docker CA trust (optional).** A `docker build` or `docker compose build` you run yourself that reaches
  HTTPS fails certificate verification until the `docs/recipes/docker-ca-trust.md` derived CA-trusting base image adds
  the CA; then it succeeds. The launcher's own runner-image tool stages need no step — they auto-trust the sandbox CA
  and keep it out of the final image.
- [ ] **Step 10: Findings.**

## Task 6 [I]: Agent matrix (changed bits)

- [ ] **Step 1: Experimental notice.** `asb --agent hermes --dry-run` and the new profiles below print a notice that
  they are experimental (#473); `asb --agent pi`, `--agent claude-code`, and `--agent codex` with `--dry-run` do
  **not** (promoted after the #783 e2e pass).
- [ ] **Step 2: New profiles render.** For each of `kimi-code`, `qwen-code`, `goose`, `grok-build`, `mistral-vibe`,
  and `oh-my-pi`: start the session and reach its TUI (the `test-msb` seeds skip each one's first-run/trust flow).
  Expected: TUI up (#752, #758, #761, #763, #769, #478). Evidence: pane text.
- [ ] **Step 3: Session wiring.** With a loopback/dummy provider (the `test-msb` hermes-style seed), start a session and
  submit a prompt. Expected: the session starts and accepts input; the send path does not hang (no real answer expected).
- [ ] **Step 4: codex rework (#809).** `asb --agent codex`: no embedded-mode warning, no `/workspace` trust prompt, runs
  `--no-daemon`. The launcher's `/etc/codex/config.toml` defaults (update check off, `sandbox_mode`, trusted
  `/workspace`) are overridden by a user snippet / repo `.codex/config.toml`; a `--agent-version` below 0.156.0 is
  rejected and a forwarded `--remote` is rejected.
- [ ] **Step 5: Findings.**

## Task 7 [I]: Worktree / branch sessions

Shapes: `docs/branch-sessions.md`.

- [ ] **Step 1: Create.** `asb -w sweep-wt --dry-run` then for real. Expected: an isolated agent worktree named
  `sweep-wt`; the agent starts there.
- [ ] **Step 2: Reuse.** Run `asb -w sweep-wt` again. Expected: the existing worktree is reused, not recreated.
- [ ] **Step 3: Base ref.** `asb -w sweep-wt2:main`. Expected: the worktree starts from `main`.
- [ ] **Step 4: Outside-worktree refusal.** Run from a worktree outside its checkout. Expected: launch is refused before
  any VM work, the error names the worktree and its checkout, and it points to the bare-worktree layout recipe.
- [ ] **Step 5: Findings.**

## Task 8 [I]: serve-only and desktop

Shapes: `docs/recipes/connect-desktop.md`, `docs/commands.md` (`run`).

- [ ] **Step 1: Extra is authoritative.** `asb -s`; capture the printed `http://127.0.0.1:<port>`. Expected: the URL is
  printed and reachable.
- [ ] **Step 2: Basic auth.** opencode2's baked `opencode:opencode` credential is required; `curl` without
  credentials is rejected and with them it succeeds.
- [ ] **Step 3: Exit.** `Ctrl-D` in a tty exits; when stdin is not a tty, `SIGINT`/`SIGTERM` exits. Expected: clean exit.
- [ ] **Step 4: Findings.**

## Task 9 [I]: Expose a dev server (published ports)

Shapes: `docs/recipes/expose-a-dev-server.md`, `docs/configuration/networking.md#published-ports`.

- [ ] **Step 1: Publish.** `asb -p 8080:3000`; inside the VM start a server on `0.0.0.0:3000` (`python3 -m http.server
  3000 --bind 0.0.0.0`). Expected: `curl -sS http://127.0.0.1:8080` on the host reaches it (bound to loopback, not LAN).
- [ ] **Step 2: Config sources.** Repeat via `ports:` in config and `AGENTS_SANDBOX_PORTS`. Expected: same result.
- [ ] **Step 3: Change recreates.** Run without `-p` against the VM that has ports. Expected: one recreate that drops the
  ports, with a warning if another client is attached (#485).
- [ ] **Step 4: Invalid rejected.** Duplicate host ports and an out-of-range spec are rejected with an error.
- [ ] **Step 5: Findings.**

## Task 10 [I]: Docker in the sandbox

Shapes: `docs/runner-image.md#docker-in-docker`.

- [ ] **Step 1: Bake rootless.** `asb --docker build -r` (`--docker` overrides the Dockerfile). Expected: build succeeds;
  missing prerequisites (`uidmap`, `slirp4netns`, `iproute2`) for a custom base are named.
- [ ] **Step 1b: Registry errors point at the fix.** A project `FROM` on a private registry builds without a prior
  `docker pull` (credentials from the Docker CLI config); an `unauthorized`/`denied` response points at the
  troubleshooting section (#647). (Review focus 4.)
- [ ] **Step 1c: Plugins follow the capability.** With a base that provides no Compose plugin, an `asb --docker` image
  has `docker buildx version` succeed and `docker compose version` fail; after a `--docker-compose` build (or a
  final-stage `# agents-sandbox:docker-compose` marker) both succeed. On a custom base with a working Compose plugin,
  plain `--docker` does not install or link Compose, so `docker compose version` still succeeds from the base's plugin,
  while `--docker-compose` keeps the working plugin in place rather than replacing it. Each bundled binary is copied once
  to its stable path under `/opt/agents-sandbox/staged-plugins` and, when no working plugin is provided at the system
  plugin path, symlinked from `/usr/libexec/docker/cli-plugins` to that path; a working base-provided system plugin must
  be executable by `dev` and is left in place, including its target. A working plugin only under
  `/home/dev/.docker/cli-plugins` does not suppress the system symlink: the isolated `dev` probes ignore the home
  plugin directory, and the system link remains usable after a retained home volume hides the base home file.
- [ ] **Step 2: Engine runs rootless as `dev`.** In `asb shell`: `docker info | grep -i rootless`; `id`; attempt
  `docker run --rm alpine mount /` and confirm it does **not** expose root-only files (#624).
- [ ] **Step 3: fuse-overlayfs and BuildKit.** `docker info | grep -i 'storage driver'` shows `fuse-overlayfs` when
  `/dev/fuse` is usable, else `vfs` (#489); a plain `docker build -t t .` succeeds through BuildKit with no
  `DEPRECATED: The legacy builder` warning, and `docker run --rm t` works.
- [ ] **Step 4: Detach warning.** Leave a container running, detach the last client. Expected: a warning that the idle
  stop will stop the containers.
- [ ] **Step 5: Findings.**

## Task 11 [I]: Resource limits and the raise proposals

Shapes: `docs/commands.md` (`run`), `docs/sandboxes.md`.

- [ ] **Step 1: Validation.** `asb --memory 64M` (below the 128 MiB floor) is rejected naming `memory`; `asb --tmp-size
  2G --memory 2G` is rejected (`tmp-size < memory`) (#607); `asb --disk-size 0` is rejected. `asb --memory 2G` with no
  `--tmp-size` now mounts `min(2 GiB, memory/2)` = 1 GiB, not an error (#620).
- [ ] **Step 2: `--dry-run` previews the sizes.** Expected: the report names the memory/disk/quota it would use.
- [ ] **Step 3: Memory OOM raise.** With a small `--memory` (e.g. `256M`), force an OOM inside the VM; after the session,
  the launcher offers to raise `memory` and (accepted) writes it to the owning config layer, preserving format and
  permissions (#554). A non-interactive run records the hit for the next interactive launch. A raise larger than host
  RAM warns (#582).
- [ ] **Step 4: Disk quota/tmp raise + live grow.** Fill `/workspace` past `--workspace-quota`; after the session the
  launcher offers to raise `workspace-quota`/`tmp-size`; a larger `--disk-size` grows the root disk without a rebuild
  (#585).
- [ ] **Step 5: Terminal reset.** After an abnormal attach end, no alternate-screen or mouse residue remains (#544);
  `reset` is unnecessary.
- [ ] **Step 6: Findings.**

## Task 12 [I]: Lifecycle and management

- [ ] **Step 1: Inspect.** `asb list`, `asb sandbox inspect <name>`, `asb list --format json | jq .`. Expected: name,
  status, mounts, resources; JSON parses.
- [ ] **Step 2: Stop/kill.** `asb stop -f`, `asb kill`, `asb kill -f`. Expected: documented state behaviour.
- [ ] **Step 3: Idle stop warning.** After the last detach, the VM stops after `auto-stop-timeout`; with containers
  running a warning is printed.
- [ ] **Step 4: Concurrent attach.** Two `asb` invocations share one VM; the second connects.
- [ ] **Step 5: Reconfig prompt.** With one client attached, change a config key that restarts the daemon/recreates the
  VM; the second run shows a keep/quit prompt listing the changes (mount sources, network, ports, secret hosts, env
  names, changed agent config files, old→new image/volume) and never prints values (#602, #230). With no other client,
  the same list prints as a warning.
- [ ] **Step 6: Findings.**

## Task 13 [I]: Storage and prune

Shapes: `docs/sandboxes.md#pruning`, `docs/commands.md`.

- [ ] **Step 1: `df`.** `asb df`, `asb df --verbose`, `asb df --format json | jq .`. Expected: categories with host paths
  in verbose; `-` for unknown counters, never a fake `0`.
- [ ] **Step 2: Safe tier.** `asb prune --dry-run` then `asb prune --yes`. Expected: removes only sandbox/image/dangling/
  runtime/internals; **never** a home volume; lists retired projects and points at `prune --purge` (#593).
- [ ] **Step 3: Purge.** `asb prune --purge --dry-run` names the plan; `asb prune --purge --yes` removes the project
  (sandbox, volume, image, state, claims). A running sandbox fails fast until `--force`.
- [ ] **Step 4: Non-TTY.** `printf '' | asb prune 2>&1; echo "exit=$?"`. Expected: fails fast (or with `--yes`
  proceeds), no hang; declining returns `termio.ErrCancelled`-style clean exit (#529) (Review focus 1).
- [ ] **Step 5: Sub-prunes and volumes.** `image prune`, `volume prune`, `sandbox prune`; `volume list/inspect`;
  `volume remove` refuses an owned volume (state reference or adoption claim), `--force` overrides; `volume migrate/reset/edit --dry-run` name the plan;
  `sandbox compact --dry-run` reports layer counts (#593).
- [ ] **Step 6: `state repair`.** Corrupt `state.yaml` (isolated), run, confirm the quarantine rename and the fresh-start
  behaviour; a newer-version file is refused.
- [ ] **Step 7: Findings.**

## Task 14 [I]: Links, notifications, mounts, home provisioning

Shapes: `docs/configuration/opening-links.md`, `docs/configuration/notifications.md`,
`docs/configuration/home-provisioning.md`, `docs/configuration/mounts.md`, `docs/recipes/git-access.md`.

- [ ] **Step 1: Open links.** With `--open-links` (default), open a URL from the VM (xdg-open) and confirm the host
  opener channel handles it; `--open-links=false` disables it.
- [ ] **Step 2: Notify.** `--notify on|off|desktop|audio` with an opencode2 session; confirm the event fires
  (on-input/on-done/on-error) and is suppressed when off. Other agents ignore it.
- [ ] **Step 3: Home provisioning + hook.** A `home:` entry with `hook: startup` runs on VM start (and on a pending-mount
  boot retry of a running VM), not on an ordinary attach without a pending mount record; interactively when the
  launcher's stdin and stdout are both terminals (never under `--serve-only`), as `dev` or
  `root: true`; a bad `hook` value is rejected. `asb config home` lists the mapping.
- [ ] **Step 4: Mounts.** A `mounts:` entry appears in `sandbox inspect`; a managed target (`/home/dev`, `/workspace`,
  `/tmp`) is rejected; a missing host source is rejected; an extra-mount-only change stops and starts the same VM
  (preserving its root disk and home volume), while a change mixed with env or a creation-time setting recreates it.
- [ ] **Step 5: Git access wiring.** Against a local/loopback remote (no real SSH host), clone/fetch/push inside the VM.
  Expected: HTTPS works; an SSH remote is only reachable per `docs/recipes/git-access.md`.
- [ ] **Step 6: Findings.**

## Task 15 [I]: Learn mode end to end (opencode2)

The exploratory twin of the spine's `make test-msb-journeys` run (Task 0 Step 4): hand-drive the first-run menu and the
learn exit prompt, where wording and legibility carry signal the automated tier cannot assert, and confirm the learned
scope by hand. This covers opencode2. Shapes: `docs/get-started.md`, `docs/configuration/agent.md`,
`docs/configuration/secrets.md`.

Enter this journey's environment (`eval "$(bash scripts/surface-sweep.sh env learnmode)"`, then
`cd "$(dirname "$HOME")/project"`) and drive it on its own private socket (`tmux -L learnmode`), so it never disturbs a
sibling journey's server.

- [ ] **Step 1 [I]: Seed a stub provider, as the spine's suite does.** Using `test/msb/journeys/stub_provider.go` as the
  reference, provision a `home:` manifest entry (or the host config Step 5 reuses) writing
  `.config/opencode/opencode.json` — an OpenAI-compatible `stub` provider with an inline `apiKey`, `options.baseURL` at
  a loopback listener, and top-level `model: stub/stub` — and start a dummy listener at that baseURL (a completed turn
  is not needed). Expected: `asb-dev config home` lists the entry; the listener answers.
- [ ] **Step 2 [I]: UC1 — a fresh install is offered the menu.** `tmux -L learnmode new-session -d -s run 'asb-dev run'`,
  then `tmux -L learnmode capture-pane -p -t run`. Expected: "How would you like to set up this checkout?" with "Learn
  by using it" preselected (no host config). Evidence: pane text.
- [ ] **Step 3 [I]: Learn by using it, one turn, then leave.** Answer the menu; confirm the TUI is up; send one message;
  then `send-keys -t run C-d`. Expected: the exit prompt "Save what agents-sandbox learned from this session?" with
  `r`eview / `s`ave all / `n`ot now; answer `s`. Evidence: pane text of the menu, the TUI, and the prompt.
- [ ] **Step 4 [I]: Assert the learned scope by hand.** `asb-dev config paths`; read the per-slug `env.secret.yaml`.
  Expected: the provider's env-var name present and scoped to the stub host; **no** `.agents-sandbox/` created in the
  project (#252). UC1 asserts only the static-secret write: the launcher provisions the stub provider through the
  `home:` manifest before the baseline, so the read-back never sees that file as changed and produces no `${ENVVAR}`
  placeholder — that is UC4's host-seed effect (Step 5). Evidence: file contents.
- [ ] **Step 5 [I]: UC4 — the host seed is offered and preselected.** Seed the agent's host config
  (`~/.config/opencode/opencode.jsonc` under the isolated `HOME`) pointing at the stub, re-run `asb-dev run`, capture.
  Expected: the menu offers "Learn from my host setup" and preselects it (host config present). Choose it. Expected:
  the per-slug scope is seeded before the session (placeholdered managed config + scoped `env.secret.yaml`), and a
  login store (`auth.json`) is **not** copied. Evidence: pane + file contents.
- [ ] **Step 6 [I]: Non-interactive and `--dry-run`.** `printf '' | asb-dev run 2>&1; echo "exit=$?"` and
  `asb-dev --dry-run run`. Expected: refuse/warn fast with a clear exit, no hang; the dry-run report names the plan and
  writes nothing (Review focus 1, 3). Evidence: output.
- [ ] **Step 7: Findings** → `<run>/findings.md`. A finding worth keeping graduates into `test/msb/journeys/` as a new
  `Step` (from the shared vocabulary) and a `Journey`, never an inline step.

## Task 16 [M]: Upgrade and self-update

Real state only. Run after Task 1's backup.

- [ ] **Step 1: Automatic prompt.** With an older recorded version, a `run`/`shell` offers the upgrade per
  `upgrade.mode`/`upgrade.interval`; accepting records the check in root state.
- [ ] **Step 2: `upgrade`.** `asb upgrade` downloads, verifies the checksum, and replaces the binary; the new version
  takes effect next invocation. Homebrew-managed install prints `brew update && brew upgrade agents-sandbox` (#286).
- [ ] **Step 3: Channels.** `asb upgrade --channel stable` on a canary install switches to the newest stable even when
  older; without the flag it never downgrades and prints the switch command (#479).
- [ ] **Step 4: `--dry-run`? / state.** Confirm `state.yaml` records the check and the `agent-version` provenance label.
- [ ] **Step 5: Findings.**

## Task 17 [M]: Runtime-home migration

Real state only; `~/.microsandbox` is read, never written.

- [ ] **Step 1: Private home.** Confirm the runtime lives under `$XDG_DATA_HOME/agents-sandbox/msb` and no user-facing
  `msb` is installed.
- [ ] **Step 2: Legacy copy prompt.** With legacy `~/.microsandbox` volumes present, the one-time offer copies them and
  tracks status in root `state.yaml`. Expected: copy once, then quiet.
- [ ] **Step 3: Post-migration notice.** The one-time notice names copied/kept/excluded volumes; when some were not
  copied it prints a removal command per volume (#494, #285). `volume remove` is the cleanup path.
- [ ] **Step 4: Restore.** `tar -C ~ -xzf /tmp/asb-realstate-backup.tgz`.
- [ ] **Step 5: Findings.**

## Task 18 [M]: Bare worktrees

- [ ] **Step 1: Config root.** In a bare checkout (`core.bare` in `config.worktree`), project config is read from the
  bare root next to `.git`, not the launched worktree (#469).
- [ ] **Step 2: Workspace bind.** A worktree nested in the checkout binds the enclosing root, and `git status` resolves
  inside the VM; a worktree outside the checkout is refused with a pointer to the bare-worktree layout recipe.
- [ ] **Step 3: Findings.**

## Task 19 [I]: Consolidated report

- [ ] **Step 1: Merge.** Collect every `<run>/findings.md`; de-dupe; rank by severity (Blocker = stops the
  release; Major = a documented feature is wrong; Minor = cosmetic, docs/wording, or low-confidence). Write
  `<root>/report.md`.
- [ ] **Step 2: Record the unexercised.** List each surface that could not be exercised and why (no egress, no
  credentials, `[M]` not run, `oh-my-pi` wizard, …).
- [ ] **Step 3: Sweep the shared home.** `surface-sweep.sh sweep` (coordinator only, once, at the very end; it removes
  every sandbox and home volume in the shared data home, plus the runner images that appeared since `init`), then
  release the lock (`surface-sweep.sh unlock`). Confirm `list --include-tasks`/`volume list` are empty and no real
  sandbox or volume was touched. The journeys suite's root (`<root>/smoke`, Task 0 Step 4) sits outside this shared
  data home: the suite sweeps its own sandboxes at teardown, but its image cache stays, and the whole root goes when
  the throwaway sweep root is removed. The runner-image removal diffs against the `init` snapshot, so it also removes
  a runner image built after `init` — including one an `[M]` task built — which is rebuilt on the next real run; keep
  the `[M]` build steps after the sweep, or accept that rebuild.
