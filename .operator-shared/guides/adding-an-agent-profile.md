---
description: 'Checklist for adding a built-in agent profile in `internal/agent`, covering the pitfalls earlier profiles hit. A file written outside the tool tree never reaches the runner image. Update-check and TLS behaviour must be verified on the built binary. The drop-in copies only credential-free files, and the read-back declares only classifiable files. The guide also lists every place a profile touches and the manual e2e bar for dropping the experimental flag.'
read_if: 'Adding or reviewing a new agent profile (`ImageSpec`, `ProvisionRules`, `ReadBackPaths`, the `driver.Specs` entry); deciding whether a profile may drop `Experimental()`; writing an agent''s install command, update switch, or credential docs; or diagnosing an agent setting that is missing from the shipped image, a secret placeholder sent upstream unsubstituted, or a claim about an agent that turned out wrong.'
---

# Adding an agent profile

The profile code shows how a profile is built. This guide records what the code cannot show: the traps a new profile
falls into and how to verify each one.

## Verify on the built artifact, not the source

A claim about upstream behaviour goes into code comments, docs, or a PR only after it has been checked against the
binary the image actually installs: an update check, a subcommand, a config key, an environment variable, or a first-run
screen. Source and docs describe other builds and other versions, and features can sit behind build flags. Where a check
is not possible, the text says the claim is unverified. A switch that no code reads is not set, because a harmless-looking
extra variable reads as a working guarantee.

Probes that worked:

- **Effective config:** ask the agent's own config reader, for example Vibe's app-server `config/read`. Compare the
  result with and without the variable, and against a user config that sets the opposite value.
- **Subcommands:** run `<binary> --help` from the release asset the image installs. The upstream source tree is not
  enough.
- **First-run screen:** take it from the msb smoke test. Write the harness comment and the spec row from what the
  test showed.

## Image build

- **Install a pinned version, verified where upstream allows.** Check a published checksum (a `SHA256SUMS` file or a
  per-asset `.sha256`). Otherwise embed the digest of a pinned helper, as `mistral-vibe` does for uv. A PyPI install is
  held to the release tag's lock file. An official installer is used only if it can install a pinned version.
