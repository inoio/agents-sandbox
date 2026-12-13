---
description: 'Design for extending the launcher''s self-upgrade with release channels - an `upgrade.channel` setting (`stable` default, `canary` for opted-in testers) where canary means "the newest release eligible for that channel" (a final release or a `canary`-identified prerelease), a tag-addressed download replacing the `/latest` URL, a switch back to stable only via an explicit `--channel` (a configured channel never downgrades), an undocumented dev-only lever that lifts the `dev`-build short-circuit so a locally built binary can drive the real check/install, and the in-scope release-CI change that classifies a `v*-canary.N` tag as a GitHub prerelease and skips the Homebrew bump.'
read_if: 'Self-upgrade release channels (`upgrade.channel`), canary resolution and eligibility, the tag-pinned release download, the undocumented dev-build upgrade lever, or the release CI''s prerelease classification and the docs workflow''s prerelease guard (`.github/workflows/pages.yml`).'
---

# Self-upgrade release channels

## Intent

The launcher's self-upgrade resolves exactly one artifact: GitHub's `releases/latest`, which by design never serves a
prerelease. That is correct for the general population but leaves no way to hand a build to a small group before it is a
release. Two needs drive this:

- **A test fest.** A hand-picked group is invited to exercise an upcoming release. Fresh machines must be able to install
  the canary; existing installs must be able to switch to it at the start of the event with one action.
- **A standing canary pool.** Users worldwide opt in to early feedback on major releases, permanently, and the operator
  has a lever to push a prerelease to exactly that pool without touching everyone else.

A third, internal need: the upgrade machinery itself is otherwise untestable without cutting a release, because `dev`
builds short-circuit it.

## Goals

- A config setting selects which releases the launcher is willing to offer itself.
- Canary prereleases reach only installs that opted in; a canary tester rolls forward onto the real release with no
  special rule.
- A locally built `dev` binary can drive the real resolution/install path.

## Non-goals

- **No implicit downgrade.** A configured channel never reinstalls an older binary. Only an explicit
  `agents-sandbox upgrade --channel stable` may move a prerelease install onto an older stable; even then a stable release
  is never downgraded.
- **Homebrew installs are out of scope.** The tap only ever serves full releases, so the channel is inert for keg
  installs. This is documented, not silently ignored.
- **No channel in persisted state.** The channel is configuration; `LauncherState` (`updates.launcher`) is unchanged.
- **One prerelease channel.** `canary` is the only prerelease channel for now; further channels (`rc`, `alpha`) are
  introduced when a need appears, not designed up front.
- **No repeatable canary ceremony.** Several prereleases per version without the full release flow is not designed here;
  the release skill cuts one at a time, as it does today.
- **No version pinning** (`--version <tag>`) and no per-invocation install of an arbitrary tag.

## Anti-goals

- A canary offered to a stable-channel install, however narrow the window.
- An **implicit** downgrade: an older launcher driving a newer runtime home and state would fail in ways that are
  expensive to reason about. Only an explicit `--channel` switch may move a prerelease install to an older stable;
  nothing else re-offers an older binary.
- The dev lever reachable by accident: it must stay undocumented and off unless explicitly set.

## Decisions the maintainer made

- **A canary is a tagged prerelease** of the real upcoming version: `v1.9.0-canary.1`, `v1.9.0-canary.2`, … accumulated
  under that version.
