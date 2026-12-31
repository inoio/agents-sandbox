---
description: 'Design for confirming before a run binds a sensitive host directory at /workspace (#1326): prompt behavior, protected paths, config key, and shared-git-dir check.'
read_if: '1326; `workspace.on-sensitive-bind`; a confirmation for launching from `$HOME`, XDG/launcher dirs, credential or socket paths, or an outside worktree shared git dir.'
---

# Confirm before binding a sensitive host directory at `/workspace` (#1326)

## Intent

`run` and `shell` bind the directory returned by `git.ResolveIdentity` (`BindRoot`) at `/workspace` read-write. A launch
from a non-repo `$HOME` binds the whole home directory: the untrusted agent can read, modify, and send anything under it.
The same exposure happens for an ancestor of home, the launcher's own config/state/secret directories, other apps'
credential directories, and the extra `SharedGitDir` mount an outside worktree gets. Warn and ask before any side
effect; default to no.

## Goals

- Before a workspace-binding command has any side effect, detect when the `/workspace` bind source or an automatically
  mounted outside-worktree shared git dir overlaps a sensitive host path.
- One interactive confirmation listing the resolved bind root and every matched path/reason, default **no**. Declining
  aborts before side effects.
- Non-interactive runs refuse with an actionable error. `--yes` does not approve. A config key can preselect `allow` or
  `deny`.
- `--dry-run` warns without prompting or refusing; it mounts nothing.

## Non-goals

- Not a sandbox-escape fix. Explicit `mounts:` and `home:` stay governed by config and project-config trust.
- No content scanning for secrets, no recursive socket scan, no mount-point/volume detection.
- No Windows support (targets are Linux and macOS).
- No CLI flag in v1; the config key and env var cover persistent choices.

## Approaches

| Approach | Trade-off | Verdict |
|---|---|---|
| Confirm, default no | Allows a deliberate home launch; one prompt only when matched; non-interactive fails closed | **Chosen** |
| Hard refusal | Simplest and strongest; makes deliberate launches impossible | Rejected |
| Warning only | Cheap; a missed warning still leaks everything | Rejected |

The interactive pattern follows the project-config trust gate: check `IsInteractive`, ask through `Select` so `--yes`
cannot answer, refuse non-interactively. The persistent-answer behavior follows `specs/configuration/dialog-answers.md`.

## Behavior

### Where it runs

In `runRootPreflight` (`cmd/agents-sandbox/commands.go`), after identity resolution and `gateProjectConfig` plus
`NewResolver`/`applyCLISettings` (so the config key is resolved), and before `validateExplicitSetup`, MSB runtime
preparation, and image-cache refresh. It applies only to commands that bind `/workspace`: the implied root `run`, `run`,
`shell`, and their `sandbox run`/`sandbox shell` aliases. Other commands are untouched.

Because the config key is read after `gateProjectConfig`, an unapproved `.agents-sandbox` still asks its own trust
approval first; an unapproved project layer contributes no `allow`. That ordering is accepted: the project trust prompt
is itself a human gate.

Previews (`runoptions.ResolveMode(cmd).Previews()`, i.e. `--dry-run`) report the matched risks as warnings and return
without prompting or using `allow`/`deny`. `--dry-run-vm` is not a preview here: it prompts/refuses like a real run.

### Config key

`workspace.on-sensitive-bind`: `ask | allow | deny`, default `ask`. Ordinary launcher key, so it is file- and
env-settable (`AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND`); validated against those values. No CLI flag.

- `ask` (default): `--dry-run` warns only; interactive runs show the confirmation; non-interactive runs, including
  `--yes` and `--serve-only`, refuse with `workspace.on-sensitive-bind=ask` and the matched paths as the remedy context.
  Answers default to no.
- `allow`: proceed without the dialog and print one info line naming the key, its value, and the matched paths.
- `deny`: always refuse when matched, naming the key and matched paths; no prompt.

