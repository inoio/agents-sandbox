---
title: Trust the Sandbox CA in Docker
description: "Make an in-VM docker build, docker compose build, or docker run container trust the microsandbox interception CA, so HTTPS from inside a container succeeds."
layout: default
parent: Recipes
nav_order: 60
---

# Trust the Sandbox CA in Docker

Inside the sandbox, a browser or a command-line tool that uses the system trust store already trusts the interception
CA. A container does not: it carries its own root store, so an HTTPS download from inside a `docker build`,
`docker compose build`/`up --build`, or `docker run` fails certificate verification. This recipe makes that container
trust the CA.

The launcher's own runner-image build needs no step: it auto-detects the sandbox interception CA and adds any CA files
listed in `build-ca-certificates`, then trusts the bundle only in the earlier tool stages (the agent, Node, Docker,
buildx, Compose, and guest-helper installs), carried as a build-context file. Those stages are not part of the final
image, so the tool-stage trust and its CA-only environment do not reach the runner. This recipe is for your project Dockerfile's body
(the final stage), Compose builds inside the sandbox, and `docker run`.

> **Note:** The `Dockerfile` snippets in this recipe add the microsandbox CA to the container's bundle. Everything here
> applies when interception is active — when a [secret]({% link configuration/secrets.md %}) is configured,
> `network.intercept-tls` is `on`, or a `network.tls-bypass` is configured (which activates interception under `auto`
> for every host except the bypass).

## No step is needed for the daemon

A base-image pull already succeeds with no setup. microsandbox installs its CA into the VM's system store when the
sandbox boots, and the in-VM dockerd reads that store, so `docker pull` verifies the registry's certificate. Only the
container — not the daemon — needs the CA added.

## In a build

The launcher does not use your project directory as the build context. It renders the project Dockerfile into a
synthetic context that carries only the launcher's own assets, so a `COPY` of a CA file from the project directory
fails in the launcher's build. Build a derived base image outside the launcher instead, then name it in the project
Dockerfile.

The launcher builds the runner image with the Docker engine it talks to — the host's daemon, not the in-VM engine the
agent uses. Copy the CA out of the running sandbox into a directory on that host:

```console
$ mkdir ca-base
$ agents-sandbox cp vm:/usr/local/share/ca-certificates/microsandbox-ca.crt ./ca-base/microsandbox-ca.crt
```

The image you build is a custom base, so it must also meet the [base image
contract]({% link runner-image.md %}#the-base-image-contract). The examples install `curl` for convenience; the
Alpine example also installs the `shadow` package for the build-time `shadow-utils` tools, which the Debian base
already provides.

### Alpine

The Alpine base ships the bundle but no `update-ca-certificates`, so append the CA to the bundle directly. Do that
before `apk add`: Alpine's repositories are HTTPS, so the package install would otherwise fail under interception.

```dockerfile
# ca-base/Dockerfile
FROM alpine:3.25
COPY microsandbox-ca.crt /usr/local/share/ca-certificates/microsandbox-ca.crt
RUN cat /usr/local/share/ca-certificates/microsandbox-ca.crt >> /etc/ssl/certs/ca-certificates.crt
RUN apk add --no-cache curl shadow
```

### Debian and Ubuntu

`update-ca-certificates` rebuilds the bundle from `/usr/local/share/ca-certificates/`. apt's default sources are `http`,
so the install step itself is not intercepted:

```dockerfile
# ca-base/Dockerfile
FROM debian:trixie-slim
COPY microsandbox-ca.crt /usr/local/share/ca-certificates/microsandbox-ca.crt
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
 && update-ca-certificates \
 && rm -rf /var/lib/apt/lists/*
```

Build the derived base image with that host engine, from the directory holding the copied CA:

```console
$ docker build -t agents-sandbox-ca-base:debian ca-base
```

An image built only in the sandbox's in-VM dockerd is not visible to the host engine the launcher uses, so the project
Dockerfile's `FROM` would fail to resolve. Build (or load) it on the host where the launcher runs. The host image
persists across VM recreates; rebuild it if you remove it from the host daemon.

Then name it in the project Dockerfile. Every `RUN` in the body that reaches HTTPS trusts the CA from the start:

```dockerfile
# .agents-sandbox/Dockerfile
FROM agents-sandbox-ca-base:debian

# ... your project body
```

## In `docker run`

A container started with `docker run` has the same problem. Mount the CA read-only and add it to the bundle at entry:

```console
$ docker run --rm \
    -v /usr/local/share/ca-certificates/microsandbox-ca.crt:/microsandbox-ca.crt:ro \
    alpine:3.25 \
    sh -c 'cat /microsandbox-ca.crt >> /etc/ssl/certs/ca-certificates.crt && your-command'
```

Alternatively bake a derived image with the `Dockerfile` from the build section and run that, so the container trusts the
CA on every start without the mount. `docker run` uses the in-VM engine, which cannot see the host-built base from the
previous section, so build this copy inside the VM from the CA that is already there:

```console
$ mkdir ~/ca-base && cd ~/ca-base
$ cp /usr/local/share/ca-certificates/microsandbox-ca.crt ./microsandbox-ca.crt
$ cat > Dockerfile <<'EOF'
FROM debian:trixie-slim
COPY microsandbox-ca.crt /usr/local/share/ca-certificates/microsandbox-ca.crt
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
 && update-ca-certificates \
 && rm -rf /var/lib/apt/lists/*
EOF
$ docker build -t agents-sandbox-ca-base:debian .   # the in-VM dockerd
$ docker run --rm agents-sandbox-ca-base:debian your-command
```

## Related

- To skip interception for a host instead — for example a registry whose client you cannot reconfigure — use
  `network.tls-bypass` in the [Networking]({% link configuration/networking.md %}) configuration. A bypassed host is
  still denied under the runtime's strict mode unless you also set `network.disable-strict: true`.
- The [Java recipe]({% link recipes/java-ca-trust.md %}) covers a JVM's own trust store, a similar case where the
  application does not read the system store.
