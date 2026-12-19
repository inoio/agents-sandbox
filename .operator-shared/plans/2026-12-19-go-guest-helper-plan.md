# Go Guest Helper Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace every launcher in-guest `curl` invocation with the static `agents-sandbox-guest` helper and typed host HTTP requests, so a custom runner base needs no `curl` for opencode2, notifications, or host-opener callback replay.

**Architecture:** A pure-stdlib Go `package main` under `internal/sandbox/image/guestcmd` provides `http` and `sse` verbs and is embedded as source into a cached Dockerfile stage that compiles a static binary into `/opt/agents-sandbox/bin/agents-sandbox-guest`. A host `guesthelper` package converts typed `guest.HTTPRequest` specs into direct argv executions of that binary, and opencode2, notify, worktree, directory-load, detached-health, and host-opener call sites consume the typed API instead of shell command strings.

**Tech Stack:** Go 1.27.5 standard library, existing `msb` sandbox seam, Dockerfile renderer and build-context files, `httptest` and `msbtest` unit fakes, integration/msb tests.

**Spec:** `.operator-shared/plans/2026-12-19-go-guest-helper.md`

## Global Constraints

- Helper install path: `/opt/agents-sandbox/bin/agents-sandbox-guest`; invoked by absolute path through `sb.Exec`/`sb.ExecStream`, never through a shell or PATH.
- Helper is Linux, pure Go stdlib, `CGO_ENABLED=0`, no repo or third-party imports, no generated or checked-in binaries.
- Image delivery: embedded source in `buildContextFiles()`, pinned `GUEST_HELPER_GO_VERSION=1.27.5`, reserved stage alias `agents-sandbox-guest` emitted for every runner image.
- Exit codes: `0` success, `1` operational failure, `2` usage/invalid request, `3` connect failure, `4` timeout, `5` HTTP status rejected.
- HTTP client contract: no environment proxy, no redirect follow, no automatic gzip/`Accept-Encoding`/decompression, only `http`/`https`; diagnostics never contain URL, headers, or bodies.
- Add `StdinBytes []byte` to `msb.ExecRequest`, projected with `msbSdk.WithExecStdinBytes`; do not use `StdinPipe` and `StdinBytes` together.
- Preserve call-site behavior: directory-load timeout retry, worktree closed-fail and transient retries, notify framing/reconnect/seed, opener `::1` fallback and URL-free errors, detached health verbose diagnostics.
- Phase 1 only: ship `http` and `sse`. The Phase 3 `open`, `chmod`/`chown`, and `docker-ps` verbs are follow-up work and must not be added here.
- Use `make fmt` and `make lint` (never `go fmt`/`go vet`); final gate is `make check`. Targeted tests use `go test -tags microsandbox_ffi_path <packages>`.

## Review Focus

- **Callback URL containing an authorization code** in a timeout, connect error, bad redirect, or malformed response: helper stderr and every host error must omit the URL, query, headers, and body. Tasks 2, 3, and 8 pin this.
- **Ambient environment and server behavior** — `HTTP_PROXY` set, a 3xx response, a gzip `Content-Encoding`, and repeated headers: the helper must connect directly, return redirects to the host, preserve encodings, and keep duplicate headers. Tasks 2 and 3 pin this.
- **Helper failure classes** — connect, timeout, and rejected HTTP status versus malformed invocation or permanent request errors: transient classification must retry only the intended worktree/directory-load failures and never turn a failed worktree list into "no worktrees". Task 6 pins this.
- **Curl-less custom base** — a base image with no `curl` builds an image whose helper executes in the final stage despite `CGO_ENABLED=0` and the source stage living outside the runner lineage. Tasks 4 and 10 pin this.
- **`--include` response framing** — known length, unknown/chunked length, duplicate headers, 204/304/no-body, and a truncated body: host `http.ReadResponse` must parse the body exactly once and report malformed/truncated replies. Tasks 3 and 8 pin this.

---

### Task 1: Shared guest helper contract and `msb.ExecRequest.StdinBytes`

**Files:**
- Create: `internal/sandbox/guest/helper.go`
- Test: `internal/sandbox/guest/helper_test.go`
- Modify: `internal/sandbox/msb/requests.go`
- Modify: `internal/sandbox/msb/translate.go`
- Test: `internal/sandbox/msb/translate_test.go`

**Interfaces:**
- Consumes: existing `msbSdk.WithExecStdinBytes([]byte) ExecOption` from microsandbox SDK v0.8.7.
- Produces: `guest.HelperPath`, `guest.ExitOK/ExitFailure/ExitUsage/ExitConnect/ExitTimeout/ExitHTTPStatus`, `guest.HTTPRequest`, and `msb.ExecRequest.StdinBytes`.

- [ ] **Step 1: Write the failing contract tests**

Create `internal/sandbox/guest/helper_test.go`:

```go
func TestHelperContractConstants(t *testing.T) {
	if HelperPath != "/opt/agents-sandbox/bin/agents-sandbox-guest" { t.Fatalf(...) }
	want := []int{0, 1, 2, 3, 4, 5}
	got := []int{ExitOK, ExitFailure, ExitUsage, ExitConnect, ExitTimeout, ExitHTTPStatus}
	if !slices.Equal(got, want) { ... }
}
```