- **`canary` is the only new channel.** Other prerelease channels come later if needed.
- **The publishing CI change is in scope.** A `v*-canary.N` tag must not reach stable-channel installs and must not bump
  the Homebrew formula (see [Publishing](#publishing)).
- **Leaving canary: the default is to wait.** With `channel: stable` configured, the install stays on its prerelease
  until a release newer than it ships. The immediate escape is the explicit switch below.
- **The only downgrade is an explicit channel switch.** `UpgradeOptions.AllowChannelSwitch`, set by the `upgrade` command
  from `cmd.Flags().Changed("channel")`, lets `agents-sandbox upgrade --channel stable` reinstall the newest stable over
  a newer canary. A configured channel never downgrades: without the flag the command reports up-to-date and prints the
  `agents-sandbox upgrade --channel stable` hint.
- **The dev lever offers the newest release for the configured channel** and shortens the check interval to
  `MinInterval`; it does not name an exact tag and never removes the throttle.

## Design

### Config surface

A new key beside `upgrade.mode`/`upgrade.interval`:

| Key               | Values                  | Default  | Env                            |
|-------------------|-------------------------|----------|--------------------------------|
| `upgrade.channel` | `stable`, `canary`      | `stable` | `AGENTS_SANDBOX_UPGRADE_CHANNEL` |

- Parsed by `upgrade.ParseChannel` mirroring `ParseMode` (case-insensitive, trimmed), with a `Channel` type so an
  unknown value fails loudly.
- Validated in `viperconfig.validateUpgrade`. The key is part of the derived config-key registry
  (`viperconfig.configkeys.go` walks `UpgradeConfig.Channel`'s mapstructure tag), so the env binding and the key listing
  follow from the struct rather than a hand edit.
- A `Resolver.UpgradeChannel()` accessor, defaulting to `ChannelStable`.
- Threaded into `upgrade.UpgradeOptions` and `upgrade.Upgrade`.
- The `upgrade` command respects the configured channel, and gains a one-shot `--channel` flag so a test-fest instruction
  is a single command line.

### Resolution

`stable` keeps today's single call to `releases/latest`.

`canary` enumerates `GET /releases` and takes the maximum by semver among **eligible** non-draft releases. A release is
eligible for the canary channel when it is either a final release or a prerelease whose first prerelease identifier is
`canary` (`1.9.0-canary.3`). That single rule yields the behaviours the design needs:

- `1.9.0-canary.3` is eligible and outranks the `1.8.0` a canary tester started from, so the canary is offered.
- `1.9.0` is eligible and outranks every one of its own canaries, so when the release ships the pool rolls onto it with
  no rule.
- `2.0.0-alpha.1` is *not* eligible, so a prerelease line with a different identifier never reaches the canary pool —
  it needs its own channel (Non-goals).

Masterminds/semver already orders prereleases correctly (`1.9.0-canary.10` > `1.9.0-canary.9`, and
`1.9.0-canary.1` < `1.9.0`), so no custom comparison is needed. Tags that do not parse as semver are skipped when
choosing the maximum.

Resolution must yield the exact release to install, not a floating "latest": the download is addressed by the resolved
release's tag (below). Because this repo's release tags are always `v<version>` — the publish job only triggers on `v*`
tags — the tag is reconstructed from the resolved version. The asset name stays
`agents-sandbox-<os>-<arch>`, so the planted URL is
`https://github.com/inoio/agents-sandbox/releases/download/v<version>/agents-sandbox-<os>-<arch>`.

### Download

`updateExecutable` currently ignores the version it is handed and fetches `releases/latest/download/<asset>`. `/latest`
cannot serve a prerelease, so the download becomes tag-addressed: `releases/download/<tag>/<asset>`, where `<tag>` is the
tag resolution chose.

This applies to both channels. For stable it is a small improvement rather than a change in outcome: pinning the tag
closes the race where the release moves between resolution and download, so the installed artifact is the version that
was resolved.

### The dev lever

An undocumented, test-only lever that lifts the `dev`-build short-circuit in `Check` and `Upgrade`:

- Set via `AGENTS_SANDBOX_UPGRADE_ANY` (truthy). Read at the `cmd` boundary into an `upgrade.UpgradeOptions` field, so
  `internal/upgrade` stays pure and the behaviour is testable without the environment.
- With it on, a current version that is empty, `dev`, or otherwise unparseable is treated as older than any release, so
  the newest release for the configured channel is offered and installable. A parseable current version behaves
  normally, which is what keeps the lever from re-offering a version it just installed.
- The Homebrew skip is unchanged: a keg install stays out of the self-upgrade path.
- It does not appear in `--help`, the docs, or any config key.
- It **reduces** the check interval rather than removing it: with the lever on, the effective interval is
  `MinInterval` (1h) regardless of `upgrade.interval`. Resolution spends one unauthenticated GitHub request per check —
  `/releases/latest` on the stable channel, the `/releases` listing on the canary channel, never both — against a limit
  shared by every install behind the same address. An unthrottled check on every `run`/`shell` would exhaust it. A
  one-hour floor is short enough to exercise the automatic path within a testing session.

### Choosing the right lever for the job

- **Immediate, deterministic verification of the check/install mechanics:** the dev lever.
- **A test fest:** set `upgrade.channel: canary` (or the one-shot flag) and run `agents-sandbox upgrade`, which ignores
  the interval. The automatic prompt then keeps the tester current at the normal cadence.
- **Leaving canary now rather than at the next release:** `agents-sandbox upgrade --channel stable`, which switches even
  onto an older stable. A configured `channel: stable` alone does not — it changes only what the automatic check offers
  and prints the same hint.

### Downgrade

A configured channel never reinstalls an older binary. The single exception is the explicit
`agents-sandbox upgrade --channel stable`, which moves a prerelease install onto the newest stable even when it is older;
the CLI grants `UpgradeOptions.AllowChannelSwitch` only for that flag. The restraint is deliberate, and two independent
doors make a cross-line downgrade fail:

- **The launcher state schema (deterministic, schema-aware releases only).** State documents carry a schema version and a
  schema-aware older binary refuses a document a newer one wrote (`ErrStateSchemaUnsupported`,
  `internal/sandbox/state/schema.go`) rather than reading it, so such an older revision can never round-trip a newer
  revision's fields away; `state repair` will not quarantine a valid-but-newer document. The 0.7 line is home schema 4 /
  root schema 2 (at v0.7.4); the 0.8 line is home 5 / root 4 (learn, first-run, project trust). A 0.7-line launcher on a
  project a 0.8 launcher has run therefore refuses to start. This protection only holds for a release that knows the
  schema field: a **pre-schema** release (e.g. v0.6.0) neither stamps nor checks one, so downgrading to it and then
  writing state can silently discard the fields it does not know. The deterministic refusal is a property of the schema
  mechanism, not of every older binary.
- **The microsandbox runtime database (version-pair dependent).** The runtime's database is forward-only: a runtime
  refuses a home carrying migrations it lacks ("database schema is newer than this msb binary"). This bites only when the
  older release pins a runtime whose migration set predates the home's. It does **not** block the 0.7 line's latest runtime
  against 0.8's: v0.7.16 and v0.8.3 ship an identical `seaql_migrations` set, and a v0.7.16 SDK opens and reads a
  v0.8.3-created home. Verified on the dev VM, 2026-11-29 — the runtime database is not the dominant blocker it was once
  recorded as being; the state schema is.

The switch to an older stable therefore fails outright until the user switches back with `--channel canary` (a plain
`upgrade` on the stable channel reports up to date). That is documented, not guarded: the launcher cannot know the runtime
an older release pins, nor the schema an older release writes.

### Publishing

Canaries are published as GitHub prereleases tagged `v<version>-canary.N`, and the CI change that makes that true is part
of this work. The tag-triggered `publish` job in `.github/workflows/ci.yml` runs on any `v*` tag and calls
`softprops/action-gh-release@v3`, which defaults to a normal release and does not infer a prerelease from a hyphen in the
tag. Without the change, `/releases/latest` would serve a canary and every stable-channel install would be offered it —
the anti-goal, not a narrow window — and the job would force-push a Homebrew bump pinned to the canary tag.

Required change:

- The `publish` job classifies the tag as a prerelease when it carries a semver prerelease part and passes
  `prerelease: true`. `make_latest` needs no change: GitHub does not allow a prerelease to be "latest". The test is the
  **semver prerelease part**, not a hyphen: build metadata may itself contain a hyphen (`v1.9.0+build-42` is a final
  release), so strip a `+…` suffix before looking for the prerelease hyphen. It is independent of canary eligibility —
  the flag is true for `-rc.N`/`-alpha.N` too.
- The Homebrew bump steps are skipped for a prerelease tag, so the tap keeps pointing at a full release.
  The docs dispatch is not one of them: it runs only for a final release (`env.IS_PRERELEASE == 'false'`, so a failed
  classification dispatches nothing), and it runs after the Homebrew steps with an `!cancelled()` guard, so neither a
  failed dispatch can block the Homebrew handoff nor a failed bump can leave a published Release without its docs. It
  also requires `Create GitHub Release` to have succeeded: `!cancelled()` alone drops the implicit `success()`, and a
  partial create can leave a published release that pages.yml's existence check would accept.

The `release` job already resolves `BARE_VERSION=${GITHUB_REF_NAME#v}` and bakes it into the binary, so a canary reports
its own version and is comparable; no change is needed there.

Docs publishing falls out of the same classification. `.github/workflows/pages.yml` triggers on `release: published` and
on manual dispatch; a `v*` tag push is deliberately not a trigger, because the site advertises only a published release
and a tag can exist when the release job or the attest gate failed. Because `publish` creates the Release with
`GITHUB_TOKEN` (and that token does not trigger `release` workflows), its final step also runs
`gh workflow run pages.yml --ref main -f tag=<tag>` after creating the Release; the `release: published` trigger
still covers a release a maintainer publishes by hand. A manual or dispatched tag must be a published final release.
A canary tag would otherwise stamp the canary version into the footer. Its `classify` job resolves the tag (release
tag, dispatch input, else the newest published final release tag — for each final tag newest-first, the first whose
GitHub release exists and is neither draft nor prerelease) and applies that same published/draft/prerelease check to
an explicitly named tag before setting a `prerelease` output by the semver-prerelease-part rule; `build`/`deploy` runs
only when that output is not `true`, and the guard is unconditional — a manually dispatched prerelease tag is blocked
too. Only a missing release (HTTP 404) is skipped or reported as unpublished; any other lookup failure (auth, rate
limit, network) fails the step with its real error.

Two constraints fall out on the publishing side: canary numbers must increase monotonically per version and a published
canary tag must never be re-pushed (the check is version-string based, so a moved tag is neither newer nor re-offered),
and the channel is inert until the first prerelease exists.

### Docs, changelog, deprecation

- `docs/configuration/self-upgrade.md`: a Channels section (what `canary` means, the opt-in, leaving, the Homebrew
  note, the roll-forward onto the real release).
- `docs/install/installation.md`: a canary install snippet pinned to a prerelease tag.
- `docs/configuration/launcher.md`'s config-key and env-var tables and `docs/commands.md`'s `### upgrade` section (the
  `--channel` flag) are kept in sync too.
- `CHANGELOG.md` `[Unreleased]`: one line for the channel, one for the canary publishing fix.
- No deprecation-register entry: a new key, nothing removed.

## Invariants

- **The channel gates the offer.** A stable-channel install is never offered a prerelease; a canary-channel install is
  offered the newest eligible release, where eligible means a final release or a `canary`-identified prerelease.
- **A non-canary prerelease reaches no channel yet.** An `-alpha`/`-rc` prerelease is offered to nobody until a channel
  for it exists.
- **The published Release is a prerelease.** A `v*-canary.N` tag must produce a GitHub prerelease and must not bump the
  Homebrew formula, because `/releases/latest` is the stable channel's only source of truth.
- **The docs site is published only from a final release.** A prerelease tag never builds or deploys Pages, under any
  trigger (including manual dispatch), because the site is the stable-facing surface.
- **The installed artifact is the resolved version.** The download is addressed by the tag resolution chose, not by
  `/latest`.
- **The channel is configuration, not state.** Nothing about the channel is persisted; `LauncherState` keeps
  `last_checked` and `dismissed_versions` unchanged.
- **Dismissals are exact versions.** A dismissed canary (`1.9.0-canary.3`) does not suppress the final release
  (`1.9.0`) or a later canary.
- **Homebrew installs never self-upgrade**, channel or not.
- **The dev lever is invisible and inert by default.** With it unset, `dev`/empty builds behave exactly as before.
- **Only an explicit channel switch downgrades.** A configured channel never installs an older release; a prerelease
  install moves to an older stable only when `agents-sandbox upgrade --channel stable` is passed, and a stable release is
  never downgraded.

## Edge cases

- Canary channel, no eligible release newer than the running release: nothing is offered.
- Canary channel, a newer final release than the newest canary: the final release is offered; eligibility has no
  prerelease preference.
- A newer `-alpha.N`/`-rc.N` than every canary: not eligible, so it is offered to nobody — a missing channel, not a
  bug. (No such tags exist today; the repo's tags are plain `vX.Y.Z`.)
- A prerelease tag that does not parse as semver: skipped when choosing the maximum.
- A canary tester on `1.9.0-canary.3` when `1.9.0` ships: offered `1.9.0`, and thereafter rides the stable line while
  still flagged canary, so the next cycle's canaries reach them.
- A canary tester who set `channel: stable`: no offer until a release newer than their prerelease exists, unless they run
  `agents-sandbox upgrade --channel stable` to switch now.
- Dev lever on a release build: normal behaviour (the current version parses, so the lever changes nothing).
- Dev lever with no releases reachable: nothing offered, same as today's network-failure path.