Under `ask`, after the user chooses Continue (not Quit/interrupt), follow the dialog-answers contract: offer (default
no) to remember `allow` in the user config layer that supplies `ask`. Use the existing remembering machinery; never
rewrite a project config that sets the key, refuse when an env var overrides the write, and skip the offer under
previews. The remembered answer is printed on subsequent runs as any configured answer. `deny` is set directly in
config or env, not offered by the prompt.

The key is subject to normal layered config. Setting `allow` in a project config is effective only after that project
layer is trusted; setting it in user config or the env var is the user's personal override.

### Prompt

One prompt, no matter how many paths match. It shows:

- the resolved `BindRoot` and that it is mounted read-write at `/workspace`;
- each matched path with a short reason (home directory, launcher state/config, credential directory, secret/socket,
  temporary directory, contains other checkouts, outside-worktree shared git dir, ...), terminal-escaped;
- that the agent can read and modify those files and may send their contents to the model and external networks.

Choices follow `Select`: `y` Continue (described as exposing the listed host paths) and `n` Quit (default), with
`n` returning a cancellation wrapping `termio.ErrCancelled` before any side effect.

Non-interactive refusal error names the matched paths and suggests running interactively, changing directory to a
project, or setting `workspace.on-sensitive-bind=allow` (or `deny` to refuse consistently). It must not leak anything
beyond paths already resolvable by the user.

## Sensitive-path predicate

All paths are made absolute, cleaned, and symlink-resolved (resolve the longest existing prefix when a candidate does
not exist; `/var/run` vs `/run` and macOS `/tmp` vs `/private/tmp` must match). `BindRoot` is already resolved by
`git.ResolveIdentity`.

Three relations:

- **Broad root** — prompt only when `BindRoot` equals or contains the path (`within(path, BindRoot)`). Descendants are
  normal projects.
- **Sensitive directory** — prompt on any overlap: equal, `BindRoot` inside it, or it inside `BindRoot`.
- **Sensitive file/socket** — prompt only when the path is inside `BindRoot` (a bind root cannot be inside a file).

### Protected paths

Inputs come through `configpaths` where it exposes them; XDG base dirs are the parents of the tool's user config/data/
state/cache dirs (so `$XDG_CONFIG_HOME` and the fallback `~/.config` are both covered), and env-derived paths use a
small injectable environment lookup. If `UserHomeDir` fails, omit the home-derived entries rather than failing the run;
the env and XDG-derived entries still apply.

| Path | Relation | Risk summary |
|---|---|---|
| `$HOME` | broad root | Whole home, including default XDG and launcher dirs; Critical impact, high accidental likelihood |
| `/` | broad root | Entire host tree; explicit even if home is unusual |
| `os.TempDir()` (`$TMPDIR`), `/tmp`, `/var/tmp` | broad root | Other processes' temp files and sockets; projects under them stay allowed |
| `UserConfigDir`, `UserDataDir`, `UserStateDir`, `UserCacheDir`, `MSBHome` | sensitive directory | Config/secret specs, launcher state and trust approvals, literal secret store under `msb/secrets/managed`; cross-run privilege escalation via forged trust state |
| XDG bases (parents of the four user dirs), `$XDG_RUNTIME_DIR` | sensitive directory | Other apps' tokens/keyrings/sockets and agent credential configs |
| `$HOME/.ssh`, `$HOME/.gnupg`, `$HOME/.aws`, `$HOME/.kube`, `$HOME/.docker`, `$HOME/.password-store` | sensitive directory | Private keys and cloud/registry credentials; writes enable hooks/keys persistence |
| `$HOME/Library` (darwin only) | sensitive directory | Keychains, Application Support tokens, cookies |
| `GNUPGHOME`, `DOCKER_CONFIG`, `AZURE_CONFIG_DIR` | sensitive directory (when set; defaults already sit under the home/credential entries) | Same stores at custom locations |
| `SSH_AUTH_SOCK` | sensitive file/socket | SSH agent socket; launching over its directory exposes it |
| `DOCKER_HOST` | sensitive file/socket only for a `unix://` URL; ignore `tcp://`/`ssh://`; unset means no extra entry (the default `/var/run/docker.sock` has no directories above it beyond the broad `/`) | Host Docker daemon if the mount transport forwards the socket |
| `KUBECONFIG` (`filepath.SplitList`, every file), `AWS_SHARED_CREDENTIALS_FILE`, `AWS_CONFIG_FILE`, `AWS_WEB_IDENTITY_TOKEN_FILE`, `GOOGLE_APPLICATION_CREDENTIALS`, `GIT_CONFIG_GLOBAL` | sensitive file/socket | Cloud/cluster/git credentials if their containing directory is the bind root |

