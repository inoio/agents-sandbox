---
description: 'Design spec for #263''s static Go guest helper: name and install path, embedded-source image stage, CLI verbs and exit-code contract, the Phase 1 typed HTTP/SSE host migration, and planned Phase 3 verbs.'
read_if: 'Implementing #263 or the agents-sandbox-guest helper: its Dockerfile stage and build context, the http/sse CLI and exit codes, the guesthelper host client and StdinBytes seam, typed HTTP requests replacing curl, or the later open, chmod/chown, and docker-ps verbs.'
---

# Go guest helper (#263)

Date: 2026-12-19
Status: proposed design — not implemented.

## Intent

#263 removes the in-guest runtime tools the launcher itself invokes. Phase 1 replaces every in-guest `curl` call
with a launcher-owned static Go binary, so a custom base needs neither `curl` nor a shell on the daemon, notification,
or host-opener paths. The acceptance criterion is unchanged: a custom base with no `curl`/`bash`/`jq` builds, and
`agents-sandbox run --agent opencode2 --worktree feature-x` runs with notifications.

The helper is one multi-verb binary installed with the image at
`/opt/agents-sandbox/bin/agents-sandbox-guest`. The launcher invokes it by **absolute path** through
`sb.Exec`/`sb.ExecStream` (and later `sb.ExecDetached` if a verb needs it), never through a shell, never through `PATH`.
It is pure Go stdlib, `CGO_ENABLED=0`, Linux-only in the guest. The host owns SSE framing, reconnect policy, retries,
JSON decoding, redirect policy for the host browser, and error wording; the helper only performs the guest-local
operations the launcher cannot perform from the host.

Phase 1 of this spec is the `http` and `sse` verbs plus the host request/stream migration. Phase 3's `open`,
`chmod`, `chown`, and `docker-ps` verbs share the binary and contract but land separately.

## Goals

- Remove `curl` from every launcher guest path: opencode2 daemon health, directory loading, worktree resolve/list/create,
  notify SSE stream and session-list seed, and host-opener callback replay.
- Replace shell command strings returned by agent capabilities with typed HTTP request specs; no shell quoting, no
  guest shell, no guest `curl` flags.
- Keep the runner-image build self-contained: helper source is embedded in the launcher, compiled into a cached image
  stage on the tool base, and copied into the final image as one static executable.
- Preserve existing behavior at every call site: timeouts, fail-on-status, response-body decoding, `::1` fallback, error
  classification, best-effort polling, reconnect behavior, and the "errors must never contain the callback URL" rule.
- Keep `go build ./cmd/agents-sandbox`, `go test ./...`, and `make check` working with no generated artifacts.

## Non-goals

- A general-purpose `curl` clone (cookies, resume, upload modes, auth negotiation, compression, redirect following).
- Publishing a daemon port or allowing guest egress in normal runs.
- Replacing `/bin/sh` in user hooks, the resolved login shell, volume scripts, or the interactive shell.
- Moving daemon/dockerd lifecycle off runtime-owned detached jobs.
- An `exec`, `find`/`remove`, `signal`, or standalone `sleep` verb: #1009 removed the `env`, `find`, and `pkill`
  dependencies, and the reaper uses the SDK `Touch` keepalive instead of `sleep`.
- The optional vsock transport for link opening; the Phase 3 `open` verb keeps the existing spool protocol.

## Anti-goals

- A helper that needs a shell, a PATH lookup, a base-provided binary, a host toolchain at image-build time, or a
  third-party Go module.
- Leaking a callback URL (which carries an authorization code), request headers, or bodies into stdout, stderr, or an
  error message.
- Parsing or reconnecting SSE inside the helper; `internal/notify` keeps framing and `Watch` keeps reconnects.
- Letting a base-provided binary shadow the helper: it is addressed by absolute path and lives in the tool-owned tree.
- Generating or checking in prebuilt helper binaries.

## Constraints

- `go.mod` pins Go 1.27.5; the helper uses only the standard library and must stay standalone (no imports from this
  module) so the image build can compile its source without the repo's module graph or network access.
