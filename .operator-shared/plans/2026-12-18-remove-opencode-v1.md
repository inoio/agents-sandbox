---
description: 'Design for removing the deprecated opencode (v1) agent profile in 0.9.0: name-only stop/kill targeting, kept opencode2 legacy config-dir fallback, in-sandbox `opencode` alias for opencode2, quiescence removal, and docs/tests cleanup.'
read_if: 'Planning or executing the 0.9.0 removal of the opencode (v1) profile; changing removed-profile lookup/errors, stop/kill targeting, opencode2 shared profile/config code, the `opencode` in-sandbox alias, or session quiescence/auto-stop config.'
---

# Remove the opencode (v1) agent profile in 0.9.0

Date: 2026-12-18
Tracking: #1240 (split off from #1042 P1-6)

## Intent

The `opencode` (v1) profile was deprecated in 0.8.0 with replacement `opencode2` and removal
eligible in `0.9.0`. `main` now carries the 0.9.0 work (`v0.8.1` is the latest tag), so the removal
is eligible. The profile is hidden from advertised lists and warns on every use, yet still costs
maintenance and CI: its upstream v1 installer stopped serving 1.x and broke the integration Docker
build until PR #1238 replaced it with direct GitHub-release tarball downloads. Removing v1 ends
that fragility and reduces the agent surface.

Goals:

- Remove the `opencode` v1 profile from the registry, image builder, version resolver, event stream,
  worktree provider, session-status provider, docs, and tests.
- Fail loudly with the replacement named when a profile-using command selects `opencode`.
- Keep existing opencode-keyed VMs and artifacts manageable and stoppable after the upgrade.
- Make the opencode2 CLI available inside the sandbox as `opencode` as well as `opencode2`, so
  scripts and muscle memory survive the removal.
- Remove the now-unused session-quiescence wait, deprecating its two config keys per policy.

Non-goals:

- No change to opencode2's identity, default status, daemon API, or guest config path:
  opencode2 still uses `~/.config/opencode/opencode.jsonc` and `~/.local/share/opencode/auth.json`
  for drop-in/read-back.
- Do not remove opencode2's legacy launcher-config fallback to `opencode/` (see Decisions).
- Do not silently alias the launcher agent name `opencode` to `opencode2`; they key different VMs,
  volumes, and state.
- No automatic deletion or migration of existing `opencode` VMs, home volumes, runner images, or
  state files. Cleanup stays explicit.
- No unrelated opencode1-compatible CLI features inside the VM beyond the binary alias.

## Decisions

### 1. Removed profile targeting: name-only stop/kill

`agent.Lookup("opencode")` and the registry no longer resolve a profile, and `agent.Names()` /
`agent.AdvertisedNames()` omit it. Every command that needs a profile (`run`, `shell`, `build`,
`build dockerfile`, `config agent`, `config provision`, `volume migrate|reset|edit`, and any other
`--agent` consumer) rejects `opencode` with an error that names both the removal and `opencode2`.

