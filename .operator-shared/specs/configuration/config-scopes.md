---
description: 'Contract for the launcher''s config path resolution and scope order - `internal/configpaths` is the one authority for host paths (the `ConfigPaths` seam, home and workspace root included), and `configpaths.ConfigScopes`/`ConfigScopesWithGroups` are the ordered file-based config dirs (generic user < group scopes outer to inner < per-slug user < project) that the launcher derives its config inputs from.'
read_if: 'Changing config-scope order or precedence, project-group launcher config/env/secrets/agent config/home provisioning and home sources, per-slug user config, host config/home path resolution, `configpaths.ConfigPaths`/`ConfigScopes`/`ConfigScopesWithGroups`/`WorkspaceRoot`/`ScopeGroup`, `viperconfig.ConfigLayers`, `envsecret.LoadEnvAndSecrets`, `homeconfig` layer loading, `reprovision.ResolveConfigSource`/`LoadConfigFilesForHost`, `ConfigSource.UserDirKinds`; or diagnosing a per-slug or group config file that is silently ignored, or a test that must not touch the real home.'
---

# Config paths and scopes

## Host-path seam

`internal/configpaths` is the single authority for the **host** paths agents-sandbox resolves. `configpaths.Get()` returns a `ConfigPaths`; production code obtains host paths through it, never by hand-building them. The resolver is also injected below each entry point (image render helpers, `viperconfig`, the prepare/upgrade migrations) so those call sites take a `ConfigPaths` parameter; `Get()` remains the boundary factory and the process-root residue (`state`, `runtime`/`MSBHome`, `homeconfig`) — see `specs/architecture/client-injection.md`.

- Methods cover the tool's XDG dirs (`UserConfigDir`/`UserSlugConfigDir`/`UserCacheDir`/`UserStateDir`/`UserDataDir`), the project config dir and env/secret/Dockerfile paths, `IgnoredWorktreeConfigDir`, `WorkspaceRoot()`, and `UserHomeDir() (string, error)` — the host user's home, the root the home-relative agent config and `home:` manifests resolve against. `WorkspaceRoot()` returns the host directory the current directory binds at `/workspace` through the injected `WorkspaceRootLocator` (`configpaths.UseWorkspaceRootLocator`; the composition root installs `git.BindRoot`, and the default canonicalizes the CWD), anchored per invocation: checkout root, bare root, an outside worktree's own root (deprecated compatibility for non-launch commands, eligible removal in 0.10.0; launch refuses it), or resolved CWD for a non-repo directory. Its results and group discoveries are cached per locator installation.
- The per-agent config-dir candidates are resolved by `agent.ConfigDirNames(a) ([]string, error)` (the primary name then each `ConfigDirAliaser` alias), joined under each config scope's agent config dir by `ConfigScope.AgentConfigDir` via `reprovision.absoluteAgentConfigDir` inside `reprovision.ResolveConfigSource`. `agent.validateConfigDirName` is the one guard: it returns an error when a profile's config-dir name is not a single clean path element (`""`, `"."`, `".."`, or one containing a path separator), so a malformed profile fails at the resolution boundary (`reprovision.ResolveConfigSource` / `LoadConfigFilesForHost`) with a message naming the agent, rather than panicking deep inside a path join.
- `MSBHome()` is a free function (not a method) so the low-level `sandbox/msb` adapter can resolve the private microsandbox home without importing the higher-level runtime package. It owns the home decision, including shortening the unset-`XDG_DATA_HOME` default home to `~/.asb/msb` when the default exceeds the Unix socket path limit; consumers use it (or `runtime.PrivateHome`, which delegates) rather than deriving the home from `UserDataDir`.
- Config-file discovery (`FindConfigFile`, with `ExtJSONC`/`ExtJSON5`) is a free function here too: the launcher-config and home-manifest loaders both call it, so the extension order and the first-existing-file lookup have one definition and the two loaders cannot silently read different `config.<ext>` files from one directory.
- Guest/VM config paths (e.g. `agent.VMConfigPath(home)`, `reprovision.AgentConfigPath`) are sandbox paths, derived from the VM home, and deliberately do **not** use this seam.

