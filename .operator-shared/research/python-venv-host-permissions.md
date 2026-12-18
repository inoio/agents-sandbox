---
description: 'Host `uv run` EACCES on a guest-created `/workspace/.venv/bin/python3`: Linux strict file-backed symlinks, why `host-permissions=mirror` cannot fix them, and host/uv/launcher mitigations.'
read_if: 'Triaging a host `uv` or Python venv `Permission denied (os error 13)` under a bind-mounted `/workspace`; deciding whether recreating the VM with `host_permissions=mirror`, a host `chmod`, or uv copy/relocatable options fixes it; changing `/workspace` mount defaults or `PlanReconfig`.'
---

# Guest-created Python venv unreadable on the host: file-backed symlinks

Research note, compiled 18 Dec 2026. Sources: microsandbox runtime source at the pinned tag v0.8.5
(`go.mod`: `github.com/superradcompany/microsandbox/sdk/go v0.8.5`), the uv repository at commit
`627afeb5eecd8c29e0d4c81d697014082ba62d51` (2026-12-17), the Python venv docs and PEP 405, man7
`execve(2)`, and the upstream issues linked below. No VM was executed for this note; the mechanism is
read from the shipped source and confirmed by uv's exact error path.

## Verdict

The reported failure is uv's `Error::PermissionDenied` from spawning
`/…/.venv/bin/python3` with `-I -B -c …`. On a Linux host, a symlink created inside the guest on a
microsandbox bind mount with the launcher's default `stat_virtualization=strict` is stored as a
**file-backed symlink**: a regular file whose content is the target path and whose mode is `0o600`
(or narrower under an unusual host umask) with no execute bit. The host `uv` process owns that file,
so reading and `stat` work, but `execve(2)` returns `EACCES` because no execute permission is set. uv maps `io::ErrorKind::PermissionDenied` to
exactly `Failed to query Python interpreter at <path>` / `Caused by: Permission denied (os error 13)`.

This is independent of `host_permissions=private` versus `host_permissions=mirror`: microsandbox's
`mirror` policy applies only to regular files and directories, and the Linux strict symlink path is
created at `0o600` without a mirror `fchmod`. **Recreating the VM so `/workspace` picks up `mirror`
does not fix a guest-created venv's interpreter symlinks.**

Existing VMs created before the launcher switched `/workspace` to `mirror` have an additional
problem for ordinary files (`0o600` files / `0o700` directories on the host, so console scripts also
lack the execute bit), but that is a separate, partial effect and cannot repair the symlink entries.
Even if permissions or symlink types were repaired, a guest-created venv is not directly portable to
the host: its interpreter link targets the guest base Python, its console-script shebangs contain
guest absolute paths (`/workspace/...`), and `pyvenv.cfg` records the guest base prefix.

## The failure path

### uv spawns the venv interpreter

- `PythonEnvironment::from_root` accepts the interpreter when it is a symlink *or a regular file*
  (`if !(executable.is_symlink() || executable.is_file())` in
  `crates/uv-python-interpreter/src/environment.rs`), so a file-backed symlink passes discovery, then
  calls `Interpreter::query`.
- `virtualenv_python_executable` prefers `.venv/bin/python` and falls back to `.venv/bin/python3`
  (`crates/uv-python-interpreter/src/virtualenv.rs`). The reported `python3` path is whichever alias
  the user's uv resolution reached; uv creates `python`, `python3`, and `python3.X` as symlinks, and
  all have the same failure.
- `InterpreterInfo::query` runs `Command::new(interpreter).arg("-I").arg("-B").arg("-c")…`
  (`crates/uv-python-interpreter/src/interpreter.rs`). A spawn error with
  `io::ErrorKind::PermissionDenied` becomes `Error::PermissionDenied`, whose display is
  `Failed to query Python interpreter at \`{path}\`` and whose source is the OS error
  (`interpreter.rs`, `Error` variant and the `command.output().map_err` match).
- Linux `execve(2)` returns `EACCES` when "execute permission is denied for the file" (also on a
  `noexec` filesystem, a non-regular file, or denied path search; man7 `execve(2)` Errors). `EACCES`
  on a regular file containing the interpreter target is therefore the predicted error.

