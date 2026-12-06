# Guest login shell: run the resolved shell, remembered per image

## Intent

`docs/runner-image.md` promises a custom base only needs a POSIX shell, but the
launcher hardcodes `/bin/bash` for the agent attach (`session/run.go`) and the
volume-edit attach (`volume/operations.go`). A base providing only `sh` passes
the build and fails at attach. This is Phase 2 of #263.

## Goals

- `run`, `shell`, and the volume-edit session use the `dev` account's login
  shell recorded in `/etc/passwd`, not `/bin/bash`.
- A base with a POSIX `sh` and no `bash` supports `run --worktree` and the
  shell/volume-edit sessions.
- The resolved shell is remembered per runner-image digest, so an unchanged
  image is not re-probed on every attach (the shape of #1021's recorded agent
  version).
- `-l`/`-lc` behavior and the `AGENTS_SANDBOX_IMAGE_PATH` login-shell PATH merge
  stay unchanged.

## Non-goals

- Removing `run`'s shell entirely (argv attach). That stays open decision 4 in
  #263; it loses `~/.profile` sourcing and cannot be verified without a real VM.
- Curl, coreutils, and the remaining floor (Phases 1 and 3).
- Changing the `AttachRunner` profile API or deleting `shellQuote`.

## Decisions

- **Runtime source of truth: `/etc/passwd`.** The launcher reads it through the
  sandbox filesystem API, so no guest tool (`getent`, `cat`) is required and a
  base-provided `dev` user is covered. Read errors, a missing user, or an empty
  or non-absolute shell fall back to `/bin/sh` with a verbose message.
- **One shell, the `dev` account's.** It is used for every attach user,
  including `--root`; root may execute the same binary, and resolving root's
  own entry would fail on bases whose root shell is `nologin`. The `dev`
  account's shell must be POSIX per the existing custom-base contract.
- **Remembered per image digest in `HomeState`.** A new `login_shell` section
  stores `{image_digest, shell}`. A recorded shell is reused only when its
  digest equals the run's image digest; a different image resolves again and
  replaces it. The digest is stored beside the shell rather than read from
  `HomeState.image_digest`, because prepare updates that field on an image
  change without touching the shell.
- **Owner package.** A new leaf `internal/sandbox/loginshell` owns the
  `/etc/passwd` parse, the cache read/write, and the fallback; `state` owns only
  the wire type and field. This follows the feature-owned-section registry.
- **Lazy resolution.** `loginshell.Ensure` runs in the attach path: it returns
  the recorded shell on a hit, otherwise resolves and records it. A miss costs
  one filesystem read; later attaches and boots cost one state read. Serve-only
  runs never resolve.

## Shape

- `internal/sandbox/state`: `HomeState.LoginShell *LoginShellState`
  (`login_shell.image_digest`, `login_shell.shell`); bump `HomeStateSchema`
  5 → 6 and pin the new field set.
- `internal/sandbox/loginshell`: `Resolve` (parse), `Ensure` (read-or-resolve-and-record).
- `internal/sandbox/prepare.Session`: expose the prepared image digest.
- `session.Run`/`Shell` thread the digest into `runGuardedAttach`, which resolves
  the shell and passes it to `AttachWith`; `volume.editVolumesInteractively`
  does the same against its throwaway sandbox.
- Docs: `docs/runner-image.md`, `docs/configuration/launcher.md`; the
  `specs/runner-image/login-shell-path.md` and
  `specs/state/state-model.md` contracts; changelog fragment.

## Testing

- `loginshell`: `/etc/passwd` parse (found, root/dev, missing user, empty shell,
  relative shell, read error), cache hit skips the read, cache miss resolves and
  records, a changed digest re-resolves, a missing state file still returns the
  shell.
- `state`: schema pin for the new fields.
- `session`: attach uses the recorded/resolved shell instead of `/bin/bash`
  (mock captures `AttachCmd`), and falls back to `/bin/sh` when the FS read
  fails.
- `volume`: the edit attach uses the resolved shell.

## Open call for correction

Using the `dev` shell for `--root` rather than root's own passwd entry. If root
should resolve separately, it becomes a second cached entry and a `nologin`
check.
