---
description: 'Design and plan for #1395: replacing OwnsToolTree with OwnedToolPaths, selective tool-tree copies so launcher binaries stay root-owned, Hermes checkout/store dev-owned.'
read_if: 'Implementing #1395; changing ImageSpec ownership fields, agentToolTreeCopy, tool-tree COPY rendering, or the Hermes ownership contract.'
---

# Root-own launcher tool binaries for OwnsToolTree agents (#1395)

## Problem

Hermes sets `ImageSpec.OwnsToolTree`, so `agentToolTreeCopy` copies the whole agent tool tree with
`--chown=dev:dev`. `bin` (docker, dockerd, plugins, `bin/hermes`) becomes dev-owned and replaceable; a
compromised harness can tamper with launcher tooling and persist it on a retained VM. Hermes needs only
its checkout and tool store writable.

## Decision

- Replace `OwnsToolTree bool` with `OwnedToolPaths []string` (absolute paths under `/opt/agents-sandbox`).
  Empty means the agent owns nothing and the tree is copied root-owned as today. No bool remains.
- An agent with owned paths places every non-owned file under `bin`, so the renderer can copy:
  ```dockerfile
  COPY --from=agents-sandbox-agent /opt/agents-sandbox/bin /opt/agents-sandbox/bin
  COPY --chown=dev:dev --from=agents-sandbox-agent /opt/agents-sandbox/hermes /opt/agents-sandbox/hermes
  COPY --chown=dev:dev --from=agents-sandbox-agent /opt/agents-sandbox/hermes-home /opt/agents-sandbox/hermes-home
  ```
  Each file is read from the agent stage once; no root copy is overwritten and no layer duplicates tree
  bytes.
- `bin`, `libexec`, `staged-plugins` stay: `bin` is on `PATH` and holds every launcher binary;
  `libexec` holds the root-run helper at an absolute path; `staged-plugins` holds plugin binaries linked
  into Docker's plugin directory. `libexec` and `staged-plugins` come from their own stages root-owned
  and are not touched by the agent copy.
- `bin/hermes` stays root-owned: the shim only `exec`s the bundled launcher in the checkout and writes
  nothing to `bin`.

## Approaches considered

1. Whole-tree root copy, then overwrite owned subtrees with `--chown=dev:dev`: duplicates every owned
   file in a layer (`hermes-home` is the large store). Rejected.
2. Per-agent ownership table on `ImageSpec` listing every entry: restates each agent's install layout
   and edit drift. Rejected.
3. `OwnedToolPaths` plus the "everything non-owned lives under `bin`" install contract: one field, two
   render forms, owned files read once. Chosen.

## Consequences

- Hermes: `hermes` and `hermes-home` remain `dev:dev` for ledger, bytecode and tool-store writes;
  `bin` and `bin/hermes`, `bin/docker`, `bin/dockerd` are `root:root`, not writable by dev.
- Stateless agents are unchanged: one root-owned whole-tree copy.
- A future agent with a non-owned top-level entry besides `bin` needs a render extension; the contract
  is documented on the field.

## Plan

1. **`ImageSpec.OwnedToolPaths`** (`internal/agent/image.go`): remove `OwnsToolTree`, add
   `OwnedToolPaths []string` with the contract comment. Update `hermes.go` to
   `OwnedToolPaths: []string{hermesCheckout, hermesBuildHome}` and drop `OwnsToolTree: false` lines from
   the other profiles and their tests.
2. **`agentToolTreeCopy`** (`internal/sandbox/image/dockerfile.go`): empty owned paths emits the existing
   whole-tree copy; otherwise emit the root-owned `bin` copy and one `--chown=dev:dev` copy per owned
   path.
3. **Unit tests** (`internal/sandbox/image/dockerfile_test.go`): update
   `TestRenderDockerfileOwnsAgentToolTreeAtCopy` for Hermes to expect root-owned `bin` and dev-owned
   `hermes`/`hermes-home`; `TestRenderDockerfileNoChownForStatelessAgents` unchanged.
4. **Integration tests** (`internal/sandbox/image/render_integration_test.go`): `ownedPathsStubAgent`
   installs `bin/stub-marker` and `stub/marker`, sets `OwnedToolPaths: []string{"/opt/agents-sandbox/stub"}`;
   `TestRenderDockerfileOwnsToolTreeOnPreProvidedDevBase` asserts `bin` is `root:root` and `stub` is
   `dev:dev`.
5. **Docs**: `.operator-shared/specs/agents/hermes-agent.md`, `.operator-shared/specs/runner-image/image-composition.md`,
   `docs/runner-image.md`, and `changelog.d/<pr>.enhancement.md`.
6. **Verification**: `go test ./internal/agent/... ./internal/sandbox/image/...`; integration build of
   `ownedPathsStubAgent` and the Hermes image where Docker is available; `make check`. A Hermes smoke run
   (`make test-msb TEST=...`) where KVM is available to confirm checkout/store writes.

## Files

- Modify: `internal/agent/image.go`, `internal/agent/hermes.go`, other `internal/agent/*.go` profiles and
  their tests.
- Modify: `internal/sandbox/image/dockerfile.go`, `dockerfile_test.go`, `render_integration_test.go`.
- Modify: the three docs above.
