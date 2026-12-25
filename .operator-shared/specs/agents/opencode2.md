---
description: 'Contract for the opencode2 (opencode v2) agent - its own launcher config namespace (`opencode2/`) with an open-ended `opencode/` fallback while the guest path stays `opencode`, the in-sandbox `opencode` command alias, the baked fixed `OPENCODE_SERVER_PASSWORD` and `opencode:<password>` basic auth on every `/api/*` call, the typed `guest.HTTPRequest` builders run by the guest helper, and the v2 worktree API (project-scoped routes, the `WorktreeProvider` seam with no guest `jq` or `curl`, base-ref handling).'
read_if: 'Changing the opencode2 profile, its in-sandbox `opencode` alias, its config-namespace fork / `ConfigDirAliaser` / snippet merge / mirror resolution, `OPENCODE_SERVER_PASSWORD` / `DaemonHealthRequest` / the daemon health probe, `DirectoryLoadRequest`, the `DirectoryLoader` wait before an attach, the v2 worktree routes or `WorktreeProvider` seam, or `vm.ResolveTarget`/`validateWorktreeBase`; or diagnosing a session on `opencode/big-pickle` instead of the configured model, a dead-looking opencode2 daemon, `--worktree` that 404s or attaches to the main checkout, or a custom base without `jq` or `curl` breaking `--worktree`.'
---

# opencode2

opencode2 is opencode **v2**. Its `serve` enforces HTTP basic auth on every `/api/*` route, uses project-scoped worktree routes, and keeps its guest config at `~/.config/opencode/opencode.jsonc`.

## In-sandbox `opencode` command alias

The opencode2 runner image copies the upstream binary to `/opt/agents-sandbox/bin/opencode2` and creates
`/opt/agents-sandbox/bin/opencode -> opencode2`. Users typing `opencode` in `shell` or scripts inside the VM get
opencode2, while the launcher invokes the canonical `opencode2` command. This is an in-VM command alias only; it does
not affect launcher agent selection, state keys, or host commands. Base-provided agent detection keeps probing
`opencode2`, not the alias, so a custom base that still ships a v1 `opencode` is not mistaken for an opencode2-provided
agent. The runner appends the tool bin after the base PATH and `~/.local/bin` is prepended at finalization, so a
base-provided or user-installed `opencode` shadows the symlink.

## Launcher config namespace and legacy fallback

`opencode2Profile` owns its launcher namespace (`.../opencode2/`) so snippets and mirror read there, **without** changing
anything the VM sees: the guest config path stays `~/.config/opencode/opencode.jsonc` and the host drop-in stays
`~/.config/opencode/`.

`opencode2Profile` overrides `ConfigDirName() string` to return `"opencode2"`. Snippet merge and mirror then read
`.../opencode2/`, while `VMConfigPath`/`ProvisionRules`/`ConfigFileNames`/`SnippetPattern` continue to come from the
embedded `opencodeConfig` and remain `opencode`. The shared resolver `os.Stat`s candidate dirs for every agent, so a
non-"not exist" stat error on a candidate surfaces instead of being swallowed. The `home:` manifest and hooks are read
from the launcher **root** (`~/.config/agents-sandbox/`), one level above the agent subdir, and stay shared.

### Fallback: declarative aliases + consumer-side resolver

`opencode2Profile` implements the optional `ConfigDirAliaser` capability (`agent.ConfigDirAliaser`, `agent.AsConfigDirAliaser`), returning `[]string{"opencode"}`; agents that never shared a dir (pi, claude-code, and the others) do not implement it, so the agent owns declarative names only. The fallback is open-ended. This is chosen over "agent resolves concrete paths" (violates the config-paths seam and puts host I/O in pure profiles) and over "configpaths stats the filesystem" (smears an I/O decision into the pure path factory).

Name→path resolution is a pure function, `agent.ConfigDirNames(a) ([]string, error)`: the primary `ConfigDirName()` first, then each alias. `reprovision.absoluteAgentConfigDir` joins those names under each config scope via `ConfigScope.AgentConfigDir`. Each name is validated as a single clean path element (rejecting `""`, `.`, `..`, and any name containing the path separator — including a bare `/`) by `validateConfigDirName`, which **returns an error**; `ConfigDirNames` and `ResolveConfigSource` propagate it. Without this, `filepath.Join` cleans `..`, so an unvalidated `..` would resolve to the launcher config root and the mirror would copy its files — including `env.secret` — into the VM, bypassing the msb-secret rule. Resolution is pure name→path and never creates a directory.