If the host path were a *real* symlink to a missing guest path, uv's `query_cached` sees
`NotFound` and `symlink_metadata().is_symlink()`, returning `BrokenLink` ("Broken symlink at …, was
the underlying Python interpreter removed?") rather than `PermissionDenied`.

### microsandbox strict mounts create file-backed symlinks on Linux

In `crates/filesystem/lib/backends/passthroughfs/unix/create_ops.rs`:

- `do_create` and `do_mkdir` under `xattr_enabled()` create host inodes with `0o600` / `0o700`
  respectively; with `host_permissions=private` they stay there (the guest mode lives in
  `user.msb.override_stat`), and with `mirror` they are widened by `fchmod_with_owner_floor` to the
  guest's ordinary `rwx` bits with an owner-access floor. `mirror_eligible_type` in
  `host_mode.rs` admits only `MODE_REG` and `MODE_DIR`; its comment says symlinks and special types
  are excluded because they live in the overlay.
- `do_symlink` on Linux under `strict_enabled()` (`stat_virtualization=strict`, the launcher's
  mounted default) opens a **regular file** with `O_CREAT | O_EXCL | O_WRONLY` and mode
  `S_IRUSR | S_IWUSR` (`0o600`), writes the link target bytes into it, and records
  `MODE_LNK | 0o777` in the `user.msb.override_stat` xattr. The source comment states the result:
  "Host tools see a regular file with the target path as bytes — that is the cost of uniform
  metadata virtualization." No `fchmod` or mirror widening runs on this path.
- `do_readlink` detects the xattr type and returns the file content as the target for the guest.
  Under `relaxed`/`off`, the Linux branch instead calls real `symlinkat(2)` (and on macOS the
  `do_symlink` branch always uses a real symlink with its xattr through `O_SYMLINK`).
- Ownership is never propagated: `Mirror` explicitly does not `fchown` the host inode
  (`test_mirror_does_not_fchown_host` and the enum docs in `passthroughfs/unix/mod.rs`). New host
  files are owned by the host process running microsandbox (same ordinary user as the launcher);
  guest uid/gid exist only in the xattr. Host ownership therefore does not explain `EACCES` for the
  same user, while `0o600` without execute does.

Upstream history matches this: superradcompany/microsandbox#743 ("Linux host: guest-created symlinks
in bind mounts appear as regular files on host") was closed via #751, which added the per-mount
`stat_virtualization` and `host_permissions` policies; the maintainer reply called the
file-backed-symlink design an intentional security decision and pointed at bypassing it only when
xattr stat virtualization is off/relaxed. #742 documents the `private` `0o600`/`0o700` default.
The v0.8.5 source still has the strict file-backed branch described above.

## Why `mirror` and an existing `private` VM behave differently but both fail here

- Current launcher: `buildMounts` in `internal/sandbox/vm/vm_lifecycle.go` sets
  `HostPermissions: workspaceHostPermissions` (`msb.HostPermissionsMirror`) on `/workspace`; extra
  configured mounts (`opts.Mounts`) are created with an unset `HostPermissions` and therefore keep
  microsandbox's `private` default (`.operator-shared/specs/vm/workspace-bind-permissions.md`).
- Existing VMs are not migrated: the spec's migration caveat says the persisted mount fingerprint
  covers only `opts.Mounts`, and `PlanReconfig` (`internal/sandbox/reconfig/plan.go`) compares only
  `/tmp` size, `/workspace` quota, the home volume, published ports, and `flags.Mounts` from
  `state.MountsChanged`. The live mount is readable now (`ConfigMounts` in
  `internal/sandbox/msb/configmounts.go`, applied by `applyLiveMounts` in
  `internal/sandbox/prepare/reconfig.go`), which returns `HostPermissions` on Bind entries, but no
  detector compares it. Such VMs retain `private` until recreated for another reason.
- On a `private` VM, guest regular files land at `0o600` (dirs `0o700`) on the host. The host owner
  can read and traverse them, so `pyvenv.cfg`, `.py` files, and extension modules are readable; but
  every guest-created executable loses its execute bit, including entry-point scripts installed by
  uv (uv writes those as regular files) and the interpreter placeholder.
- On a newly created `mirror` VM, ordinary files mirror guest modes (`0o644`/`0o755`), so a newly
  installed console script becomes executable on the host. Symlinks are still file-backed `0o600`
  regular files, so `uv` still fails at `.venv/bin/python3` / `python`. Also, `mirror` only touches
  inodes on create/chmod; files already written under `private` remain `0o600` on the host.
- Configured user mounts (`opts.Mounts`) remain `private` even on a new VM; moving a Python project
  into a configured host mount does not help.

## Residual portability failures after modes/symlinks

These are Python/uv facts, not a microsandbox permission bug, and they mean a launcher-side
permission fix would still not make a guest-created venv runnable on the host in general:

- **Interpreter link target.** uv creates `.venv/bin/python` as a symlink to the base interpreter
  (`uv_fs::replace_symlink(&executable_target, &executable)` in
  `crates/uv-virtualenv/src/virtualenv.rs`), and `.venv/bin/python3`/`python3.X` as symlinks to
  `python`. If uv used a uv-managed Python inside the guest (commonly under
  `/home/dev/.local/share/uv/python/...`), that target path does not exist on the host; if it used
  the guest system `/usr/bin/python3`, the host's `/usr/bin/python3` may be a different version or
  absent. `pyvenv.cfg` records `home = <parent of executable_target>`, and PEP 405 says the
  standard library is found through that base prefix (`sys.base_prefix`), while `sys.prefix` is the
  directory containing `pyvenv.cfg`.
- **Console-script shebangs and non-relocatability.** Python's venv docs state that scripts have
  absolute `#!/<path-to-venv>/bin/python` shebangs and that environments are "inherently
  non-portable", "not considered as movable or copyable — you just recreate the same environment in
  the target location". When uv runs in the guest, the venv path is `/workspace/...`, while the host
  checkout is `/home/ole/projects/...`; host execution of a console script whose shebang is
  `#!/workspace/.../.venv/bin/python` fails unless rewritten. uv's `--relocatable` /
  `UV_VENV_RELOCATABLE` makes entrypoints and activation scripts use paths relative to the
  environment (`format_shebang` / `get_relocatable_executable` in
  `crates/uv-install-wheel/src/wheel.rs`, and `relocatable = true` in `pyvenv.cfg`), and omits
  `activate.csh`, but it does **not** copy the interpreter or change the absolute interpreter
  symlink target.
- **uv has no venv copy mode for the interpreter.** `uv venv --link-mode` (and `UV_LINK_MODE`) is
  documented as "only used for installing seed packages"; `uv venv` creates the interpreter symlinks
  unconditionally on Unix. `--managed-python` / `UV_PYTHON` only chooses the base interpreter.
  Standard `python3 -m venv --copies` does copy the interpreter, but PEP 405 and the Python docs still
  call venvs non-movable/non-copyable; the copied binary still depends on the base prefix's stdlib
  and on host/guest ABI compatibility, and a copy made under `private` still lands at `0o600` on the
  host. This is not a supported cross-boundary strategy.
- **Hardlinks/clones from the uv cache** are not the cause of the interpreter error. Packages from
  the cache use clone/copy/hardlink/symlink modes only for installed files; with `private` all
  guest-created regular files land `0o600` on the host, and with `mirror` ordinary guest modes carry
  over. Symlink-mode installs from the cache would add more guest-created symlinks, which hit the
  same file-backed-symlink issue on the host.

## Host-side diagnostic

Run these on the host checkout (not in the guest), in the directory that has `.venv`:

```console
ls -la .venv/bin/python* .venv/bin/kafka-test-data
readlink .venv/bin/python3; echo "readlink exit: $?"
cat .venv/bin/python3
file .venv/bin/python3
stat -c '%a %U:%G %F %n' .venv .venv/bin .venv/bin/python3
id
getfattr -n user.msb.override_stat --only-values .venv/bin/python3 2>/dev/null | xxd
findmnt -T .venv/bin/python3 -o TARGET,OPTIONS
```

What distinguishes the causes:

- **Strict file-backed symlink (predicted):** `ls -l` shows a regular file (`-rw-------`, not
  `lrwxrwxrwx`), `readlink` exits non-zero with `Invalid argument` (EINVAL), `file` says ASCII text
  or short data, and `cat` prints the link target (`python` or an interpreter path). The xattr, if
  `getfattr` is available, has `S_IFLNK` mode bits. The host user in `id` is the file owner, and the
  parent directories are at least owner-traversable.
- **A real cross-boundary symlink (macOS hosts use real symlinks):** `ls -l` shows `->`, `readlink`
  prints the target. If the target is a guest-only path, uv reports a broken-symlink error rather
  than `Permission denied (os error 13)`. If a real symlink target exists but cannot execute, check
  the target's mode and `findmnt` (`noexec`) or a different host user's search permission.
- **`private` vs `mirror` history:** `stat` showing `0o600` files and `0o700` directories for regular
  guest-created files points to an existing `private` VM; `0o644`/`0o755` regular files point to a
  `mirror` VM or host-created files. Symlink placeholders are `0o600` regular files under either
  policy.
- **`noexec` host filesystem or different user:** `findmnt -T … -o OPTIONS` would show `noexec`, or
  `id` differs from the owner of `.venv`/its ancestors. Either is an independent `EACCES` source to
  rule out before concluding the microsandbox mechanism.
- **If `.venv` was created on the host normally:** `.venv/bin/python3` should be a real symlink with
  a target that exists on the host; that configuration is not the reported guest-created case.

## Mitigations

### User-side, ranked

1. **Recreate `.venv` on the host (direct fix for host `uv run`).** Remove the guest-created `.venv`
   and run `uv sync --locked` (or the first `uv run --locked …`) from the host checkout. Host-created
   symlinks are real and host paths/shebangs match. A venv is disposable by design; the lockfile
   recreates it. If the agent inside the VM also needs a project environment, give it a separate
   path outside `/workspace`: set `UV_PROJECT_ENVIRONMENT=/home/dev/.venvs/<project>` in the guest
   (uv docs: an absolute path is used as-is and uv creates the environment there; it is not read from
   `VIRTUAL_ENV` by default). The lockfile stays shared, while each side owns its own interpreter
   links, shebangs, and site-packages. Conversely, if the guest owns `/workspace/.venv`, give the
   host a separate `UV_PROJECT_ENVIRONMENT` outside the checkout if host `uv` must run.
2. **Do not rely on recreating the VM for this error.** `agents-sandbox sandbox remove <name> --yes`
   (or any config recreate) makes the next VM use `mirror` for new regular files and directories;
   `sandbox remove` leaves persisted state and the home volume intact, so the next run recreates
   against the same home volume. That fixes the class of issue in #221 for future guest writes, but
   it cannot make a guest-created `.venv/bin/python*` executable on the host, and it does not
   retroactively change modes of files already created under `private`. Recreating the venv in the
   new VM still leaves file-backed interpreter symlinks.
3. **Host `chmod` is not a viable repair.** Under `private`, owner mode is already `u+rw` on files
   and `u+rwx` on directories, so `chmod -R u+rwX` / `a+rX` changes nothing for files: `X` only adds
   execute where some execute bit already exists, and a `0o600` file has none. `chmod u+x` on the
   placeholder makes it executable, but its bytes are the target path, not an ELF binary or
   `#!` script, so `execve` returns `ENOEXEC` (os error 8); it cannot launch Python. Manually
   replacing the placeholder with a real symlink is also unreliable because the guest target may
   not exist on the host and the venv's scripts/shebangs still carry guest paths. Prefer recreating
   the venv over editing `.venv` in place.
4. **uv options do not provide a copy workaround.** `UV_LINK_MODE=copy` only affects cache-to-venv
   package installation, not the interpreter symlink; `--relocatable` only relativizes entrypoints
   and activation scripts; `--managed-python` only selects uv-managed base Pythons. None changes the
   file-backed symlink EACCES. `python3 -m venv --copies` exists in CPython but is not a uv option
   and hits the non-portability/ABI caveats above; do not recommend it as a general fix.
5. **Host-only tool invocation.** If the host only needs a CLI help page and not the project
   environment, `uvx` or an isolated host environment avoids loading the guest-created `.venv`; this
   is a workflow workaround, not a shared-venv solution.

### Launcher-side options

1. **Document the limitation (low-risk, immediate).** Add a troubleshooting / mounts note (and a
   sentence near the `mirror` contract in `docs/configuration/mounts.md`) that on Linux strict
   stat virtualization, guest-created symlinks are file-backed regular files on the host; guest
   `chmod`/mode mirroring covers regular files and directories only; a guest-created Python venv is
   not host-consumable, and the workarounds are host-side venv recreation or `UV_PROJECT_ENVIRONMENT`
   separation. This prevents users from expecting `mirror` or VM recreation to fix `uv run` on the
   host. (The mounts docs already explain `mirror` for executable bits from #221; extend it with the
   symlink/venv boundary.)
2. **Migrate existing VMs to `mirror` using the live mount readback (real gap, but not a venv fix).**
   `applyLiveMounts` already populates `cfg.Volumes` from `ConfigMounts()`, and
   `ParseConfigMounts` preserves `HostPermissions`. Add a recreate detector in `PlanReconfig` (when
   `cfg.Volumes["/workspace"].HostPermissions` is known and differs from
   `msb.HostPermissionsMirror`, and possibly report the change as a `Change`) or a seeded `HomeState`
   fingerprint; the spec `.operator-shared/specs/vm/workspace-bind-permissions.md` already names the
   live comparison as the possible route. Tradeoffs: a one-time recreate of existing VMs (with the
   usual alone-warning / attached-client prompt via `ResolveReconfig`), a degraded `ConfigMounts`
   read must continue to skip the detector, and it still only repairs future regular-file/dir
   modes, not symlink placeholders or files written before the recreate. Update the spec and its
   migration caveat when implementing.
3. **Configured mounts / per-mount policy (not recommended for this issue).** `buildMounts` leaves
   `opts.Mounts` at the SDK's `private` default, and the spec states that as a deliberate contract.
   Switching them to `mirror` would propagate guest mode changes (including group/other writes) onto
   configured host directories and would fail `chmod` on host files the launcher does not own; it
   also does not fix symlinks. If users need mode mirroring on another mount, a future explicit
   per-mount option would be a separate security/configuration design, not a venv mitigation.
4. **Expose/use `stat_virtualization=relaxed` on `/workspace` (partial and security-relevant; not
   recommended as a default).** In v0.8.5, `do_symlink` uses real `symlinkat(2)` when
   `strict_enabled()` is false (`relaxed`/`off` on Linux), so guest-created symlinks would become
   real host symlinks. That weakens identity virtualization for symlinks (host uid/gid become
   guest-visible; no per-symlink override xattr), requires a VM recreate, and is not currently
   wired through the launcher's `buildMounts`. Even then, guest-created interpreter links target
   guest paths unless both host and guest use the same base Python path and the venv scripts are
   relative (`--relocatable`), making it unreliable as a general fix. Upstream #743 was closed on
   this security tradeoff; `strict` is the launcher's contract, so this would need an explicit
   opt-in/spec decision, not a silent change.
5. **Launcher-side conversion of guest symlink placeholders is not viable.** Rewriting files under
   `/workspace` on the host behind the VM's back would race the guest, bypass microsandbox's xattr
   metadata model, and still face guest-only link targets and absolute guest shebangs. There is no
   permission-only launcher change that makes a guest-created venv relocatable; the fix is to keep
   one environment per side or recreate it in the host layout.

## Duplicate / related issue search

No existing open agents-sandbox issue matches this report: `gh search issues` for `venv`, `uv`,
`python`, `permission`, and host-permissions/executable-bit terms found only #221 (closed, fixed by
PR #222 / the `mirror` change) and unrelated docs/agent issues. Upstream microsandbox #742 and #743
are the relevant prior reports, and #743's resolution (#751) is the policy mechanism the launcher now
uses. This note is the first record of the combination "guest-created venv + Linux strict
file-backed symlink + `mirror` does not fix it."

## Primary sources

- microsandbox v0.8.5 runtime checkout (`crates/filesystem/lib/backends/passthroughfs/unix/`):
  `create_ops.rs` `do_create`/`do_mkdir` (`0o600`/`0o700` and `Mirror` widening at creation),
  `do_symlink` (Linux strict file-backed symlink at lines ~379-438, `0o600` open and `MODE_LNK` xattr;
  Linux relaxed/off `symlinkat` branch), `do_readlink` (~568-607); `host_mode.rs`
  `mirror_eligible_type` (lines ~41-46), `fchmod_with_owner_floor` and `OWNER_FLOOR_FILE`/`DIR`
  (lines ~26-29, 49-70); `mod.rs` `StatVirtualization`/`HostPermissions` enums and
  `strict_enabled`/`xattr_enabled`/`mirror_host_permissions` (lines ~74-165, 541-556);
  `metadata.rs` `do_setattr` mirror path (~188); `tests/test_host_permissions.rs` (`private` 0o600/0o700,
  `mirror` create/chmod, `test_mirror_does_not_fchown_host`); docs `docs/security/filesystem.mdx`
  identity virtualization, `docs/changelog/2026-05-22.mdx:35`, `docs/sandboxes/volumes.mdx` mount
  options.
- microsandbox issues/PRs: #742 (`private` host-mode default), #743 (Linux guest symlinks appear as
  regular files), #751 (`stat_virtualization`/`host_permissions` policies).
