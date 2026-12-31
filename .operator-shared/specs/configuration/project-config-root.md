---
description: 'Contract for where a bare checkout''s project config (`.agents-sandbox`) is read from: the bare root next to `.git`, selected by `core.bare`, with every project accessor routed through one base-dir resolver. Non-bare and non-repo behavior is unchanged; a bare checkout''s worktree-level `.agents-sandbox` is ignored with a warning; the bare-worktrees recipe is marked beta.'
read_if: 'The bare-layout project-config root, the `core.bare` discriminator, the project config base-dir resolver, or the bare-worktrees recipe/Beta marking.'
---

# Bare checkout project config root

Related: [worktree-layout.md](../worktrees/worktree-layout.md) (the `/workspace` bind rule this builds on; supersedes its "project config unchanged" implication) and [checkout-identity.md](../identity/checkout-identity.md) (the checkout-scoped identity that extends the same `configpaths` seam).

## Problem

In the bare layout the checkout root is bound at `/workspace` and the project's `.agents-sandbox` lives at the
bare root next to `.git`, while the documented recipe launches from a worktree (`<bare>/IDE`). Resolving project
config from `$PWD` misses `<bare>/.agents-sandbox` for every project config file and source.

## Decision

Split on the repository's `core.bare`:

- **bare checkout** (worktree inside the bare root) → project config is `<bare root>/.agents-sandbox` only;
- **non-bare checkout, and subdirectories of it** → unchanged, `$PWD/.agents-sandbox`;
- **not in a repository** → unchanged, `$PWD/.agents-sandbox`;
- **outside worktree** (bare or not; discouraged, and not possible in the documented bare layout) → unchanged,
  the worktree's own `$PWD/.agents-sandbox`. Do not reach across the tree. Launching from one is refused
  ([worktree-layout.md](../worktrees/worktree-layout.md)); non-launch config commands keep reading this root as a
  deprecated compatibility path (eligible removal in 0.10.0).

No ancestor walk and no multi-directory layering in this change. A `.agents-sandbox` inside the launched worktree
of a bare checkout is **ignored** — the one intended behavior change. Because it is silent otherwise, warn when
such a directory exists and add a CHANGELOG (Unreleased) line. This deliberately reverses "the worktree's copy
wins" for the bare layout only.

Slugs, VM/volume/state names, home-volume resolution and the runner-image tag do not move. In the bare layout the
bare root is the bind root, so the config lands at `/workspace/.agents-sandbox` and stays visible to the agent.

## The resolver (contract)

One project-config **base dir** replaces the implicit `$PWD`:

- It is derived by one function from the CWD and must agree across every entry point that reads project config
  (`run`, `shell`, `build`/`dockerfile`, the `volume …` ops, `config …`) — the consistency lesson #144 paid for,
  where `/tmp` vs `/private/tmp` must not change the answer.
- Every project accessor resolves against it: `ProjectConfigDir`, `ProjectConfigDirAbs`, `ProjectDockerfile`,
  `ProjectEnvFile`, `ProjectEnvSecretFile`, and `ProjectEnvSecretYAMLFile`. Standing consumers (homeconfig home sources and
  hooks, `reprovision.ResolveConfigSource`, `envsecret.LoadEnvAndSecrets`, `viperconfig.mergeDir`,
  `image.readProjectDockerfile`) follow without their own special case. A partial routing — some accessors fixed,
  some not — is worse than no fix.
- It is pure: it resolves paths and inspects files, and never creates a directory.

Implementation facts that shape the resolver:

- The discriminator is `core.bare`, read with go-git (`config.ReadConfig` → `cfg.Core.IsBare`), the same route
  `internal/git/git.go`'s `originURL` uses. It comes from the common git dir's `config` and, when
  `extensions.worktreeConfig` is enabled, from that git dir's `config.worktree` too — git moves `core.bare` there
  once the extension is set (a sparse worktree does), so the shared `config` alone would read a bare repo as
  non-bare (see `internal/git/isBare`). No host `git` binary. `internal/git` imports no internal package, so it
  stays a leaf the locator can live in without a cycle.
- `git.BareCheckoutRoots` reports the bare root and the worktree root when cwd lies in a bare checkout whose
  worktrees live inside it; it wraps `ResolveIdentity`, so the base dir is `<bare root>/.agents-sandbox` when
  `core.bare` and the worktree is inside it. A bare root and a main checkout root both look like `Dir(.git)`,
  which is exactly why `core.bare` (via `ResolveIdentity`) decides.
- `ProjectConfigDir()` is deliberately **relative** today while `ProjectConfigDirAbs()` is absolute; a bare base
  is an absolute bare root. The representation is settled below.

### Resolver ownership and representation