`reprovision.ResolveConfigSource(a agent.Agent, scopes []configpaths.ConfigScope) (ConfigSource, error)` owns existence/precedence/warning. `ConfigSource` carries `UserDirs` (every user scope's dir, in precedence order) and `ProjectDir`, the `Fallback` legacy dir name actually in use (`""` for primary), and the primary `PrimaryUserDirs`/`PrimaryProjectDir` the agent migrates to. The resolver rejects an empty or length-mismatched candidate pair, and an `os.Stat` error other than "not exist" is propagated rather than treated as absent. Two intended edge behaviors: a stat error on the **primary** aborts resolution before aliases are considered (fail-closed), and when one scope is unreadable but the other resolves, resolution proceeds with the readable scope and emits no warning (the warning is keyed to `Fallback`).

### The signal: "an opencode2 dir anywhere"

At any time the agent reads exactly one source per scope — never both, never merged; resolution is directory-granular, with no per-file fallback. `.../opencode2/` is never auto-created: the directory's existence is the switch. Existence is checked on directories (`os.Stat` + `IsDir`) across **both scopes**:

- The resolution picks **one source name globally**, then reads that name in both scopes — it never mixes names across scopes.
- If a **primary** dir exists in *either* the user or the current-project scope, both scopes resolve to the primary dirs. An absent scope contributes nothing; a legacy dir in the other scope is ignored.
- Only when **no** primary dir exists anywhere do both scopes fall back to the **first alias whose dir exists in either scope**; `Fallback` is that alias's name. With multiple aliases, order decides; at most one alias is ever active.

| user `…/opencode2` | user `…/opencode` | proj `…/opencode2` | proj `…/opencode` | reads user | reads proj | warns |
|---|---|---|---|---|---|---|
| ✓ | — | — | — | opencode2 | opencode2 | no |
| — | ✓ | — | — | opencode | opencode | yes |
| — | — | ✓ | — | opencode2 | opencode2 | no |
| — | — | — | ✓ | opencode | opencode | yes |
| — | — | — | — | opencode2 | opencode2 | no |
| ✓ | ✓ | ✓ | ✓ | opencode2 | opencode2 | no |
| — | ✓ | ✓ | — | opencode2 | opencode2 | no |

### Warning

Emitted at the single config-load boundary (`reprovision.LoadConfigFilesForHost`) when `Fallback != ""` (which by construction implies a legacy dir exists), always — not gated to once. It names the agent, the full legacy user/project paths actually read (`reprovision.SourceDirs`, verbatim so display cannot diverge from what was read), and the primary paths to migrate into. It says to **copy** everything needed in one go into the `opencode2/` namespace; it states that an `opencode2` dir in either scope switches both scopes, that a partial copy will not fall back for the rest, and that the guest `~/.config/opencode` path is unchanged. It names only the legacy scopes whose dir exists. Paths are absolute (the project dir resolves through `configpaths.ProjectConfigDirAbs`). The load runs once per process; `config agent` invokes it once. A regression test asserts the warning fires exactly once per load.

### Deprecation stance

No register entry and no alias cycle: the legacy **path** is not a flag/key/env/command, so `../conventions/deprecation-policy.md` does not apply. The fallback is open-ended.

### Reconfig / fingerprints

Guest keys (`ConfigFiles.Keys` = VM paths) are unchanged, so reconfig fingerprints are unaffected. Content differences between the primary and legacy dirs produce different materialized config for an opencode2 VM, as designed. Known pre-existing limitation (now reachable via the source switch): `reprovision.ChangedAgentConfigPaths` compares content but not mirror *removals*, so moving to a source with strictly fewer mirror files leaves the stale VM copies without a daemon restart. Out of scope; noted for a follow-up.

### Accepted tradeoff

The signal is binary: once a primary dir exists in any scope, the legacy dir is ignored entirely. An accidentally-created **empty** `.../opencode2/` dir silently disables the fallback, and a **partial** migration silently drops the leftovers — the warning does not fire in either case (it is tied to `Fallback != ""`). Deliberate cost of "existence is the signal"; the warning is deliberately not widened to fire on partial migration.

`ResolveConfigSource` lives in `reprovision` (the module that already owns reading the agent config and its precedence). No shared "effective agent config dir" API is introduced until a real consumer needs one (YAGNI): a consumer that needs the primary dirs takes them from `ConfigSource`.

## Daemon authentication

v2's `serve` enforces HTTP basic auth on every `/api/*` route and on the `/openapi.json` document (the root path and the static web UI are served without credentials); when `OPENCODE_SERVER_PASSWORD` is unset it generates a random password and prints it to the log, so the server is never unauthenticated. A health probe without credentials gets 401, so `detached.EnsureDaemon` polled until its 60s timeout even though the daemon was healthy.

- The opencode2 runner image bakes a fixed `OPENCODE_SERVER_PASSWORD` (`ImageSpec.AgentEnv`). The value is a constant in the profile, not a secret: it only gates a loopback/tunnel-exposed dev server, and a known value is what lets the launcher and client agree without a state round-trip.
- v2 hardcodes the basic-auth username to `opencode`; `OPENCODE_SERVER_USERNAME` no longer exists. The effective credential is `opencode:<password>`.
- **Every** request the launcher makes to the v2 server must authenticate: the profile's typed request builders carry `Authorization: Basic base64(opencode:opencode)` from `opencode2BasicAuthHeader()`. That covers `DaemonHealthRequest`, `DirectoryLoadRequest`, the worktree resolve/list/create requests, `EventStreamSpec.StreamRequest`, and the `SessionListSpec` request. `DaemonHealthRequest` targets `/api/info` and its parser accepts any decoded `ServerInfo` with a version (there is no `/api/health` route; it returns 404). The in-VM attach client (`opencode2 --server …`) inherits the baked env var, so it needs no explicit flag — this relies on the image `ENV` reaching both the serve daemon and the login-shell attach session.
- Changing the fixed password is a breaking change for already-built images and for external `--serve-only` clients, which must connect as `opencode` with the baked password. A VM keeps serving the password baked into its image until it is rebuilt.

Non-goals: no per-VM random password and no state persistence of a credential (a fixed env value is simpler); no reliance on an unauthenticated endpoint (`/` web UI reports "listening", not "healthy"); no reliance on making `serve` unauthenticated when the password is unset.

## Directory load before an attach

v2's server loads a directory's config when a client first asks for that directory; `/api/info` (the health probe) does not load it. Until the config plugins have been applied, `GET /api/model/default` answers `opencode/big-pickle`, whatever `model` and `enabled_providers` say, and a session created then stores that model for good: the user's prompt goes to a provider they did not configure, or fails with `provider.no-route` (anomalyco/opencode#66110; seen on 2.4.1 and 2.4.3). Measured on 2.4.3 in the runner image: `null`, then 0.2-0.45 s of `big-pickle`, then the configured model; at 0.5 CPU the first load took 10 s. Driving the TUI against a cold server (typed prompt and `--prompt`, 2 and 0.5 CPUs) put 8 of 24 sessions on `big-pickle`; with the directory loaded first, 0 of 24.

- The launcher therefore asks for the attach target's plugins (`DirectoryLoader`, a typed `GET /api/plugin?location[directory]=` request run by the guest helper) and attaches the agent client once the list is non-empty. In a cold directory the list stays empty until the config has been applied, with a configured, an unavailable, and no `model`; in 72 of 72 cold directories a non-empty list was followed by the configured default. `GET /api/model/default` itself cannot be the signal, because a user may have configured no model.
- The state is per directory, so the wait targets what the client attaches to (the resolved `--worktree`, not `/workspace`) and runs before every agent attach. `--serve-only` and `shell` start no client and do not wait. At 0.5 CPU (2.4.3), `opencode2 mcp auth` and `auth login` without `--server` start a second server and loading the launcher's does not help them ("not found": mcp 6/12 cold, 7/12 loaded; login 0/12, 8/12; cause not established). With `--server` it does (mcp 4/12, login 2/12 cold; 0/24 loaded), but nothing we document uses that form, so only the journeys wait, in their shell line.
- It is best effort: a daemon that cannot answer (dead, or an older server without the route) ends the wait at once, and 15 s (`directoryLoadTimeout`) end it with a warning. Neither fails the run, and the client then attaches without the guarantee. A helper timeout (`ErrTimeout`) keeps polling until the deadline; any other helper error ends the wait with verbose logging. The wait keeps the VM alive, since the attach takes its client lease only afterwards.
- It covers the first load only. A hot config reload in a loaded directory keeps the old non-empty list while the default is wrong for a moment (seen after adding a plugin file). Whether the server unloads idle directories is not known.
- It is a workaround. Drop it once upstream no longer answers with the built-in default before the config is applied.

## Credential store

Verified on opencode2 2.2.6:

- opencode2 keeps provider credentials in `opencode.db` (table `credential`), not in `auth.json`. The `import_legacy_credentials` migration reads `~/.local/share/opencode/auth.json` only when it migrates an existing database. A fresh database, which every new home volume starts with, is bootstrapped with every migration marked done, so a provisioned `auth.json` is never imported.
- Copilot activates only through a connection backed by an `oauth` credential; the integration removes the key method. A config `options.apiKey` does not create one. API-key providers declared in `opencode.jsonc` keep working without a credential.
- `POST /api/credential` (`{integrationID, label, value, activate}`, basic auth like every `/api/*` route) stores a credential. opencode2's own Copilot device login stores `value: {type: "oauth", methodID: "device", refresh: <GitHub OAuth token>, access: <same>, expires: 0, metadata: {enterpriseUrl?}}` and uses both: `refresh` as the Bearer token for the model list at `copilot-api.<domain>` (or the default endpoint), `access` as the API key for model requests. It sends the GitHub OAuth token directly to Copilot rather than exchanging it for a short-lived token, so both fields hold the same token. Storing an msb placeholder there keeps the real token out of the VM, which is the documented user workaround (`docs/configuration/secrets.md`, "GitHub Copilot with opencode2").
- This is user-side coupling to an undocumented API. The launcher does not register credentials itself; doing so would put v2 field names into the profile and is not decided.

## Worktree API (v2 routes, project scoping, base refs)

`--worktree <name>` with opencode2 uses v2's project-scoped worktree API. Three v2 facts matter: the worktree routes are **project-scoped** (the id comes from a separate response and nothing registers the project before `ResolveTarget` runs), the create body follows v2's `additionalProperties: false` schema, and base refs use `branch`.

### Verified v2.0.32 API

- `GET /api/location?location[directory]=<dir>` → `{directory, project:{id, directory, canonical}}`. Resolves (and registers) the project for a directory in one request. A subdirectory and a linked worktree both resolve to the same `id`; `canonical` is the repository root.
- `GET /api/project` → an array of every project the server has seen. Project ids are stable at 40 hex chars.
- `GET /api/worktree?projectID=<id>` → `[{directory, strategy?}]`, containing **every git worktree including the canonical root entry** (which carries no `strategy`). There is no `/api/worktree/{id}` route.
- `POST /api/worktree` with `Worktree.CreateInput {projectID (required), name?, directory?, from?, branch?}` → `Worktree.Info {"directory": "<absolute path>"}`. `name` + `directory`: `directory` is the **parent**, result `<directory>/<name>`. `name` only: `$HOME/.local/share/opencode/worktree/<first 6 chars of project id>/<name>`. Neither: default parent + random name. An existing name is never reused (server appends `-2`, `-3`, …), so reuse stays client-side. `from`: an absolute path of an existing worktree to create from. `branch`: an existing ref; an unresolvable ref fails the create. Created worktrees are **detached HEAD** — v2 never leaves a worktree on a branch. Failures return 400 `WorktreeError {name, data: {message, forceRequired?}}` or `ProjectNotFoundError {projectID, message}`; the other errors carry a top-level `message` too. A git failure's message is git's whole stderr. A create without `branch` starts from the canonical checkout's `HEAD`. When a `post-checkout` hook fails, git and therefore the daemon report a failure but leave the worktree in place.
- `Worktree.Info` and `Worktree.Directory` both carry `directory`, so the shared `{"directory": ...}` parser (`parseWorktreeDirectory`) handles v2 responses. `/api/worktree/refresh` (POST) and `DELETE /api/worktree` exist; unused.

### The `WorktreeProvider` seam

Every v2 worktree request runs in the guest through the bundled static `agents-sandbox-guest` helper (`guesthelper.Do`), and `jq` is not part of the runner's lineage (the tool base is deliberately independent of the user's base). The launcher therefore moves **all daemon JSON handling into Go, on the agent that owns the daemon's shape**. The daemon's field names never appear outside the owning profile.