- uv source at commit `627afeb5eecd8c29e0d4c81d697014082ba62d51`:
  `crates/uv-python-interpreter/src/interpreter.rs` (Error variants lines ~1015-1040;
  `InterpreterInfo::query` `Command::new` ~1223 and `PermissionDenied` mapping ~1250-1256;
  `query_cached` BrokenLink handling ~1458-1488; `canonicalize_executable` ~900);
  `crates/uv-python-interpreter/src/environment.rs` `from_root` (~171-225);
  `crates/uv-python-interpreter/src/virtualenv.rs` `virtualenv_python_executable` (~61-95);
  `crates/uv-virtualenv/src/virtualenv.rs` `create` (`executable_target`/`replace_symlink` ~222-296,
  `pyvenv.cfg` `home` ~547, `relocatable` ~580);
  `crates/uv-install-wheel/src/wheel.rs` `format_shebang` (~128-155) and `get_relocatable_executable`
  (~966-980); `docs/concepts/projects/config.md` "Project environment path" (~162-196); uv CLI
  reference `uv venv --link-mode` / `--relocatable`.
- Python: [venv docs](https://docs.python.org/3/library/venv.html) ("not considered as movable or
  copyable", shebang warning, `--copies`/`--symlinks`); [PEP 405](https://peps.python.org/pep-0405/)
  (`pyvenv.cfg` `home`, `sys.prefix`/`sys.base_prefix`, "Copies versus symlinks").
- Linux: [man7 `execve(2)`](https://man7.org/linux/man-pages/man2/execve.2.html) `EACCES` cases
  (execute permission denied, non-regular file, `noexec` filesystem) and `ENOEXEC`.
- Repo: `go.mod` microsandbox pin v0.8.5; `internal/sandbox/vm/vm_lifecycle.go` `buildMounts`,
  `workspaceHostPermissions`; `internal/sandbox/msb/mount_values.go` and `configmounts.go`;
  `internal/sandbox/prepare/reconfig.go` `applyLiveMounts` and `MountsChanged` call;
  `internal/sandbox/reconfig/plan.go` `PlanReconfig`; `internal/sandbox/state/fingerprint.go`;
  `.operator-shared/specs/vm/workspace-bind-permissions.md` (contract, scope, migration caveat);
  `.operator-shared/specs/vm/live-mount-readback.md` (mount readback contract);
  `docs/configuration/mounts.md`; `CHANGELOG.md:884-889`; issue #221.

## Unverified / limits

- Not reproduced in a live microsandbox VM or with the user's exact uv version. The error string and
  mapping are from current uv source (the `PermissionDenied` variant predates this note; the message
  has existed since PR #7928, 2024). The exact alias in the report (`bin/python3` vs uv's current
  preferred `bin/python`) is version/invocation-dependent; the file-backed mechanism is identical
  for every venv interpreter alias.
- The user's host OS is not stated; `/home/ole/...` and `os error 13` strongly indicate Linux, where
  the strict branch is file-backed. On macOS microsandbox creates real symlinks, so a missing guest
  target produces uv's `BrokenLink` error instead; that path is not the reported `EACCES` unless the
  real symlink target exists but is non-executable or on a `noexec` filesystem.
- It is not known whether the guest venv used uv-managed CPython (`/home/dev/.local/share/uv/...`) or
  the image's system `/usr/bin/python3`; the choice determines which target path a repaired/real
  symlink would need. Host/guest Python version and ABI compatibility for any shared-venv experiment
  (including `--relocatable` or `--copies`) was not tested and is not claimed to work.
- No runtime change was made; all mitigation recommendations are design proposals, not verified
  implemented behavior.
