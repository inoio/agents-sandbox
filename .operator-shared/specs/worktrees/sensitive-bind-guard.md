---
description: 'Contract for confirming before run/shell binds a sensitive host directory at /workspace: protected paths, workspace.on-sensitive-bind, prompt, remembering.'
read_if: 'Changing /workspace bind safety, workspaceguard.Assess/Ensure/Remember, workspace.on-sensitive-bind, the run/shell preflight guard, or a start that unexpectedly prompts/refuses.'
---

# Sensitive host-bind guard

`run` and `shell` bind the host directory chosen by `git.ResolveIdentity` at `/workspace` read-write. Before any
side effect, the launcher checks whether that bind source, or an outside worktree's automatically mounted shared git
dir, overlaps a protected host path. A match is confirmed interactively, default no.

## Where it runs

`runRootPreflight` (`cmd/agents-sandbox`) runs the guard after `gateProjectConfig`, `NewResolver`, and
`applyCLISettings`, and before `validateExplicitSetup`, MSB runtime preparation, and image-cache refresh. It applies
only to commands that bind `/workspace`: the implied root `run`, `run`, `shell`, and their `sandbox run`/`sandbox shell`
aliases. Other commands are untouched.

Because the key is read after the project-config trust gate, an unapproved project layer contributes no `allow` and
asks for its own approval first.

The preflight assessment's bind root and outside-worktree shared git dir are carried into preparation. When the
resolve-identity stage re-resolves the checkout after runtime preparation, a bind root or shared git dir that differs
from the assessed value is refused before any VM is created, so a `.git` edit during startup cannot mount an unassessed
host path.

## Config key

`workspace.on-sensitive-bind` accepts `ask` (default), `allow`, or `deny`; it is env-settable as
`AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND` and has no CLI flag. Invalid values fail config validation naming the key.

- `ask`: interactive runs show the confirmation; non-interactive runs and any run with `--yes` (which clears
  interactivity) refuse with `ErrConfirmationRequired`, naming the matched paths, the key, and the remedies (run
  interactively, change directory to a project, or set `allow`).
- `allow`: proceed without the dialog and print one info line naming the key, its value, the bind root, and matched
  paths.
- `deny`: refuse whenever matched, naming the key and matched paths, without prompting.
- `--dry-run` (`runoptions.ResolveMode(cmd).Previews()`) reports the matched paths as a warning and returns without
  prompting or applying `allow`/`deny`; no bind is created. `--dry-run-vm` obeys the policy.

## Confirmation and remembering

The prompt lists the resolved bind root, any outside-worktree shared git dir, and each matched path with its reason,
all escaped for the terminal, and warns that the agent can read and modify those files and may send their contents to
the model and external networks. Choices are `y` Continue / `n` Quit, default `n`; a non-`y` answer returns an error
wrapping `termio.ErrCancelled`. The prompt uses `Select`, not `Confirm`, so assume-yes cannot approve it.

After Continue, `ask` offers (default no) to remember `allow` in the user config layer that supplies `ask`. Writing
follows the configurable-dialog rules: it never rewrites a project config that owns the key, an environment variable
that would override the write refuses it, and previews offer nothing. `deny` is set directly in config or env, not
offered by the prompt. Configured answers follow the same contract: an applied answer is visible on every run.

## Protected-path predicate

All paths are absolute, cleaned, and resolved component by component: existing symlinks are followed, a dangling symlink
resolves to its missing target while retaining the target tail, and a missing candidate keeps its unresolved tail on the
longest existing parent's physical path. Existing components compare by filesystem identity (so a case-insensitive
volume matches `.SSH` to `.ssh`), while unresolved components compare lexically. `BindRoot` is resolved by
`git.ResolveIdentity`. Three relations:

- **Broad root** — matches when the bind root equals or contains the path: `$HOME`, `/`, `os.TempDir()`/`TMPDIR`,
  `/tmp`, `/var/tmp`. Projects beneath them are normal.
- **Sensitive directory** — matches on any overlap (bind root inside it or containing it): the launcher's
  `UserConfigDir`, `UserDataDir`, `UserStateDir`, `UserCacheDir`, and `MSBHome`; the XDG base directories (parents of
  those user dirs; a base that contains `$HOME` is skipped because the home rule already covers it and protecting it
  would reject every project under home); `$XDG_RUNTIME_DIR`, `GNUPGHOME`, `DOCKER_CONFIG`, `AZURE_CONFIG_DIR`;
  `$HOME/.ssh`, `.gnupg`, `.aws`, `.kube`, `.docker`, `.password-store`; `$HOME/Library` on darwin.
- **Sensitive file/socket** — matches when the path lies inside the bind root: `SSH_AUTH_SOCK`; a `unix://` `DOCKER_HOST`
  path (other schemes ignored); every non-empty `KUBECONFIG` list entry; `AWS_SHARED_CREDENTIALS_FILE`,
  `AWS_CONFIG_FILE`, `AWS_WEB_IDENTITY_TOKEN_FILE`, `GOOGLE_APPLICATION_CREDENTIALS`, `GIT_CONFIG_GLOBAL`. Paths are
  protected whether or not the file exists.

Sources are deduplicated by resolved path, keeping the first (broad roots precede sensitive directories). A
`UserHomeDir` failure omits the home-derived entries only; launcher, XDG, and env paths still apply. Credential
directories are a curated list, not an exhaustive classification. There is no content scanning, recursive socket
scan, or mount-point detection.

When `BindRoot` is a non-repo directory (`CheckoutRoot` empty) and `git.HasCheckoutChild` finds an immediate child with
a `.git` entry or a bare git-dir marker, a "contains other checkouts" finding is added: sibling checkouts, their
`.env`/CI secrets, and writable corruption are exposed. `HasCheckoutChild` resolves symlinked children and excludes
targets outside the bind root, matching in-root targets by filesystem identity as well. One level only.

For an outside worktree (`OutsideWorktree`, `SharedGitDir` non-empty), the resolved shared git dir is checked against
the same table with the bind root replaced by that mount source. A git dir merely under `$HOME` is normal; overlap
with a sensitive path adds a finding prefixed as the outside-worktree shared git dir. The check is conservative even
when `withSharedGitDirMount` would later skip the mount (relative recorded path or configured-target collision).

## Non-goals

- Not a sandbox-escape fix; explicit `mounts:` and `home:` remain governed by config and project-config trust.
- No content scanning, no recursive socket scan, no mount-point/volume detection, no Windows support.