- The image renderer has two builders: classic `docker`/podman and BuildKit. Both share one synthetic build context
  (`buildContextFiles()`), one Dockerfile render, and one `computeDockerfileID` source signature.
- The launcher already runs the resolved login shell (`#1029`) and keeps `/bin/sh` as an interactive/hook floor; Phase 1
  does not change that floor.
- The launch path's one-shot `Exec` output is bounded (~1 MiB by the SDK/exec collector); SSE uses `ExecStream`.
  One-shot helper responses stay within the existing JSON/response sizes.
- `msb` is the only guest transport seam; the helper never gets a new host socket or network path.

## Approaches considered

1. **Host-side HTTP with a published daemon port.** Publish the daemon port on host loopback in normal runs and call it
   with `net/http`. Rejected: it changes the VM surface (published port, reconfig fingerprint, auth exposure) and cannot
   reach a loopback-bound OAuth callback listener inside the guest; the design comment settled on no published port and
   no guest egress.
2. **Ship a static `curl` or a third-party Go HTTP CLI.** Rejected: a curl binary has maintenance and PATH-precedence
   costs; a general CLI library (`gocurl`, etc.) is a broad dependency for a handful of loopback requests. SSE framing
   already lives on the host, so the helper needs only plain `net/http` and `io.Copy`.
3. **Multi-verb binary vs one binary per verb.** One binary is chosen: one artifact to install, test, and version, one
   flag/exit/stderr contract, and Phase 3 verbs reuse the same framing and security rules. The cost is a dispatch table
   and one shared `main` package; the code is kept small and focused inside it.
4. **Delivery: prebuilt binaries embedded in the launcher vs embedded source compiled in an image stage.** Embedded
   source compiled in a cached image stage is chosen. Prebuilt binaries would require generated files present before
   every `go build`/`go test`/`golangci-lint` run (or checked-in binaries), add release-pipeline cross-build work, and
   make the rendered build context depend on the host arch. Compiling embedded source keeps the repo toolchain simple
   and the build context reproducible; the tradeoff is a one-time Go toolchain download in a cached tool-base layer
   and a build stage in every runner-image build. The final image carries only the helper binary, never the toolchain.

## Binary contract

- **Identity:** `agents-sandbox-guest`. **Install path:** `/opt/agents-sandbox/bin/agents-sandbox-guest`, mode `0755`,
  root-owned. No setuid/capabilities. It runs as the invoking user (`dev` normally; root only for verbs that require
  it).
- **Invocation:** `agents-sandbox-guest <verb> [flags] [arguments...]`. Missing/unknown verb or bad flags exits `2` with
  usage on stderr. Phase 3's aliases (`xdg-open`, `x-www-browser`, `sensible-browser`) dispatch to `open` when invoked
  through a symlink/copy with that argv[0]; that detection is additive and not in Phase 1.
- **No shell:** the helper never invokes `sh`, never expands globs or variables, and never resolves another executable
  by PATH in Phase 1. Arguments are passed directly; bodies are passed on stdin (the host wrapper sets
  `msb.ExecRequest.StdinBytes`; see below).
- **Streams:** stdout carries only the verb's response/output (JSON body, SSE bytes, raw response, or a later verb's
  output). stderr carries only a short diagnostic. No verbose logging, no request/response dumping, no panic text.
- **Error hygiene:** helper diagnostics and the host's wrapped errors never contain the request URL (including path and
  query), header values (including `Authorization`), or request/response bodies. A status rejection prints only the
  numeric status (e.g. `HTTP status 503`); transport errors use a fixed reason class. The opener URL carries an OAuth
  code and must never be echoed.
- **No ambient network policy:** the HTTP client uses no environment proxy (`Proxy: nil`), never follows redirects
  (`CheckRedirect` returns `http.ErrUseLastResponse`), and disables automatic `Accept-Encoding`/gzip decompression
  (`DisableCompression: true`). It accepts only `http` and `https` URLs. Connections are made directly to the loopback
  target the caller supplies.