The seam exposes v2's protocol as explicit typed HTTP requests (`guest.HTTPRequest`, executed by the helper) instead of one merged shell command:

- `WorktreeResolveRequest(target string) guest.HTTPRequest` — returns the request that resolves the launch directory to a project. A zero request (empty URL) for a provider with no resolve step, which then skips the step.
- `WorktreeParseProject(stdout string) (WorktreeProject, bool)` — decodes the resolve response into `WorktreeProject{ID, Canonical}`, both required non-empty. `ok` is false otherwise, so a request is never sent with an empty `projectID`.
- `WorktreeListRequest(project WorktreeProject) guest.HTTPRequest` — returns the request that lists the project's worktrees.
- `WorktreeParseList(stdout string, project WorktreeProject) ([]string, bool)` — decodes the list into a **normalized, already-filtered list of directories**. It fails closed: a non-array payload, or any entry lacking a non-empty string `directory`, returns `ok == false`; the canonical root entry is dropped. The strict shape check is load-bearing: an entry whose field was renamed, blanked, or retyped would otherwise be skipped by the base-name match and a second worktree created beside it.
- `WorktreeCreateRequest(spec WorktreeSpec, project WorktreeProject) guest.HTTPRequest` — returns the request that creates a worktree. The body is built as JSON in Go and sent on stdin, so arbitrary names and refs need no guest tooling.
- `WorktreeParseDir(stdout string) (string, bool)` — unchanged.
- `WorktreeParseError(body string) string` — decodes the daemon's message from a rejected request's body.

