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

<!-- doc-example: config -->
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
`~/.m2/repository`, `~/.gradle/caches`, `~/.gradle/wrapper`, or `~/.npm/_cacache` if it is missing. A change to only
these extra mounts stops and starts the existing project VM with the new mounts, normally preserving its root disk and
home volume; if the live update fails with no client attached, the launcher recreates the VM instead (with a client
attached, the change is deferred), and a change mixed with env or another creation-time setting still recreates the
VM.

The npm token lives in npm's user config file, which is `~/.npmrc` unless `npm config get userconfig` names another path.
Keep any such file outside `~/.npm/_cacache`, because a custom user config placed inside the mounted cache would reach the
VM through it. With a private registry authenticated by a secret placeholder, leave the npm cache unmounted as the table
describes, so npm keeps its own cache in the home volume.

To share a cache without letting the sandbox write to it, use the long form:

<!-- doc-example: config -->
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

Check that the mount is live by passing a unique marker through it, then remove the marker. This needs no build tool.
The commands use the Maven mapping from [Mount cache directories, never
credentials](#mount-cache-directories-never-credentials), guest `/home/dev/.m2/repository` onto host `~/.m2/repository`.
The example maps a guest target onto a host source, so these two paths differ; the guest target can also be another
tool's cache such as `/home/dev/.gradle/caches` or `/home/dev/.npm/_cacache`, or a repository you configured, such as
the one `MAVEN_OPTS=-Dmaven.repo.local=...` sets.

For a writable mount, write an exclusive marker with a timestamp and the shell's PID through the mounted guest target,
then exit back to the host:

```console
$ agents-sandbox shell
$ marker="mount-check-$(date +%s)-$$"
$ (set -o noclobber && : > /home/dev/.m2/repository/"$marker") && echo "$marker"
mount-check-1765324800-4121
$ exit
```

On the host, the marker appears under the host source of the mount, not the guest target. `ls` takes the name the guest
printed, because `$marker` exists only in the guest shell that created it:

```console
$ ls ~/.m2/repository/mount-check-1765324800-4121
mount-check-1765324800-4121
```

Remove that marker from the host source, and it disappears inside the sandbox as well. This `rm` runs in the same host
shell as the `ls`, which is why it can use the name:

```console
$ rm ~/.m2/repository/mount-check-1765324800-4121
```

A `readonly: true` mount refuses the write, so create the marker on the host instead, exclusively, and look for it through
the guest target. The second command must see the name the first one printed:

```console
$ marker="mount-check-$(date +%s)-$$"
$ (set -o noclobber && : > ~/.m2/repository/"$marker") && echo "$marker"
mount-check-1765324800-4121
$ agents-sandbox shell
$ ls /home/dev/.m2/repository/mount-check-1765324800-4121
mount-check-1765324800-4121
$ exit
```

The `noclobber` redirect fails instead of overwriting a file of that name, which is why the marker carries a timestamp and
the shell's PID. The empty file belongs to this check, so remove it on the host once it is visible, using the name it
printed:

```console
$ rm ~/.m2/repository/mount-check-1765324800-4121
```

Create the marker exclusively, and do not use `touch` for it: `touch` succeeds on a file already there, so a
pre-existing `mount-check` would let the check pass with no mount and then be deleted. Verify by presence, not by a
write, and the marker proves the mount because the guest target shows a file only the host source holds. A listing alone
does not: when the cache also exists in the home volume, listing it succeeds even if the mount is missing.

The marker proves the mount. To prove a build writes into it, fetch something the cache does not hold yet and look for it
on the host. Never delete from a mounted cache to create a miss: the deletion reaches the host copy, and an unreachable
registry then leaves the host build without that artifact. This step needs Maven and a JDK in the image, which the runner
image does not include; install them as described in [Add the build tool to the
image]({% link recipes/package-registries.md %}#add-the-build-tool-to-the-image). The next `agents-sandbox shell` rebuilds
the image for the new Dockerfile first.

Under `profile: none` the fetch cannot reach Maven Central until its hosts are allowed. See [Allow the registry
hosts]({% link recipes/package-registries.md %}#allow-the-registry-hosts) for the allow list and the TLS interception
setting it needs; under the default `public` profile the registry is already reachable.

Pick a version the host cache does not have, such as `2.0.17` of `org.slf4j:slf4j-api`, whose group and artifact name
form the `org/slf4j/slf4j-api/2.0.17` path in the commands. In the sandbox, run the fetch against the guest target
explicitly, then exit back to the host. The `-Dmaven.repo.local` property overrides a `localRepository` in
`~/.m2/settings.xml`, so the fetch lands in the mapped directory even when that file points Maven elsewhere:

```console
$ agents-sandbox shell
$ test -d /home/dev/.m2/repository/org/slf4j/slf4j-api/2.0.17 || echo absent
absent
$ mvn -q dependency:get -Dartifact=org.slf4j:slf4j-api:2.0.17 -Dmaven.repo.local=/home/dev/.m2/repository
$ exit
```

On the host, look under the host source of the mount, not the guest target, and expect the new directory:

```console
$ ls ~/.m2/repository/org/slf4j/slf4j-api/2.0.17/
slf4j-api-2.0.17.jar
slf4j-api-2.0.17.jar.sha1
slf4j-api-2.0.17.pom
slf4j-api-2.0.17.pom.sha1
```

A version already on the host proves nothing: Maven serves it from the cache or the guest home volume, so the listing
succeeds while the mount is missing. The two paths are different, and only the host source shows whether a write reached
the host. A guest target other than the mapping's `/home/dev/.m2/repository`, such as one `MAVEN_OPTS=-Dmaven.repo.local=...`
sets, needs that target in the property instead. Pass `-Dmaven.repo.local=/home/dev/.m2/repository` to your own builds
as well, because a `localRepository` in the guest's `~/.m2/settings.xml` diverts their downloads away from the mount and
the host never sees them; alternatively, set `localRepository` in that settings file to the mounted path.

For Gradle, the same check with a build that resolves a new dependency: expect it under the host source of the mounted
`caches`, at `modules-2/files-2.1`. For npm, a new package fetch adds entries under the host source of `_cacache`.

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
  a `localRepository` in `~/.m2/settings.xml` or `MAVEN_OPTS=-Dmaven.repo.local=...`, `GRADLE_USER_HOME`, or
  `npm_config_cache`, and mount the corresponding directory instead, or point it at the mount.
- `npm: command not found`: only the pi agent's image installs npm. See [npm and
  Node]({% link recipes/package-registries.md %}#npm-and-node).
- `mvn: command not found`: Maven and a JDK are not in the image yet. See [Add the build tool to the
  image]({% link recipes/package-registries.md %}#add-the-build-tool-to-the-image).
- `home:` provisioning writes through the mount. A mapping such as `.m2/settings.xml` targets `/home/dev/.m2/settings.xml`
  and is fine because only `~/.m2/repository` is mounted, but a mapping into a mounted directory targets your host file.
  Keep `home:` files out of the mounted subdirectories.

See [Host mounts]({% link configuration/mounts.md %}) for the full `mounts` reference, including the managed targets that
cannot be replaced.
