---
description: 'Learn-mode journey suite v1: UC1, UC4 and the `config learn` replay, J3 Later-then-`config learn`, J4 Review and save, the upgrade from the default copy, J5 `run --setup` instruction and scripted-skill import, the exposed-login-key and env-route journeys, strict save/restart journeys, assertion granularity, and attribution.'
read_if: 'Working on a learn-mode journey (UC1, UC4, `config learn`, J3 Later, J4 Review and save, J5 `run --setup`, instruction files or scripted skills, `learn-exposed-login-key`, `learn-login-key-env-route`, attribution, `strict-upgrade-from-default-copy`, or `strict-codex-save`), or a secret/write-back assertion in the automated tier.'
---

# Harness journeys (msb) — learn mode

## Journey suite v1 (learn mode)

UC1, UC4, `config learn`, the attribution and the login-key journeys run with `experimental.strict-config-transfer`
on, except codex's UC4 cell. pi and oh-my-pi have no reviewed policy, so their cells still drive the default copy.

Every learning entry a journey drives passes the #1525 copy-off gate. On a fresh home the run's resolved
`provision-host-config` is the seed's opt-in, so every first `run --learn` launch and every first-run learning
choice is followed by `StepAcceptHostCopyGate` (or the refusal journey's `StepDeclineHostCopyGate`): the step
waits for the launcher's "Learning needs the raw host-config copy off" question, answers it, and requires the
"Wrote provision-host-config: false" write notice; a no requires the "stays on deliberately" refusal instead. The
write lands in the journey's per-slug scope, so a journey's later launches resolve the copy off and are not asked
again. What later steps otherwise took from the raw copy rides on the routes that do not depend on it: the exposed
login store travels through the `home:` manifest (`StepSeedExposedLoginKey`), the provider config through `home:`
or the launcher env, and `later-config-learn`'s scope baseline is captured after the gate's write, so
`StepAssertScopeUnchanged` sees only the journey's learn-path writes. `run-setup-instructions` and
`host-copy-switch-off` switch the copy off before their first run and stay unasked. `learning-gate-keeps-the-copy-on`
pins the refusal: a declined question records nothing, so `config learn` reports no session to review and a second
`run --learn` is asked again. The guard test `TestLearnLaunchesAnswerTheCopyGate` gives every `run --learn`
journey an answer step.

A copy-off launch that keeps the launcher's offer open also answers the new-home-volume offer:
`StepAnswerHomeVolumeOffer` follows every copy-gate answer (the guard `TestCopyGateAnswersMeetTheHomeVolumeOffer`
pins the order). The launcher offers a new volume on any home volume it cannot prove clean — a recovered volume's
`HostCopySettledVolume` is empty by contract — and the journeys' shared project hands a fresh state to the
previous cell's stop-persisted VM and its home volume, whose state ran with that cell's temporary home: the offer
names the actual earlier cell's volume and never a copy the journey itself made, so the journey answers no
(settles and keeps it). When the launcher does not ask, the step waits until the launcher reaches its harness —
the readiness or setup-screen marker the spec names, the harness's own env-key dialog (claude-code's imported
key puts its first-launch key question up before its splash, and the approval steps after the offer answer it),
or a full-screen TUI when the spec names none (the signal
`driver.WaitReady` blocks on) — so a prompt the launcher shows later is never mistaken for the offer. The step's
unit scripts drive `sh`, which the CI runner executes as dash: its `printf` prints a `\xHH` escape literally, so
they draw terminal sequences with printf's octal escape and shrink the step budgets through the suite's timeout
factor, whose full minutes belong only to real launches.

- **UC1** — fresh install, no host config: the menu offers "Learn by using it"; drive the stub
  provider, exit, assert the exit prompt ("Review and save / Save all / Later / Discard"), accept, and assert
  the static credential lands scoped in `env.secret.yaml` under the per-slug user scope. It asserts no
  managed config: the provisioned provider file precedes `CaptureBaseline`, so the read-back reports
  nothing changed (see below).
- **UC4** — host config present: assert the menu offers "Learn from my host setup" and that
  `firstrun.SeedFromHost` pre-populates the per-slug scope (static secrets placeholdered, login stores
  dropped) before the session. opencode2 answers the strict import's summary and endpoint question. codex runs
  with the switch off: its strict import leaves out a provider that holds a key for a local host, which the stub is.