Deliberate exceptions (host paths that are not the tool's config and keep their own resolution): `mounts.expandHome` (user-supplied `~/` bind-mount sources), `sandbox/docker`'s `~/.docker` (third-party CLI config with its own `DOCKER_CONFIG` override), and the `xdgBaseDir` home fallback inside `configpaths` itself.

### Test isolation

Under tests `configpaths.Get()` defaults to a fail-fast implementation that panics on first use; a test exercising home-relative resolution installs `WithMockConfigPaths(t)` (which also redirects `$HOME` into its temp tree) or `WithMockConfigPathsHomeError(t, err)`. `homeconfig` and `runtime` tests that resolve the home via an empty or `~` manifest source therefore opt in explicitly. See `../testing/test-isolation.md` for the full fail-fast and host-home-redirect contract, and `specs/vm/reconfig-decision.md` for the spurious "agent config changed" prompt that motivated it.

## Ordered config scopes

`configpaths.ConfigScopes(paths, slug)` is the one list of file-based config dirs, lowest precedence first. It is the single authority for "which config dirs exist, in what order"; no reader owns a copy. The per-slug user dir (`~/.config/agents-sandbox/<repo-slug>/`) is a full configuration scope — a layer in `config paths` — not a launcher-config-file-only dir.

- The full ordered chain is **generic user < group scopes (outer to inner) < per-slug user < project**. `ConfigScopesWithGroups(paths, slug)` includes the group scopes for the launcher config, agent config, home layers (`NewResolver`), home provisioning (`loadHomeFiles`/`loadHooks`), and host-env home detection (`hostenv.ProvisionedGitConfig`); `ConfigScopes(paths, slug)` stays group-free for config-content readers (config harden, learn/seed); automatic writes resolve owners through the group-aware layers and redirect a group-owned key to the per-slug override, so they never target a group directory.
- All file-based inputs share one authority for the scope list and its order. Adding a scope or a file input is a one-site change, and a reader cannot carry a stale order because it does not own one.
- Absent per-slug or group files change nothing: no new fingerprint, recreate, or restart prompt for an existing project.

Non-goals:

- The project layer's trust gate (`specs/configuration/project-config-trust.md`) is unchanged. The per-slug user dir is trusted user-layer config; project-group dirs are approved per group by content (see [Project group scopes](#project-group-scopes)). An unapproved project layer is left out of the scope list itself: `ConfigScopes`/`ConfigScopesWithGroups` omit the project scope when the paths carry no project config dir (`configpaths.WithoutProjectLayer`), so every reader loses it at once while approved group scopes stay.
- No user-level Dockerfile; the project Dockerfile stays project-only.
- No new config-file formats or new file-based inputs beyond the existing four.
- No change to the `config paths` displayed layer names or the relative project row.

Anti-goals:

- `ConfigScope` must not become a behavior hub. It exposes its dir and role and joins known file names under it; readers must not branch on its kind.
- The order must not be restated in any reader or in any per-input list.

The authority lives in `internal/configpaths` — the lowest-level host-path seam, already imported by `homeconfig`, `envsecret`, `reprovision`, and `viperconfig`. `homeconfig` cannot import `viperconfig` (the reverse edge exists), so the authority cannot live there; `configpaths` has no such constraint and no import cycle. This was chosen over per-slug accessors read by each reader (which keeps two authorities and re-encodes the order per reader) and over per-scope provenance mirroring the trust gate (the user scopes are trusted and need no provenance).

### The value

```go
// ScopeKind is a configuration scope's role.
type ScopeKind int

const (
    ScopeGenericUser ScopeKind = iota
    ScopePerSlugUser
    ScopeProject
    ScopeGroup
)

// ConfigScope is one ordered layer of file-based config inputs: the base dir and
// its role. It carries no behavior beyond joining the known file names under it.
type ConfigScope struct {
    Kind ScopeKind
    Dir  string
}
```

Free function over the seam (no new interface method, so the mock stays a mock of host paths):

```go
// ConfigScopes returns the group-free file-based config scopes lowest precedence
// first: generic user, per-slug user (when slug is non-empty), project.
func ConfigScopes(paths ConfigPaths, slug string) []ConfigScope

// ConfigScopesWithGroups inserts the discovered ScopeGroup dirs outer to inner
// between generic user and per-slug user.
func ConfigScopesWithGroups(paths ConfigPaths, slug string) []ConfigScope
```

### Project group scopes

A project group is a directory strictly inside canonical host `$HOME` (never `$HOME` itself) that contains an existing `.agents-sandbox/` directory and is neither a git checkout/worktree root nor inside one. Candidates with a `.git` entry or a bare git-dir marker at or above them (up to home) are excluded, including subdirectories of an outer checkout. A symlinked `.agents-sandbox` must resolve inside home and outside the workspace root.

- **Anchor:** discovery walks the ancestors of `ConfigPaths.WorkspaceRoot()` (from `git.Identity.BindRoot`), not the CWD: a checkout's root, a bare checkout's root, an outside worktree's own root, or the resolved CWD for a non-repo directory. A bare checkout launched from any worktree inside the bare checkout anchors on the bare root, so a group above the bare root applies and the bare root's own `.agents-sandbox` stays project config; an outside worktree inherits only groups above its own location.
- **Order and layering:** nested groups apply outer to inner, between generic user and per-slug user. `WithoutProjectLayer` drops only the project scope; approved group scopes survive so an unapproved project layer keeps group config.
- **Trust and approval:** group scopes have their own per-group trust gate separate from project-config approval and are never part of `projecttrust.Compute`, `RootState.project_trust`, or `project_trust` decisions. A group is approved by content and recorded in `RootState.GroupTrust` (`RootStateSchema` 5): shared group inputs are keyed by its canonical config dir, while workspace-only `home:` source inputs (guest-writable through the current workspace root but not the group root) are keyed by both that canonical dir and the workspace root; `ApproveGroupForWorkspace`/`RecordGroupApprovals` record both and `LoadGroupApprovals` combines them for evaluation. `projecttrust.ComputeGroup` projects the group inputs it consumes:
  - the launcher config file (its first existing `config.{yaml,yml,json,jsonc,json5}` file), read once and projected as both a `KindLauncherConfig` input and a `KindHomeManifest` input parsed by `homeconfig.ParseHomeConfig`, including every `home:` entry the group declares (even one a higher scope overrides) and its hook fields;
  - `env`, `env.secret`, and `env.secret.yaml` (secret values never enter the projection);
  - every file under each registered agent config dir tree (`agent.RegisteredConfigDirNames`, primary and aliases joined with `ConfigScope.AgentConfigDir`) as `KindFile` with the project layer's digest/line-display rules;
  - each declared `home:` source resolved against the group's own config dir, when its spelled path, resolved path, or any intermediate path visited while resolving its symlinks is inside the group root (`filepath.Dir(groupConfigDir)`, covering the group config dir and every sibling project under it) **or the current workspace root**, as a guest-writable content input (`KindFile`; a source that names any project layer's `env.secret` or `env.secret.yaml`, including the group's, the current workspace's, or a sibling project's, is digest-only, so changing a copied secret's value changes the digest and asks again), including a hook script's source bytes. A missing or unreadable guest-writable source is recorded as an approved absence with no content input. A source whose resolution visits neither the group root nor the workspace root is trusted host config: its manifest entry is projected, but its content is not part of group approval.

  `Evaluate` compares the projection with `LoadGroupApprovals`, and approved reads are verified through `projectguard`. The guard roots are exact-file roots for every launcher config file candidate, the three env/secret files, and each guest-writable home source, each matching only its named path (never children, even when the named path is a skipped directory), plus one exact subtree root per `<group>/<agent-config-dir>` — never the whole group directory (a shared directory may also be the generic user config dir): an added, removed, or changed file under a consumed agent-config tree or guest-writable home source is refused, while unrelated files elsewhere in a shared group directory stay readable. The guard rejects an unapproved group path whose symlink-resolved location leaves the guarded boundary, verifies guarded file content by digest, and captures the `dev`/`ino` identity of each approved group directory and each guest-writable home source's parent directory at projection, refusing a replaced or relinked directory or source parent even when the paths and digests match. A regular source file replaced under the same parent with different bytes is refused by its digest; a replacement under that parent with identical bytes is accepted because the guard binds the parent directory's identity and the content digest, not the file inode. Installation refuses conflicting approvals that normalize to one path. Malformed agent config content is projected as content and keeps the existing read, parse-skip, and warning behavior; either an unreadable agent config file or a malformed home section fails `ComputeGroup`, which makes applying commands error while non-applying commands warn and ignore the group. Unapproved or changed groups are left out of `ConfigScopesWithGroups` by the CLI-installed `configpaths.WithApprovedGroupDirs` filter (mirroring `WithoutProjectLayer`): applying commands ask interactively or refuse without a terminal, previews warn and leave the group out, and other commands warn and ignore a group whose projection cannot be read.