`stop` and `kill` are the exception: an existing VM keyed `opencode` must remain stoppable. Their
agent flag/config/env resolution accepts `opencode` as a name-only target (`state.Key.Agent =
"opencode"`) without resolving a profile. Unknown names still fail as before. This mirrors the
deprecation policy's lifecycle exemption for removed selectors. `agents-sandbox stop --agent
opencode` (and `kill`, with `--force` to remove persisted sandbox state) works; all profile-using
commands refuse it.

Rejected alternatives:

- **Purge path only:** refuse `opencode` everywhere and tell users to clean up with `sandbox remove
  <name>` / `sandbox remove --purge <slug>-opencode`. Leaves no graceful stop/kill for a running old
  VM and contradicts the policy's stop/kill exemption.
- **Launcher alias to opencode2:** makes `--agent opencode` target the `opencode2` VM and its state,
  not the old `opencode` artifacts. Wrong target and confusing.

Existing artifacts remain inspectable/removable through `sandbox inspect <key>`, `sandbox remove
<name> [--force]`, and the purging commands (`prune --purge <slug>-opencode`, `sandbox remove
--purge <slug>-opencode`). Document these paths in the 0.9.0 upgrade/removal notes.

The removed profile's error metadata (`opencode` → replacement `opencode2`, removed in `0.9.0`) lives
in one place in `internal/agent`, so every rejection path names the same replacement. The generic
`agent.Deprecated` warning path and interface remain for future deprecations, though no built-in
profile implements `Deprecated` after this change.

### 2. Keep opencode2's legacy config-dir fallback

Keep `opencode2`'s `ConfigDirAlias` (`opencode`) and the shared resolver's fallback to the legacy
launcher `opencode/` directory while no `opencode2/` directory exists in any scope. The tracker's
P1-6 note to remove `ConfigDirAliases` is superseded by this decision: removing it silently drops
existing users' opencode2 launcher config in 0.9.0. The fallback stays open-ended, as the opencode2
spec states.

Update the fallback warning text to remove the claims that the `opencode` agent also uses the dir
and that copy-not-move is needed because of that agent. It still names the legacy paths read, the
`opencode2/` paths to copy into, the all-scopes switch rule, and the unchanged guest
`~/.config/opencode` path.

### 3. In-sandbox `opencode` alias for the opencode2 binary

The opencode2 runner image installs the upstream binary at `/opt/agents-sandbox/bin/opencode2`
(copied from the installer's `opencode` binary). Add a symlink
`/opt/agents-sandbox/bin/opencode -> opencode2` so users typing `opencode` in `shell` or scripts
inside the VM get opencode2 after v1 is gone. The launcher's own commands keep invoking the
canonical `opencode2` name. This is an in-VM command alias only; it does not affect launcher agent
selection, state keys, or host commands. Document the alias in the agent docs and changelog.

PATH precedence matters: the runner appends the tool bin after the base image's PATH (and
`~/.local/bin` is prepended at finalization), so a base-provided or user-installed `opencode`
wins over this symlink. Base-provided agent detection keeps probing `opencode2`, not the alias, so
a custom base that still ships a v1 `opencode` is not mistaken for a v2-provided agent.

### 4. Aliasing opencode2 as `opencode`: other surfaces and timing

| Surface | Alias in 0.9.0? | Why / when |
|---|---|---|
| In-VM command name | Yes (`opencode` -> `opencode2` in tool bin) | Users' shell scripts/muscle memory call `opencode`; upstream binary is already named `opencode`. Only resolves when no base/`~/.local/bin` `opencode` shadows it. |
| In-VM config/data paths, snippet pattern, drop-in (`~/.config/opencode/`, `~/.local/share/opencode/`, `opencode*.json*`) | Already uses `opencode` | opencode2 reads the same upstream paths natively; no alias layer. Guest path stays authoritative. |
| Host drop-in source (`~/.config/opencode/`) and read-back paths | Already uses `opencode` | Upstream locations; unchanged. |
| Host launcher config namespace (`~/.config/agents-sandbox/<agent>/`) | Keep `opencode2/` primary; `opencode/` stays the open-ended legacy fallback | Already reachable as `opencode/` while no primary exists. Do not make `opencode/` an always-on second namespace in 0.9.0: two live namespaces need a precedence rule and invite split config. Revisit only as a deliberate later migration (not 0.9/0.10) if the product wants one canonical name; otherwise keep the open-ended fallback. |
| Launcher agent selection (`--agent`, `agent` config key, `AGENTS_SANDBOX_AGENT`) | No | `opencode` is keyed to old VMs, volumes, images, and state; aliasing it to opencode2 would make `stop`/`kill --agent opencode` target the wrong VM and hide legacy artifacts. Removal must fail loudly naming `opencode2`. Only reconsider after legacy v1 artifact support is gone (e.g. a post-0.10/1.0 deprecation), and probably leave it removed permanently since the default is already opencode2 and the error makes migration one line. |
| Artifact identity (state keys, sandbox/volume/image names, labels) | No, never as an alias | These are data identities, not user-input aliases. Old artifacts must remain `opencode` so `stop`/`kill`/purge can find them; new artifacts stay `opencode2`. Collapsing the names would collide with old data. |
| Base-provided agent detection (`agentAdoptionBlock` / image source) | No | Probing `opencode` would treat a stale base-provided v1 binary as opencode2. Keep probing `opencode2`; a custom base that wants to supply opencode2 must provide the `opencode2` command (the tool symlink is only in the managed opencode2 tool layer). |
| HTTP/basic-auth username, `OPENCODE_*` env vars, server URLs/port | Already `opencode` | opencode2's protocol uses `opencode:opencode` auth and `OPENCODE_SERVER_PASSWORD`; no alias. |
| Old opencode v1 install artifacts/build arg (`OPENCODE_VERSION`, v1 GitHub tarball) | No | Delete with v1; don't alias the old version ARG to opencode2's `OPENCODE2_VERSION` because their version spaces differ. |

### 5. Remove session quiescence with v1

opencode v1 is the only profile implementing `agent.SessionStatusProvider`
(`SessionStatusCmd`/`QuestionListCmd`). Delete the capability, the resolved field, the v1
session-status/question endpoints, and the reaper's quiescence wait and state/question parsing.
After this change every agent uses the existing no-provider path: on last-client detach, the
sandbox stops via `auto-stop-timeout` (unless `auto-stop-on-active-sessions` etc.; see below), with
the existing container-running warning retained.

Consequence for user-facing config: `auto-stop-on-active-sessions` and
`auto-stop-max-session-retries` lose their behavioral effect. Both are shipped config keys and are
not currently deprecated, so they must not be removed outright. Deprecate both in 0.9.0 as
no-op keys eligible for removal in 0.10.0, following the existing deprecated-config-key mechanism:
they still parse and validate (keeping invalid-value errors), emit the policy warning, and stay in
the register, docs, and changelog until removed later. `auto-stop-timeout` keeps working. Update
`ReapPolicy`/runoptions/validation tests and docs to reflect that the quiescence behavior is gone
while the deprecated keys remain accepted.

## Removal surface

### Agent registry and shared opencode code (`internal/agent`)

- Delete the `opencode` v1 profile (`opencodeProfile`), its 1.x GitHub release scan/resolver, its
  event parser/session list, v1 worktree routes/create body, attach/daemon/version commands, daemon
  health parser, and v1 tests; remove the profile from `builtinRegistry`.
- Retain the shared opencode config/guest behavior that `opencode2` embeds: `ConfigDirName()
  "opencode"` for guest paths and legacy fallback, `SnippetPattern` (`opencode*.json*`),
  `VMConfigPath`, `ConfigFileNames`, `ProvisionRules`, `RetiredProvisionPaths`, `InstructionPaths`,
  `ReadBackPaths`, `CredentialProbes`, `opencodeAutoupdateDisabled`, `daemonGuestTools`, and
  `parseWorktreeDirectory`. Re-home these under opencode2/shared opencode ownership and retarget
  comments to v2; remove v1-only helpers such as `opencodeCmdName` and `parseDaemonHealth`.
- Move `sessionParent`/`sessionRefs` and `sessionErrorEvent` out of the deleted v1 file into
  opencode2/shared ownership (v2's event stream and session list use them).
- Add the removed-profile metadata/helper and removal error text; update lookup/names tests.
- opencode2's `ImageSpec.InstallCommand` adds the `opencode` symlink beside `opencode2`.
- Record/update version-source contract tests: `opencode2`, `pi`, and `claude-code` remain the
  version providers; remove `opencode` expectations.

### CLI, runoptions, lifecycle, config

- Update `resolveAgent`/`resolveAgentFlag`/`resolveAgentAndValidate` (and config command lookups)
  so removed `opencode` returns the explicit removed-in-0.9.0/use-opencode2 error while unknown names
  keep the advertised-list error.
- Give `stop`/`kill` a name-only target resolver that accepts live names and the removed
  `opencode` key, and refactor `StopProjectVM`/`KillProjectVM` so they do not require a profile for
  the state key (identity adoption still receives the target name). Add CLI tests for
  `stop --agent opencode`, `kill --agent opencode`, and rejection on run/build/config/volume.
- Remove the deprecated-profile warning path's built-in test coverage; add removal tests.
- Update flag help that lists `(opencode, opencode2)` to `(opencode2)`, and any short/long help that
  presents `opencode` as the default agent.
- Remove/adjust tests and fixtures that call `agent.Lookup("opencode")`; fixtures using `"opencode"`
  only as an arbitrary state key stay useful for legacy-key cleanup tests.

### Reprovision, readback, prepare, session

- Keep `ConfigDirAliaser`/`ConfigDirNames` and opencode2's alias; update the fallback warning text
  and its tests.
- Audit readback's v1-only login-store classification for `.local/share/opencode/auth.json`
  (`agents: []string{"opencode"}`) and remove/adjust it for opencode2's SQLite credentials; keep
  opencode2's read-back paths and SQLite credential probe.
- Update `prepare`'s version-acceptor comment (the v1 rejection case is gone; opencode2's pre-GA
  guard remains).
- Remove `SessionStatusProvider`, `QuestionListCmd`, session/quiescence parsing, and the wait loop
  from `internal/sandbox/session`; keep last-client idle stop, container warning, and reaper
  maintenance. Update `ReapPolicy`, options, runoptions, viperconfig validation/deprecation, and
  session tests. Deprecate `auto-stop-on-active-sessions` and `auto-stop-max-session-retries` per
  policy (register rows eligible `0.10.0`, warnings, changelog).

### Tests, msb suite, docs, changelog

- Update unit tests across `cmd/agents-sandbox`, `internal/agent`, `internal/runoptions`,
  `internal/sandbox/image`, `internal/sandbox/prepare`, `internal/sandbox/reprovision`,
  `internal/sandbox/readback`, `internal/sandbox/session`, `internal/viperconfig`, and others that
  use `opencode` as a profile.
- `test/msb/driver`: remove `opencode` from `Specs`; switch the docker-storage smoke, root args, and
  runner-image prebuild from the v1 agent to `opencode2` (the docker-enabled image becomes
  opencode2's), updating tests accordingly.
- `test/msb/journeys`: delete the v1 harness/adapter and its tests; remove `opencode` from
  `Harnesses`, `coreSessionJourney`, `loginJourney`, stub-provider/tables/tests, and update
  `JOURNEYS.md` generated text. Keep opencode2 harness coverage.
- Docs updates include: `README.md` agent selection; `docs/configuration/agent.md` (remove v1
  bullet/notes, capability matrix column/row, permissions v1 example framing, drop-in/read-back
  wording, add `opencode` in-sandbox alias and legacy fallback warning); `docs/deprecations.md`
  (remove profile row, add the two auto-stop key deprecations, document removed-profile failure and
  stop/kill exception); `docs/configuration/launcher.md` (`opencode2` examples, deprecated keys);
  `docs/sandboxes.md` (idle timeout now stops directly; sandbox naming examples); `docs/runner-image.md`
  (only opencode2 install; drop v1 tarball/version details); `docs/branch-sessions.md`,
  `docs/recipes/connect-desktop.md`, `docs/recipes/opencode-plugin-dependencies.md`,
  `docs/configuration/notifications.md`, `docs/configuration/secrets.md`,
  `docs/install/uninstall.md`, `docs/install/upgrading.md`, `docs/commands.md`, `docs/tutorial.md`,
  `docs/manage-config.md`, `docs/how-it-works.md`, `docs/switch.md`, `docs/index.md`,
  `docs/troubleshooting.md`, and `docs/learn-your-setup.md` where they cite the removed profile.
- Update `.operator-shared` specs in the same landing PR: `specs/agents/opencode2.md`,
  `specs/conventions/deprecation-policy.md` (remove profile row, add auto-stop-key deprecations,
  update enforcement tests), and the idle-timeout/reaper spec; delete this plan once its clauses
  have folded into those specs.
- Changelog fragments: a `removed` fragment announcing removal of `opencode` (with replacement
  `opencode2`, stop/kill behavior, and in-sandbox alias), a `deprecated` fragment for the two
  auto-stop keys, and a `changed`/`fixed` fragment for opencode2 image alias and quiescence behavior
  as appropriate.

## Verification

- `make check`, `make compile-all`, and the relevant `make test-*` targets pass; lint/deadcode
  catch leftover v1-only symbols.
- New/updated tests pin:
  - `agent.Lookup("opencode")` is not ok; `Names()`/`AdvertisedNames()` omit it.
  - Profile-using commands reject `opencode` with an error naming `opencode2` and the removal;
    unknown names keep the existing unknown-agent error.
  - `stop --agent opencode` and `kill --agent opencode` target the `opencode` state key without a
    profile; `--force` removes persisted state; purge cleans the legacy key.
  - opencode2's legacy config-dir fallback still resolves `opencode/`, with the updated warning
    text and no v1 references.
  - The opencode2 image install creates `/opt/agents-sandbox/bin/opencode` pointing at
    `opencode2`, the rendered Dockerfile contains the alias, and agent adoption still probes
    `opencode2` (a base-provided `opencode` does not mark the agent user-provided).
  - No profile implements `SessionStatusProvider`; last-client detach uses the idle-timeout path;
    the two deprecated auto-stop keys still parse/validate and warn, and are listed for 0.10.0
    removal.
- The `integration (docker build)` and msb image-preflight jobs build the opencode2 runner images
  without the v1 tarball path; the msb smoke/journeys suite runs with opencode2 for the docker-storage
  smoke and without the v1 harness.
- Docs link check (`make check-docs`) and deprecation register/changelog checks pass.