- **`config learn`** — replay a finished session (owning process gone) through the review path.
  opencode2's real replay is J3 (`later-config-learn`): a `run --learn` that chooses "Later" keeps its
  recorded session, real baseline and saved capture, and the next `config learn` reviews and applies
  that real session. `config-learn-replay` covers the other harnesses with a seeded session record.
  **Call (`config-learn-replay`):** seed the `state.LearnSession` record and a real home volume (what
  the CLI tests already do) rather than abnormally killing a launcher mid-turn. Avoids an
  abnormal-kill path and a leaked VM the suite's clean-quit model would not cover; the journey
  exercises the analysis, which is the unit `config learn` owns. The CLI test's seams
  (`seedLearnState`, `stubLearnHomeVolume`) are unavailable to a blackbox suite that drives the real
  binary, and there is no `volume create` — the volume commands only replace an existing home volume
  — so the journey obtains the real volume from a **preliminary `run --learn`** that reaches the
  TUI, quits, and answers the exit prompt with "Discard": it creates the VM and home volume,
  provisions the stub provider into the home (where it persists for the replay's read-back), writes
  nothing, and clears its own session record. `config-learn-replay` then seeds the record and a
  scrubbed observation through `learn.RecordSession` and `channel.Save` under an isolated state root.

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
  with no credential of its own. The learned secret is scoped to `api.anthropic.com` while the stub's host is not,
  so the turn also proves the blanket placeholder passthrough: msb forwards the placeholder to the stub instead of
  blocking the turn. On the next `run` claude-code asks once
  whether to use the `ANTHROPIC_API_KEY` it found ("Detected a custom API key in your environment", "No"
  preselected); the journey accepts and requires every turn to carry the learned secret's placeholder
  `${ANTHROPIC_API_KEY}` in `x-api-key`. Only the turn shows that the key was taken: the start screen reads "API
  Usage Billing" even with no credential at all. It runs on its own project under `public,host`. The approval is
  remembered in `customApiKeyResponses` by the key's last 20 characters, so the constant placeholder is approved
  once per home volume; the journey cannot show that, because its `home:` seed rewrites `~/.claude.json` on every
  start.

**codex.** The `home:` key refuses `~/.codex/config.toml`, so a journey without host config (UC1, `config learn`)
writes the provider config inside the VM with a startup hook that leaves an existing file alone
(`StepSeedProviderInVM`).

UC1 and `config learn` run codex on a project of their own (`StepOwnProjectForProviderConfig`). The launcher
removes only the config keys it wrote, so on a shared home volume a later journey without a launcher layer keeps the
provider table with the token alone, and codex refuses to start ("provider name must not be empty"). A run of one
journey does not show this: the volume sweep cleans up between runs.

**Assertion granularity (call).** A journey asserts the *semantic* effect, not a byte-for-byte
golden: the credential's env-var name appears in `env.secret.yaml` with its host scoping, the managed
config file contains the `${ENVVAR}` placeholder (or the harness's own reference form), and the expected config keys are present. This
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
the assertion does not depend on the session editing anything. The `config learn` replay asserts the secret
only: its seeded baseline is empty (the journey cannot synthesize the run's real baseline, whose hashes live
only in the volume), and without one the strict write-back writes no managed config, which the replay asserts for
the harnesses with a reviewed policy.

**Upgrade journey.** `strict-upgrade-from-default-copy` (`test/msb/journeys/upgrade.go`, opencode2) takes the host
config over with the switch off, turns it on, and runs `run --learn` on the per-slug config the default copy wrote:
a turn reaches the stub, and "Save all" after a change in the VM keeps the copied provider and adds the change. A second change, to a setting
the strict policy does not review, must stay out, which only the strict write-back does. It
drops the stub's `home:` provider file, since the strict transfer refuses a config unit in which two files set one
provider (#1495). It runs under `host`, so the first session's turn reaches the stub and the learned policy keeps it.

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
The gate's copy-off applies to this journey too, so the provider config the session read is the launcher's own
provisioning and #1550's secret host gate trusts the stub host without asking: opencode2's cell pins the negative
side with `StepAssertNoSecretHostQuestionShown`, while the host-seeded flows (UC1 on codex, UC4 on pi/oh-my-pi,
the replay) still assert the question itself.

**Strict write-back selection.** `strict-config-write-back` (`test/msb/journeys/strict_writeback.go`, opencode2 only)
runs `run --learn` with `experimental.strict-config-transfer` on and a launcher snippet beside the stub provider's
`home:` file. The session flips the snippet's compaction setting and picks a web-search provider whose baseline provider entry the
baseline lacks, which needs consent. Save all opens the numbered selection: compaction is preselected and the provider
choice starts under Leave out. Accept writes only compaction. The per-slug `opencode.jsonc` and the next home-volume
start both assert the provider choice stayed out; the recorded baseline covered the snippet and the `home:` member. The edit step fails when the file does not hold the
provisioned value, so a home volume left by an earlier run cannot pass for the session's change.

**Save and restart journey (J2).** `strict-claude-save`, `strict-config-write-back`, and `strict-codex-save` cover the
saved managed config across a replacement home volume, each through its live save selection. The claude-code and Codex
journeys use Review and save; OpenCode 2 uses Save all with an asked web-search provider line left out. Each plants and verifies a
sentinel in the old guest home, stops the project VM, runs `volume reset --rm`, starts another `run`, and checks through
a shell that the sentinel is absent and the selected setting is present. Codex's journey saves `model_verbosity` from a
fresh home. The sentinel fails the journey when the old home is reused; it does not detect an old volume that was
replaced but left behind.

**New provider journey.** `strict-new-provider` (claude-code, codex) writes a new provider with its key and model
into the guest config, switches its one asked selection line on, and asserts the per-slug managed config and secret
scope hold it, then checks the same config in a replaced home volume.

**Strict codex seed journey.** `strict-codex-seed` (`test/msb/journeys/strict_codex_seed.go`, codex only) imports the
hooks of a host `hooks.json` and `config.toml`, declines one, leaves out the MCP server of the `config.toml`, and answers codex's own startup review with "Trust all and
continue". It asserts that the imported hook wrote its file, that the guard blocked a command, that neither the scope nor
"Save all" holds hooks, trust, the MCP server or the host's `[projects]` in `config.toml`, and that codex runs the hooks after a restart without a second review and that session ends without a prompt to save.

**Strict seed journey.** `strict-config-seed` (`test/msb/journeys/strict_seed.go`, opencode2 only) runs a plain `run`
with `experimental.strict-config-transfer` on, a host config holding the reviewed Context7 and GitHub servers (the
token as an `{env:NAME}` reference), and that variable set in the launcher's environment (`StepSetHostEnv`). It
chooses "Learn from my host setup", checks the secret prompt names the variable, host and header and never the
value, accepts it, and asserts the per-slug managed config keeps the servers and the reference, `env.secret.yaml`
scopes the name to the GitHub host and the `authorization` header, and the VM's variable holds a value other than the
token, and no file of the per-slug scope but `env.secret.yaml`, which stores it owner-private, holds the token. It does not connect to the servers: the endpoints are fixed to the reviewed hosts, so no stub can stand in.

This also absorbs #252's project-scaffolding check: `StepAssertNoProjectScaffolding` asserts the run
creates no `.agents-sandbox` directory in the project, which belongs to a journey, not to the minimal
startup gate. It does **not** assert #252's other first-run prompts (upgrade, migration offer,
config-fork warning). The first-turn round-trip half is likewise **not** covered by the automated tier:
a journey's scope assertion is read-back-driven
(`analyser.SessionFacts.secretFindings` iterates the read-back's static credentials and `credentialHosts`
uses real-value channel attribution when present and otherwise falls back to the config entry's hosts), so
UC1 and UC4 pass even if no request leaves the VM. The core-session journey asserts real turns outside learn mode, and
`proxy-observes-the-stub` and the attribution journey assert them through the learn proxy.

## Explicit setup instructions and scripted skills (J5)

`run-setup-instructions` drives claude-code first; codex and opencode2 follow. It records a first-run decision before
adding host instruction files, then confirms an ordinary `run` stays quiet before using `run --setup` to choose the host
setup. Instruction files do not re-arm the decision, so only explicit setup opens the second menu. `provision-host-config`
stays off after the home manifest is initialized, because the raw host drop-in could copy a scripted skill without the
user's answer. The host fixture uses run-specific skill paths and distinct content markers per file. A later shell client
re-provisions the VM from the home volume before checking the imported global and agent instruction files, the accepted
skill and its executable script, and the absence of the declined skill directory. This proves that `run --setup` saved
content is provisioned to the VM, not that the setup run's own session received it; old home-volume content cannot
satisfy those checks.

## Review and save (J4)

`review-and-save` drives claude-code alone through the exit prompt's review. The session changes its settings with
`/model` and `/effort` and holds a plain-text login key. Review and save presents the numbered settings selection and
the login-key finding: `StepAnswerReview` accepts the preselected settings and declines the key move. The checks assert
the managed settings hold the model and effort level, the per-slug secret file does not declare the harness credential,
and the declined login-key value appears in no file under the generic-user, per-slug-user, or project config scope. The
no-leak check reports paths only and never prints the value: a review that wrote both proposals, or neither, fails.

## Later, then `config learn` (J3)

`later-config-learn` drives opencode2 alone. Its first run records a real learning session (baseline and
capture), which `StepAssertLearnSessionPending` checks before the exit prompt is answered with "Discard"; the
journey then asserts the session and capture are cleared, the per-slug scope is unchanged (no credential, managed
config, or other entry was written), and a later `config learn` exits 0 reporting no learning session to review.
A second run chooses "Later"; the pending assertion checks the session and capture are kept, then `config learn`
reviews that real session rather than a seeded record, shows at least one per-finding apply prompt before applying
its findings (the stub credential with its value in the per-slug scope, no managed config), and consumes the
record and capture. `config-learn-replay` no longer drives opencode2, so the seeded-record path stays covered on
the remaining harnesses.

Non-interactive and dry-run behaviour are asserted per the repo's invariants (warn, never hang).