- **Writes:** group files are never written automatically. `resourceproposal.PersistSetting` treats a group layer owner as non-writable and writes the per-slug user override, which outranks the group layer, rather than creating or editing a group config file; harden and learn per-slug config-key writes use the same override selection. Every automatic config edit (write, removal, segment-keyed home mapping, project-approval write, seed pattern write) refuses a target path that resolves through a config-file or config-dir symlink to any group launcher config candidate, including a missing file created through a linked parent directory. An automatic per-slug override follows the spelling of the winning key it replaces: a literal dotted key gets a literal dotted override (viper resolves a literal dotted key ahead of a nested mapping at any layer), while a nested key gets a nested per-slug override so a higher-precedence project nested mapping still overrides it. Automatic writers (learn/harden/seed) otherwise remain on the group-free scopes; agent provisioning/learn/harden/seed and home provisioning write no group file.
- **Display:** `config paths` derives its rows from `viperconfig.ConfigLayers`, so group layers appear as `group config` rows outer to inner between `generic user config` and the per-slug user row, marked `(missing)` only when that group has no launcher config file; its hint names directory-group config only when at least one group layer is present, and without groups the rows and hint stay byte-identical.
- **Authority:** discovery, boundary checks, ordering, canonical paths, and the approved-group filter live in `configpaths` (leaf package, no internal imports). The resolved group dirs are cached per workspace-root and home pair, and the cache resets when `UseWorkspaceRootLocator` installs a locator. `WithApprovedGroupDirs` wraps paths so `ConfigScopesWithGroups` drops unapproved groups; `WithProjectLayer` clears both wrappers for a fresh gate decision.

