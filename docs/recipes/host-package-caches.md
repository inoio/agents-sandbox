---
title: Reuse Host Package Caches
description: "Mount your host Maven, Gradle, and npm download directories into the sandbox VM, so builds reuse dependencies instead of fetching them again."
layout: default
parent: Recipes
nav_order: 70
---

# Reuse Host Package Caches

Mount a package cache from your machine into the sandbox, so a build reuses the dependencies it already downloaded on the
host.

> **Note:** Mounts are host configuration. Put them in your user config, because the source path is on your machine and
> the agent should not be able to change what gets mounted by editing the repository.

## Mount cache directories, never credentials

Mount the directories that hold downloaded packages only. The tool home directories also hold credentials:
`~/.m2/settings.xml` and `~/.gradle/gradle.properties` can carry registry passwords and tokens, and `~/.npmrc` holds an
auth token. A read-only mount does not help, because the guest can still read it. Registry credentials reach the VM
through the [secret mechanism]({% link configuration/secrets.md %}) instead, as
[Reach Package Registries]({% link recipes/package-registries.md %}#authenticate-to-a-private-registry) shows.

An npm cache can hold a credential marker even when no config file is mounted. For every response whose `Vary` header
names a request header, npm writes that request header into the cache index under `~/.npm/_cacache`, so a private registry
that answers `Vary: Authorization` leaves the `Authorization` value each request sent on disk. From inside the VM that
value is only the secret placeholder the proxy substitutes for it, but a host-side install against the same private
registry writes your real token there. Do not mount `~/.npm/_cacache` while you use an authenticated private registry.

| Tool | Mount this | Leave on the host |
| --- | --- | --- |
| Maven | `~/.m2/repository` | `~/.m2/settings.xml`, `~/.m2/settings-security.xml`, `~/.m2/toolchains.xml` |
| Gradle | `~/.gradle/caches`, `~/.gradle/wrapper` | `~/.gradle/gradle.properties`, `~/.gradle/init.d/`, `~/.gradle/init.gradle` |
| npm | `~/.npm/_cacache`, unless an authenticated private registry is in use | `~/.npmrc`, or the file `npm config get userconfig` names |

The `mounts` map takes a guest target and a host source. Mount each directory at the path the tool expects inside the VM:

```yaml
# ~/.config/agents-sandbox/config.yaml
mounts:
  /home/dev/.m2/repository: ~/.m2/repository
  /home/dev/.gradle/caches: ~/.gradle/caches
  /home/dev/.gradle/wrapper: ~/.gradle/wrapper
  /home/dev/.npm/_cacache: ~/.npm/_cacache  # drop this line when using an authenticated private registry
```

A subdirectory nested inside the guest home is a valid target; `/home/dev` itself and its managed content stay intact.
Leave out a target and the tool creates its cache in the home volume on first use, which is the default when you mount
nothing.

Mount only the caches you use. A source must already exist on the host: run the tool once to create
`~/.m2/repository`, `~/.gradle/caches`, `~/.gradle/wrapper`, or `~/.npm/_cacache` if it is missing. A mount change
recreates the project VM, because mounts are part of its creation configuration.

The npm token lives in npm's user config file, which is `~/.npmrc` unless `npm config get userconfig` names another path.
Keep any such file outside `~/.npm/_cacache`, because a custom user config placed inside the mounted cache would reach the
VM through it. With a private registry authenticated by a secret placeholder, leave the npm cache unmounted as the table
describes, so npm keeps its own cache in the home volume.

To share a cache without letting the sandbox write to it, use the long form:

```yaml
mounts:
  /home/dev/.m2/repository:
    source: ~/.m2/repository
    readonly: true
```

A read-only mount is a reference snapshot, not a working cache. Gradle opens `~/.gradle/caches` read-write for its journal,
file-hashes, and lock files, and npm writes `_cacache` index and temp entries on every install, so both fail on a read-only
mount even when the modules are already downloaded. Use `readonly: true` only to inspect a cache the sandbox must not touch;
a build that resolves dependencies needs the writable default.

## Verify from inside the sandbox

Check that the mount is live by writing a marker through it, then remove the marker. This needs no build tool. The
commands use `~/.m2/repository`; substitute the path you mounted, either another tool's cache such as
`~/.gradle/caches` or `~/.npm/_cacache`, or a repository you configured, such as the one
`MAVEN_OPTS=-Dmaven.repo.local=...` sets:

```console
$ agents-sandbox shell
$ mkdir -p ~/.m2/repository && touch ~/.m2/repository/mount-check
```

On the host, the marker appears in your cache:

```console
$ ls ~/.m2/repository/mount-check
```

Remove it, and the file disappears on the host as well:

```console
$ agents-sandbox shell
$ rm ~/.m2/repository/mount-check
```

Verifying a write rules out a false pass: when the cache also exists in the home volume, a listing succeeds even if the
mount is missing. The marker can only reach the host through the mount.

To check that the build itself reuses the cache, run the download in the sandbox and look for the new file on the
host. This step needs Maven and a JDK in the image, which the runner image does not include; install them as described in
[Add the build tool to the image]({% link recipes/package-registries.md %}#add-the-build-tool-to-the-image). The next
`agents-sandbox shell` rebuilds the image for the new Dockerfile first.

`dependency:get` succeeds from the cache as readily as from a download, and it does not refetch a checksum whose jar is
still there, so a leftover file proves nothing. Delete the artifact directory for one version and ask for it again: only
a resolving build can put it back, and a re-created file on the host shows the sandbox wrote through the mount. The
commands use the default `~/.m2/repository`; substitute your configured repository path, such as the one
`MAVEN_OPTS=-Dmaven.repo.local=...` sets, wherever `~/.m2/repository` appears:

```console
$ agents-sandbox shell
$ rm -rf ~/.m2/repository/org/slf4j/slf4j-api/2.0.16
$ mvn -q dependency:get -Dartifact=org.slf4j:slf4j-api:2.0.16
```

Back on the host, the jar and its checksum reappear only if the mounted repository received the download:

```console
$ ls ~/.m2/repository/org/slf4j/slf4j-api/2.0.16/
slf4j-api-2.0.16.jar
slf4j-api-2.0.16.jar.sha1
slf4j-api-2.0.16.pom
slf4j-api-2.0.16.pom.sha1
```

Deleting only the `.sha1` beside the jar does not work as a test on Maven 3.9.9: with the jar already in the repository,
`dependency:get` succeeds without refetching the checksum.

Do the same for Gradle, with a build that resolves dependencies: `~/.gradle/caches/modules-2` on both sides holds the
downloaded modules. For npm, `ls ~/.npm/_cacache` inside the sandbox and on the host lists the same cache content.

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

File ownership on a mount is the host's to decide: the host inode's owner decides whether the sandbox can write, and the
sandbox does not `chown` host files. Configured mounts keep microsandbox's default `stat_virtualization=strict`, so
ownership and mode as the guest sees them are virtualized, and a guest-side change does not repair the host inode.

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
  `MAVEN_OPTS=-Dmaven.repo.local=...`, `GRADLE_USER_HOME`, or `npm_config_cache`, and mount that directory instead.
- `npm: command not found`: only the pi agent's image installs npm. See [npm and
  Node]({% link recipes/package-registries.md %}#npm-and-node).
- `mvn: command not found`: Maven and a JDK are not in the image yet. See [Add the build tool to the
  image]({% link recipes/package-registries.md %}#add-the-build-tool-to-the-image).
- `home:` provisioning writes through the mount. A mapping such as `.m2/settings.xml` targets `/home/dev/.m2/settings.xml`
  and is fine because only `~/.m2/repository` is mounted, but a mapping into a mounted directory targets your host file.
  Keep `home:` files out of the mounted subdirectories.

See [Host mounts]({% link configuration/mounts.md %}) for the full `mounts` reference, including the managed targets that
cannot be replaced.