- The real `configpaths` implementation resolves the base **lazily on each project accessor call**, so CLI
  commands, direct library callers, and tests all see the same answer. It asks an injected locator —
  `configpaths.UseBareCheckoutLocator`, installed in `cmd/agents-sandbox/main.go` with `git.BareCheckoutRoots`,
  which wraps `ResolveIdentity` and reports the checkout root and worktree root — and memoizes the result per CWD
  (`bareCheckoutCache`), since a checkout's layout does not change while the launcher runs. The dependency is
  inverted this way, so `configpaths` does not import `internal/git` and `internal/git` stays a leaf. The mock
  seam keeps its current fixed-dir shape and does not consult git.
- Non-bare and non-repo keep today's behavior exactly: the relative `projectConfigDir` constant, resolved against
  the **logical** CWD at call time, no `EvalSymlinks` (an unreadable CWD degrades to the relative constant, as
  `ProjectConfigDirAbs` already did). Every string those accessors return today is unchanged, so
  existing unit tests hold.
- Bare: the locator derives the layout from the **symlink-resolved** CWD (as the bind root is) and the base is the
  absolute `<bare root>/.agents-sandbox`, so it equals the bind root. Only this branch pays `EvalSymlinks`.
- "Byte-identical resolution to today" constrains the resolved file/dir for non-bare, not the returned
  representation, which stays as above.

### The ignored-worktree warning

The resolver stays pure: it exposes the ignored directory as a fact through
`configpaths.ConfigPaths.IgnoredWorktreeConfigDir`, empty when there is no ignored copy. The fact is the **worktree root**'s
`.agents-sandbox` reported by the locator (exposed for this), not one derived from the CWD — so a launch from any
subdirectory of the worktree still detects the copy the bare root replaces, which a CWD-derived check missed. A `.agents-sandbox` at a deeper subdirectory is not inspected; that is the
deferred layering extension's job. When the CWD is the bare root itself the worktree root *is* the bare root, so the
ignored path equals the base: that is the directory being read, not an ignored copy — no warning (guard:
`ignored == base`). One `termio`-facing helper, `image.WarnIgnoredProjectConfig`, warns from the image path
every VM-bound command passes through — `image.EnsureImage` (called by `PrepareSandbox`, `run`/`shell` and the `volume …`
ops), `image.Build` (`image build`), and `build dockerfile` — not from `PersistentPreRunE`. `config`, `doctor`, `list`,
`version`, `prune` and `df` stay quiet, and each such command reaches exactly one call site, so the warning cannot repeat
within a run without a process-global guard.

### Test seam

`WithMockConfigPaths` fixes the project dir and cannot express a bare base, so the four-row resolution is
unit-tested in `configpaths` against a real temp bare repo (`t.Chdir`); the CLI acceptance for `build dockerfile`
and `run` uses real config paths (XDG pinned for isolation) for the bare case. The real-resolver opt-in,
`WithRealConfigPaths`, pins the CWD to a temp dir (see [test-isolation.md](../testing/test-isolation.md)), so a project-path
accessor test that does not chdir cannot inherit the checkout layout the suite runs in; the bare cases chdir into
their own fixture after opting in.

## Docs and the beta recipe

- `docs/recipes/bare-worktrees.md` is updated for this behavior (project config at the bare root; a worktree's
  `.agents-sandbox` is ignored with a warning) and **marked beta**, since the layout and its config rules are
  still moving. There is no callout system in the site; use a leading blockquote notice (e.g.
  `> **Beta** — the bare-checkout layout and its configuration rules may still change.`).
- `.agents/skills/bare-worktrees/SKILL.md` is a 1:1 content copy of the recipe (required by
  [worktree-layout.md](../worktrees/worktree-layout.md)) and must carry the same Beta notice.
- Keep in sync: `configuration/launcher.md` (the `.agents-sandbox/<file>` table and "project directory"
  wording), `commands.md` (`build`/`dockerfile`, `.agents-sandbox/Dockerfile`), `how-it-works.md`,
  `sandboxes.md`, and the CHANGELOG Unreleased section.

## Non-goals

- No layering/overlay of multiple `.agents-sandbox` directories, and no ancestor walk.
- No change to non-bare checkouts, including the existing subdirectory behavior.
- No new slugs, state, or migration; no change to `--worktree`.
- No bare-layout support for outside worktrees; such a worktree keeps its configuration behavior for non-launch
  commands as a deprecated compatibility path (eligible removal in 0.10.0) and is refused at launch
  ([worktree-layout.md](../worktrees/worktree-layout.md)).

## Anti-goals

- Silently changing what a non-bare project builds.
- Fixing some project artifacts and not others.
- Making the base dir depend on which entry point ran.