`envsecret`, the launcher config readers (`viperconfig`), `reprovision` agent config and home provisioning (`ResolveConfigSource`/`LoadConfigFilesForHost`, `loadHomeFiles`, `loadHooks`), `NewResolver`'s home layers, host-env home detection (`hostenv.ProvisionedGitConfig`, fed the same `ConfigScopesWithGroups` list `prepare` loads env/secrets from so a group-provisioned git config suppresses the host git identity), and `config paths`/`config home` consume group scopes; the launch-equivalent env/secret checks read approved groups too: `DeclaredForTransfer` resolves the launch-equivalent winner, but a group winner authorizes no saved per-slug reference because the per-slug target is shared more broadly than the group; the analyser's OpenCode integration check loads the runtime environment; hook-need checks count group-provided variables; and firstrun/run/preview secret validation checks the same group secret files launch reads so the seed does not commit an import that launch rejects. Config harden and learn/seed config content remain on the group-free `ConfigScopes`. Automatic writes use the group-aware `ConfigLayers`/`LayerSettingOwner`, and a group-owned key is redirected to the per-slug override rather than writing into the group directory.

The project scope's `Dir` is the value its readers already use — `ProjectConfigDir()`, absolute in a bare layout and relative to the CWD otherwise — so the env/secret/home readers and the `config paths` display are unchanged. A consumer that needs an absolute path resolves it there with `filepath.Abs`; the agent-candidate resolver, which already renders and stats absolute paths (`ProjectConfigDirAbs`), is the one such boundary.

