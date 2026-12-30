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

The `/workspace` bind mount mirrors ordinary `rwx` permission bits set inside the VM onto the real host files (ownership
and setuid/setgid are never propagated). This keeps host git working trees consistent with the VM, which otherwise
silently drop the executable bit on rewritten files while the VM still sees a clean tree. Configured mounts keep
microsandbox's default `private` host-permissions policy; guest permission changes there do not reach the host. The
policy applies to the project VM when it is created, so an existing VM picks it up on its next recreate. Because
mirroring calls `chmod` on the real host inode, an in-VM permission change on a host file the launcher process does not
own fails instead of being virtualized.

Symlinks are not regular files and keep no mirrored mode. On a Linux host, microsandbox stores a symlink created
inside the sandbox under `/workspace` as a regular file containing the link target, so host tools cannot follow a
target the sandbox chose; host tools also cannot execute it. Keep tool-generated environments that rely on symlinks or
absolute paths out of the shared tree; see [Keep Tool Environments Out of
/workspace]({% link recipes/tool-environments.md %}).
