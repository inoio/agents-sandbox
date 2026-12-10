---
title: Reach Package Registries
description: "Allow builds in the sandbox to download Maven and npm dependencies, and authenticate to private registries, under the deny-by-default network profile."
layout: default
parent: Recipes
nav_order: 65
---

# Reach Package Registries

Give the agent and your builds access to Maven-family and npm registries from inside the sandbox. Under the default
`public` network profile the public registries are already reachable. This recipe matters when you run a narrower
profile such as `none` (allowlist-only), and when a build authenticates to a private registry.

> **Note:** The network settings and the Dockerfile are project config: they live in `.agents-sandbox/` and take effect
> only after you approve that directory once. Credentials belong in the per-slug user config, outside the repository.

## Allow the registry hosts

Under `profile: none`, a host must be in `network.egress-allow` to be both reachable and resolvable, so list every
host your build contacts. Under that profile a plain host entry only admits an intercepted TLS connection, so also turn
interception on; with a secret configured it is already on. Public registries use these hosts:

| Tool | Hosts to allow |
| --- | --- |
| Maven Central | `repo.maven.apache.org` (older setups also use `repo1.maven.org`) |
| npm | `registry.npmjs.org` |
| Gradle (in addition to a Maven repository) | `plugins.gradle.org`, `plugins-artifacts.gradle.org`, `services.gradle.org` |

```yaml
# .agents-sandbox/config.yaml
network:
  profile: none
  intercept-tls: on
  egress-allow:
    - repo.maven.apache.org
    - registry.npmjs.org
```

Add the Gradle hosts only for a Gradle build: `services.gradle.org` serves the wrapper's distribution download, and
the two `gradle.org` hosts serve plugins from the Gradle Plugin Portal.

## Add the build tool to the image

The runner image does not include Maven or a JDK, and only the pi agent's image carries npm. Install what your build needs
in the project Dockerfile:

```dockerfile
# .agents-sandbox/Dockerfile
FROM agents-sandbox/runner-base:latest
RUN apt-get update \
 && apt-get install -y --no-install-recommends maven openjdk-21-jdk-headless \
 && rm -rf /var/lib/apt/lists/*
```

Swap or drop packages for a different JVM build tool or package manager, and pin versions where your build needs to.

