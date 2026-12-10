---
title: Reuse Host Package Caches
description: "Mount your host Maven, Gradle, and npm caches into the sandbox VM, so builds reuse downloaded dependencies instead of fetching them again."
layout: default
parent: Recipes
nav_order: 70
---

# Reuse Host Package Caches

Mount a package cache from your machine into the sandbox, so a build reuses the dependencies it already downloaded on the
host. The same mechanism serves Maven's `~/.m2`, Gradle's `~/.gradle`, npm's `~/.npm`, and any other cache directory with
a stable host path.

> **Note:** Mounts are host configuration. Put them in your user config, because the source path is on your machine and
> the agent should not be able to change what gets mounted by editing the repository.

## Add the mounts

The `mounts` map takes a guest target and a host source. Mount each cache at the path the tool expects inside the VM:

```yaml
# ~/.config/agents-sandbox/config.yaml
mounts:
  /home/dev/.m2: ~/.m2
  /home/dev/.gradle: ~/.gradle
  /home/dev/.npm: ~/.npm
```

Mount only the caches you use. A source must already exist on the host: create `~/.m2`, `~/.gradle`, or `~/.npm` by
running the tool once if the directory is missing. A mount change recreates the project VM, because mounts are part of
its creation configuration.

To share a cache without letting the sandbox write to it, use the long form:

```yaml
mounts:
  /home/dev/.m2:
    source: ~/.m2
    readonly: true
```

A read-only cache still serves downloads the build already made, but a build that resolves a new artifact fails. Use it
for a reference cache, not for day-to-day work.

## Verify from inside the sandbox

Build once in the sandbox, then check that the artifact appears on the host:

```console
$ agents-sandbox shell
$ mvn -q dependency:get -Dartifact=org.slf4j:slf4j-api:2.0.16
$ ls ~/.m2/repository/org/slf4j/slf4j-api
```

On the host, the same path under your home directory now holds the downloaded artifact:

```console
$ ls ~/.m2/repository/org/slf4j/slf4j-api
```

For Gradle, run a build that resolves dependencies and look for the modules cache under `~/.gradle/caches/modules-2` on
both sides. For npm, `ls ~/.npm/_cacache` inside the sandbox and on the host lists the same cache content.

If the sandbox intercepts TLS and Maven fails with a certificate error, import the CA first as described in
[Reach Package Registries]({% link recipes/package-registries.md %}#trust-the-interception-ca-in-the-jdk).

## Ownership and permissions

A writable mount lets the agent and every process it starts modify your real host cache. Mount only directories whose
contents may change; use `readonly: true` for anything else.

Ordinary Unix permission bits on mounted host files are not the sandbox's to change. A `chmod` inside the VM stays in
microsandbox's metadata overlay and does not reach the host inode, so it cannot repair a host cache the sandbox cannot
write. The sandbox user `dev` is created with the uid and gid of the host user who built the runner image, so the cache
is normally writable. An image built under a different uid presents foreign-owned files, and writes fail with
`Permission denied` until the host ownership or permissions are fixed.

File ownership inside the VM is the host's. On a mount, the guest sees the host inode's owner; the sandbox does not
rewrite it to `dev`.

## Do not share a cache with a concurrently running build

Maven, Gradle, and npm are not built for two builds writing one cache at the same time. Stop a host build before starting
one in the sandbox, and the other way around. Gradle can also leave lock files behind after a killed build; a later build
reports a lock timeout or waits, and deleting the stale lock under `~/.gradle/caches` on the host clears it.

## Caches that should stay on the sandbox disk

A mounted cache is fast to reuse but goes through the same host-to-VM filesystem path as `/workspace`, which is slow for
many small files. A cache that is re-created on every run is better placed on the sandbox's own disk, for example
`GRADLE_USER_HOME=/var/tmp/gradle` in `.agents-sandbox/env`. Do not set both for the same tool: the environment variable
moves the cache away from the mounted path, so the mount is ignored. See
[Slow filesystem, compilation, or sandbox commands]({% link troubleshooting.md %}#slow-filesystem-compilation-or-sandbox-commands)
for the measured difference and the per-tool variables.

## When it fails

- `Permission denied` creating files under the cache: the host directory is not writable by the uid the image was built
  with, or the mount is read-only. Check with `ls -ln` on the host and drop `readonly: true` when the build must write.
- A build ignores the cache and downloads again: the tool uses a different directory. Check its configured path, such as
  `GRADLE_USER_HOME` or `npm_config_cache`, and mount that directory instead.
- `home:` provisioning writes through the mount. A mapping such as `.m2/settings.xml` targets `/home/dev/.m2/settings.xml`,
  which is your host `~/.m2/settings.xml` when the cache is mounted. Provision the file somewhere outside the mount, or
  put the settings in the host file deliberately.

See [Host mounts]({% link configuration/mounts.md %}) for the full `mounts` reference, including the managed targets that
cannot be replaced.