- **Only the tool tree ships.** The runner copies just `/opt/agents-sandbox` from the agent stage. Anything the install
  writes elsewhere (`/etc`, `/root`, `/usr`) is lost. Either relocate it into the tool tree through an environment
  variable the agent honours (qwen's `QWEN_CODE_SYSTEM_SETTINGS_PATH`), or return the file from
  `ReportingHooks()`, which the runner stage copies to its path (grok's `/etc/grok/requirements.toml`).
- **Tool-tree ownership.** Launcher binaries stay root-owned. If the agent writes into its own installation at runtime,
  list those absolute paths under `/opt/agents-sandbox` in `ImageSpec.OwnedToolPaths`; the runner copies each with
  `--chown=dev:dev` and `bin` root-owned, so every other file the install creates must live under `bin` (owned paths
  are rejected with `RequiresNode`, which installs extra top-level directories). Hermes owns `/opt/agents-sandbox/hermes`
  and `/opt/agents-sandbox/hermes-home`.
- **The integration build does not prove the ancillary final-stage content.** `TestRenderDockerfileBuildsEveryAgent`
  builds the full final Dockerfile and runs the agent's version probe in the built final image, so the agent binary is
  proven. It does not assert ancillary final-stage content (files from `ReportingHooks()` such as grok's
  `/etc/grok/requirements.toml`). Pin that content with a profile test instead (see the qwen and grok tests).
- **Turn the update check off and prove it.** Use an environment variable or a pinned system setting, verified as
  above. The sandbox pins the baked version and offers upgrades itself.
- Integration builds of heavy installs exceed `go test`'s default 10-minute timeout, so pass `-timeout 40m`.

## TLS and secrets

Secret substitution needs TLS interception, and the image puts the interception CA into the system store and into
`SSL_CERT_FILE`/`REQUESTS_CA_BUNDLE`/`NODE_EXTRA_CA_CERTS`. An agent whose HTTP stack ignores both cannot reach its
provider once a secret is configured. Known cases:

- Rust clients built with webpki roots.
- Python on a strict `certifi` context.

Find the agent's system-trust switch (Vibe: `VIBE_ENABLE_SYSTEM_TRUST_STORE`) and set it in `AgentEnv`. Also check
that the provider key reaches only the hosts the docs name for its `env.secret`.

## Credentials

- **Drop-in:** copy only credential-free files, such as global instructions, skills, prompts, agents, and workflows.
  A file that mixes settings with keys, tokens, MCP headers, or env tables stays on the host, and its settings move to
  config snippets. The same goes for hooks, which run host commands, and for plugins, which can bundle MCP configs.
  The opencode `auth.json` copy is the only exception.
- **Read-back:** declare only files the reader fully classifies (see `specs/onboarding/learn-mode/home-read-back.md`).
  Declare nothing rather than an unclassified file.
- **Strict transfer policy:** a profile that gets a `transfer.TransferPolicy` resolves provider endpoint hosts
  through `modelsdev` (`ProviderFor`, then `DefaultHost`), never a table of its own. If its SDKs address a provider
  the catalogue lacks, add the provider to the catalogue or refuse its key; re-verify the `sdkDefaultHosts` base URLs
  against the SDK versions the harness bundles (the maintenance checklist in
  `specs/onboarding/learn-mode/config-transfer.md` § Parsers and policy maintenance).
- **Config family:** the launcher reconciles the agent's main config file in the VM on every run and keeps the
  settings the agent wrote there itself (`specs/configuration/main-config-ownership.md`). A login store kept outside
  the family persists on the home volume.
- **Resume:** implement `agent.SessionResumer` only when the agent's CLI continues its latest session in the current
  directory without an id; check the flag on the built binary. The launcher prints the host command after the session
  ends, because the agent's own resume line names an in-VM command.

## Places a profile touches

- **Code:**
  - `internal/agent/<name>.go` and `<name>_release.go`, with their tests;
  - the profile entry in `builtinRegistry`;
  - the `TestReadBackPaths` map;
  - any login store in `readback.loginCredentialStores`;
  - for a harness with a strict transfer policy, its `ConfigUnit()` (unit files, the ones never copied, the managed
    file, the provider key, the credential stores, the retired files): the profile's config names, managed path,
    read-back and provisioning paths, the login-store classification in `readback`, and the policy's
    `FileSupported`, `UnitMember`, `UnitFiles`, `ManagedFile` and provider key derive from it. claude-code is the second harness with a unit and policy (seed only).

  The CLI, runoptions, image, and readback contract tests derive their agent lists from the registry.
- **Harness:** the `driver.Specs` entry and the Ctrl-C/Ctrl-D comment; the quit-key table, the buffer split, the
  egress paragraph, and the cold-home build count in `specs/testing/msb/harness-smoke-tests.md`.
- **Journeys:** add the harness adapter in `test/msb/journeys/harness_<name>.go` and register it in `Harnesses`;
  add the harness to `placedHarnesses` in `table.go`. For each scenario, add the harness to its `Harnesses` list or
  record an exemption in `table.go`, then regenerate `test/msb/journeys/JOURNEYS.md`.
- **Docs:** `docs/configuration/agent.md` is the canonical list. It takes:
  - the profile bullet under *Built-in agents*;
  - the snippet bullet and the TOML/YAML/JSON list;
  - the drop-in bullet;
  - the credentials bullet and its "do either" sentence;
  - a capability-matrix column and the ◐ sentence.

  `docs/runner-image.md` takes the install sentence and the version-source sentence. The README, the docs landing
  page, and the command reference name only the most-used agents and link to *Built-in agents*. A new agent adds
  nothing there.
- `changelog.d/<PR>.added.md`.

## Dropping the experimental flag

A new profile starts with `Experimental()` returning `true`. It drops the flag after a manual end-to-end pass on the
host, with real logins, an isolated `HOME`/`XDG_*` per journey (`scripts/surface-sweep.sh env <journey>`), and the
binary from `make build`, never the maintainer's installed one. The pass covers:

- **A, first run:** the image builds, the VM starts, the TUI comes up with the experimental notice, and quitting
  restores the terminal.
- **B, auth:** the agent's own login (OAuth/device, through the host opener and callback forwarding) and the
  `env.secret` route, where the agent sees only the placeholder and a turn still succeeds.
- **C, real turn:** a file written in `/workspace` appears on the host, owned by the host user.
- **D, persistence:** the login survives a restart, and the agent's resume restores the session.
- **E, second client:** a second attach joins the same VM, and both clients keep working.
- **F, drop-in:** only credential-free files arrive.
- **G, snippet:** a config snippet takes effect.
- **H, upgrade:** a pinned older version is followed by an upgrade offer; the agent's own updater stays silent.
- **I, abnormal end:** Ctrl-C, a closed pane, or a VM kill leaves the host terminal clean, and the next run recovers.

File an issue per defect. A defect that is specific to the agent blocks the promotion unless the maintainer accepts it
with a documented workaround. The promotion PR flips `Experimental()`, moves the agent in `TestExperimentalAgentSet`
and `TestRunDryRunTestedAgents`, and updates the tested-agent sentences in the README, `docs/configuration/agent.md`,
and `docs/alternatives.md`.