The `FROM` is not optional: the renderer builds the project's final stage on the managed base only when the Dockerfile
declares it, and your `RUN` lines end up welded into that instruction in a body without one. `FROM
agents-sandbox/runner-base-docker:latest` adds the Docker engine; see [The runner image]({% link runner-image.md
%}#the-base-image-contract).

### npm and Node

An npm build needs npm and Node on `PATH`. The pi agent's image already has both: its `agents-sandbox-node` stage unpacks
the Node 24 tarball — `node`, `npm`, and `npx` — into `/opt/agents-sandbox/bin`, so an npm build needs no extra package
there. Any other agent's image carries no Node, because only pi requires it.

Do not install Debian's `npm` to get Node in the pi agent's image. Its `nodejs` dependency is `20.x` on trixie, older
than pi's `22.19.0` minimum, and the runner only **appends** `/opt/agents-sandbox/bin` to `PATH`. A login shell resets
`PATH` through `/etc/profile` before `/etc/profile.d/agents-sandbox-path.sh` re-appends the image entries, so `/usr/bin/node`
would win over the managed one. A project `ENV PATH=/opt/agents-sandbox/bin:${PATH}` does not change that: the reset
discards it and the merge only appends. With pi, omit the package and the managed npm and Node 24 are used.

Any other agent's image has no managed Node, so Debian's `nodejs npm` is the smallest way to get an npm build running
there. It caps the build at Node `20.x`; a build that needs a newer Node has to install one, or run under pi. See
[Add node to the image]({% link recipes/opencode-plugin-dependencies.md %}#add-node-to-the-image) for the opencode case.

### Trust the interception CA in the JDK

With interception on, a JDK does not read the VM's system trust store, so Maven fails with
`SunCertPathBuilderException` or `PKIX path building failed` until you import the CA. Do it once from a root shell:

```console
$ agents-sandbox shell --root
$ msb-trust java
```

The import lives in the image, not the home volume, so repeat it after a VM recreate. The
[Java CA recipe]({% link recipes/java-ca-trust.md %}) shows a startup hook that does it on every boot.

## Verify from inside the sandbox

Start a shell in the sandbox and fetch from each registry:

```console
$ agents-sandbox shell
$ curl -fsS -o /dev/null -w '%{http_code}\n' https://repo.maven.apache.org/maven2/
200
$ curl -fsS -o /dev/null -w '%{http_code}\n' https://registry.npmjs.org/left-pad
200
$ npm view left-pad version
1.3.0
$ npm pack left-pad@1.3.0 --pack-destination /tmp
left-pad-1.3.0.tgz
$ sha1sum /tmp/left-pad-1.3.0.tgz
5b8a3a7765dfe001261dde915589e782f8c94d1e  /tmp/left-pad-1.3.0.tgz
$ mvn -q dependency:get -Dartifact=org.slf4j:slf4j-api:2.0.16 -Dmaven.repo.local=/tmp/m2-check
$ grep -c '^0172931663a09a1fa515567af5fbef00897d3c04$' \
    /tmp/m2-check/org/slf4j/slf4j-api/2.0.16/slf4j-api-2.0.16.jar.sha1
1
```

A `200` from `curl` proves the network policy admits the host. `npm view` fetches only the metadata document and
`npm pack` the tarball named in it, so both have to pass to prove npm can reach and download.

`dependency:get` succeeds from a cache that already holds the artifact, so point `maven.repo.local` at an empty directory
and compare the checksum Maven recorded. A configured mirror still decides where the artifact comes from, as
[Maven and Gradle](#maven-and-gradle) sets up: with a mirror configured, Maven fetches from that repository rather than
Central, and a mirror that cannot serve the artifact fails here even though Central is reachable.

An empty directory is also the honest check for a Maven mirror. A configured `<mirrorOf>*</mirrorOf>` is what resolves
the artifact, and resolving from the cache is what proves the mirror works. Pick a version your private repository does
not serve, point `maven.repo.local` at an empty directory, and the failure names the repository Maven consulted:

```console
$ mvn -q dependency:get -Dartifact=org.slf4j:slf4j-api:9.9.9 -Dmaven.repo.local=/tmp/mirror-check
[ERROR] Failed to resolve artifact org.slf4j:slf4j-api:9.9.9 from private (https://repo.example.com/repository/maven-public/)
```

The `private` in that line is the `<id>` of the mirror from [Maven and Gradle](#maven-and-gradle).

Both need their tool in the image: [Add the build tool to the image](#add-the-build-tool-to-the-image) installs Maven and a
JDK, and the [npm and Node](#npm-and-node) section covers npm. Run only the commands whose tool you installed; without it
the shell reports `command not found` rather than a registry failure.

## Authenticate to a private registry

A private registry such as Artifactory, Nexus, or GitHub Packages needs the same egress entry plus a credential. Keep
the token in a secret file and expose it to the tool as an environment variable; the tool sends the placeholder, and the
proxy replaces it only for the registry host. The [Secrets]({% link configuration/secrets.md %}) page explains the full
model.

Define the secret in the per-slug user config, not in the repository:

```yaml
# ~/.config/agents-sandbox/<slug>/env.secret.yaml
MAVEN_TOKEN:
  value: <token>
  hosts: [ repo.example.com ]
  header_fields: [ authorization ]
NPM_TOKEN:
  value: <token>
  hosts: [ registry.example.com ]
  header_fields: [ authorization ]
```

`<slug>` is the repository's slug; `agents-sandbox config paths` prints the exact directory. The secret is scoped to
the registry host, so the placeholder is inert anywhere else.

### Maven and Gradle

Point Maven at the private repository with a mirror and read the token from the environment. Provision the file so
every VM boot has it:

```xml
<!-- .agents-sandbox/maven-settings.xml -->
<settings>
  <mirrors>
    <mirror>
      <id>private</id>
      <mirrorOf>*</mirrorOf>
      <url>https://repo.example.com/repository/maven-public/</url>
    </mirror>
  </mirrors>
  <servers>
    <server>
      <id>private</id>
      <username>dev</username>
      <password>${env.MAVEN_TOKEN}</password>
    </server>
  </servers>
</settings>
```

```yaml
# .agents-sandbox/config.yaml
home:
  .m2/settings.xml:
    source: maven-settings.xml
```

Gradle reads the same credentials from a `credentials` block that names the environment variable, for example
`password = System.getenv("MAVEN_TOKEN")` in the repository declaration. A Gradle plugin portal download needs no
credential and only the egress entry.

### npm

npm reads the token from its user config, where `${NPM_TOKEN}` is expanded when npm reads that file at startup:

```text
# .agents-sandbox/npmrc
registry=https://registry.example.com/
//registry.example.com/:_authToken=${NPM_TOKEN}
```

```yaml
# .agents-sandbox/config.yaml
home:
  .npmrc:
    source: npmrc
```

For packages on the public npm registry, use `registry.npmjs.org` in both lines and list that host in the secret
instead. An `always-auth=true` line is not needed on current npm, which sends the token whenever the registry challenges
it; a very old client may need it.

The environment variable must reach the build. `env.secret.yaml` entries are exported into every process the launcher
starts, so the tool sees `NPM_TOKEN` (holding the placeholder) without extra setup.

## When it fails

- `npm` or `mvn` reports `403` with `Request blocked by network policy`, or `curl` exits with code 7: the host is not
  allowed. Add it to `network.egress-allow`; see
  [Forbidden: Request blocked by network policy]({% link troubleshooting.md %}#forbidden-request-blocked-by-network-policy).
- A name fails to resolve under `profile: none`: an allow entry is also the DNS allow list, so add the host rather
  than a DNS server.
- The registry returns `401` or `403`, and the error names `Request blocked by secret policy`: the placeholder reached a
  host the secret does not list, or the tool used plain HTTP. Add the host the tool actually calls to `hosts`, and use
  HTTPS; see
  [Forbidden: Request blocked by secret policy]({% link troubleshooting.md %}#forbidden-request-blocked-by-secret-policy).
- Java fails with `PKIX path building failed` or
  `SunCertPathBuilderException: unable to find valid certification path to requested target`: interception is on
  (`intercept-tls: on` or a configured secret), and the JDK does not read the system trust store. Import the CA with
  the [Java CA recipe]({% link recipes/java-ca-trust.md %}).
- A `docker build` inside the sandbox fails certificate verification: the build container has its own trust store. See
  [Trust the Sandbox CA in Docker]({% link recipes/docker-ca-trust.md %}).

## Which settings live where

| Setting | Scope | Why |
| --- | --- | --- |
| `network.egress-allow` | Project `.agents-sandbox/config.yaml` | Applies to this repository and is approved with it. |
| `Dockerfile` | Project `.agents-sandbox/Dockerfile` | Build tools are part of this project's image. |
| `home:` mappings and the files they copy | Project `.agents-sandbox/` | Only the environment-variable names, never values. |
| Registry tokens | Per-slug user `env.secret.yaml` | Kept out of git and shared by every clone of the repository. |

For a host you want every project to reach, put the same `network` block in `~/.config/agents-sandbox/config.yaml`
instead; a project entry overrides it.