- **Exit codes** (stable contract shared by the helper and host wrapper; host constants are pinned by a test):

  | Code | Meaning |
  |---|---|
  | `0` | Success: response completed and passed the fail policy; or the stream ended cleanly. |
  | `1` | Operational failure not classified below (request/response read failure, stdout write failure, later verb I/O failure). |
  | `2` | Usage or invalid request configuration (unknown verb, bad flag, malformed URL/header/mode). |
  | `3` | Connection setup failed (dial, DNS, connection refused, TLS handshake). |
  | `4` | The request deadline expired (connect, headers, or body read). |
  | `5` | `--fail-on-status` rejected the response status (outside 2xx); response body is not written. |

## Build and delivery

- **Source:** a self-contained `package main` at `internal/sandbox/image/guestcmd`, with files split by responsibility
  (`main.go` dispatch, `http.go`, `sse.go`, later `open.go`/`fs.go`/`docker.go`) and unit tests alongside. It imports
  only the standard library; a boundary test or import scan fails if it gains a repo or third-party import.
- **Embedding and identity:** `internal/sandbox/image` embeds the guestcmd production `.go` files (excluding
  `*_test.go`) and exposes them as build-context files. `buildContextFiles()` remains the single source of truth for the
  context tar, BuildKit filesync, and `computeDockerfileID`: helper source edits and Go-version bumps change the rendered
  Dockerfile or context-file bytes and therefore invalidate a warm image. The build-context tar and BuildKit writer
  carry the helper source under a `guestcmd/` subdirectory (adding parent-directory creation to the BuildKit writer is
  required); file modes are `0644`.
- **Reserved stage:** add `agents-sandbox-guest` to the renderer's reserved stage aliases; emit the stage for **every**
  runner image (every agent uses the helper for the host opener once `curl` is gone). A project Dockerfile naming or
  building on it is refused like other reserved aliases.
- **Stage** (built on `agents-sandbox-toolbase`, so build-time CA trust and no base dependency are inherited):

  ```dockerfile
  FROM agents-sandbox-toolbase AS agents-sandbox-guest
  USER root
  ARG GUEST_HELPER_GO_VERSION=1.27.5
  RUN set -e; case "$(uname -m)" in \
        x86_64) goarch=amd64 ;; \
        aarch64) goarch=arm64 ;; \
        *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
      esac; \
      curl -fsSL "https://go.dev/dl/go${GUEST_HELPER_GO_VERSION}.linux-${goarch}.tar.gz" \
        | tar -C /usr/local -xzf -
  COPY guestcmd /src/guestcmd
  RUN set -e; cd /src/guestcmd; \
      printf 'module agents-sandbox-guest\n\ngo 1.27\n' > go.mod; \
      CGO_ENABLED=0 GOOS=linux GOTOOLCHAIN=local GOPROXY=off \
        /usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o /out/agents-sandbox-guest .
  ```

  The rendered `ARG` default is a renderer constant (like `nodeVersion`, `dockerVersion`); a test keeps it equal to
  `.go-version`. The toolchain-install `RUN` is a separate cached layer from the source `COPY`/build, so editing helper
  source re-runs only the compile layer; the layer caches across projects and agents. The binary is static
  (`CGO_ENABLED=0`), stripped, and needs no network at compile time (`GOPROXY=off`, `GOTOOLCHAIN=local`).
- **Runner copy:** in `runnerStage`, after the agent tool-tree copy and before the finalization/check blocks, copy
  `--from=agents-sandbox-guest /out/agents-sandbox-guest /opt/agents-sandbox/bin/agents-sandbox-guest`. It stays
  root-owned/0755 and is addressed by absolute path, so a base-provided `agents-sandbox-guest` cannot shadow it.
  Document the stage and tool in the image composition spec and `docs/runner-image.md`.

## Phase 1 verbs

### `http`

`agents-sandbox-guest http [flags] URL`

One-shot request. Flags:

