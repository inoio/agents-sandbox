---
id: sandbox-contracts
name: Sandbox VM and security contracts
paths:
  - "internal/sandbox/**/*.go"
---

This package drives microsandbox VMs and is security- and migration-sensitive. Check changes against the contracts in `.operator-shared/specs/` (network-and-secrets, vm, volumes, state, configuration).

Flag anything that weakens:

- secret substitution, header scoping (`HeaderFields`), the blanket placeholder passthrough, the msb secret mechanism, or anything that could log or persist a raw secret value;
- network policy: profile composition (public/private/host/none), egress-allow/egress-deny rule order, gateway-DNS emission, TLS interception/tls-bypass, or the proxy;
- the project-config trust gate and its verify-on-read (`projectguard`), or any read of the project config layer that bypasses the gate;
- the `/workspace` bind permissions, or any path that exposes a host directory or file inside the VM (`mounts`, `home:`, `provision-host-config`);
- state locking, `atomicwrite`, or any read-modify-write of persisted state.

Treat a fingerprint or content-hash change (`NetworkState`, `SecretsContentHash`, `MountState`, the agent-version label) as needing a stated migration reason: a live VM must be recreated exactly when its behaviour changed, and not otherwise.

The msb adapter keeps a currency rule: launcher-owned behaviour types stay distinct from pure-data aliases to SDK observations (see `specs/architecture/msb-seam.md`).

Production code reachable only from tests fails `make deadcode` unless it carries a reasoned `//deadcode:ignore`.

Treat a helper that deletes host files or takes host locks (for example under `msbtest/`) as security-sensitive. Require that it resolves containment through symlinks before any delete, deletes only under the directory it owns, attributes a resolver or installer error to that directory before acting on it, and takes locks by canonical identity so one process cannot acquire the same lock twice through an alias.
