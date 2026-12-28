---
description: 'Slice 1 design: directory-group scope sharing env and secrets across projects under an ancestor directory; discovery, boundaries, trust, precedence, staging switch.'
read_if: 'Working on group-shared env/secrets (#1554), `ConfigScopesWithGroups`, `ScopeGroup` discovery, `WorkspaceRoot`, bare-checkout or trust-boundary rules for project groups.'
---

# Group-shared env and secrets

Status: design approved 2026-12-28. Slice 1 of 3 for issues #1554 (this), #1556 (shared project config), #1555 (group-aware audit/automation). Writable-mount trust consent is separate in #1552.

## Why

A user keeps related projects under a directory group:

```text
~/projects/
  group/
    .agents-sandbox/env.secret.yaml    # shared GITHUB_TOKEN
    g1proj1/
    g1proj2/
  othergroup/
    g2proj1/                           # does not receive it
```

Setting a secret once for `group/` must apply to `g1proj1` and `g1proj2`, not to `othergroup/g2proj1` and not to every host project. Today scopes are generic user, per-repo-slug user, and project; none is a directory group.

## Foundation contract (owned by this slice)

- **Group root:** a directory strictly inside canonical host `$HOME` (not `$HOME` itself) that is neither a git checkout/worktree root nor inside one, containing an existing `.agents-sandbox/` directory. Candidates with a `.git` entry or bare git-dir marker at/above them (up to home) are excluded, including subdirectories of an outer repo. Symlink-resolved `.agents-sandbox` must stay inside home and outside the workspace root.
- **Anchor:** walk ancestors of `Identity.BindRoot` (`git.Identity`), not CWD: checkout root, bare root, outside-worktree root, or resolved CWD for non-repo. Bare checkout launched from any worktree uses the bare root, so a group above the bare root applies and the bare root's own gated `.agents-sandbox` is never a group. Outside worktrees inherit only groups above their own location.
- **Order:** generic user < group scopes outer→inner < per-slug user (omitted for empty slug) < project. `WithoutProjectLayer` keeps group scopes. Nested groups layer outer→inner.
- **Trust:** group scopes are trusted host-side user-layer config, never in `projecttrust.Compute` or `RootState.project_trust`, and never approval-gated. `projectguard` guards only the project layer; group reads pass through. A read-write mount of an ancestor directory can make group config guest-writable; writable-mount trust consent is #1552, not this design.
- **Single authority:** `configpaths` owns discovery, boundaries, ordering, and paths (leaf package, no internal imports). The real resolver obtains the workspace root through an injected `WorkspaceRootLocator`; composition installs `git.BindRoot`. Mock/fail-fast paths implement the seam; default without locator is canonical CWD.
- **Staging switch:** `configpaths.ConfigScopesWithGroups(paths, slug)` includes group scopes; existing `ConfigScopes` stays group-free until later slices switch remaining readers. Slice 3 removes the split and makes `ConfigScopes` include groups.

## Slice 1 inputs

Only `envsecret` consumes group scopes:

- `env`, `env.secret`, `env.secret.yaml` load in scope order; all legacy entries first across scopes, then all YAML entries across scopes (a YAML entry beats a legacy entry for the same key even from a lower scope). A later scope wins within a tier.
- Malformed group `env.secret.yaml` fails validation with the file named and no file content; missing/oversized/refused files behave as today.
- `allow_any_host_dangerous` warning copy mentions group scopes as report-only alongside generic.
- Group env/secret values flow into the existing fingerprint/recreate path; no substitution/host/header semantics change.
- Secrets stay `$MSB_<NAME>` placeholders in the VM, values host-side, host-filtered by the existing proxy path.

Other readers (launcher config, agent config, home/hooks, config harden/learn/seed, `config paths`) do not see group scopes in this slice.

## Non-goals and anti-goals

- No launcher/agent/home config from groups until #1556.
- No automatic writes to group files, no group Dockerfile, no group approval state.
- No groups outside `$HOME`, no explicit registration, no marker file, no glob membership.
- No group scope for warnings about mounts here (#1552 covers all writable mounts).

## Acceptance

- Group env/secret applies only under that group, is overridden per-slug/project, and obeys unchanged YAML/legacy tiering.
- Boundary tests cover outside home, `$HOME` itself, git checkout roots and subtrees, symlink into workspace/home escape, nested order, bare checkout worktree launch, outside worktree, and unapproved-project-layer retention.
- `envsecret` validation error and warning tests pass; existing suites unaffected because non-env readers still use `ConfigScopes` without groups.
- Docs/spec updates for this slice: `docs/configuration/secrets.md` and folded config-scopes contract when implemented.