| Flag | Meaning |
|---|---|
| `--method METHOD` | HTTP method, default `GET`. |
| `--header "Name: Value"` | Repeatable; adds a header (split on the first colon; reject malformed names/values and CR/LF injection). Multiple flags preserve order. No implicit `Authorization` or `Content-Type`; the caller sets them. |
| `--timeout DURATION` | Go duration (`0` = no timeout). Bounds the whole request: connect, response headers, and response-body read. A deadline maps to exit `4`. |
| `--body-stdin` | Read the request body from stdin until EOF before sending; otherwise no body. |
| `--fail-on-status` | Treat a non-2xx final response as failure: write no body to stdout, print `HTTP status <code>` to stderr, exit `5`. Without this flag any HTTP status is a successful response. |
| `--include` | Write a complete HTTP/1.1 response (status line, headers, blank line, body) for the opener's `http.ReadResponse` parse instead of body-only. |

Behavior:

- Client settings are the contract above: no proxy, no redirect follow, no automatic gzip/`Accept-Encoding`, only
  `http`/`https`, direct connection. If `--body-stdin` is set, the body is fully read and sent with its length (no chunked
  request needed).
- Default output is the response body bytes verbatim (`Content-Encoding` is preserved and not decoded; transfer encoding
  is decoded by the HTTP client because a synthetic response must not double-frame). `io.Copy` the body to stdout so
  large one-shot responses stream; write errors exit `1`.
- `--include` writes `HTTP/1.1 <code> <text>\r\n`, then the response headers with hop-by-hop/framing headers
  (`Transfer-Encoding`, `Connection`, `Keep-Alive`, `Proxy-Connection`, `Trailer`, `Upgrade`) removed and duplicate
  values preserved. It then writes either `Content-Length: <n>` when known, or chunked framing (`Transfer-Encoding:
  chunked` plus chunks and terminator) when the length is unknown, then the decoded body bytes exactly as received.
  This is deliberately a canonical response, not curl `--raw` byte framing: the host's `http.ReadResponse` must decode
  the body exactly once. Status text falls back to `http.StatusText` when the upstream (e.g. HTTP/2) carries none.
  Redirects stay in the response for the host to inspect and relay or block.
- Exit mapping: URL/flag/header validation `2`; connect/DNS/TLS failures `3`; deadline `4`; status rejection under
  `--fail-on-status` `5`; other request/read/write failures `1`; success `0`.
- Diagnostics never echo the URL, headers, or body.

### `sse`

`agents-sandbox-guest sse [--header "Name: Value" ...] [--timeout DURATION] URL`

- `GET` only, no request body. Same client settings as `http` (no proxy, no redirect follow, no compression).
- Requires a 2xx response; otherwise print only `HTTP status <code>` to stderr and exit `5` without streaming a body.
- Copies the response body to stdout as it arrives (each read written immediately and flushed; no line buffering, no SSE
  parsing, no reconnection). The host's scanner sees raw bytes.
- No default timeout: an SSE stream is long-lived and ends when the host cancels the stream (the SDK kills the process)
  or the daemon closes it. If `--timeout` is supplied, it bounds the request/response deadline and maps to exit `4`.
- Clean EOF exits `0`; connect failure `3`; read/write failure `1`; usage `2`.

## Host client and seam

- **Shared request value:** add a small stdlib-only request type (in `internal/sandbox/guest`, the leaf package both
  `agent` and the sandbox packages already share) with `Method`, `URL`, `Header` (`http.Header`), `Body []byte`,
  `Timeout time.Duration`, `FailOnStatus bool`, and `Include bool`. The installed helper path constant lives beside it.
  The helper's numeric exit constants live in the host client and are duplicated in the standalone helper package with
  a unit test pinning the values.
