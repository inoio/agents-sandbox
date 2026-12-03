---
description: Design for the user-facing build-time CA trust in the runner-image build - the `build-ca-certificates` config list, the zero-config discovery chain for CAs the sandbox publishes, and the build-context CA file the toolbase stage trusts.
read_if: Working on runner-image build-time CA trust (`build-ca-certificates`, `buildCACertificatesAsset`, the toolbase trust block); or diagnosing a build that cannot verify HTTPS behind a TLS-intercepting proxy.
---

# Build-time CA certificates for the runner-image build

Status: approved (2026-12-03).

## Intent

A runner-image build runs its tool stages in containers, and a container has its own root store. When the build's
egress passes through a TLS-intercepting proxy — the sandbox's own interception, or a corporate gateway such as
Zscaler/Netskope on a normal host — the Node, agent, and Docker downloads fail with self-signed certificate errors.
The launcher should let a user trust their own CA during the build, and should keep working with no configuration in
the agents-sandbox case.

## Goals

- A user-configurable list of additional CA files applies to the launcher's runner-image tool stages.
- The sandbox case stays zero-config.
- The trust is build-time only and never reaches the final runner image.
- The rendered Dockerfile stays reproducible; the CA is a host-dependent build input outside the content identity.

## Non-goals

- Trusting the CA at runtime in the guest (the `msb-trust` helper and the docker CA recipe own that).
- Auto-discovering an arbitrary host trust store (macOS Keychain, a corporate bundle) without configuration.
- Changing `network.trust-host-cas` or how the launcher creates project VMs.

## Approaches considered

1. **Config list of CA files** (chosen): explicit, portable, survives future runs, fits the `image-cache-from`
   pattern.
2. **Auto-detect the host trust store**: zero config, but ships the whole public bundle, is implicit, and cannot read
   the macOS Keychain as a file.
3. **Per-invocation `--ca-cert` flag**: explicit but forgettable and not durable.

## Zero-config discovery

The launcher unions the configured files with CAs its environment already publishes:

1. `NODE_EXTRA_CA_CERTS` — agentd sets it to `/.msb/tls/ca.pem` (the interception CA); any environment can use this
   standard "extra CA" pointer.
2. `/.msb/tls/host-cas.pem` — opportunistic: the enclosing microsandbox ships the host's trust store here when
   host-CA shipping is enabled, covering a corporate gateway. It is absent otherwise.
3. `/.msb/tls/ca.pem` — the active interception CA. The distro-store copies are deliberately not read: they can
   outlive interception, and automatic trust must follow the runtime that is active now.

A normal host without a sandbox has none of these, so discovery injects nothing. A corporate user on a normal host
uses `build-ca-certificates`; that is the reliable path.

## Mechanism

`assembleBuildCACertificates(configured)` reads the configured files and the discovered sources, keeps only `CERTIFICATE` PEM
blocks, deduplicates by DER, and returns one bundle. A configured file that is unreadable or holds no certificate
fails the build with a message naming the file; an absent discovered source is skipped.

The bundle travels as a build-context file (`agents-sandbox-build-ca.crt`) that `toolbaseStage` COPYs in. A context
file, not a build arg, keeps the bundle clear of the ~128 KiB per-variable environment limit. The stage writes it to
`/usr/local/share/ca-certificates/agents-sandbox-build-ca.crt`, runs `update-ca-certificates`, and points
`NODE_EXTRA_CA_CERTS` and `UV_NATIVE_TLS` at it alongside `SSL_CERT_FILE`/`CURL_CA_BUNDLE`. The node, agent, and
docker stages inherit the tool base. The runner stage does not, so neither the CA nor the CA-only env reaches the final
image. The rendered Dockerfile is constant; the value is host-dependent and stays out of the content identity.

## Config surface

- `build-ca-certificates` (`[]string` of host file paths), global or project config, with the derived
  `AGENTS_SANDBOX_BUILD_CA_CERTIFICATES` env var (comma-separated). No flag.
- The standalone `build` command and the volume ops read it from the resolved config, like `image-cache-from`; the
  `run`/`shell` path threads it through `runoptions`/`options`/`prepare`.

## Consequences

- One-time rebuild: the rendered Dockerfile gains the trust block.
- A full `host-cas.pem` bundle grows the build context, but it is not bounded by the per-variable environment limit and
  is deduplicated.
- A changed CA list does not trigger a rebuild, because the final image is unchanged; a changed rendered recipe does.
