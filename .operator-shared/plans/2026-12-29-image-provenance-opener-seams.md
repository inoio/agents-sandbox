---
description: 'Plan for #1307: explicit profile binary for image provenance, one agent-version resolver, one Dockerfile render entry point, and a typed guest HTTP response at the opener seam.'
read_if: 'Working on #1307: ImageSpec.BinaryName, agentBinary/provenance, AgentVersionResolver/ResolveAgentVersion, RenderProjectDockerfile removal, or opener.GuestFetcher/HTTPResponse and session callback framing.'
---

# Image provenance/version and host-opener seams (#1307)

Issue: [inoio/agents-sandbox#1307](https://github.com/inoio/agents-sandbox/issues/1307).

## Context

Four implicit seams named in the issue:

1. **Agent binary for provenance.** `image.agentBinary` (`internal/sandbox/image/dockerfile.go`) takes the first
   word of `VersionCmd()` (`strings.Fields(provider.VersionCmd())[0]`), falling back to the profile name. The
   rendered `agentAdoptionBlock` uses it to decide `agent-source` (`tool` vs `user`), so editing a version probe
   changes image content and provenance, and `dockerfile-id`.
2. **Version resolution is duplicated.** `image.DefaultAgentVersionResolver` (`internal/sandbox/image/fetch.go`)
   returns `requested` when non-empty, else `agent.LatestVersion(ctx, a)`.
   `prepare.buildVersionResolver` and `prepare.agentVersionResolverFor`
   (`internal/sandbox/prepare/upgrade.go`) wrap the same rule around `prepare.agentLatestVersion`, `options.Seams.AgentLatestVersion`,
   and a package var. `cmd/agents-sandbox/commands_system.go` injects its own `agentVersionResolver`
   (`image.DefaultAgentVersionResolver`) into `image.BuildOptions.ResolveVersion`.
3. **Dockerfile render entry point is duplicated.** `image.RenderProjectDockerfile` is a pass-through alias of
   `image.RenderDockerfile`; callers are `image/preview.go` (`RunnerDockerfileID`), `cmd/agents-sandbox/commands_system.go`
   (`build dockerfile` preview), and tests.
4. **Opener depends on raw HTTP/1.1 bytes from the guest helper.** `opener.GuestFetcher` returns `[]byte`; the
   session adapter `session.guestFetcher` returns helper output from `http --include`; `opener.relayResponse`
   (`internal/opener/forward.go`) calls `http.ReadResponse` on those bytes and applies the header/redirect filter.
   `GuestFetcher`'s contract names the helper's wire format (`HTTP/1.1` status line, headers, blank line, body).

## Design

### 1. Explicit profile binary: `agent.ImageSpec.BinaryName`

Add `BinaryName string` to `agent.ImageSpec` (`internal/agent/image.go`). It is the binary name used for image
provenance (`agentAdoptionBlock`'s `command -v <binary>` and the `agent-source` file), not the version probe.
Each profile sets it to the command word its `VersionCmd()` currently starts with:

| Profile | `BinaryName` | `VersionCmd()` |
|---|---|---|
| `claude-code` | `claude` | `claude --version` |
| `codex` | `codex` | `codex --version` |
| `goose` | `goose` | `goose --version` |
| `grok-build` | `grok` | `grok --version` |
| `hermes` | `hermes` | `hermes --version` |
| `kimi-code` | `kimi` | `kimi --version` |
| `mistral-vibe` | `vibe` | `vibe --version` |
| `oh-my-pi` | `omp` | `omp --version` |
| `opencode2` | `opencode2` | `opencode2 --version` |
| `pi` | `pi` | `pi --version` |
| `qwen-code` | `qwen` | `qwen --version` |

`agentBinary(a agent.Resolved)` returns `a.Profile.ImageSpec().BinaryName`; an empty value (test or unknown
profile) falls back to the profile name, never to `VersionCmd` (the probe is not a binary source).
`agentAdoptionBlock` keeps `command -v <binary>` and the `case "$bin" in %s/*)` shape otherwise unchanged.
Rendered output is byte-identical for every real profile, so `dockerfile-id` and existing image identity do
not change.

### 2. One version resolver

One implementation lives in `image`:

```go
// AgentVersionResolver returns the agent release to bake, returning requested
// when non-empty and otherwise looking up the latest release.
type AgentVersionResolver func(ctx context.Context, a agent.Agent, requested string) (string, error)

// LatestReleaseLookup returns an agent's newest release.
type LatestReleaseLookup func(ctx context.Context, a agent.Agent) (string, error)

// DefaultLatestReleaseLookup is the production lookup (agent.LatestVersion).
var DefaultLatestReleaseLookup LatestReleaseLookup = agent.LatestVersion

// NewAgentVersionResolver builds the one resolver from a latest-release lookup.
func NewAgentVersionResolver(latest LatestReleaseLookup) AgentVersionResolver
```

The resolver returns `requested` when non-empty, else `latest(ctx, a)`. `DefaultAgentVersionResolver` is
replaced by `NewAgentVersionResolver(DefaultLatestReleaseLookup)`. `image.resolveAgentVersion` and the
`defaultAgentVersionResolver` package var stay as the test seam for direct image callers.

Callers:
- `prepare.buildOptions` (`internal/sandbox/prepare/prepare.go`) sets `ResolveVersion: image.NewAgentVersionResolver(agentLatestVersionFor(opts.Seams))`
  — no `buildVersionResolver` package var and no second `agentVersionResolverFor` closure; `upgrade.go` keeps only
  `agentLatestVersion` (the reset seam) and `agentLatestVersionFor(seams)`.
- `cmd/agents-sandbox/commands_system.go` keeps `agentVersionResolver` as the command-boundary seam, set to
  `image.NewAgentVersionResolver(image.DefaultLatestReleaseLookup)`.
- The upgrade check (`resolveBuildVersion` → `availableAgentUpgrade` → `checkAgentUpgrade`) keeps taking
  `latestVersion func(context.Context, agent.Agent) (string, error)`; `agentLatestVersionFor(opts.Seams)` is its
  only source. Tests keep overriding `agentLatestVersion` and `options.Seams.AgentLatestVersion`; the removed
  `buildVersionResolver` seam is replaced by injecting `options.Seams.AgentLatestVersion` in the tests that used it.

### 3. One render entry point

Delete `image.RenderProjectDockerfile`. `image.RenderDockerfile` (same signature) is the single render entry point
for build (`parseProjectDockerfile(...).render`), `RunnerDockerfileID`, and `build dockerfile` preview. Update
`internal/sandbox/image/preview.go`, `cmd/agents-sandbox/commands_system.go`, and the tests that reference the
alias.

### 4. Typed guest HTTP response at the opener seam

Add to `internal/opener`:

```go
// GuestResponse is the guest's HTTP answer to a replayed callback, already
// decoded from the guest helper's wire framing.
type GuestResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// GuestFetcher performs an HTTP GET for url inside the VM. Errors must not
// include url: it carries the authorization code.
type GuestFetcher func(ctx context.Context, url string) (GuestResponse, error)
```

`relayResponse(writer http.ResponseWriter, response GuestResponse, ownPort int) (string, error)` takes the
typed value. It keeps the exact filter: `Location` loopback/non-web block, `relayedHeaders` relay,
`Content-Security-Policy: sandbox; default-src 'none'`, `X-Content-Type-Options: nosniff`, status and body
write. The `http.ReadResponse` call and the `bufio`/`bytes`/`io.ReadAll` framing code leave `forward.go`.

The session adapter `session.guestFetcher` (`internal/sandbox/session/host_opener.go`) owns the framing: after
`guesthelper.Do(ctx, sb, request)` succeeds (with the existing IPv6 retry on `guesthelper.ErrConnect`), it
parses the helper's `http --include` bytes (`HTTP/1.1 <status> <reason>\r\n<headers>\r\n\r\n<body>`, chunked
bodies decoded) into `opener.GuestResponse`, with the same tolerances as today's `http.ReadResponse` path
(`io.ErrUnexpectedEOF` tolerated on the body; malformed framing is an error). Errors stay the generic
`"replaying the login callback in the VM failed"` so the URL never leaks. `forward.go` no longer mentions
`http --include` or HTTP/1.1 framing.

## Files

- `internal/agent/image.go` — `BinaryName` field + doc
- `internal/agent/{claudecode,codex,goose,grok_build,hermes,kimi_code,mistral_vibe,oh_my_pi,opencode2,pi,qwen_code}.go` — set `BinaryName`
- `internal/sandbox/image/dockerfile.go` — `agentBinary` reads `ImageSpec().BinaryName`; delete `RenderProjectDockerfile`
- `internal/sandbox/image/fetch.go` — `LatestReleaseLookup`, `DefaultLatestReleaseLookup`, `NewAgentVersionResolver`; drop `DefaultAgentVersionResolver`
- `internal/sandbox/image/preview.go` — call `RenderDockerfile`
- `internal/sandbox/prepare/upgrade.go` — drop `buildVersionResolver`/`agentVersionResolverFor`
- `internal/sandbox/prepare/prepare.go` — `buildOptions` uses `NewAgentVersionResolver(agentLatestVersionFor(opts.Seams))`
- `cmd/agents-sandbox/commands_system.go` — `agentVersionResolver` via `NewAgentVersionResolver`; `RenderDockerfile`
- `internal/opener/forward.go` — `GuestResponse`, typed `GuestFetcher`, typed `relayResponse`
- `internal/sandbox/session/host_opener.go` — parse helper framing into `opener.GuestResponse`
- Tests: `internal/sandbox/image/dockerfile_test.go`, `fetch_test.go`, `helpers_test.go`, `plan_test.go`,
  `preview_test.go`, `build_test.go`, `docker_build_test.go`; `internal/agent/*_test.go` (BinaryName is per-profile or
  table-pinned); `internal/sandbox/prepare/upgrade_test.go`, `prepare_sandbox_flow_test.go`;
  `internal/opener/forward_test.go`; `internal/sandbox/session/host_opener_test.go`;
  `cmd/agents-sandbox/cli_fixture_test.go`, `cli_build_test.go`, `cli_run_shell_test.go`, `cli_lifecycle_journey_test.go`.
- `changelog.d/<PR>.chore.md`

## Task 1: Explicit binary name

- Add `BinaryName` to `ImageSpec` and set it on every profile (table above).
- `agentBinary`: return `a.Profile.ImageSpec().BinaryName`, falling back to `a.Profile.Name()` when empty.
- Replace `dockerfile_test.go` `TestAgentBinaryFallsBackToProfileName` / `TestAgentBinaryUsesVersionCmdBinary`
  (and the `versionlessAgent`/`emptyVersionCmdAgent`/`binaryNamedAgent` fixtures) with:
  - `TestAgentBinaryUsesProfileBinaryName` — a profile with `ImageSpec{BinaryName: "agent-bin"}` renders
    `command -v agent-bin` in the adoption block regardless of its `VersionCmd` ("agent-bin --version" and a
    changed probe "agent-bin --probe" render identically for the provenance block).
  - `TestAgentBinaryIgnoresVersionCommand` — a profile whose `ImageSpec.BinaryName` is empty and whose
    `VersionCmd` is `"foo --version"` renders `command -v <profile-name>` and no `command -v foo` (the binary
    comes from profile data only).
  - A contract test in `internal/agent` that every registered profile has non-empty `ImageSpec().BinaryName`.
- Run `go test ./internal/sandbox/image ./internal/agent`.

## Task 2: One version resolver

- Add `LatestReleaseLookup`/`DefaultLatestReleaseLookup`/`NewAgentVersionResolver` to `image/fetch.go`; remove
  `DefaultAgentVersionResolver`; update `fetch_test.go` and `helpers_test.go`.
- `prepare`: delete `buildVersionResolver` and `agentVersionResolverFor`; `buildOptions` injects
  `image.NewAgentVersionResolver(agentLatestVersionFor(opts.Seams))`. Replace `prepare` tests that swapped
  `buildVersionResolver` with `options.Seams.AgentLatestVersion`; keep `TestAgentLatestVersionForSeamResolution`,
  `TestAgentLatestVersionAsksOnlyUpgradeCheckers`, and `TestBuildVersionResolverPrefersRequestedVersion` (renamed
  to assert `NewAgentVersionResolver(agentLatestVersionFor(nil))`).
- `cmd`: `var agentVersionResolver = image.NewAgentVersionResolver(image.DefaultLatestReleaseLookup)`.
  `withMockAgentVersionResolver` still installs the resolver on the command boundary and `runSeams.AgentLatestVersion`.
- Run `go test ./internal/sandbox/image ./internal/sandbox/prepare ./cmd/agents-sandbox`.

## Task 3: One render entry point

- Delete `RenderProjectDockerfile`; switch `preview.go`, `commands_system.go`, `preview_test.go`,
  `dockerfile_test.go` (`TestRenderProjectDockerfile*`) and any other test references to `RenderDockerfile`.
- `go test ./internal/sandbox/image ./cmd/agents-sandbox`, `grep -rn RenderProjectDockerfile` empty.

## Task 4: Typed opener response

- In `opener/forward.go`: add `GuestResponse`, change `GuestFetcher` to return `(GuestResponse, error)`,
  change `relayResponse` to take `GuestResponse` and drop the `http.ReadResponse` block. Update
  `forward_test.go`'s `recordingFetcher` to build a `GuestResponse` (response strings parsed with
  `http.ReadResponse` in the test helper only); add `TestRelayResponseRejectsUnsafeRedirect`-style coverage
  through the typed value and a `TestForwarderRelaysChunkedGuestResponse` equivalent where the body is already
  decoded.
- In `session/host_opener.go`: `guestFetcher` returns `opener.GuestFetcher`; parse the helper's included response
  bytes into `opener.GuestResponse` (status, headers, decoded body). Keep the IPv6 retry and the generic error.
- `session/host_opener_test.go`: `TestGuestFetcherReplaysCallbackWithHelper` asserts the typed status/header/body;
  the IPv6, host-rewrite, URL-redaction, and non-success-exit tests assert the typed error/empty response; add
  `TestGuestFetcherDecodesChunkedResponse` and `TestGuestFetcherRejectsMalformedFraming`.
- Run `go test ./internal/opener ./internal/sandbox/session`.

## Verification

- `make check`
- Add `changelog.d/<PR>.chore.md` and open the PR.

## Out of scope

- Image build behavior, Dockerfile contents, opener security policy, viewer/redirect rules.