In `internal/sandbox/msb/translate_test.go`, extend `TestExecOptionsProjectRequest` with `StdinBytes: []byte("payload")` and assert `string(cfg.StdinBytes) == "payload"`; also assert `cfg.StdinPipe` is false when `StdinBytes` is provided and move `StdinBytes` from `execNotModeled` to `execProjected` in the drift registers (the reflection test must fail until updated).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/guest ./internal/sandbox/msb`
Expected: FAIL with undefined `HelperPath`/`HTTPRequest` and missing `StdinBytes` field.

- [ ] **Step 3: Implement the shared contract and projection**

In `internal/sandbox/guest/helper.go`, define:

```go
const HelperPath = "/opt/agents-sandbox/bin/agents-sandbox-guest"

const (
	ExitOK         = 0
	ExitFailure    = 1
	ExitUsage      = 2
	ExitConnect    = 3
	ExitTimeout    = 4
	ExitHTTPStatus = 5
)

type HTTPRequest struct {
	Method       string
	URL          string
	Header       http.Header
	Body         []byte
	Timeout      time.Duration
	FailOnStatus bool
	Include      bool
}
```

Add `StdinBytes []byte` to `msb.ExecRequest`; in `execOptions`, when `r.StdinBytes != nil`, append `msbSdk.WithExecStdinBytes(r.StdinBytes)`. Update `execProjected`/`execNotModeled` and the doc comments in `requests.go`/`translate.go`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/guest ./internal/sandbox/msb`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/guest/helper.go internal/sandbox/guest/helper_test.go internal/sandbox/msb/requests.go internal/sandbox/msb/translate.go internal/sandbox/msb/translate_test.go
git commit -m "feat(guest): add helper contract and exec stdin bytes"
```

---

### Task 2: Helper CLI dispatch and `http` verb core

**Files:**
- Create: `internal/sandbox/image/guestcmd/main.go`
- Create: `internal/sandbox/image/guestcmd/http.go`
- Test: `internal/sandbox/image/guestcmd/main_test.go`
- Test: `internal/sandbox/image/guestcmd/http_test.go`

**Interfaces:**
- Consumes: `guest.HelperPath`/exit values conceptually (the production helper holds private numeric constants; a same-package test imports `internal/sandbox/guest` to pin them).
- Produces: `run(args []string, stdin io.Reader, stdout, stderr io.Writer) int`; `runHTTP(args []string, stdin io.Reader, stdout, stderr io.Writer) int`; private client/error helpers reused by Task 3.

- [ ] **Step 1: Write the failing tests**

Create `main_test.go` with:

```go
func TestRunUnknownVerbIsUsage(t *testing.T) { /* run([]string{"nope"},...) == 2; stderr contains "usage" */ }
func TestRunNoArgsIsUsage(t *testing.T)
func TestHelperExitConstantsMatchGuestContract(t *testing.T) {
	if exitOK != guest.ExitOK || exitFailure != guest.ExitFailure || ... { t.Fatal(...) }
}
```

Create `http_test.go` with `httptest.NewServer` cases covering:

```go
func TestHTTPDefaultPrintsBodyAndSendsMethodHeadersBody(t *testing.T)
func TestHTTPStatusNon2xxSucceedsWithoutFailFlag(t *testing.T)       // 404 body on stdout, exit 0
func TestHTTPFailOnStatusSuppressesBodyAndExits5(t *testing.T)        // exit 5, stderr "HTTP status 503", stdout empty
func TestHTTPTimeoutExits4WithoutLeakingURL(t *testing.T)             // slow handler > --timeout, token absent from stderr
func TestHTTPConnectFailureExits3WithoutLeakingURL(t *testing.T)     // closed listener, token absent from stderr
func TestHTTPRejectsInvalidURLAndHeader(t *testing.T)                 // exit 2 for ftp://, CR/LF header, bad flag
func TestHTTPIgnoresProxyEnvironment(t *testing.T)                    // t.Setenv("HTTP_PROXY", bad); server still receives request
func TestHTTPDoesNotFollowRedirect(t *testing.T)                      // 302 target handler count stays 0
func TestHTTPPreservesEncodedBodyWithoutAutoGzip(t *testing.T)        // gzip bytes + Content-Encoding gzip pass through; no Accept-Encoding added
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image/guestcmd`
Expected: FAIL with undefined `run`, `exitOK`, `runHTTP`.

- [ ] **Step 3: Implement dispatch and `http`**

In `main.go`: `func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }`; private `exitOK..exitHTTPStatus` constants `0..5`; `run` dispatches only `"http"` for now (Task 3 adds `"sse"`) and returns `exitUsage` with a short usage line on stderr for no args/unknown verb.

In `http.go`: use `flag.NewFlagSet("http", flag.ContinueOnError)` with `fs.SetOutput(stderr)` and a repeatable `--header` flag value. Flags in this task: `--method` (default `GET`), `--header`, `--timeout` (`time.Duration`, default 0), `--body-stdin`, `--fail-on-status`; Task 3 adds `--include`. Validate exactly one URL positional; accept only `http`/`https` scheme; validate header names/values against CR/LF and malformed tokens. Build one `http.Client` with `Transport: &http.Transport{Proxy: nil, DisableCompression: true}` and `CheckRedirect: func(...) error { return http.ErrUseLastResponse }`; apply `--timeout` through `context.WithTimeout` around the request and body read. Read stdin into `[]byte` only when `--body-stdin` is set; pass `bytes.NewReader(body)` to `http.NewRequestWithContext`. On request/transport errors classify without formatting `err.Error()` into output: deadline/`net.Error.Timeout` → `exitTimeout`; dial/DNS/connection-refused (`*net.OpError` with dial op, `*net.DNSError`, `syscall.ECONNREFUSED`) → `exitConnect`; else `exitFailure`. Map `--fail-on-status` non-2xx to `exitHTTPStatus` with `HTTP status <code>` on stderr and no stdout body. Otherwise copy `resp.Body` to stdout with an explicit loop (not `io.Copy` to avoid `ReaderFrom` buffering) and return `exitFailure` on read/write error. Every stderr message uses a fixed sanitized reason (`invalid request`, `could not connect`, `timed out`, `request failed`, `HTTP status N`), never URL/header/body.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image/guestcmd`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/guestcmd/main.go internal/sandbox/image/guestcmd/main_test.go internal/sandbox/image/guestcmd/http.go internal/sandbox/image/guestcmd/http_test.go
git commit -m "feat(guest): add helper http verb and exit contract"
```

---

### Task 3: Helper `--include` response framing and `sse` verb

**Files:**
- Modify: `internal/sandbox/image/guestcmd/http.go`
- Create: `internal/sandbox/image/guestcmd/sse.go`
- Test: `internal/sandbox/image/guestcmd/http_test.go`
- Test: `internal/sandbox/image/guestcmd/sse_test.go`

**Interfaces:**
- Consumes: `run`, `runHTTP`, private client/error helpers from Task 2.
- Produces: `runSSE(args []string, stdin io.Reader, stdout, stderr io.Writer) int`; `--include` behavior in `http`; `run` dispatch for `"sse"`.

- [ ] **Step 1: Write the failing tests**

Add include tests to `http_test.go`:

```go
func TestHTTPIncludeRoundTripsThroughReadResponse(t *testing.T)  // plain body with Content-Length
func TestHTTPIncludeFramesUnknownLengthChunked(t *testing.T)      // upstream chunked; output parsed by http.ReadResponse
func TestHTTPIncludeKeepsDuplicateHeadersAndBlocksHopByHop(t *testing.T)
func TestHTTPIncludePreservesRedirectStatusAndLocation(t *testing.T)
func TestHTTPIncludeHandlesNoBodyStatus(t *testing.T)             // 204 yields parseable status/headers no body
```

Create `sse_test.go`:

```go
func TestSSEStreamsChunksBeforeEOF(t *testing.T)               // server flushes chunk 1 then blocks; client writer observes it before server close
func TestSSEHeadersAndNoFailOnSuccess(t *testing.T)
func TestSSENon2xxExits5WithoutStreamingBody(t *testing.T)
func TestSSETimeoutExits4WithoutLeakingURL(t *testing.T)
func TestSSEConnectFailureExits3(t *testing.T)
func TestSSEDoesNotFollowRedirectOrParseFrames(t *testing.T)   // raw "event:/data:" bytes unchanged
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image/guestcmd`
Expected: FAIL on unimplemented include output and undefined `runSSE`/`"sse"` dispatch.

- [ ] **Step 3: Implement include framing and `sse`**

`--include` mode in `http.go`: after receiving `resp`, write `HTTP/1.1 <code> <text>\r\n` (fallback `http.StatusText(code)`), copy headers with hop-by-hop/framing headers removed (`Transfer-Encoding`, `Connection`, `Keep-Alive`, `Proxy-Connection`, `Trailer`, `Upgrade`) and duplicate values preserved; for a body-bearing response write `Content-Length: <n>` when `resp.ContentLength >= 0`, otherwise write `Transfer-Encoding: chunked` and emit 32KiB-max chunk frames plus the `0\r\n\r\n` terminator; write decoded body bytes verbatim; write CRLF separators. Use a 32KiB read loop and classify read/write errors as in Task 2. No-body statuses (204/304, HEAD) emit headers and no body. Redirects remain in the response.

`sse.go`: parse `--header` (repeatable) and optional `--timeout`; fixed `GET`; same client settings; require 2xx or return `exitHTTPStatus` with status-only stderr and no body output; read with a 32KiB buffer and write each chunk directly to `stdout`, returning immediately on write error; clean EOF returns `exitOK`; classify connect/timeout/read failures as in Task 2; no SSE parsing, no reconnect, no default timeout. Add `case "sse": return runSSE(args[1:], stdin, stdout, stderr)` to `run`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image/guestcmd`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/guestcmd/http.go internal/sandbox/image/guestcmd/http_test.go internal/sandbox/image/guestcmd/sse.go internal/sandbox/image/guestcmd/sse_test.go
git commit -m "feat(guest): add helper include response and sse verb"
```

---

### Task 4: Image delivery for the helper

**Files:**
- Modify: `internal/sandbox/image/embed.go`
- Modify: `internal/sandbox/image/docker_build.go`
- Modify: `internal/sandbox/image/buildkit_build.go`
- Modify: `internal/sandbox/image/dockerfile.go`
- Modify: `internal/sandbox/image/project_dockerfile.go`
- Test: `internal/sandbox/image/embed_test.go`
- Test: `internal/sandbox/image/docker_build_test.go`
- Test: `internal/sandbox/image/dockerfile_test.go`
- Test: `internal/sandbox/image/buildkit_build_test.go`

**Interfaces:**
- Consumes: `internal/sandbox/image/guestcmd/*.go` production files from Tasks 2–3.
- Produces: `guestHelperGoVersion = "1.27.5"` renderer constant; `guestStage() string`; `agents-sandbox-guest` reserved stage alias; helper source files in `buildContextFiles()` under `guestcmd/<name>`; runner-stage copy to `/opt/agents-sandbox/bin/agents-sandbox-guest`.

- [ ] **Step 1: Write the failing image tests**

Add tests asserting:

```go
func TestRenderDockerfileIncludesGuestHelperStage(t *testing.T)
// for opencode2, pi, claude-code: contains "FROM agents-sandbox-toolbase AS agents-sandbox-guest",
// "ARG GUEST_HELPER_GO_VERSION=1.27.5", go build command with CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off,
// and "COPY --from=agents-sandbox-guest /out/agents-sandbox-guest /opt/agents-sandbox/bin/agents-sandbox-guest"
func TestRenderDockerfileGuestHelperStageIsReserved(t *testing.T)
// project Dockerfile naming/building on agents-sandbox-guest is refused
func TestGuestHelperGoVersionMatchesRepo(t *testing.T)
// also reads ../../../.go-version and compares trimmed value to guestHelperGoVersion
func TestBuildContextCarriesGuestHelperSources(t *testing.T)
// classic tar and BuildKit context contain guestcmd/<every non-test .go file>, mode 0644
func TestDockerfileIDChangesWhenGuestHelperSourceChanges(t *testing.T)
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image`
Expected: FAIL on missing stage, reserved alias, source context files, and Go version pin.

- [ ] **Step 3: Implement embedding, render stage, and copy**

In `embed.go`, embed the `guestcmd` directory (`//go:embed guestcmd`) and expose a deterministic sorted list of production source files (filter `.go`, exclude `*_test.go`) with names `guestcmd/<basename>` and mode `0644`. Add those entries to `buildContextFiles()`; in `buildkit_build.go`, create parent directories before `os.WriteFile` so `guestcmd/` works on both builders; ensure `writeDockerfileTar` handles the slash path.

In `dockerfile.go`: add `guestHelperGoVersion = "1.27.5"`; render `guestStage()` exactly as the spec's Dockerfile block (toolbase parent, `USER root`, `ARG GUEST_HELPER_GO_VERSION`, arch case for `x86_64`/`aarch64`, cached Go tarball install, `COPY guestcmd /src/guestcmd`, minimal `go.mod`, `CGO_ENABLED=0 GOOS=linux GOTOOLCHAIN=local GOPROXY=off` build to `/out/agents-sandbox-guest`). Add `COPY --from=agents-sandbox-guest /out/agents-sandbox-guest /opt/agents-sandbox/bin/agents-sandbox-guest` to `runnerStage` after `agentToolTreeCopy` and before the finalization/check blocks. Initialize `runnerStage` parts with the same ordering convention as existing blocks.

In `project_dockerfile.go`: add `guestStageAlias = "agents-sandbox-guest"` to the reserved alias list and emit `guestStage()` before `runnerStage` in `renderValid` for every render (managed and custom).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/embed.go internal/sandbox/image/docker_build.go internal/sandbox/image/buildkit_build.go internal/sandbox/image/dockerfile.go internal/sandbox/image/project_dockerfile.go internal/sandbox/image/embed_test.go internal/sandbox/image/docker_build_test.go internal/sandbox/image/dockerfile_test.go internal/sandbox/image/buildkit_build_test.go
git commit -m "feat(image): ship the guest helper in a cached tool stage"
```

---

### Task 5: Host `guesthelper` client

**Files:**
- Create: `internal/sandbox/guesthelper/helper.go`
- Test: `internal/sandbox/guesthelper/helper_test.go`

**Interfaces:**
- Consumes: `guest.HTTPRequest`, `guest.HelperPath`, `guest.Exit*`, `msb.ExecRequest.StdinBytes` (Task 1); helper CLI flags (Tasks 2–3).
- Produces: `guesthelper.Do(ctx, sb, req) ([]byte, error)`, `guesthelper.OpenStream(ctx, sb, req) (msb.StreamHandle, error)`, and `ErrConnect`, `ErrTimeout`, `ErrHTTPStatus`, `ErrFailed`.

- [ ] **Step 1: Write the failing tests**

In `helper_test.go`, use `msbtest.MockSandbox` (and a recording fake if needed) to pin:

```go
func TestDoBuildsDirectHelperArgvAndPassesStdin(t *testing.T)
// exact command guest.HelperPath, args: http --method POST --header "Authorization: Basic ..." --header "Content-Type: application/json" --timeout 30s --fail-on-status --body-stdin URL; stdin bytes == body; no Shell call
func TestDoMapsExitCodesToSentinels(t *testing.T)
// 3→ErrConnect, 4→ErrTimeout, 5→ErrHTTPStatus, 2→ErrFailed, 1→ErrFailed; error wraps sentinel, includes sanitized stderr, omits URL/header/body
func TestOpenStreamBuildsSSEArgv(t *testing.T)
// ExecStream with guest.HelperPath and sse --header ... --timeout ... URL; returns handle
func TestDoIsDeterministicForHeaderMaps(t *testing.T) // sorted header names, value order preserved
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/guesthelper`
Expected: FAIL with undefined package/functions.

- [ ] **Step 3: Implement the host client**

`Do`: validate `req.Method`/`req.URL` only as needed to build argv (helper still validates), build `http` args in deterministic order (`--method`, repeated `--header` in sorted key order with each value, `--timeout` as `req.Timeout.String()` when >0, `--fail-on-status`, `--include`, `--body-stdin` when `req.Body != nil`, URL last), call `sb.Exec(ctx, guest.HelperPath, args, msb.ExecRequest{StdinBytes: req.Body})`. If `sb.Exec` errors, return it; on non-zero helper exit map exit code to the sentinel and wrap `strings.TrimSpace(result.Stderr())` without adding URL/headers/body; on success return `result.StdoutBytes()`. `OpenStream`: build `sse` args (`--header` repeated sorted, optional `--timeout`, URL) and call `sb.ExecStream(ctx, guest.HelperPath, args, msb.ExecRequest{})`; return the handle. Define exported sentinel errors and document exit-code mapping.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/guesthelper`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/guesthelper/helper.go internal/sandbox/guesthelper/helper_test.go
git commit -m "feat(sandbox): add host client for the guest helper"
```

---

### Task 6: Typed opencode2 requests and one-shot caller cutover

**Files:**
- Modify: `internal/sandbox/guest/helper.go` (only if request constants are needed)
- Modify: `internal/agent/capabilities.go`
- Modify: `internal/agent/opencode2.go`
- Modify: `internal/agent/opencode2_test.go`
- Modify: `internal/sandbox/options/seams.go`
- Modify: `internal/sandbox/detached/daemon.go`
- Test: `internal/sandbox/detached/daemon_test.go`, `internal/sandbox/detached/helpers_test.go`
- Modify: `internal/sandbox/session/directory_load.go`
- Test: `internal/sandbox/session/directory_load_test.go`
- Modify: `internal/sandbox/vm/worktree.go`
- Test: `internal/sandbox/vm/worktree_test.go`
- Modify test seams in: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`, `internal/sandbox/vm/setup_sandbox_flow_test.go`, `internal/sandbox/vm/setup_sandbox_test.go`, `internal/sandbox/readback/readback_msb_test.go`

**Interfaces:**
- Consumes: `guest.HTTPRequest`, `guesthelper.Do`, `guesthelper.ErrConnect/ErrTimeout/ErrHTTPStatus` (Tasks 1, 5).
- Produces: `DaemonProvider.DaemonHealthRequest() guest.HTTPRequest`, `DirectoryLoader.DirectoryLoadRequest(target string) guest.HTTPRequest`, `WorktreeProvider.WorktreeResolveRequest/WorktreeListRequest/WorktreeCreateRequest`, `options.Seams.DaemonHealth func(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (string, int, error)`.

- [ ] **Step 1: Write failing agent and caller tests**

Update/extend `internal/agent/opencode2_test.go`:

```go
func TestOpencode2DaemonHealthRequest(t *testing.T)
// GET http://127.0.0.1:4096/api/info, Authorization Basic base64(opencode:opencode), 2s, FailOnStatus false, Body nil
func TestOpencode2DirectoryLoadRequest(t *testing.T)
// GET /api/plugin?location[directory]=%2Fworkspace (url.Values encoding), Basic auth, 5s, FailOnStatus false
func TestOpencode2WorktreeRequests(t *testing.T)
// resolve/list/create: 30s, FailOnStatus true, Basic auth; create POST /api/worktree with Content-Type application/json and exact JSON body {"projectID":"abc","name":"feature-x"} / with branch
func TestOpencode2WorktreeRequestsHaveNoCurlOrJq(t *testing.T)
// request URL/header/body contain neither "curl" nor "jq"
```

Update `directory_load_test.go` to stub `ExecOut` for helper argv and assert timeout exit `4` returns `(false, nil)`, other non-zero maps to error, and success parses body. Update `daemon_test.go`/`helpers_test.go` fakes to receive `guest.HTTPRequest`; assert helper command/args and that a connect/timeout error yields the verbose "health probe failed" detail while a 200 body parses healthy. Update `worktree_test.go` (and setup flow tests) to stub helper `Exec` results/errors; assert:

- `attemptWorktreeProjectResolve` wraps `guesthelper.ErrConnect`, `ErrHTTPStatus`, `ErrTimeout` as transient and retries until deadline.
- `WorktreeList` / `Create` non-zero helper exit or non-success fails closed with the helper sanitized message; failed list never reads as empty.
- existing resolve/reuse/base-validation tests use typed request fakes and still pass.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./internal/sandbox/detached ./internal/sandbox/session ./internal/sandbox/vm ./internal/sandbox/prepare ./internal/sandbox/readback`
Expected: FAIL because new request methods/types and helper execution are absent.

- [ ] **Step 3: Implement typed requests and migrate the one-shot callers**

`agent/opencode2.go`: replace the four `...Cmd` methods with request builders. Build Basic auth once in a helper (`Authorization: "Basic " + base64.StdEncoding.EncodeToString([]byte(opencode2ServerUsername+":"+opencode2ServerPassword))`). Use `url.Values` for query parameters; set `Timeout` and `FailOnStatus` from the table in the spec; build create body with `json.Marshal` into `Body` and add `Content-Type: application/json`. Leave the EventStream `StreamCommand`/`SessionList` curl pieces for Task 7. Keep parsers and `DaemonAuthHint`.

`agent/capabilities.go`: update the three interfaces and comments.

`options/seams.go` + `detached/daemon.go`: change the `DaemonHealth` seam to take `guest.HTTPRequest`; production `daemonHealthFunc` calls `guesthelper.Do(ctx, sb, req)` and returns `(string(out), 0, nil)` on success or `("", -1, err)` on failure; `probeDaemonHealth` passes `provider.DaemonHealthRequest()`. Update all test fakes/seams to compare `req.URL`/method/header rather than `DaemonHealthCmd()` strings.

`session/directory_load.go`: build `request := loader.DirectoryLoadRequest(target)` once; `directoryLoaded(ctx, loader, sb, request)` calls `guesthelper.Do`; `errors.Is(err, guesthelper.ErrTimeout)` returns `(false, nil)`; other errors return `(false, err)`; parse `string(out)` on success; remove `curlTimeoutExitCode`.

`vm/worktree.go`: pass the typed requests to `attemptWorktreeProjectResolve`, list, and create calls through `guesthelper.Do`; an empty resolve URL still means the provider has no resolve step; replace `isTransientResolveExitCode` with `isTransientResolveError(err)` checking `errors.Is` against `ErrConnect|ErrHTTPStatus|ErrTimeout`; wrap errors with the helper message; keep deadline, delay, reuse, and base validation logic unchanged.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./internal/sandbox/detached ./internal/sandbox/session ./internal/sandbox/vm ./internal/sandbox/prepare ./internal/sandbox/readback`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/guest/helper.go internal/agent/capabilities.go internal/agent/opencode2.go internal/agent/opencode2_test.go internal/sandbox/options/seams.go internal/sandbox/detached internal/sandbox/session/directory_load.go internal/sandbox/session/directory_load_test.go internal/sandbox/vm/worktree.go internal/sandbox/vm/worktree_test.go internal/sandbox/prepare/prepare_sandbox_flow_test.go internal/sandbox/vm/setup_sandbox_flow_test.go internal/sandbox/vm/setup_sandbox_test.go internal/sandbox/readback/readback_msb_test.go
git commit -m "refactor(agent,vm,session): use typed helper HTTP requests"
```

---

### Task 7: Notify typed stream/seed cutover

**Files:**
- Modify: `internal/agent/capabilities.go`
- Modify: `internal/agent/opencode2.go`
- Test: `internal/agent/opencode2_test.go`, `internal/agent/capabilities_test.go`
- Modify: `internal/notify/watch.go`
- Test: `internal/notify/helpers_test.go`, `internal/notify/watch_test.go`, `internal/notify/event_test.go`
- Modify: `internal/sandbox/session/run.go` (`startNotifyWatcher` parameter type if narrowed to `msb.Sandbox`)
- Test: `internal/sandbox/session/run_test.go`

**Interfaces:**
- Consumes: `guest.HTTPRequest`, `guesthelper.Do/OpenStream` (Tasks 1, 5), opencode2 request builder style (Task 6).
- Produces: `EventStreamSpec.StreamRequest guest.HTTPRequest`; `NewSessionList(request guest.HTTPRequest, parse func([]byte) []SessionRef) *SessionListSpec`; `SessionListSpec.Request() guest.HTTPRequest`; `notify.StreamOpener` methods `Do(ctx, guest.HTTPRequest) ([]byte, error)` and `OpenStream(ctx, guest.HTTPRequest) (msb.StreamHandle, error)`.

- [ ] **Step 1: Write failing notify tests**

Update `internal/agent/opencode2_test.go` / `capabilities_test.go` to assert:

```go
// StreamRequest: GET http://127.0.0.1:4096/api/event, Basic auth, Timeout 0, FailOnStatus false
// SessionList.Request(): GET /api/session, Basic auth, Timeout 30s, FailOnStatus true
// NewSessionList panics on empty URL or nil parser; no command strings remain in EventStreamSpec
```

Update `notify` stubs to implement the typed `StreamOpener`; add tests:

```go
func TestWatchOnceOpensStreamRequestAndSeedRequest(t *testing.T)
// asserts exact guest.HTTPRequest values and seeds from Do result; non-2xx/Do error ignored
func TestSandboxStreamOpenerDelegatesTypedRequests(t *testing.T)
// MockSandbox receives ExecStream/Exec at guest.HelperPath with sse/http argv; no Shell/ShellStream call
func TestSandboxStreamOpenerPropagatesErrors(t *testing.T)
```

Keep all existing reconnect/tracker/framing tests by adapting fakes to typed requests.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./internal/notify ./internal/sandbox/session`
Expected: FAIL because `StreamRequest`/`NewSessionList` types and typed `StreamOpener` are missing.

- [ ] **Step 3: Implement notify typed requests**

In `capabilities.go`: replace `EventStreamSpec.StreamCommand` with `StreamRequest guest.HTTPRequest`; make `SessionListSpec` hold `request guest.HTTPRequest` and `parse`; `NewSessionList(request guest.HTTPRequest, parse ...)` panics if `request.URL == ""` or `parse == nil`; add `Request()`.

In `opencode2.go`: populate `StreamRequest` with the GET /api/event request and `NewSessionList` with the GET /api/session request; remove `opencode2CurlAuth`, `opencode2CurlFlags` if no longer referenced anywhere (keep only if another production file needs them; after Task 6 the only `curl` strings were notify).

In `notify/watch.go`: replace the string-based `StreamOpener` with typed methods (`Do`, `OpenStream`); `SandboxStreamOpener` takes `msb.Sandbox` (or a narrow interface with Exec/ExecStream) and delegates to `guesthelper.Do`/`guesthelper.OpenStream`. `watchOnce` calls `streams.OpenStream(ctx, spec.StreamRequest)`, reseeds via `streams.Do(ctx, spec.SessionList.Request())` and `spec.SessionList.Parse(payload)` on `err == nil`; keep framing, reconnect, ResetTransient, and error/drop summaries unchanged. Adjust `session.startNotifyWatcher`/callers and tests to the required sandbox type.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./internal/notify ./internal/sandbox/session`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/agent/capabilities.go internal/agent/opencode2.go internal/agent/opencode2_test.go internal/agent/capabilities_test.go internal/notify/watch.go internal/notify/helpers_test.go internal/notify/watch_test.go internal/notify/event_test.go internal/sandbox/session/run.go internal/sandbox/session/run_test.go
git commit -m "refactor(notify): drive streams and seeds from typed helper requests"
```

---

### Task 8: Host-opener callback replay through the helper

**Files:**
- Modify: `internal/sandbox/session/host_opener.go`
- Test: `internal/sandbox/session/host_opener_test.go`
- Modify: `internal/opener/forward.go` (comments only; update `GuestFetcher` contract wording)
- Test: `internal/opener/forward_test.go` (only if comment-driven fixtures need update)

**Interfaces:**
- Consumes: `guest.HTTPRequest`, `guesthelper.Do`, `guesthelper.ErrConnect` (Tasks 1, 5).
- Produces: `guestFetcher(sb msb.SandboxExecutor) opener.GuestFetcher` using helper `http --include`; no curl references in `session/host_opener.go`.

- [ ] **Step 1: Write failing host-opener tests**

Rewrite `host_opener_test.go` expectations from curl command keys to helper exec keys (`guest.HelperPath http --method GET --timeout 1m50s --include <url>`; use the exact timeout string `1m50s` for 110s), and add/keep:

```go
func TestGuestFetcherReplaysCallbackWithHelper(t *testing.T)
func TestGuestFetcherRetriesOnIPv6WhenIPv4IsRefused(t *testing.T) // first ExecOut false exit 3, second success
func TestGuestFetcherRetriesOnlyTheCallbackHost(t *testing.T)
func TestGuestFetcherErrorsNeverContainTheCallbackURL(t *testing.T) // exit 4/3/1 and ExecErr with URL+secret in stderr; error and output omit secret
func TestGuestFetcherRejectsNonSuccessHelperExit(t *testing.T)
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/session ./internal/opener`
Expected: FAIL because guestFetcher still invokes curl.

- [ ] **Step 3: Implement helper callback replay**

Replace `curlExitCouldNotConnect`, `curlCallbackArguments`, and `fetchInGuest` with a helper request:

```go
req := guest.HTTPRequest{Method: http.MethodGet, URL: url, Timeout: 110 * time.Second, Include: true}
raw, err := guesthelper.Do(ctx, sb, req)
```

If `errors.Is(err, guesthelper.ErrConnect)` retry with the same host replacement (`strings.Replace(url, "://127.0.0.1:", "://[::1]:", 1)`). On any failure return the existing generic `"replaying the login callback in the VM failed"` error without wrapping the URL; on success return `raw`. Update comments in `host_opener.go` and `opener/forward.go` to describe the canonical `http --include` response rather than curl `-i --raw`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/session ./internal/opener`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/session/host_opener.go internal/sandbox/session/host_opener_test.go internal/opener/forward.go internal/opener/forward_test.go
git commit -m "refactor(opener): replay callbacks through the guest helper"
```

---

### Task 9: Retire curl declarations, update checks, docs, and brain

**Files:**
- Modify: `internal/agent/capabilities.go`
- Modify: `internal/agent/resolved.go`
- Modify: `internal/agent/opencode2.go`
- Modify: `internal/agent/opencode_config.go`
- Test: `internal/agent/capabilities_test.go`, `internal/agent/resolved_test.go`, `internal/agent/opencode2_test.go`, `internal/agent/goose_test.go`, `internal/agent/grok_build_test.go`, `internal/agent/hermes_test.go`, `internal/agent/kimi_code_test.go`, `internal/agent/mistral_vibe_test.go`, `internal/agent/oh_my_pi_test.go`, `internal/agent/qwen_code_test.go`
- Modify: `internal/sandbox/image/dockerfile.go`
- Test: `internal/sandbox/image/dockerfile_test.go`
- Modify: `docs/runner-image.md`, `docs/configuration/launcher.md`, `docs/configuration/opening-links.md`
- Modify: `.operator-shared/specs/runner-image/image-composition.md`, `.operator-shared/specs/runner-image/docker-engine.md`, `.operator-shared/specs/agents/opencode2.md`, `.operator-shared/specs/agents/notify.md`, `.operator-shared/guides/agent-link-opening.md`
- Create: `changelog.d/<PR>.changed.md`

**Interfaces:**
- Consumes: typed request cutovers from Tasks 6–8.
- Produces: no `GuestToolRequirer`, `GuestTools` field, `daemonGuestTools`, `guestToolsBlock`, or `curl` entry in `launcherGuestTools`; `launcherGuestTools` contains only `tar`; docs/specs describe the helper and curl-less base contract.

- [ ] **Step 1: Write failing removal/check tests**

Update `dockerfile_test.go`:

```go
func TestRenderDockerfileChecksLauncherTools(t *testing.T)
// final stage verifies only tar ("required to create and migrate a home volume") and never "curl"
func TestRenderDockerfileHasNoGuestToolRequirerBlock(t *testing.T)
// rendered opencode2 image contains no "agent runtime tool missing"
```

Update agent tests to assert no profile implements `GuestToolRequirer` (or remove those assertions and the interface test); add a boundary test that opencode2's request builders contain no `"curl"` string.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./internal/sandbox/image`
Expected: FAIL on remaining curl checks/declarations.

- [ ] **Step 3: Remove the curl mechanism and sync docs/specs**

Delete `GuestToolRequirer`, `AsGuestToolRequirer`, `Resolved.GuestTools` (and resolution assignment), `opencode2Profile.GuestTools`, and `opencode_config.go`'s `daemonGuestTools`. In `dockerfile.go`, remove the `curl` entry from `launcherGuestTools`, delete `guestToolsBlock`, and remove its call from `runnerStage`; keep `tar` and `guestToolCheck`/`launcherToolsBlock`. Remove `"agent runtime tool missing"` comments/tests as appropriate.

Update `docs/runner-image.md` to list the `agents-sandbox-guest` tool stage and shipped path, remove the custom-base `curl` requirements for the daemon agent and host opener, keep `tar`/POSIX-shell requirements, and remove the duplicated stale Docker paragraph around the plugin bullet. Remove the curl requirement sentence in `docs/configuration/launcher.md` and `docs/configuration/opening-links.md`. Update the listed `.operator-shared` specs/guide to replace curl-command references with the typed helper contract and note the helper stage/build-context source. Add a changelog fragment with the final PR number (use `changelog.d/<PR>.changed.md`, one bullet under Changed).

- [ ] **Step 4: Run the tests and docs/brain checks**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./internal/sandbox/image`
Run: `make check-docs`
Expected: PASS (including `brain-check` and `docs-linkcheck`).

- [ ] **Step 5: Commit**

```bash
git add internal/agent internal/sandbox/image docs/runner-image.md docs/configuration/launcher.md docs/configuration/opening-links.md .operator-shared/specs/runner-image/image-composition.md .operator-shared/specs/runner-image/docker-engine.md .operator-shared/specs/agents/opencode2.md .operator-shared/specs/agents/notify.md .operator-shared/guides/agent-link-opening.md changelog.d/
git commit -m "refactor(guest): retire curl runtime-tool requirements"
```

---

### Task 10: Acceptance coverage, final gate, and plan retirement

**Files:**
- Modify: `internal/sandbox/image/render_integration_test.go`
- Test: `test/msb/journeys/journeys_msb_test.go` or a focused `test/msb` test file (use the existing harness/driver fixtures)
- Modify: `.operator-shared/plans/2026-12-19-go-guest-helper.md` (delete after folding clauses into specs)
- Delete: `.operator-shared/plans/2026-12-19-go-guest-helper.md` and this plan after the durable clauses live in specs; remove their catalog entries
- Modify: `.operator-shared/catalog.md`

**Interfaces:**
- Consumes: all prior tasks.
- Produces: integration/msb coverage of the curl-less base acceptance path and final docs/brain state.

- [ ] **Step 1: Replace the expected-failure curl integration test**

In `render_integration_test.go`, replace `TestRenderDockerfileMissingGuestToolFailsBuild` with:

```go
func TestRenderDockerfileBuildsOpencode2WithoutCurl(t *testing.T)
// custom base "FROM debian:trixie-slim\n" has no curl in its base
// build succeeds for opencode2; inspect final image: /opt/agents-sandbox/bin/agents-sandbox-guest exists and is executable,
// running it with no args exits 2 with usage on stderr (proves the static helper runs in the final image)
```

- [ ] **Step 2: Add/extend the msb acceptance check**

Extend the msb journey/driver fixture with a curl-less custom base option (add a small test helper/journey fixture alongside `test/msb/driver/testimage.go` rather than changing all journeys): the fixture writes a project Dockerfile `FROM debian:trixie-slim` (or a curl-free base that still supplies shadow-utils/POSIX shell) and runs the opencode2 `worktree-session` and `notify` flows, asserting both succeed without any `curl: command not found` in output. Run the focused test on a KVM host or the nested-virt dev VM.

- [ ] **Step 3: Fold durable clauses and retire plans**

Fold the implemented contract clauses into the owning specs already touched in Task 9 (helper binary/stage, verb/exit contract, typed request seams, curl-less base contract), then delete `.operator-shared/plans/2026-12-19-go-guest-helper.md` and `.operator-shared/plans/2026-12-19-go-guest-helper-plan.md` and remove their catalog entries. Keep `make brain-check` green.

- [ ] **Step 4: Run the final gates**

Run: `make fmt` if `make check` reports formatting drift, then `make check`.
On a KVM host or nested-virt dev VM, run the focused msb test and `make test-msb` as applicable.
Expected: `make check` PASS; focused integration/msb tests PASS; `make brain-check` PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/render_integration_test.go test/msb .operator-shared
git commit -m "test(guest): cover curl-less opencode2 workflows"
```