File-name joins live on the scope so the names have one home:

```go
func (s ConfigScope) EnvFile() string
func (s ConfigScope) EnvSecretFile() string
func (s ConfigScope) EnvSecretYAMLFile() string
func (s ConfigScope) AgentConfigDir(name string) string
```

### Per-input wiring

- **Launcher config file** — `viperconfig.ConfigLayers` projects `ConfigScopesWithGroups(paths, slug)` to the file layers and appends the non-file `env` / `flags` rows. `NewResolver` merges the same scopes, so launcher config reads generic user < group scopes (outer to inner) < per-slug user < project. A group layer reads its first existing `config.{yaml,yml,json,jsonc,json5}` file as launcher config, including a `home:` key as written; `ComputeGroup` reads the same file once for both its launcher-config and home-manifest inputs. `LayerSettingOwner` and `SettingValue` see a group owner with the same precedence, and `PersistSetting` treats a group owner as non-writable and writes the per-slug override (see [Project group scopes](#project-group-scopes)).
- **`home:` sources** — `NewResolver` and `reprovision` (`loadHomeFiles`/`loadHooks`) both load `ConfigScopesWithGroups(paths, slug)` dirs, so home layers and hooks merge generic user < groups outer to inner < per-slug user < project, overridden per VM target. Relative sources resolve against the declaring scope dir (a group's `.agents-sandbox`).
- **env files** — `envsecret.LoadEnvAndSecrets` reads each scope's `EnvFile()` in order, merging so later scopes win: generic < group (outer to inner) < per-slug < project, using `ConfigScopesWithGroups` at the run and preview call sites. `prepare` passes the same scope list to `hostenv.Defaults`/`ProvisionedGitConfig`, so a group `home:` entry provisioning `.gitconfig` or `.config/git/config` suppresses the host `GIT_AUTHOR_*`/`GIT_COMMITTER_*` defaults.
- **secret files** — legacy specs for every scope in order, then YAML specs for every scope in order (including group scopes). This preserves the rule that a YAML entry always beats a legacy entry for the same key even across scopes; within a tier, later scopes win. The `allow_any_host_dangerous` warning names generic-user-scope and hostless reports; `config harden` does not audit group secrets. On the session path (`run`, `shell`, and their `--dry-run` previews) a YAML secret file that exists but cannot be parsed is an error naming the file; `envsecret.ValidateSecretFiles` checks it before the identity stage, so the refusal precedes any VM create or reuse. A missing, oversized, or unapproved file still yields no specs. The loader's diagnostics (`envsecret` reading, not the `config harden`/apply writer) carry the file, the kind of failure, and the position where the parser reports one, never file content: the YAML error is built from the parser's stage and mark, not its message, and a malformed legacy line names only its key. The config and analyser readers (`ParseSecretSpecYAML`) keep warning.
- **agent config dirs** — `reprovision.LoadConfigFilesForHost` resolves agent config from `ConfigScopesWithGroups`, and `ResolveConfigSource` treats group scopes as user scopes in the same ordered list: `ConfigSource.UserDirs` is generic user, group scopes outer to inner, per-slug user, and `ProjectDir` is the project dir. `ConfigSource` carries the scope kind for every user dir in `UserDirKinds []configpaths.ScopeKind` and `PrimaryUserDirKinds` (parallel to `UserDirs`/`PrimaryUserDirs` in the same order), so provenance labels derive from the carried kind, never by parsing paths. The primary/legacy-namespace selection considers all of them in one global decision. `configmerge.BuildMergedOverriding` / `ScanMirror` take the same ordered dir list, so generic, group (outer to inner), per-slug, and project snippets/mirrors merge with later scopes overriding earlier ones and the project dir last; `noLauncherConfigDir` sees group scopes as existing agent config, and `suggestedSnippetDir` remains the generic user dir.

#### Agent config namespace selection

The primary/legacy-namespace choice is one global decision across generic user, all group scopes (outer to inner), per-slug user, and project: the primary dir (`opencode2`) wins when it exists in **any** of them; otherwise the first alias (`opencode`) that exists in any scope is used; the chosen namespace applies to every scope. The rule switches all scopes together because a partial fallback — some snippets from the primary namespace, some from an alias — is unsafe; a group or per-slug scope is one more equal participant in that single decision, not an independent chooser. The consequence, that a generic legacy dir is dropped when a group or per-slug primary dir exists, is intended (the user is migrating) and is surfaced by the existing fallback warning, which renders `group: "<path>"` for a group scope and `user: "<path>"` for user scopes.

### Slug threading

The scope list needs the effective config slug. It is resolved once at the CLI boundary as `effectiveConfigSlug(identity)` in `cmd/agents-sandbox` and threaded the same way `ResolvedAgent` is — resolved at the boundary and carried on `options.RunOptions` (see `specs/architecture/package-boundaries.md`).

- `viperconfig.Config` gains `ConfigSlug string` (`mapstructure:"-"`), set by `NewResolver` from its existing slug parameter. `NewResolverWithConfig` leaves it empty, so tests keep generic-only behavior unless they set it.
- `runoptions.Build` copies it to `RunOptions.ConfigSlug`.
- `prepare` passes it to the env/secret load and to `reprovision.LoadConfigFiles`.
- The `config agent` path passes `effectiveConfigSlug` to `reprovision.Describe`.
- `SlugHasUserInputs`/`EffectiveConfigSlug` live in `reprovision` (exported; the legacy slug list is passed in so the helper does not import `git`), called by the CLI boundary. They cannot live in `configpaths`: the predicate iterates the agent registry (`internal/agent`), and `internal/agent`'s tests import `configpaths`, so `configpaths` importing `agent` would create a test import cycle. They treat a per-slug dir as populated when it holds **any** per-slug user input — the launcher config file, an env/secret file, or an agent config dir — not only the config file. This keeps a secrets-only per-slug dir from being skipped during bare-root legacy-slug selection, which would silently reintroduce the underlying failure.

#### Bare-root fallback

A bare root's pre-split per-slug config dir is never renamed, so the CLI boundary's `effectiveConfigSlug` resolves it once and the run threads that slug through `options.RunOptions.ConfigSlug`. No later stage recomputes it.

### Blast radius

- `configpaths` — new scope types/functions; remove all six env/secret file accessors (`UserEnvFile`, `UserEnvSecretFile`, `UserEnvSecretYAMLFile`, `ProjectEnvFile`, `ProjectEnvSecretFile`, `ProjectEnvSecretYAMLFile`) from the interface, since `envsecret` is their only production caller and scopes now carry every join; update `testmock.go`, the fail-fast mock, `image/render_test.go`'s `projectDockerfilePaths`, and the path tests.
- `envsecret`, `homeconfig`, `configmerge`, `reprovision` — signatures take ordered dirs; test call sites updated.
- `viperconfig` — `ConfigSlug`, `ConfigLayers` derived from scopes, home layers from scopes.
- `options`, `runoptions`, `prepare`, `cmd` — carry and consume the slug.

Non-impact: env/secret fingerprints derive from loaded values, so absent per-slug files leave them unchanged; `home:` and agent config changes already apply on the next startup / daemon restart (no new recreate path); the project trust projection is unchanged (it reads the project scope alone).

`config harden` consumes `ConfigScopes` (through `analyser.ConfigFacts.Scopes`) for its per-scope findings. The tiered
`config wizard` never landed (it was described by `specs/onboarding/onboarding.md`, now retired with the declaration
model), so no scope inspection is added for it.

## Credentials in agent config

A literal credential in an agent config file of any scope is not a supported setup. The launcher authors none
there — import and the learned save replace or refuse what they recognize — and the docs never suggest one.
`config provision --target` copies the user's own files as they are to the destination the user names.
