---
title: Host mounts
description: "Expose additional host directories inside the sandbox, writable or read-only."
layout: default
parent: Configuration
nav_order: 40
---

# Host mounts

The `mounts` map exposes additional host directories inside the sandbox. Each key is an absolute guest target and its
value is either the host source directory or a mapping with `source` and optional `readonly`. Sources may be absolute or
start with `~/`. Mounts are writable by default; set `readonly: true` when the sandbox must not modify the host directory.

<!-- doc-example: config -->
```yaml
mounts:
  /home/dev/.m2: ~/.m2
  /home/dev/reference:
    source: /opt/company/reference
    readonly: true
```

Configured source directories must already exist on the host and must be directories. The managed mount targets
`/home/dev`, `/workspace`, and `/tmp` cannot be replaced, and a target may not shadow a parent of them. Nesting a mount
inside `/workspace` or `/tmp` is rejected because it would hide managed content; nesting inside `/home/dev` is allowed
and is the common case. A change to only the extra mounts stops and starts the existing project VM with the new mounts
instead of recreating it: the root disk and home volume are preserved, and startup hooks, Docker, and the agent daemon
rerun against the new mounts. On a stopped VM the mounts are saved for its next start. A mount change mixed with an
environment change or a creation-time setting still recreates the VM. A failed live update falls back to recreating
the VM when no client has attached; if a client attached before the recreate, the change is deferred instead. Writable mounts
let sandbox processes modify host files directly, so only mount directories whose contents may be changed by sandboxed tools.

A configured mount whose guest target contains anything the launcher would provision — a `home:` entry, an agent
drop-in or mirror file, or an agent state default — is an invalid configuration and stops the run before any VM is
stopped, recreated, or created and before any state is written. The error names the config file declaring the mount,
the mount's guest target and host source, and every conflicting entry or file (with the config file declaring a
`home:` entry, or the host source path of a drop-in or mirror file). Mount a subdirectory instead, or remove those
entries or files. A mount with nothing to write beneath it stays valid, such as mounting `~/.m2/repository` while a
`home:` entry writes `.m2/settings.xml`. Stale-file cleanup and main-config reconciliation still skip mounted paths
without failing.

A symlink inside the home volume can lead the launcher's writes into a mount even when no provisioned path is lexically
beneath the mount's target, including the `/workspace` bind of the host repo. When provisioning first works in the VM
it resolves every path it may write or remove — including each state default's temporary file and the written-home-files
record, and each touched path's parent directory, whose resolution an entry operation (a remove, a rename-over, a
create) is judged by — plus the mount targets, in one guest-helper call, before touching a file. A write whose resolved
location is in a mount, or that sits as an entry inside a mounted directory whose own last component points elsewhere
(a remove, a rename-over, and a create act on that entry through its parent, without following anything on it), stops
the run with the config file declaring the mount, the conflicting entry, and the symlink named. The `/workspace` bind
is not declared in any config file, so its error names the target instead of a host source. A cleanup path whose
resolution lands in a mount either way is skipped instead of deleted, like the lexical case. A dangling or looping
symlink —
including one whose target passes through a regular file — resolves to where the link points instead of failing the
answer, so legitimate home symlinks keep provisioning working. If the running VM's helper predates the resolution — or
resolving the paths fails otherwise — provisioning stops (an old helper stops the run asking to recreate the VM)
rather than writing an unvalidated path.

The `/workspace` bind mount mirrors ordinary `rwx` permission bits set inside the VM onto the real host files (ownership
and setuid/setgid are never propagated). This keeps host git working trees consistent with the VM, which otherwise
silently drop the executable bit on rewritten files while the VM still sees a clean tree. Configured mounts keep
microsandbox's default `private` host-permissions policy; guest permission changes there do not reach the host. The
policy applies to the project VM when it is created, so an existing VM picks it up on its next recreate. Because
mirroring calls `chmod` on the real host inode, an in-VM permission change on a host file the launcher process does not
own fails instead of being virtualized.