- **Host wrapper:** a new `internal/sandbox/guesthelper` package owns command construction and execution:
  - `Do(ctx, sb, req) ([]byte, error)` builds the helper argv, sets `StdinBytes` when `req.Body != nil`, calls
    `sb.Exec(ctx, guest.HelperPath, argv, msb.ExecRequest{StdinBytes: req.Body})`, and maps helper exit codes to
    typed sentinel errors (`ErrConnect`, `ErrTimeout`, `ErrHTTPStatus`, `ErrFailed`, with usage mapped to `ErrFailed`
    or an internal error). Error text includes the sanitized stderr reason, never the URL/headers/body.
  - `OpenStream(ctx, sb, req) (msb.StreamHandle, error)` builds the `sse` argv and calls `sb.ExecStream`.
  - Command construction is direct argv, no quoting, no shell; flags are emitted from the typed request
    deterministically (`--method`, repeated `--header`, `--timeout`, `--fail-on-status`, `--include`, `--body-stdin`).
  - `msb.ExecRequest` gains `StdinBytes []byte`, projected to `msbSdk.WithExecStdinBytes` in `execOptions`; update the
    field-projection drift register and tests (`StdinBytes` moves from `execNotModeled` to `execProjected`). The
    launcher does not set `StdinPipe` and `StdinBytes` together; the SDK's last-option-wins rule is not relied on.
- **Capability refactor:** replace command-string methods with typed requests (see `internal/agent`):
  - `DaemonProvider.DaemonHealthCmd() string` → `DaemonHealthRequest() guest.HTTPRequest`.
  - `DirectoryLoader.DirectoryLoadCmd(target) string` → `DirectoryLoadRequest(target) guest.HTTPRequest`.
  - `WorktreeProvider.WorktreeResolveCmd/WorktreeListCmd/WorktreeCreateCmd` → `WorktreeResolveRequest` /
    `WorktreeListRequest` / `WorktreeCreateRequest` returning `guest.HTTPRequest`.
  - `EventStreamSpec.StreamCommand` → `StreamRequest guest.HTTPRequest`; `SessionListSpec` pairs a `guest.HTTPRequest`
    with its parser (`NewSessionList(request, parse)`), with a `Request()` accessor.
  - Remove `GuestToolRequirer`, `AsGuestToolRequirer`, `Resolved.GuestTools`, `opencode2Profile.GuestTools`, and
    `daemonGuestTools`: opencode2 was the only implementer and its curl requirement goes away. Keep `RuntimeLibs` and
    `launcherGuestTools` (now only `tar`).
  - `AttachCommand`/`shellQuote` are untouched by this spec (Phase 2 #1029 already resolved the login shell; direct argv
    attach remains separate).

## Phase 1 call-site migration

| Caller | Request | Method/URL | Headers | Timeout | Fail on status | Output |
|---|---|---|---|---|---|---|
| `detached` daemon health (`opencode2`) | `DaemonHealthRequest` | `GET http://127.0.0.1:4096/api/info` | Basic auth | `2s` | no | body parsed by `DaemonHealthParse` |
| `session` directory load | `DirectoryLoadRequest(target)` | `GET http://127.0.0.1:4096/api/plugin?location[directory]=<encoded>` | Basic auth | `5s` | no | body parsed by `DirectoryLoadParse` |
| `vm` worktree resolve | `WorktreeResolveRequest(target)` | `GET .../api/location?location[directory]=<encoded>` | Basic auth | `30s` | yes | body parsed by `WorktreeParseProject` |
| `vm` worktree list | `WorktreeListRequest(project)` | `GET .../api/worktree?projectID=<encoded>` | Basic auth | `30s` | yes | body parsed by `WorktreeParseList` |
| `vm` worktree create | `WorktreeCreateRequest(spec, project)` | `POST .../api/worktree` | Basic auth + `Content-Type: application/json` | `30s` | yes | body built in Go, JSON on stdin; parsed by `WorktreeParseDir` |
| `notify` event stream | `EventStreamSpec.StreamRequest` | `GET .../api/event` | Basic auth | none | no | `sse` stream to host scanner |
| `notify` seed | `SessionListSpec` request | `GET .../api/session` | Basic auth | `30s` | yes | body parsed by `SessionListSpec.Parse` |
| host opener replay | direct request in `session/guestFetcher` | `GET <guest callback URL>` | none | `110s` | no | `--include` raw response bytes parsed by `opener.relayResponse` |

All opencode2 requests use the fixed `opencode:opencode` basic credential encoded into an `Authorization: Basic ...`
header (the helper has no `--user` flag). URL query values are built with `net/url`, not `shellQuote`. Existing JSON
parsers stay in the owning agent and are unchanged.