`agent.WorktreeSpec.Target` is removed: the resolved project replaces it, and the launch directory is passed only to `WorktreeResolveRequest`.

`vm.ResolveTarget` orchestrates the steps and keeps the reuse decision: resolve (skipped when the request URL is empty) → list → match a reused worktree by base name → validate the base → create. A helper failure or a `WorktreeParseProject` `ok == false` aborts the run before the list; transient resolve failures (`ErrConnect`, `ErrTimeout`, a non-2xx answer) retry until the resolve deadline. The v2 create **reuses the project resolved for the list** rather than re-fetching `/api/location`.

### Route and body semantics

- **v2 resolves the project through `/api/location`**, not by scanning `/api/project`; the resolve request sends `location[directory]=<target>` (URL-encoded with `net/url`), and its parser reads `.project.id` and `.project.canonical`. This deviates from the prescribed `GET /api/project` + canonical matching: `/api/project` lists only projects the server has already seen, and nothing registers this project before `ResolveTarget` runs.
- **v2 lists with `GET /api/worktree?projectID=<id>`** and the parsed list **excludes the canonical root entry**. Otherwise a worktree name equal to the repository directory name would silently "reuse" the main checkout.
- **A failed or unparsable worktree list must never be read as "no worktrees".** A non-2xx answer, a helper failure, or `WorktreeParseList` `ok == false` aborts in `ResolveTarget`. A silent fall-through would abandon an existing worktree for a new server-suffixed one and hide a daemon route or field rename.
- **A rejected worktree request shows the daemon's reason.** The resolve, list, and create requests set `Include` without `FailOnStatus`, so the host sees status and body and checks the status itself (`vm.requestWorktreeDaemon`). The reason is untrusted: it is bounded, joined to one line, and control-escaped; an unusable body falls back to the status. A create whose outcome stays unknown (a timeout, a connection lost after connecting, an unreadable response) says that the daemon may still have created the worktree; a rejection or a connect failure does not.
- **v2 creates with `POST /api/worktree`** and the body `{"projectID": …, "name": …}`, plus `"branch": <base>` when a base is given. Deliberately absent: `strategy`, `directory`, `from`, `startCommand`. No `directory`: the launcher lets the daemon choose the location under the opencode data dir on the home volume. No `from`: `--worktree` has no stacked-worktree concept.
- **All v2 calls keep the baked credential** (`opencode2BasicAuthHeader`, `Authorization: Basic base64(opencode:opencode)`) and explicit per-request timeouts (`2s` health, `5s` directory load, `30s` worktree and session list, none on the event stream), so a hung daemon cannot block a run.
- **Reuse matching is unchanged in effect**: `findWorktreeDir(dirs []string, slug string)` over the normalized directory list, exact because `--worktree` names are slugs. It lives in `vm`, not the profile: the base-name rule is not daemon-shape knowledge.
- **Worktree reporting is user-visible.** On both create and reuse the resolved directory is reported at info level. When the daemon auto-suffixes a name, a warning names the directory actually used. opencode2's daemon creates worktrees detached, so the launcher appends a detached-HEAD note via the optional `DetachedWorktreeReporter` capability, naming the `git switch -c <branch>` recovery; the note is **create-only** — a reused worktree's checkout state is unknown.
- **Base handling: the base is validated *before* the create, on the host.** `validateWorktreeBase` calls `internal/git.ResolveCommit` (go-git, no fetch) against the launch directory; the guest `/workspace` bind is the same repository, so no in-guest `git rev-parse --verify` is needed. `ResolveCommit` resolves upstream selectors (`@{u}`/`@{upstream}` and `<branch>@{u}`, mapped through the branch's remote fetch refspec) and reflog selectors before delegating to go-git, which resolves neither. `@{n}` reads the current branch's reflog when attached and the worktree's HEAD reflog when detached; `@{-n}` reads the worktree's HEAD reflog and counts every checkout entry, including detached-HEAD hashes and since-deleted branches, so the n-th source is selected before resolution. It tolerates negative fetch refspecs that go-git's config parser rejects, and rejects non-commit object selectors such as `^{tree}`. This keeps git out of the guest tool floor, as `specs/worktrees/worktree-layout.md:32` requires. The post-create validation is dropped. On reuse the base is still ignored with the existing warning. The create uses `branch`.

### Deviations (must be reflected in docs)

- Project resolution uses `/api/location`, not the prescribed `GET /api/project` + canonical matching.
- Checkout state: opencode2 leaves a **detached HEAD** at the base ref (or the source tip without a base). `docs/branch-sessions.md` states this.
- Name validation is stricter than a naive repro: `ResolveWorktreeSpec` rejects anything that is not a slug, so `--worktree feature/x` never reaches the daemon; the repro command is `--worktree feature-x`.
- **No in-guest `curl` or `jq` prerequisite on current images.** Every launcher call is a typed `guest.HTTPRequest` executed by the bundled static `/opt/agents-sandbox/libexec/agents-sandbox-guest` helper through `guesthelper.Do`/`OpenStream`; the image ships the helper, so a custom base works without either tool. A retained pre-upgrade image without the helper falls back to its `curl` through `guesthelper`, preserving compatibility for old VMs.

### Non-goals

- No worktree location control: the launcher sends no `directory`, so worktrees stay on the home volume. Nesting them inside the checkout remains `../worktrees/worktree-layout.md`'s convention-only story, and `--worktree` there stays "kept as-is".
- No `from`/stacked worktrees, no `--worktree` CLI surface change.
- No daemon-side worktree removal or `refresh` wiring, and no worktree listing command in the CLI.
- No caching of project ids or worktree lists: resolution happens per run, only when `--worktree` is set.

### Verification

- `opencode2Profile` unit tests: the resolve request is `GET /api/location` with the URL-encoded directory and Basic auth; the list request is `GET /api/worktree?projectID=`; the create request carries the Go-built JSON body (`projectID`/`name`/`branch`, no `strategy`) and `Content-Type: application/json`; every request builder's fields contain no `curl` or `jq`.
- `parseOpencode2WorktreeProject`/`parseOpencode2WorktreeList` fixtures: a valid response yields `{ID, Canonical}`; an empty/missing `id`/`canonical` is not-ok; the canonical root is dropped (including a server-suffixed `name-2`); a non-array payload or an entry without a non-empty string `directory` is not-ok.
- `vm.ResolveTarget` tests: a failed or unparsable resolve aborts before the list; the base is validated before the create; the create carries the detached-HEAD note for opencode2 while a reuse does not; the create reuses the project from the list.
- Manual end-to-end (user-side; needs a KVM host or the nested-virt development VM): `agents-sandbox run --agent opencode2 --worktree feature-x` creates, attaches, and a second run reuses the same directory; `-w feature-x:main` checks out at `main` (detached); against a custom base without `jq` or `curl`, `--worktree` works.