Credential directories are a curated list, not an exhaustive classification; false negatives remain possible. Env paths
are protected whether or not the file exists (no stat race); a nonexistent socket entry is harmless.

### Checkout-parent heuristic

When `BindRoot` is a non-repo directory (identity has no `CheckoutRoot`), inspect its immediate children for a `.git`
entry or a recognized bare git-dir marker. If any child is a checkout, add a "contains other checkouts" risk: sibling
repos and their `.env`/CI secrets would be exposed, and writes could corrupt them. One level only, no recursion. A
normal project directory is itself a checkout and is unaffected.

### Outside-worktree shared git dir

When `identity.OutsideWorktree` and `identity.SharedGitDir` is non-empty, run `SharedGitDir` through the same
protected-path predicate, with `BindRoot` replaced by that mount source. Apply the broad-root relation to it as well,
so a git dir under `$HOME` is allowed just as a project under `$HOME` is; a shared git dir that overlaps a sensitive
directory or contains a sensitive path adds a risk named as the worktree's shared git dir. Check conservatively even
when `withSharedGitDirMount` would later skip the mount (relative recorded path or configured-target collision), since
mount configuration is not resolved at this point.

## Decisions and calls

- Confirm interactively, default no; no hard refusal by default (chosen over hard refusal and warning-only).
- Config key shape: `workspace.on-sensitive-bind: ask | allow | deny`, default `ask`, env var derived; remember offer
  under `ask` follows the existing dialog-answers contract.
- `--yes` does not approve the prompt; a non-interactive run must set `allow` explicitly to proceed automatically.
- `--dry-run` warns only; `--dry-run-vm` obeys the policy because it prepares for real.
- Include the curated protected-path set, env-named socket/secret paths, macOS `~/Library`, and the one-level
  sibling-checkout heuristic. Defer mount-point/volume detection and arbitrary content scanning.
- Check `SharedGitDir` with the same predicate but out of an abundance of caution; its normal home-located main
  repository does not prompt.

## Builder notes

- Suggested home: a leaf package (e.g. `internal/workspaceguard`) with a pure assessment function over `(identity,
  configpaths, env)` and a separate prompt/policy function taking a narrow `Logger`/`IsInteractive`/`Select` role;
  call it from `cmd`'s preflight. Keep the predicate table-driven and unit-testable; no new `configpaths.ConfigPaths`
  methods are required if XDG bases derive from the existing user-dir accessors.
- Config: add the nested `workspace` struct/field, validation values, resolver accessor, golden env-key test update, and
  docs/config-key catalog sync.
- Tests: predicate table (each relation, symlink resolution, missing home, env parsing including multi-entry
  `KUBECONFIG` and non-unix `DOCKER_HOST`), config validation, preflight CLI tests for interactive yes/no,
  non-interactive refusal, `--yes` ignored, `--dry-run` warning, `--dry-run-vm`, `allow` info line, `deny`, remember
  offer and project-config refusal, and the outside-worktree shared git dir case. Follow TDD.
- User docs: describe the confirmation and key where `/workspace` binding is documented, plus a changelog fragment.