Call-site behavior to preserve:

- **Health:** the health probe's `parseOpencode2Health` still receives the body even on an HTTP error (no fail flag);
  the detached job's readiness loop, timeout, and verbose diagnostics stay. A connect/timeout error maps to the probe
  result without shelling.
- **Directory load:** `session/awaitDirectoryLoaded` keeps its 15s total wait, 100ms poll, keepalive, best-effort
  behavior, and warning. A helper timeout (`ErrTimeout`) means "not loaded yet" and retries; any other error ends the
  wait with verbose logging. Drop `curlTimeoutExitCode` and its curl comment.
- **Worktree:** resolve/list/create errors stay closed-fail; a failed or unparsable list aborts rather than reading as
  no worktrees; the resolve retry deadline/delay and base validation are unchanged. Transient resolve failures are
  recognized by typed helper errors (`ErrConnect`, `ErrHTTPStatus`, `ErrTimeout`) instead of curl exit codes 7/22/28;
  remove `isTransientResolveExitCode`'s curl naming. Error messages retain the helper's status/reason text of the
  request where they currently include stderr, without the URL.
- **Notify:** `notify.StreamOpener` becomes typed request-based (`Do`/`OpenStream` or equivalent); `watchOnce` opens
  the SSE request and runs the seed request through it. SSE framing (`parseSSEBlock`), tracking, reconnect
  policy/backoff, transient reset, and best-effort seeding are unchanged. `streamReader` treats a non-zero helper exit
  or stream failure as a drop, exactly as it treats a curl stream exit today.
- **Host opener:** `session/guestFetcher` calls `guesthelper.Do` with `Include: true`, `Timeout: 110s`, and no fail
  flag. It retries the IPv6 URL when the IPv4 attempt fails with `ErrConnect` (the replacement for curl exit 7), and
  preserves the generic error wording that never includes the URL. `opener.relayResponse` continues to parse the
  response with `http.ReadResponse`.
- **Image build checks:** remove the `curl` entry from `launcherGuestTools` (keep `tar` and its check), delete
  `guestToolsBlock` and its renderer call now that `GuestToolRequirer` has no implementers, and update the
  `dockerAdoptionBlock`/`pluginLinkBlock` build-time HTTP-only checks as unaffected. The helper stage is emitted before
  the runner stage.

## Documentation and observability

- Update `docs/runner-image.md`: add the `agents-sandbox-guest` tool stage and shipped path; remove the custom-base
  `curl` requirements for the daemon agent and host opener; keep the `tar` requirement and the POSIX login-shell
  contract. `docs/configuration/launcher.md` and `docs/configuration/opening-links.md` lose their `curl` requirements.
- Fold the durable clauses into the owning `.operator-shared` specs when the work lands: runner-image composition
  (stage/tool/build context), docker-engine final-stage checks (`GuestToolRequirer` removal), agents/opencode2 (typed
  requests), agents/notify (`StreamRequest`/seed request), and the agent-link-opening guide (helper callback replay).
- Add a `changelog.d/<PR>.changed.md` fragment when the code lands. Verbose logs may name the helper path/verb and
  exit class, but never URLs, headers, or bodies.

## Phase 3 extension register

These verbs are not part of the Phase 1 PR; their CLI and security discipline are the same binary contract. Each lands
with the call-site migration that removes its tool row from the #263 floor.

- **`open`** — compiled replacement for `internal/sandbox/image/data/xdg-open.sh`. Installed as
  `/usr/local/bin/xdg-open` (plus `x-www-browser`/`sensible-browser` symlinks) pointing at the helper, dispatching to
  `open` by argv[0]. Keeps the spool directory/env (`AGENTS_SANDBOX_OPEN_SPOOL`, default
  `/home/dev/.local/state/agents-sandbox/open`; `AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS`, default 80), the `.id.tmp` →
  `.request` atomic write, `.response` polling at 100ms, request id format (24 lowercase hex characters from 12
  random bytes), target-size limit, and exit codes/messages
  (0 opened, 1 usage/oversized, 3 no launcher/spool failure, 4 refused/failed). Uses only Go stdlib (`os`, `time`,
  `crypto/rand`); no shell. Delete the shim script and its shell tests once the Go shim passes the same round-trip
  tests. The spool protocol and host `opener.Watcher` stay unchanged; vsock is out of scope.
