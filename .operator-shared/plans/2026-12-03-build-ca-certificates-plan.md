# Build-time CA certificates Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let users trust their own CA during the runner-image build via a `build-ca-certificates` config list, while the sandbox's interception CA stays zero-config.

**Architecture:** A config list of host CA files is threaded to `image.BuildOptions`. The image package unions it with CAs the active runtime publishes (`/.msb/tls/host-cas.pem`, `/.msb/tls/ca.pem`), deduplicates PEM certificates, and carries one `agents-sandbox-build-ca.crt` build-context file to the tool base. A
context file avoids the per-variable environment limit. The tool base trusts it only there; the runner image is
unaffected.

**Tech Stack:** Go, Cobra/Viper, Docker/BuildKit, `encoding/pem`.

**Spec:** `.operator-shared/plans/2026-12-03-build-ca-certificates-design.md`

## Global Constraints

- The CA is build-time only; it must not appear in the final runner image or its `ENV`.
- The rendered Dockerfile stays constant; the CA value is host-dependent and excluded from the content identity.
- A configured file that is unreadable or holds no `CERTIFICATE` PEM block fails the build naming the file; an absent discovered source is skipped.
- `build-ca-certificates` is a `[]string` config key with the derived `AGENTS_SANDBOX_BUILD_CA_CERTIFICATES` env var and no CLI flag.
- Run `make check` before finishing.

## Review Focus

- A configured path that is a directory, missing, or a non-certificate PEM must fail with the path named, not silently build an untrusted image.
- The same certificate appearing in a configured file and a discovered source must be encoded once.
- A host with no sandbox and no configuration must ship an empty CA context file, so the tool base's `COPY` resolves
  and the trust block is a no-op.