- **`chmod` / `chown`** — root-capable filesystem verbs replacing coreutils in reprovision (`applyFileModes`,
  `chmodFile`, state defaults), rootless-dockerd prepare, and the volume copy script. `chmod MODE PATH...` accepts
  octal modes; `chown [-R] OWNER[:GROUP] PATH...` resolves names from `/etc/passwd`/`/etc/group` and supports numeric
  IDs, preserving the current non-recursive and recursive call-site semantics. Validation/usage errors exit 2;
  filesystem errors exit 1.
- **`docker-ps`** — replaces the launcher's `docker info` readiness and `docker ps -q` probes. Reads
  `DOCKER_HOST` if it is a `unix://` socket (default `/var/run/docker.sock`), calls the Docker Engine API
  `GET /containers/json?all=false` over a Unix-dial `http.Transport`, and prints one running container ID per line.
  Exit 0 when the API answers (even an empty list, which also proves readiness); non-zero on missing socket/API error
  with a short sanitized stderr. Runs as `dev` so it uses the rootless socket.

## Verification

- **Helper unit tests** (stdlib `httptest` servers): default body output, method/header/body-on-stdin, repeated
  headers, `--timeout` exit 4, `--fail-on-status` exit 5 and suppressed body, status/body pass-through without fail,
  `--include` framing round-trips through `http.ReadResponse` (known length and chunked/unknown length, duplicates,
  redirects, `Content-Encoding` preserved), no redirect follow, no proxy use despite `HTTP_PROXY`, no automatic gzip,
  SSE streaming/non-2xx/exit behavior, malformed URL/header exit 2, URL/header/body redaction in stderr, and exit-code
  constants matching the host wrapper.
- **Host wrapper tests** using `msbtest.MockSandbox`: exact absolute path and argv (no `Shell` calls), `StdinBytes`
  carried for bodies, exit-to-sentinel mapping, and errors omitting the URL; `msb` translate tests pin
  `StdinBytes`/`WithExecStdinBytes`.
- **Caller tests:** agent profile request specs (method/URL/headers/timeouts/fail flags; no `curl` strings), parsers
  unchanged; `detached` health, `directory_load`, `worktree` (resolve retry/fail-closed), `notify` (seed/stream/reconnect
  with typed request fakes), and `host_opener` (`::1` fallback on `ErrConnect`, include parse, no-URL errors).
- **Image tests:** render includes the `agents-sandbox-guest` stage for every agent, forbids project use, copies the
  binary into `/opt/agents-sandbox/bin`, keeps `curl` out of `launcherGuestTools`, embeds the helper source files in
  both context paths, changes `computeDockerfileID` on a source edit, and pins the Go version to `.go-version`.
  Integration build proves the binary runs in the final image (`CGO_ENABLED=0`, executable) and that a base without
  `curl` builds; an msb/harness journey or acceptance test covers `run --agent opencode2 --worktree feature-x` with
  notifications on a curl-less custom base.
- **Gate:** `make check` and (host) `make test-msb`, plus `make check-docs`/`brain-check` for the spec and docs
  updates.

## Resolved calls and remaining work

Resolved in this spec: helper name/path; embedded-source image-stage delivery; one multi-verb binary; stable exit codes
`0/1/2/3/4/5`; stdin request bodies via a new `msb.ExecRequest.StdinBytes` projection; canonical `--include` response
instead of curl `--raw`; Phase 1 scope is `http` + `sse`; Phase 3 verb contracts are registered above.

Remaining work for the implementation plan: task breakdown and file-level order (helper package + tests, image
stage/context, msb `StdinBytes`, host client, agent capability refactor, call-site migrations, docs/changelog, msb
verification), plus the Phase 3 follow-up issues for `open`, `chmod`/`chown`, and `docker-ps`.