- A project Dockerfile body and `docker run` remain outside this trust; the docs must keep saying so.
- A full `host-cas.pem` bundle (the host's whole store) must flow through without truncation or a build failure.

---

### Task 1: Add the `build-ca-certificates` config key and thread it to `image.BuildOptions`

**Files:**
- Modify: `internal/viperconfig/config.go` (near `ImageCacheFrom`)
- Modify: `internal/viperconfig/configkeys_test.go` (golden key list)
- Modify: `internal/runoptions/runoptions.go` and `internal/runoptions/runoptions_test.go`
- Modify: `internal/sandbox/options/options.go`
- Modify: `internal/sandbox/prepare/prepare.go` (`buildOptions`) and `internal/sandbox/prepare/prepare_test.go`
- Modify: `internal/sandbox/image/build.go` (`BuildOptions`)
- Modify: `cmd/agents-sandbox/commands_system.go` (standalone build and volume ops)
- Modify: `cmd/agents-sandbox/cli_build_test.go`

**Interfaces:**
- Produces: `viperconfig.Config.BuildCACertificates []string`; `options.RunOptions.BuildCACertificates []string`; `image.BuildOptions.BuildCACertificates []string`.

- [ ] **Step 1: Write the failing tests**

Add to `internal/viperconfig/configkeys_test.go` the key `"build-ca-certificates"` in the golden `configEnvKeys` list. Add to `internal/runoptions/runoptions_test.go`:

```go
func TestRunOptionsCarryBuildCACertificates(t *testing.T) {
	cfg := viperconfig.Config{BuildCACertificates: []string{"/etc/ssl/certs/corp.pem"}}
	opts := withConfig(t, cfg)
	if !slices.Equal(opts.BuildCACertificates, []string{"/etc/ssl/certs/corp.pem"}) {
		t.Errorf("BuildCACertificates = %v, want the configured paths", opts.BuildCACertificates)
	}
}
```

Use the existing config-fixture helper in that file instead of inventing `withConfig`; match its name. Add to `internal/sandbox/prepare/prepare_test.go` an assertion in the existing `buildOptions` test that a non-empty `RunOptions.BuildCACertificates` reaches the returned `image.BuildOptions`. Add to `cmd/agents-sandbox/cli_build_test.go`:

```go
func TestBuildCommandCarriesBuildCACertificates(t *testing.T) {
	initTestProjectDir(t)
	t.Setenv("AGENTS_SANDBOX_BUILD_CA_CERTIFICATES", "/etc/ssl/certs/corp.pem,/etc/ssl/certs/extra.pem")
	cmd, _ := setupCommandFixtures(t, cmdBuild)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	if err := seedHomeState(key, state.HomeState{HomeVolume: "home-vol"}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	var got image.BuildOptions
	withMockBuildRunnerImage(t, func(_ context.Context, _ docker.Client, _ msb.ImageStore, _ configpaths.ConfigPaths, _ agent.Agent, _ string, _ []byte, opts image.BuildOptions, _ termio.UI) (image.ImageInfo, error) {
		got = opts
		return image.ImageInfo{AgentVersion: "9.9.9"}, nil
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("build: %v", err)
	}
	want := []string{"/etc/ssl/certs/corp.pem", "/etc/ssl/certs/extra.pem"}
	if !slices.Equal(got.BuildCACertificates, want) {
		t.Errorf("BuildCACertificates = %v, want %v", got.BuildCACertificates, want)
	}
}
```

Add a default-off sibling mirroring `TestBuildCommandLeavesBuildCacheOffByDefault`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/viperconfig/ ./internal/runoptions/ ./internal/sandbox/prepare/ ./cmd/agents-sandbox/ -run 'BuildCA|ConfigKeys'`
Expected: FAIL/compile error on the missing field.

- [ ] **Step 3: Implement the plumbing**

Add `BuildCACertificates []string \`mapstructure:"build-ca-certificates"\`` to `viperconfig.Config` with a comment naming the zero-config discovery. Assign `opts.BuildCACertificates = cfg.BuildCACertificates` in `runoptions`. Add the field to `options.RunOptions` and `image.BuildOptions` with matching comments. Add `BuildCACertificates: opts.BuildCACertificates` to `prepare.buildOptions`. In `commands_system.go`, read `resolverFromContext(...).Config().BuildCACertificates` in both the standalone build and `prepareVolumeOp`, passing it into `image.BuildOptions`.

- [ ] **Step 4: Run the tests to verify they pass**

Run the Step 2 command. Expected: PASS. Then `make fmt && make lint`.

- [ ] **Step 5: Commit**

```bash
git add internal/viperconfig internal/runoptions internal/sandbox/options internal/sandbox/prepare internal/sandbox/image/build.go cmd/agents-sandbox
git commit -m "feat(image): add the build-ca-certificates config key"
```

---

### Task 2: Assemble and deduplicate the CA bundle

**Files:**
- Modify: `internal/sandbox/image/docker_build.go`
- Test: `internal/sandbox/image/docker_build_test.go`

**Interfaces:**
- Produces: `assembleBuildCACertificates(configured []string, projectRoot string) (string, error)`; the `buildCASourcePaths` resolver var backed by `productionBuildCASourcePaths()`.

- [ ] **Step 1: Write the failing table tests**

```go
func TestProductionBuildCASourcePaths(t *testing.T)                            // pin the discovery default exactly
func TestAssembleBuildCACertificatesUnionsConfiguredAndDiscovered(t *testing.T) // configured file + buildCASourcePaths entry; want both blocks
func TestAssembleBuildCACertificatesDeduplicates(t *testing.T)                 // same cert in configured and discovered; want one block
func TestAssembleBuildCACertificatesRejectsConfiguredPathInsideBindRoot(t *testing.T) // outside accepted; inside/root/../symlink rejected; missing read error
func TestBuildFromPlanRejectsBuildCACertificateInsideTheBindRoot(t *testing.T) // guard runs through the build entry point
func TestAssembleBuildCACertificatesFailsOnUnreadableConfiguredFile(t *testing.T) // want error containing the path
func TestAssembleBuildCACertificatesFailsOnConfiguredFileWithoutCertificate(t *testing.T) // want error containing the path
func TestAssembleBuildCACertificatesSkipsAbsentDiscoveredSource(t *testing.T)  // want "" and no error
```

Substitute the `buildCASourcePaths` resolver with `t.Cleanup`. Use `encoding/pem` in the test to assert the decoded count and DER equality, not string equality.

- [ ] **Step 2: Run to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image/ -run AssembleBuildCA`
Expected: FAIL/compile error `undefined: assembleBuildCACertificates`.

- [ ] **Step 3: Implement**

Add `productionBuildCASourcePaths` returning `/.msb/tls/host-cas.pem` and `/.msb/tls/ca.pem` (the distro-store copies are deliberately not read), expose it as the `buildCASourcePaths` resolver var, and pin it with a test. Implement `assembleBuildCACertificates(configured, projectRoot)` with `encoding/pem`: `projectRoot` is the `/workspace` bind root (`git.Identity.BindRoot`, threaded through `BuildOptions.ProjectRoot`); for each configured path (required), reject an empty entry and a configured or resolved path inside that bind root by `os.SameFile` ancestor comparison, read the resolved path, then decode, erroring on a read failure or zero `CERTIFICATE` blocks; then `buildCASourcePaths()` (optional, skip failures); deduplicate by `string(block.Bytes)`; `pem.EncodeToMemory` each surviving block into one bundle.

- [ ] **Step 4: Run to verify pass**

Run the Step 2 command. Expected: PASS. Then `make fmt && make lint`.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/docker_build.go internal/sandbox/image/docker_build_test.go
git commit -m "feat(image): assemble the build CA bundle from config and the sandbox"
```

---

### Task 3: Pass the bundle to the tool base as a build-context file

**Files:**
- Modify: `internal/sandbox/image/dockerfile.go` (consts and `toolbaseStage`)
- Modify: `internal/sandbox/image/docker_build.go` (`buildRequest`, the context writers)
- Modify: `internal/sandbox/image/buildkit_build.go` (the context writer)
- Modify: `internal/sandbox/image/build.go` (`buildFromPlan`)
- Test: `internal/sandbox/image/dockerfile_test.go`, `docker_build_test.go`, `build_test.go`

**Interfaces:**
- Consumes: `assembleBuildCACertificates`, `image.BuildOptions.BuildCACertificates`.
- Produces: consts `buildCACertificatesAsset = "agents-sandbox-build-ca.crt"`, `buildCACertificatesTemp`, `buildCACertificatesFile`; `buildRequest.buildCACertificates string`.

- [ ] **Step 1: Write the failing tests**

Rename the existing CA tests to the generic names and values:
- `TestBuildContextCarriesALargeBuildCACertificate` asserts a >128 KiB bundle is a complete tar entry and that an
  empty bundle still yields the entry.
- `TestRenderDockerfileToolbaseTrustsTheBuildCACertificates` asserts the `COPY` of the context file, the
  `[ -s ]`-gated `update-ca-certificates`, `NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/agents-sandbox-build-ca.crt`, `UV_NATIVE_TLS=1`.
- `TestRenderDockerfileKeepsBuildCATrustOutOfTheRunner` asserts the runner lacks `agents-sandbox-build-ca`, `NODE_EXTRA_CA_CERTS`, `UV_NATIVE_TLS`.
- `TestBuildRequestCarriesBuildCACertificates` sets `BuildOptions{BuildCACertificates: []string{caPath}}`, stubs the same BuildKit/docker mocks, and asserts the solve's context carries the PEM with no CA build arg.

- [ ] **Step 2: Run to verify fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image/ -run 'BuildCA|ToolbaseTrusts'`
Expected: FAIL on the old names/arg.

- [ ] **Step 3: Implement**

Rename the consts and the build-request field. In `buildFromPlan`, call `assembleBuildCACertificates(buildOpts.BuildCACertificates)` before `resolveBaseDigest`, returning the error, and put the result on the request. Emit the new ARG/file in `toolbaseStage`.

- [ ] **Step 4: Run to verify pass**

Run the Step 2 command. Expected: PASS. Then `make fmt && make lint`.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image
git commit -m "feat(image): trust the configured build CA certificates in the tool stages"
```

---

### Task 4: Documentation and changelog

**Files:**
- Modify: `docs/configuration/launcher.md` (table row)
- Modify: `docs/runner-image.md`, `docs/recipes/docker-ca-trust.md`, `.operator-shared/guides/dev-environment.md`
- Modify: `.operator-shared/specs/runner-image/image-build.md`, `image-composition.md`
- Modify: `changelog.d/1005.fixed.md`

- [ ] **Step 1: Update the docs**

Add the `build-ca-certificates` row to `launcher.md` (config value: a list of host CA file paths; env `AGENTS_SANDBOX_BUILD_CA_CERTIFICATES`; empty default). State in `runner-image.md` and the recipe that the launcher auto-detects the sandbox CA and accepts extra CAs from `build-ca-certificates` for its tool stages, while a project Dockerfile body and `docker run` still need the recipe. Replace the dev-environment workaround text's claim with the config key. Update the two runner-image specs' trust paragraphs and the `read_if` lines. Extend the changelog fragment with the new key.

- [ ] **Step 2: Run the gates**

Run: `make docs-linkcheck brain-check changelog-check`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add docs .operator-shared changelog.d
git commit -m "docs: document build-ca-certificates"
```

---

## Mutation triage

The advisory sweep reported four survivors on the changed lines. Three are closed, one is recorded as equivalent:

- `cmd/agents-sandbox/commands_system.go` `buildCACertificatesFromContext`, the `if r == nil { return nil }` guard
  (BRANCH_IF): killed by `TestBuildCACertificatesFromContextWithoutResolver` — removing the guard dereferences the nil
  `*Config`.
- `cmd/agents-sandbox/commands_system.go`, the `cfg == nil` guard (BRANCH_IF): removed with the guard, which was
  unreachable because `Resolver.Config()` returns nil only for a nil resolver the caller already rejects.
- `internal/sandbox/image/build.go` `if err != nil { return err }` (BRANCH_IF): killed by
  `TestBuildFromPlanFailsOnUnreadableBuildCACertificate`, which pins the returned `os.ErrNotExist` and the file name.
- `internal/sandbox/image/docker_build.go` `if err != nil { continue }` in the discovered-source loop (BRANCH_IF):
  recorded equivalent — a failed `os.ReadFile` yields nil bytes, so removing the `continue` also decodes to no blocks.

---

## Final Verification

- [ ] `make check` passes.
- [ ] The forced launcher build inside the sandbox still succeeds and the verbose log does not print the PEM.
- [ ] `git status` is clean.
