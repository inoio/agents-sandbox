//go:build integration

package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// integrationAgentVersion returns the release the integration image builds
// should bake. It prefers the launcher's real upgrade cache (the machine-global
// latest release the upgrade prompt offers), so a machine that has used the
// agent needs no network. When the cache is empty — a fresh CI runner — it
// resolves the release once through the agent's own latest-release check and
// records it in the real root state, so the rest of the suite reuses it.
func integrationAgentVersion(t *testing.T, a agent.Agent) string {
	t.Helper()
	configpathstest.WithRealConfigPaths(t)

	if version, cached := cachedAgentVersion(a); cached {
		return version
	}

	version, err := agent.LatestVersion(context.Background(), a)
	if err != nil {
		t.Fatalf("resolve %s version: %v", a.Name(), err)
	}
	recordCachedAgentVersion(t, a, version)
	return version
}

// recordCachedAgentVersion stores version as the agent's cached latest release so
// a later integration test does not resolve it again. It preserves the existing
// last_checked, so it does not suppress the developer's own upgrade check. A
// write failure only logs: the test has its version either way.
func recordCachedAgentVersion(t *testing.T, a agent.Agent, version string) {
	t.Helper()
	if _, err := state.WithRootState(true, func(tx *state.RootTxn) error {
		check := tx.State().AgentCheck(a.Name())
		check.LatestVersion = version
		tx.State().SetAgentCheck(a.Name(), check)
		return tx.Commit()
	}); err != nil {
		t.Logf("could not cache the %s release %q in the launcher root state: %v", a.Name(), version, err)
	}
}

// TestRenderDockerfileBuilds builds a real image for the Dockerfile composition
// cases TestRenderDockerfileBuildsEveryAgent does not cover: the
// docker-enablement surface (config, marker, and the implied base-ref forms) and
// a custom tar-less base (#143). These run real docker builds and are
// excluded from the main suite via the `integration` build tag; run with
// `make test-integration`. They require a working docker daemon and network
// access (base image pulls and the node/docker/agent installs baked into the
// rendered Dockerfile).
//
// They exist to give refactoring safety for the per-tool multistage composition
// in dockerfile.go RenderDockerfile: each case renders a Dockerfile and asserts
// the whole thing actually builds. The custom-base cases use Fedora (dnf) so
// they exercise a non-Debian distro; the docker cases install the engine's
// runtime prerequisites in the body, which the final-stage check must accept.
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileBuilds(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}

	version := integrationAgentVersion(t, a)

	cases := []struct {
		name              string
		projectDockerfile []byte
		docker            options.DockerSetting
	}{
		{"no-dockerfile-docker", nil, dockerOn},
		{"managed-base", []byte("FROM agents-sandbox/runner-base:latest\nRUN echo managed\n"), dockerOff},
		{
			"managed-base-docker-implied",
			[]byte("FROM agents-sandbox/runner-base-docker:latest\nRUN echo managed\n"),
			dockerOff,
		},
		// #143: the image build's downloads run on the tool base, so a custom
		// base needs no tar.
		{"custom-base-slim-no-tar", []byte(
			"FROM debian:trixie-slim\n" +
				"RUN apt-get update && apt-get install -y --no-install-recommends curl procps && rm -rf /var/lib/apt/lists/*\n"), dockerOff},
		{"custom-base-slim-no-tar-docker", []byte(
			"FROM debian:trixie-slim\n" +
				"RUN apt-get update && apt-get install -y --no-install-recommends curl procps iptables git xz-utils uidmap slirp4netns iproute2 && rm -rf /var/lib/apt/lists/*\n"), dockerOn},
		{"custom-base-fedora-docker", []byte(
			"FROM fedora:latest\n" + trustBuildCAInFedoraBody +
				"RUN dnf install -y curl tar iptables git procps-ng xz slirp4netns iproute && dnf clean all\n"), dockerOn},
		{"custom-base-docker-marker", []byte(
			"FROM fedora:latest\n" + trustBuildCAInFedoraBody +
				"RUN dnf install -y curl tar iptables git procps-ng xz slirp4netns iproute && dnf clean all\n" +
				"# agents-sandbox:docker\n" +
				"RUN echo after-docker\n"), dockerOn},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rendered := renderBytesVersion(t, a, version, tc.projectDockerfile, tc.docker)
			buildDockerfile(t, a, rendered, version, tc.docker.Enabled)
		})
	}
}

// TestRenderDockerfileBuildsEveryAgent builds and runs every registered agent
// profile on the launcher's managed base (a nil project Dockerfile; the sibling
// test's `managed-base` case is the explicit runner-base ref instead) and on a
// custom non-Debian base. The agent stage always builds on the Debian tool base,
// so the custom base exercises the final-stage merge and the agent's *runtime*,
// not its install: running the version probe in the built image catches a broken
// binary. A base that supports hermes must provide libatomic.so.1 (the runner's
// runtime-library check enforces it), so the custom base installs it; the
// managed base carries it too.
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileBuildsEveryAgent(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	bases := []struct {
		name    string
		project []byte
	}{
		{"managed", nil},
		// Hermes's managed Node.js links libatomic.so.1 on glibc, so a custom base
		// that runs hermes must provide it (the runner's build check fails naming
		// it otherwise); the expected-failure guard proves that failure.
		{"custom-fedora", []byte(
			"FROM fedora:latest\n" + trustBuildCAInFedoraBody +
				"RUN dnf install -y curl libatomic && dnf clean all\n")},
	}

	for _, name := range agent.Names() {
		a, ok := agent.Lookup(name)
		if !ok {
			t.Fatalf("agent %q not registered", name)
		}
		version := integrationAgentVersion(t, a)
		for _, base := range bases {
			t.Run(name+"/"+base.name, func(t *testing.T) {
				t.Parallel()
				tag := "agents-sandbox/it-all-" + sanitizeTag(name) + "-" + base.name
				t.Cleanup(func() { removeTestImage(t, tag) })

				buildDockerfileTag(
					t,
					a,
					renderBytesVersion(t, a, version, base.project, dockerOff),
					version,
					false,
					tag,
				)

				if got := imageAgentVersion(t, tag, a); got != version {
					t.Errorf("%s on %s: built image reports agent version %q, want %q", name, base.name, got, version)
				}
				if name == "hermes" {
					requireToolTreeOwnership(t, tag, base.name, []string{
						toolDir,
						toolBin,
					}, []string{
						"/opt/agents-sandbox/bin/hermes",
					}, []string{
						"/opt/agents-sandbox/hermes",
						"/opt/agents-sandbox/hermes-home",
					})
				}
			})
		}
	}
}

// TestHermesToolTreeOwnershipWithDockerAndCompose proves the ownership contract
// holds when Hermes ships the docker engine and Compose plugins too: the tool
// bin is root:root and refuses a dev write or launcher replacement, while the
// checkout and tool store are dev-writable. The Docker and Compose launcher
// tools live in the same bin, so this pins their ownership as well.
func TestHermesToolTreeOwnershipWithDockerAndCompose(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	configpathstest.WithRealConfigPaths(t)
	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)
	a, ok := agent.Lookup("hermes")
	if !ok {
		t.Fatal("hermes agent not registered")
	}
	version := integrationAgentVersion(t, a)
	composeOn := options.DockerSetting{Enabled: true, Explicit: true, Compose: true, ComposeExplicit: true}
	tag := "agents-sandbox/it-hermes-docker-compose"
	t.Cleanup(func() { removeTestImage(t, tag) })

	buildDockerfileTagSetting(
		t, a, renderBytesVersion(t, a, version, nil, composeOn), version, composeOn, tag,
	)

	requireToolTreeOwnership(t, tag, "hermes/docker-compose", []string{
		toolDir,
		toolBin,
		stagedPluginDir,
	}, []string{
		"/opt/agents-sandbox/bin/hermes",
		"/opt/agents-sandbox/bin/docker",
		"/opt/agents-sandbox/bin/dockerd",
		buildxBinary,
		composeBinary,
	}, []string{
		"/opt/agents-sandbox/hermes",
		"/opt/agents-sandbox/hermes-home",
	})
}

// TestRenderDockerfileBuildsOpencode2WithoutCurl proves a curl-less custom
// base needs no in-VM curl for opencode2: the build succeeds, the bundled
// static guest helper lands executable at guest.HelperPath, and running it
// with no arguments exits 2 with usage on stderr.
func TestRenderDockerfileBuildsOpencode2WithoutCurl(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	version := integrationAgentVersion(t, a)

	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)

	// debian:trixie-slim ships no curl; the runner image supplies the static
	// helper from its cached tool stage, so the build invokes no base curl.
	tag := "agents-sandbox/it-opencode2-without-curl"
	t.Cleanup(func() { removeTestImage(t, tag) })
	buildDockerfileTag(
		t, a,
		renderBytesVersion(t, a, version, []byte("FROM debian:trixie-slim\n"), dockerOff),
		version, false, tag,
	)
	requireNoCurlCommand(t, tag, "built runner image")
	requireNoCurlCommand(t, "debian:trixie-slim", "custom base image")

	result := runDockerCLI(t, "run", "--rm", tag, "test", "-x", guest.HelperPath)
	if result.err != nil {
		t.Fatalf(
			"%s is not executable in the built image: %v\n%s",
			guest.HelperPath,
			result.err,
			result.combinedOutput(),
		)
	}

	helperRun := runDockerCLI(t, "run", "--rm", tag, guest.HelperPath)
	exitErr, ok := errors.AsType[*exec.ExitError](helperRun.err)
	if !ok {
		t.Fatalf(
			"run the helper with no arguments: %v (stdout %q, stderr %q)",
			helperRun.err,
			string(helperRun.stdout),
			string(helperRun.stderr),
		)
	}
	if exitErr.ExitCode() != guest.ExitUsage {
		t.Errorf(
			"helper exit code = %d, want %d (stdout %q, stderr %q)",
			exitErr.ExitCode(), guest.ExitUsage, string(helperRun.stdout), string(helperRun.stderr),
		)
	}
	if len(helperRun.stdout) != 0 {
		t.Errorf("helper stdout = %q, want empty", string(helperRun.stdout))
	}
	if !strings.Contains(string(helperRun.stderr), "usage: agents-sandbox-guest") {
		t.Errorf("helper stderr = %q, want usage", string(helperRun.stderr))
	}
}

// TestRenderDockerfileNormalizesDevWritableHelperAncestor proves a custom base
// whose Dockerfile body leaves the helper ancestor writable by dev is
// normalized to a root-owned, dev-unwritable chain, while a restrictive
// ancestor stays restrictive but traversable by dev.
func TestRenderDockerfileNormalizesDevWritableHelperAncestor(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	version := integrationAgentVersion(t, a)

	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)

	tag := "agents-sandbox/it-helper-ancestors"
	t.Cleanup(func() { removeTestImage(t, tag) })
	project := []byte(
		"FROM debian:trixie-slim\n" +
			"RUN mkdir -p /opt/agents-sandbox/libexec && " +
			"chmod 0777 /opt/agents-sandbox && chmod 0700 /opt/agents-sandbox/libexec\n",
	)
	buildDockerfileTag(
		t, a,
		renderBytesVersion(t, a, version, project, dockerOff),
		version, false, tag,
	)

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/opt/agents-sandbox", "755 root:root"},
		{"/opt/agents-sandbox/libexec", "711 root:root"},
		{guest.HelperPath, "755 root:root"},
	} {
		result := runDockerCLI(t, "run", "--rm", tag, "stat", "-c", "%a %U:%G", tc.path)
		if result.err != nil {
			t.Fatalf("stat %s in built image: %v", tc.path, result.err)
		}
		if got := strings.TrimSpace(string(result.stdout)); got != tc.want {
			t.Errorf("%s = %q, want %s", tc.path, got, tc.want)
		}
	}
	result := runDockerCLI(t, "run", "--rm", "--user", "dev", tag, "test", "-x", guest.HelperPath)
	if result.err != nil {
		t.Fatalf(
			"%s is not traversable/executable by dev: %v\n%s",
			guest.HelperPath,
			result.err,
			result.combinedOutput(),
		)
	}
}

// TestRenderDockerfileMissingRuntimeLibFailsBuild is the expected-failure guard
// for the agent runtime-library check: a custom base lacking the shared library
// an agent's provisioned runtime links — hermes's managed Node.js needs
// libatomic.so.1 on glibc — must fail the build naming the library, not build
// successfully and then fail when the agent launches.
func TestRenderDockerfileMissingRuntimeLibFailsBuild(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("hermes")
	if !ok {
		t.Fatal("hermes agent not registered")
	}
	version := integrationAgentVersion(t, a)

	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)

	// debian:trixie-slim ships no libatomic.so.1, so the runner's library check
	// must stop the build. The hermes install in the agent stage runs first, so
	// this build is slow.
	tag := "agents-sandbox/it-missing-runtime-lib"
	t.Cleanup(func() { removeTestImage(t, tag) })

	var lines []string
	req := testBuildRequest(
		renderBytesVersion(t, a, version, []byte("FROM debian:trixie-slim\n"), dockerOff),
		version, "", "", imageIdentity{},
	)
	req.plan.rendered, req.plan.dockerfileID = withTestImageLabel(req.plan.rendered, version)
	req.buildCACertificates = integrationBuildCACertificates(t)
	buildErr := buildImage(
		ctx, docker.Get(), a,
		req,
		tag, false,
		func(s string) { lines = append(lines, s) },
	)
	if buildErr == nil {
		t.Fatal("the build must fail when the base lacks the agent's runtime library")
	}
	if out := strings.Join(lines, "\n"); !strings.Contains(out, "agent runtime library missing: libatomic.so.1") {
		t.Errorf("the failed build must name the missing library; output:\n%s", out)
	}
}

// ownedPathsStubAgent declares OwnedToolPaths but installs only a marker tree,
// so the copy-time ownership handover builds and inspects cheaply without the
// real hermes installer.
type ownedPathsStubAgent struct{ agent.Agent }

func (ownedPathsStubAgent) Name() string { return "stub-owned" }

func (ownedPathsStubAgent) ImageSpec() agent.ImageSpec {
	return agent.ImageSpec{
		VersionArg:     "STUB_VERSION",
		InstallCommand: "touch /opt/agents-sandbox/bin/stub-marker && mkdir -p /opt/agents-sandbox/stub && touch /opt/agents-sandbox/stub/marker",
		OwnedToolPaths: []string{"/opt/agents-sandbox/stub"},
	}
}

// TestRenderDockerfileOwnsToolTreeOnPreProvidedDevBase proves the dev group is
// guaranteed for a custom base, which is what makes COPY --chown=dev:dev
// well-defined on whichever builder buildImage selects: the classic builder
// fails on an unresolvable group name, while BuildKit silently falls back to the
// user's primary group, so either way the group must exist. Each base
// pre-creates the dev user in an earlier stage (the final-stage body runs after
// devUserBlock), covering a base with a dev group, one without, and one where
// the host's USER_GID is already taken (the macOS dialout/20 drift).
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileOwnsToolTreeOnPreProvidedDevBase(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	stub := ownedPathsStubAgent{}
	basePrelude := "FROM debian:trixie-slim AS predev\n" +
		"RUN apt-get update && apt-get install -y --no-install-recommends curl && rm -rf /var/lib/apt/lists/*\n"

	// A GID distinct from the host's USER_GID, so dev-with-group proves
	// groupadd -f leaves an existing dev group where the base put it. Pinning
	// the group's numeric id (not just its name) is what catches a groupadd -f
	// that moved the group onto USER_GID.
	devGroupGID := 1001
	if devGroupGID == os.Getgid() {
		devGroupGID = 1002
	}

	cases := []struct {
		name    string
		project []byte
		wantGID string
	}{
		{
			"dev-with-group", []byte(fmt.Sprintf(basePrelude+
				"RUN groupadd -g %[1]d dev && useradd -m -u 1001 -g dev dev\nFROM predev\n", devGroupGID)),
			strconv.Itoa(devGroupGID),
		},
		{"dev-without-group", []byte(basePrelude +
			"RUN useradd -m -u 1001 -g nogroup dev\nFROM predev\n"), ""},
		{"user-gid-taken", []byte(fmt.Sprintf(basePrelude+
			"RUN getent group %[1]d >/dev/null || groupadd -g %[1]d occupied; useradd -m -u 1001 -g nogroup dev\nFROM predev\n", os.Getgid())), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tag := "agents-sandbox/it-owns-dev-" + tc.name
			t.Cleanup(func() { removeTestImage(t, tag) })

			buildDockerfileTag(
				t,
				stub,
				renderBytesVersion(t, stub, "0.0.0", tc.project, dockerOff),
				"0.0.0",
				false,
				tag,
			)

			result := runDockerCLI(t, "run", "--rm", tag, "stat", "-c", "%U:%G", "/opt/agents-sandbox/stub")
			if result.err != nil {
				t.Fatalf("stat the owned tool path: %v", result.err)
			}
			if got := strings.TrimSpace(string(result.stdout)); got != "dev:dev" {
				t.Errorf("owned tool path is %q, want dev:dev", got)
			}
			result = runDockerCLI(t, "run", "--rm", tag, "stat", "-c", "%U:%G", "/opt/agents-sandbox/stub/marker")
			if result.err != nil {
				t.Fatalf("stat the owned tool path file: %v", result.err)
			}
			if got := strings.TrimSpace(string(result.stdout)); got != "dev:dev" {
				t.Errorf("owned tool path file is %q, want dev:dev", got)
			}
			result = runDockerCLI(t, "run", "--rm", tag, "stat", "-c", "%U:%G", "/opt/agents-sandbox/bin")
			if result.err != nil {
				t.Fatalf("stat the root-owned tool bin: %v", result.err)
			}
			if got := strings.TrimSpace(string(result.stdout)); got != "root:root" {
				t.Errorf("tool bin is %q, want root:root", got)
			}
			result = runDockerCLI(t, "run", "--rm", tag, "stat", "-c", "%U:%G", "/opt/agents-sandbox/bin/stub-marker")
			if result.err != nil {
				t.Fatalf("stat the root-owned launcher binary: %v", result.err)
			}
			if got := strings.TrimSpace(string(result.stdout)); got != "root:root" {
				t.Errorf("launcher binary is %q, want root:root", got)
			}
			if tc.wantGID != "" {
				result := runDockerCLI(t, "run", "--rm", tag, "stat", "-c", "%g", "/opt/agents-sandbox/stub")
				if result.err != nil {
					t.Fatalf("stat the owned tool path's group id: %v", result.err)
				}
				if got := strings.TrimSpace(string(result.stdout)); got != tc.wantGID {
					t.Errorf(
						"owned tool path group id is %s, want %s (an existing dev group must not be moved onto USER_GID)",
						got,
						tc.wantGID,
					)
				}
			}
		})
	}
}

// TestRenderDockerfileNodeAgentNodeRuns is the regression guard for #132: a
// node-dependent agent must leave a working node/npm. A node tarball with a hard
// DT_NEEDED on libatomic.so.1 builds (for a native agent like opencode) but cannot
// start, and the npm agent's install RUN then fails the whole build. The pinned
// node must therefore be a release without that dependency; here we build pi (the
// only agent that needs node, an npm-installed node bundle) and run node/npm in
// the resulting image.
//
// The managed base carries libatomic1 for hermes, so it no longer exposes that
// dependency. The libatomic-free custom base is what keeps the guard meaningful:
// it follows the documented contract that a custom base needs no extra library to
// run the tool-installed node, and the test first proves the library is absent.
//
// TestRenderDockerfileBuilds only builds opencode, a native Bun binary that does
// not exercise node at all, which is why it did not catch #132.
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileNodeAgentNodeRuns(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("pi")
	if !ok {
		t.Fatal("pi agent not registered")
	}
	version := integrationAgentVersion(t, a)

	bases := []struct {
		name           string
		project        []byte
		lacksLibatomic bool
	}{
		{"managed", nil, false},
		{"custom-libatomic-free", []byte(
			"FROM debian:trixie-slim\n" +
				"RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && " +
				"rm -rf /var/lib/apt/lists/*\n"), true},
	}
	for _, base := range bases {
		t.Run(base.name, func(t *testing.T) {
			t.Parallel()
			tag := "agents-sandbox/it-npm-agent-node-" + base.name
			t.Cleanup(func() { removeTestImage(t, tag) })

			buildDockerfileTag(t, a, renderBytesVersion(t, a, version, base.project, dockerOff), version, false, tag)

			if base.lacksLibatomic {
				requireLibraryAbsent(t, tag, "libatomic.so.1")
			}
			for _, command := range []string{"node --version", "npm --version"} {
				result := runDockerCLI(t, "run", "--rm", tag, "bash", "-lc", command)
				if result.err != nil {
					t.Errorf("%q failed in the built image: %v\n%s", command, result.err, result.combinedOutput())
				}
			}
		})
	}
}

// TestRenderDockerfileNodeMarkerRunsInImage builds the image a project
// Dockerfile with the node marker composes for an agent that brings no node of
// its own, and runs node, npm, and npx in it: the marker must leave a working
// install while the final-stage body downloads nothing, so it also has to build
// with a configured build CA, which is where the retired offered RUN block
// needed Debian's node.
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileNodeMarkerRunsInImage(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a := agentOpencode(t)
	version := integrationAgentVersion(t, a)
	project := []byte("FROM agents-sandbox/runner-base:latest\n" + NodeMarker + "\n")
	rendered := renderBytesVersion(t, a, version, project, dockerOff)

	for name, buildWithConfiguredCA := range map[string]bool{
		"managed":          false,
		"managed-build-ca": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tag := "agents-sandbox/it-node-marker-" + name
			t.Cleanup(func() { removeTestImage(t, tag) })
			if buildWithConfiguredCA {
				bundle, err := assembleBuildCACertificates([]string{
					writeCertificatePEM(t, t.TempDir(), "configured-build-ca.pem", "node-marker-build-ca"),
				}, t.TempDir(), productionBuildCASourcePaths())
				if err != nil {
					t.Fatalf("assemble build CA certificates: %v", err)
				}
				buildDockerfileTagWithBuildCACertificates(t, a, rendered, version, tag, bundle)
			} else {
				buildDockerfileTag(t, a, rendered, version, false, tag)
			}
			for _, command := range []string{"node --version", "npm --version", "npx --version"} {
				result := runDockerCLI(t, "run", "--rm", tag, "bash", "-lc", command)
				if result.err != nil {
					t.Errorf("%q failed in the built image: %v\n%s", command, result.err, result.combinedOutput())
				}
			}
		})
	}
}

// requireLibraryAbsent fails the test when the image's dynamic linker cache
// lists library, so a guard that depends on its absence cannot silently pass
// against a base that provides it.
func requireLibraryAbsent(t *testing.T, tag, library string) {
	t.Helper()
	result := runDockerCLI(t, "run", "--rm", tag, "/usr/sbin/ldconfig", "-p")
	if result.err != nil {
		t.Fatalf("listing the linker cache failed: %v\n%s", result.err, result.combinedOutput())
	}
	if strings.Contains(string(result.stdout), library) {
		t.Fatalf("the base must not provide %s for this guard to be meaningful:\n%s", library, result.stdout)
	}
}

// TestRenderDockerfileToolLayersStayCached is the regression guard for the
// per-tool composition: mutating only the user body must not invalidate the
// node, agent, or docker install layers. It builds once, then rebuilds with a
// changed body and asserts the tool-stage RUN steps are cache hits. It uses pi,
// the one agent whose render includes all three tool stages (node + agent +
// docker).
func TestRenderDockerfileToolLayersStayCached(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("pi")
	if !ok {
		t.Fatal("pi agent not registered")
	}
	version := integrationAgentVersion(t, a)

	base := []byte(
		"FROM fedora:latest\n" + trustBuildCAInFedoraBody +
			"RUN dnf install -y curl tar iptables git procps-ng xz slirp4netns iproute && dnf clean all\n" +
			"RUN echo body-v1\n")
	changed := []byte(
		"FROM fedora:latest\n" + trustBuildCAInFedoraBody +
			"RUN dnf install -y curl tar iptables git procps-ng xz slirp4netns iproute && dnf clean all\n" +
			"RUN echo body-v2\n")

	tag := "agents-sandbox/it-cache"
	t.Cleanup(func() { removeTestImage(t, tag) })

	// Prime the cache with the first body.
	buildDockerfileTag(t, a, renderBytesVersion(t, a, version, base, dockerOn), version, true, tag)

	// Rebuild with a changed body, capturing the streamed build output.
	var lines []string
	buildDockerfileTagOutput(t, a, renderBytesVersion(t, a, version, changed, dockerOn), version, true, tag, &lines)

	for _, stage := range []string{nodeStageAlias, agentStageAlias, dockerStageAlias} {
		if !stageStepCached(lines, stage) {
			t.Errorf("expected stage %q RUN to be a cache hit after only the user body changed; output:\n%s",
				stage, strings.Join(lines, "\n"))
		}
	}
}

// TestRenderDockerfileAgentVersionRebuildsInstall is the regression guard for
// the stale-agent-layer bug: after a version bump the runner image must carry
// the new release, while the node and docker install layers stay cached. It uses
// pi, the one agent whose render includes all three tool stages (node + agent +
// docker).
//
// It asserts the outcome — the version baked into the built image — rather than
// the agent install RUN being a cache miss. The classic builder's intermediate
// layers persist across test runs and across image removal, so a version-bump
// build is a cache hit on any run after the first; a cache-miss assertion would
// therefore pass only on a cold builder cache. The outcome is stable across
// runs and still catches the regression: a render that fails to fold the version
// into the agent stage reuses the previous release's layer, so the image reports
// the old version.
func TestRenderDockerfileAgentVersionRebuildsInstall(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("pi")
	if !ok {
		t.Fatal("pi agent not registered")
	}

	project := []byte(
		"FROM fedora:latest\n" + trustBuildCAInFedoraBody +
			"RUN dnf install -y curl tar iptables git procps-ng xz slirp4netns iproute && dnf clean all\n")

	tag := "agents-sandbox/it-agent-version"
	t.Cleanup(func() { removeTestImage(t, tag) })

	// Prime the image with an older release, then rebuild with a newer one. Both
	// are real published pi releases and differ, so the rebuild has a version
	// change to fold in.
	oldVersion, newVersion := "1.0.0", "1.1.0"
	buildDockerfileTag(t, a, renderBytesVersion(t, a, oldVersion, project, dockerOn), oldVersion, true, tag)

	var lines []string
	buildDockerfileTagOutput(
		t, a, renderBytesVersion(t, a, newVersion, project, dockerOn), newVersion, true, tag, &lines,
	)

	if got := imageAgentVersion(t, tag, a); got != newVersion {
		t.Errorf("built image reports agent version %q, want %q: the version bump did not reach the image",
			got, newVersion)
	}
	for _, stage := range []string{nodeStageAlias, dockerStageAlias} {
		if !stageStepCached(lines, stage) {
			t.Errorf("stage %q must stay cached on an agent version bump; output:\n%s",
				stage, strings.Join(lines, "\n"))
		}
	}
}

// imageAgentVersion runs the agent's own version probe inside the built runner
// image and returns the parsed version, so a test can assert which release the
// image actually carries.
func imageAgentVersion(t *testing.T, tag string, a agent.Agent) string {
	t.Helper()
	provider, ok := agent.AsVersionProvider(a)
	if !ok {
		t.Fatalf("agent %s has no version provider", a.Name())
	}
	command := provider.VersionCmd()
	result := runDockerCLI(t, "run", "--rm", tag, "bash", "-lc", command)
	if result.err != nil {
		t.Fatalf("%q failed in the built image: %v\n%s", command, result.err, result.combinedOutput())
	}
	version, err := provider.ParseVersion(result.combinedOutput())
	if err != nil {
		t.Fatalf("parse agent version from %q: %v\n%s", command, err, result.combinedOutput())
	}
	return version
}

// stageInstallMarkers maps each tool stage to a substring unique to its install
// RUN, so the streamed build output can be scanned for that step. BuildKit (what
// buildImage selects on the dockerd family) prints "#N [<stage> ...]" followed
// by "#N CACHED"; the classic builder prints "Step N/M : <instruction>" followed
// by " ---> Using cache", with no stage label. Keying on the instruction text
// works for both.
var stageInstallMarkers = map[string]string{
	nodeStageAlias:   "nodejs.org/dist",
	agentStageAlias:  "npm install",
	dockerStageAlias: "download.docker.com",
}

// stageStepCached reports whether the install RUN step of the given stage was a
// cache hit in a streamed build, handling both BuildKit (#N CACHED) and classic
// (---> Using cache) output.
func stageStepCached(lines []string, stage string) bool {
	marker, ok := stageInstallMarkers[stage]
	if !ok {
		return false
	}
	for i, line := range lines {
		if !strings.Contains(line, marker) {
			continue
		}
		if len(lines) > i+1 && (strings.Contains(lines[i+1], "CACHED") || strings.Contains(lines[i+1], "Using cache")) {
			return true
		}
	}
	return false
}

// trustBuildCAInFedoraBody installs the build context's CA bundle before a
// Fedora project body fetches over HTTPS. The context always carries the file
// (empty on a host without interception), so the block no-ops there. The
// launcher trusts the bundle only in its tool stages, so a project body must
// install it itself; these fixtures are the one place that runs under
// interception. This is fixture scaffolding, not the documented user recipe.
const trustBuildCAInFedoraBody = "COPY " + buildCACertificatesAsset + " " + buildCACertificatesTemp + "\n" +
	"RUN if [ -s " + buildCACertificatesTemp + " ]; then \\\n" +
	"      cp " + buildCACertificatesTemp + " /etc/pki/ca-trust/source/anchors/ && \\\n" +
	"      update-ca-trust && rm -f " + buildCACertificatesTemp + "; fi\n"

// integrationBuildCACertificates resolves the bundle exactly as production
// does. TestMain blanks buildCASourcePaths so unit tests never read a dev VM's
// runtime; these tests deliberately read it, because the suite must exercise
// the trust an intercepted user's build gets. A plain host discovers nothing
// and the bundle is empty.
func integrationBuildCACertificates(t *testing.T) string {
	t.Helper()
	bundle, err := assembleBuildCACertificates(nil, "", productionBuildCASourcePaths())
	if err != nil {
		t.Fatalf("assemble build CA certificates: %v", err)
	}
	if bundle == "" {
		t.Logf("no build CA discovered from %v; this host is not intercepted", productionBuildCASourcePaths())
	}
	return bundle
}

// buildDockerfile builds the rendered Dockerfile through the production
// buildImage helper against the real docker daemon, failing the test if the
// build does not succeed. The built image is removed on test cleanup.
func buildDockerfile(t *testing.T, a agent.Agent, dockerfile []byte, agentVersion string, dockerEnabled bool) {
	t.Helper()
	tag := "agents-sandbox/it-" + sanitizeTag(t.Name())
	buildDockerfileTag(t, a, dockerfile, agentVersion, dockerEnabled, tag)
	t.Cleanup(func() { removeTestImage(t, tag) })
}

func buildDockerfileTag(
	t *testing.T,
	a agent.Agent,
	dockerfile []byte,
	agentVersion string,
	dockerEnabled bool,
	tag string,
) {
	t.Helper()
	buildDockerfileTagOutput(t, a, dockerfile, agentVersion, dockerEnabled, tag, nil)
}

func buildDockerfileTagOutput(
	t *testing.T,
	a agent.Agent,
	dockerfile []byte,
	agentVersion string,
	dockerEnabled bool,
	tag string,
	lines *[]string,
) {
	t.Helper()
	setting := dockerOff
	if dockerEnabled {
		setting = dockerOn
	}
	buildDockerfileTagSettingOutput(t, a, dockerfile, agentVersion, setting, tag, lines)
}

func buildDockerfileTagSetting(
	t *testing.T,
	a agent.Agent,
	dockerfile []byte,
	agentVersion string,
	dockerSetting options.DockerSetting,
	tag string,
) {
	t.Helper()
	buildDockerfileTagSettingOutput(t, a, dockerfile, agentVersion, dockerSetting, tag, nil)
}

// buildDockerfileTagWithBuildCACertificates builds like buildDockerfileTag does,
// with an explicit build-CA bundle in place of the discovered one, so a test can
// exercise a configured CA without the host publishing one.
func buildDockerfileTagWithBuildCACertificates(
	t *testing.T,
	a agent.Agent,
	dockerfile []byte,
	agentVersion string,
	tag string,
	buildCACertificates string,
) {
	t.Helper()
	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)

	req := testBuildRequest(dockerfile, agentVersion, "", "", imageIdentity{})
	req.plan.rendered, req.plan.dockerfileID = withTestImageLabel(req.plan.rendered, agentVersion)
	req.buildCACertificates = buildCACertificates
	req.cacheFrom, req.cacheTo = imageCacheEnv(sanitizeTag(tag))
	if err := buildImage(
		ctx,
		docker.Get(),
		a,
		req,
		tag,
		false,
		func(string) {},
	); err != nil {
		t.Fatalf("docker image build failed: %v", err)
	}
}

func buildDockerfileTagSettingOutput(
	t *testing.T,
	a agent.Agent,
	dockerfile []byte,
	agentVersion string,
	dockerSetting options.DockerSetting,
	tag string,
	lines *[]string,
) {
	t.Helper()

	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)

	var captured []string
	line := func(s string) {
		captured = append(captured, s)
		if lines != nil {
			*lines = append(*lines, s)
		}
	}
	req := testBuildRequest(dockerfile, agentVersion, "", "", imageIdentity{})
	req.plan.rendered, req.plan.dockerfileID = withTestImageLabel(req.plan.rendered, agentVersion)
	req.buildCACertificates = integrationBuildCACertificates(t)
	req.cacheFrom, req.cacheTo = imageCacheEnv(sanitizeTag(tag))
	req.docker = dockerSetting
	if err := buildImage(
		ctx,
		docker.Get(),
		a,
		req,
		tag,
		false,
		line,
	); err != nil {
		// The engine's build log carries the failing step's own stderr (for
		// example pi's npm error); surface it, since the solve error alone
		// names only the step.
		t.Fatalf("docker image build failed: %v\nstreamed build output:\n%s", err, strings.Join(captured, "\n"))
	}
	if len(req.cacheFrom) > 0 {
		reportCacheHits(tag, captured)
	}
}

// TestIntegrationBuildContextCarriesBuildCA pins the integration wire from
// production discovery to the engine's build context without a network fetch.
// The scratch image only carries the context file, so a dropped request wiring
// shows up as an empty file even when the builder is warm; a content change
// always invalidates the COPY layer. It skips on a host that publishes no CA,
// where the empty bundle is the intended result.
func TestIntegrationBuildContextCarriesBuildCA(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	bundle := integrationBuildCACertificates(t)
	if bundle == "" {
		t.Skip("no build CA discovered; the host is not intercepted")
	}

	ctx := imageBuildContext(t)
	requireDockerDaemon(t, ctx)

	tag := "agents-sandbox/it-build-ca-context"
	t.Cleanup(func() { removeTestImage(t, tag) })
	buildDockerfileTagOutput(
		t,
		agentOpencode(t),
		// The CMD only lets docker create a container from the scratch image;
		// nothing runs.
		[]byte("FROM scratch\nCOPY "+buildCACertificatesAsset+" /ca.crt\nCMD [\"/ca.crt\"]\n"),
		"", false, tag, nil,
	)

	created := runDockerCLI(t, "create", tag)
	if created.err != nil {
		t.Fatalf("docker create %s: %v", tag, created.err)
	}
	containerID := strings.TrimSpace(string(created.stdout))
	t.Cleanup(func() { reportStalledCleanup(t, runDockerCLI(t, "rm", "-f", containerID)) })

	copied := t.TempDir()
	copiedResult := runDockerCLI(t, "cp", containerID+":/ca.crt", copied)
	if copiedResult.err != nil {
		t.Fatalf("docker cp %s:/ca.crt: %v\n%s", containerID, copiedResult.err, copiedResult.combinedOutput())
	}
	got, err := os.ReadFile(filepath.Join(copied, "ca.crt"))
	if err != nil {
		t.Fatalf("read copied /ca.crt: %v", err)
	}
	if string(got) != bundle {
		t.Errorf("built image /ca.crt = %q, want the discovered bundle %q", got, bundle)
	}
}

// reportCacheHits records how many of a build's steps the imported BuildKit
// cache served, as "cached <tag>: <cached>/<total> step(s)". The engine's
// streamed output is rendered only when a build fails, and `go test` swallows a
// passing test's stdout, so without this a silent cache miss is invisible. The
// report goes to AGENTS_SANDBOX_CACHE_REPORT when set — CI points it at a file
// the integration job prints afterwards — else it is left on stdout for `-v`.
func reportCacheHits(tag string, lines []string) {
	cached, total := countCacheHits(lines)
	writeCacheReport(fmt.Sprintf("cached %s: %d/%d step(s)\n", tag, cached, total))
}

// countCacheHits counts the distinct build steps in a stream and how many were
// cache hits. A step is a "[<stage> <i>/<n>] <INSTRUCTION>" vertex name; it is a
// hit when a bare "CACHED" line immediately follows it.
func countCacheHits(lines []string) (cached, total int) {
	steps := map[string]bool{}
	for i, line := range lines {
		if !isBuildStepName(line) {
			continue
		}
		if _, ok := steps[line]; !ok {
			steps[line] = false
		}
		if i+1 < len(lines) && lines[i+1] == "CACHED" {
			steps[line] = true
		}
	}
	for _, wasCached := range steps {
		total++
		if wasCached {
			cached++
		}
	}
	return cached, total
}

// isBuildStepName reports whether a streamed line names a build step rather than
// an internal/auth vertex or a log line. BuildKit names build steps
// "[<stage> <i>/<n>] <INSTRUCTION> ..."; logging tools such as dnf also emit
// lines starting with "[", so keying on the Dockerfile instruction after "] "
// is what distinguishes the two.
func isBuildStepName(line string) bool {
	if !strings.HasPrefix(line, "[") {
		return false
	}
	_, after, ok := strings.Cut(line, "] ")
	if !ok {
		return false
	}
	keyword, _ := instruction(after)
	return keyword != ""
}

// TestCountCacheHits pins the cache-report parsing: build steps are counted from
// "[<stage> <i>/<n>] <INSTRUCTION>" vertex names and a step followed by a bare
// "CACHED" is a hit, while internal/auth vertices and log lines that merely
// start with "[" (dnf prints "[ 2/10] ...") are ignored.
func TestCountCacheHits(t *testing.T) {
	lines := []string{
		"[internal] load build definition from Dockerfile",
		"[1/5] FROM debian:trixie-slim",
		"CACHED",
		"[2/5] RUN apt-get update",
		"[auth] library/debian:pull token for registry-1.docker.io",
		"[3/5] RUN echo hi",
		"CACHED",
		"[ 2/10] Installing something",
		"[4/5] COPY --from=builder /out /out",
		"[5/5] RUN echo done",
		"CACHED",
	}
	if cached, total := countCacheHits(lines); cached != 3 || total != 5 {
		t.Fatalf("countCacheHits = %d/%d, want 3/5", cached, total)
	}
}

// writeCacheReport appends a cache report to AGENTS_SANDBOX_CACHE_REPORT when
// set, falling back to stdout so a local `-v` run still shows it.
func writeCacheReport(report string) {
	path := os.Getenv("AGENTS_SANDBOX_CACHE_REPORT")
	if path == "" {
		fmt.Fprint(os.Stdout, report)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprint(os.Stdout, report)
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(report)
}

// imageCacheEnv reads the BuildKit build-cache specs the integration builds
// forward to the engine from the environment. Each variable holds exactly one
// spec (for example `type=gha,scope=runner-image,mode=max`) and is used as a
// single entry — never comma-split. CI sets AGENTS_SANDBOX_IMAGE_CACHE_FROM on
// every build and AGENTS_SANDBOX_IMAGE_CACHE_TO only on a push to main, so a PR
// restores from the cache without exporting a merge-ref cache. An unset or empty
// variable contributes no entry.
//
// Each spec's key gains variant — the gha scope or the registry ref tag — so
// every build restores and exports its own cache location instead of the single
// shared one where only the last build's chain survives; see keyCacheSpec.
func imageCacheEnv(variant string) (cacheFrom, cacheTo []string) {
	if spec := os.Getenv("AGENTS_SANDBOX_IMAGE_CACHE_FROM"); spec != "" {
		cacheFrom = []string{keyCacheSpec(spec, variant)}
	}
	if spec := os.Getenv("AGENTS_SANDBOX_IMAGE_CACHE_TO"); spec != "" {
		cacheTo = []string{keyCacheSpec(spec, variant)}
	}
	return cacheFrom, cacheTo
}

// TestRenderDockerfileLoginShellHasImagePath proves the profile.d merge fires
// in a real login shell: /etc/profile resets PATH, and the installed script
// re-adds the image's entries. Covers the managed base (its /opt/agents-sandbox
// is the entry the reset drops) and a project ENV PATH entry.
func TestRenderDockerfileLoginShellHasImagePath(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, _ := agent.Lookup("opencode2")
	version := integrationAgentVersion(t, a)
	project := []byte("FROM agents-sandbox/runner-base:latest\nENV PATH=\"/opt/my-tools:${PATH}\"\n")

	tag := "agents-sandbox/it-login-path"
	t.Cleanup(func() { removeTestImage(t, tag) })
	buildDockerfileTag(t, a, renderBytesVersion(t, a, version, project, dockerOff), version, false, tag)

	result := runDockerCLI(t, "run", "--rm", tag, "bash", "-lc", `printf '%s' "$PATH"`)
	if result.err != nil {
		t.Fatalf("docker run: %v", result.err)
	}
	loginPath := string(result.stdout)
	for _, want := range []string{"/opt/agents-sandbox/bin", "/opt/my-tools"} {
		if !strings.Contains(loginPath, want) {
			t.Errorf("login PATH %q missing %q", loginPath, want)
		}
	}
}

// TestRenderDockerfileTrustHelperRunsInImage proves the CA-trust helper lands in
// the built image as a runnable command, which is what a Java user needs to
// import the interception CA into a JDK trust store, and that its license lands
// beside it. The executable bit travels in the build context rather than in the
// Dockerfile, so nothing short of a real build and run shows that the installed
// file can be executed; asserting on the guest CA path also catches a vendored
// script that no longer matches our guest layout. Invoking the command directly
// (no shell) is what exercises the mode.
func TestRenderDockerfileTrustHelperRunsInImage(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	version := integrationAgentVersion(t, a)

	tag := "agents-sandbox/it-trust-helper"
	t.Cleanup(func() { removeTestImage(t, tag) })
	buildDockerfileTag(t, a, renderBytesVersion(t, a, version, nil, dockerOff), version, false, tag)

	out := runDockerCLI(t, "run", "--rm", tag, "msb-trust", "java", "--help")
	if out.err != nil {
		t.Fatalf("msb-trust java --help failed in the built image: %v\n%s", out.err, out.combinedOutput())
	}
	if !strings.Contains(out.combinedOutput(), "/.msb/tls/ca.pem") {
		t.Errorf("helper output does not name the guest interception CA:\n%s", out.combinedOutput())
	}

	license := runDockerCLI(t, "run", "--rm", tag, "cat", trustHelperLicenseDest)
	if license.err != nil {
		t.Fatalf("reading the installed trust helper license failed: %v\n%s", license.err, license.combinedOutput())
	}
	if !strings.Contains(license.combinedOutput(), "Apache License") {
		t.Errorf(
			"installed license at %s is not the vendored Apache-2.0 text:\n%s",
			trustHelperLicenseDest,
			license.combinedOutput(),
		)
	}
}

// TestRenderDockerfileDockerPlugins builds real runner images across the Docker
// and Compose capability states and asserts the in-image plugin contract: buildx
// works and plain `docker build` uses BuildKit without the legacy-builder
// deprecation warning, Compose is installed and importable only when enabled,
// each shipped binary is reached through one plugin-directory symlink, and a
// Docker-disabled image carries no plugin stage, binary, or symlink.
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileDockerPlugins(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a := agentOpencode(t)
	version := integrationAgentVersion(t, a)
	composeOn := options.DockerSetting{Enabled: true, Explicit: true, Compose: true, ComposeExplicit: true}

	cases := []struct {
		name        string
		project     []byte
		docker      options.DockerSetting
		wantDocker  bool
		wantCompose bool
	}{
		{"docker-only", nil, dockerOn, true, false},
		{"compose-enabled", nil, composeOn, true, true},
		{
			"compose-marker",
			[]byte("FROM agents-sandbox/runner-base:latest\n# agents-sandbox:docker-compose\nRUN echo compose\n"),
			dockerOff, true, true,
		},
		{"docker-disabled", nil, dockerOff, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tag := "agents-sandbox/it-plugins-" + tc.name
			t.Cleanup(func() { removeTestImage(t, tag) })

			rendered := renderBytesVersion(t, a, version, tc.project, tc.docker)
			buildDockerfileTagSetting(t, a, rendered, version, tc.docker, tag)

			if !tc.wantDocker {
				requireRenderedOmitsPluginStages(t, rendered)
				requireImagePluginAbsent(t, tag, buildxBinary, pluginDir+"/docker-buildx")
				requireImagePluginAbsent(t, tag, composeBinary, pluginDir+"/docker-compose")
				if out, err := dockerRunOutput(t, tag, "docker", "buildx", "version"); err == nil {
					t.Fatalf("docker buildx version succeeded in a Docker-disabled image:\n%s", out)
				}
				return
			}

			out, err := dockerRunOutput(t, tag, "docker", "buildx", "version")
			if err != nil {
				t.Fatalf("docker buildx version failed in the built image: %v\n%s", err, out)
			}
			if !strings.Contains(out, "github.com/docker/buildx") || !strings.Contains(out, buildxVersion) {
				t.Errorf(
					"docker buildx version output = %q, want %q and %s",
					out,
					"github.com/docker/buildx",
					buildxVersion,
				)
			}
			requirePluginSymlink(t, tag, buildxBinary, pluginDir+"/docker-buildx")

			if tc.wantCompose {
				out, err := dockerRunOutput(t, tag, "docker", "compose", "version")
				if err != nil {
					t.Fatalf("docker compose version failed in the Compose-enabled image: %v\n%s", err, out)
				}
				if !strings.Contains(out, "Docker Compose version") || !strings.Contains(out, composeVersion) {
					t.Errorf("docker compose version output = %q, want Docker Compose %s", out, composeVersion)
				}
				requirePluginSymlink(t, tag, composeBinary, pluginDir+"/docker-compose")
			} else {
				if out, err := dockerRunOutput(t, tag, "docker", "compose", "version"); err == nil {
					t.Fatalf("docker compose version succeeded without Compose enabled:\n%s", out)
				}
				requireImagePluginAbsent(t, tag, composeBinary, pluginDir+"/docker-compose")
			}

			if tc.name == "docker-only" {
				requirePlainDockerBuildUsesBuildKit(t, tag)
			}
		})
	}
}

// TestRenderDockerfileBaseProvidedDockerPlugins proves plugin adoption against
// real custom-base images: a base-provided working plugin is preserved instead
// of being replaced by the shipped symlink, while a pre-existing broken entry
// fails the build naming the path rather than being overwritten.
//
//nolint:tparallel // mutates the process-global docker.Get; sibling tests must not overlap
func TestRenderDockerfileBaseProvidedDockerPlugins(t *testing.T) {
	origGet := docker.Get
	docker.Get = docker.RealClient
	t.Cleanup(func() { docker.Get = origGet })

	a := agentOpencode(t)
	version := integrationAgentVersion(t, a)
	composeOn := options.DockerSetting{Enabled: true, Explicit: true, Compose: true, ComposeExplicit: true}

	baseWithPlugins := func(pluginSetup string) []byte {
		return []byte("FROM debian:trixie-slim\n" +
			"RUN apt-get update && apt-get install -y --no-install-recommends " +
			"ca-certificates curl tar iptables git procps xz-utils uidmap slirp4netns iproute2 && " +
			"rm -rf /var/lib/apt/lists/*\n" +
			pluginSetup)
	}
	workingSetup := `RUN mkdir -p ` + pluginDir + ` && \
    printf '%s\n' \
      '#!/bin/sh' \
      'if [ "$1" = docker-cli-plugin-metadata ]; then' \
      'echo "{\"SchemaVersion\":\"0.1.0\",\"Vendor\":\"test\",\"Version\":\"1.0.0\"}"' \
      'exit 0' \
      'fi' \
      'echo base-provided-buildx' \
      > ` + pluginDir + `/docker-buildx && \
    chmod +x ` + pluginDir + `/docker-buildx && \
    printf '%s\n' \
      '#!/bin/sh' \
      'if [ "$1" = docker-cli-plugin-metadata ]; then' \
      'echo "{\"SchemaVersion\":\"0.1.0\",\"Vendor\":\"test\",\"Version\":\"1.0.0\"}"' \
      'exit 0' \
      'fi' \
      'echo base-provided-compose' \
      > ` + pluginDir + `/docker-compose && \
    chmod +x ` + pluginDir + `/docker-compose
`
	baseBuildxTarget := toolBin + "/docker-buildx"
	baseComposeTarget := toolBin + "/docker-compose"
	symlinkSetup := `RUN mkdir -p ` + pluginDir + ` ` + toolBin + ` && \
    printf '%s\n' \
      '#!/bin/sh' \
      'if [ "$1" = docker-cli-plugin-metadata ]; then' \
      'echo "{\"SchemaVersion\":\"0.1.0\",\"Vendor\":\"test\",\"Version\":\"1.0.0\"}"' \
      'exit 0' \
      'fi' \
      'echo base-symlinked-buildx' \
      > ` + baseBuildxTarget + ` && \
    chmod +x ` + baseBuildxTarget + ` && \
    ln -s ` + baseBuildxTarget + ` ` + pluginDir + `/docker-buildx && \
    printf '%s\n' \
      '#!/bin/sh' \
      'if [ "$1" = docker-cli-plugin-metadata ]; then' \
      'echo "{\"SchemaVersion\":\"0.1.0\",\"Vendor\":\"test\",\"Version\":\"1.0.0\"}"' \
      'exit 0' \
      'fi' \
      'echo base-symlinked-compose' \
      > ` + baseComposeTarget + ` && \
    chmod +x ` + baseComposeTarget + ` && \
    ln -s ` + baseComposeTarget + ` ` + pluginDir + `/docker-compose
`
	brokenSetup := "RUN mkdir -p " + pluginDir + " && touch " + pluginDir + "/docker-buildx\n"
	homeLocalSetup := `RUN mkdir -p /home/dev/.docker/cli-plugins && \
    printf '%s\n' \
      '#!/bin/sh' \
      'if [ "$1" = docker-cli-plugin-metadata ]; then' \
      'echo "{\"SchemaVersion\":\"0.1.0\",\"Vendor\":\"test\",\"Version\":\"1.0.0\"}"' \
      'exit 0' \
      'fi' \
      'echo base-home-buildx' \
      > /home/dev/.docker/cli-plugins/docker-buildx && \
    chmod +x /home/dev/.docker/cli-plugins/docker-buildx && \
    printf '%s\n' \
      '#!/bin/sh' \
      'if [ "$1" = docker-cli-plugin-metadata ]; then' \
      'echo "{\"SchemaVersion\":\"0.1.0\",\"Vendor\":\"test\",\"Version\":\"1.0.0\"}"' \
      'exit 0' \
      'fi' \
      'echo base-home-compose' \
      > /home/dev/.docker/cli-plugins/docker-compose && \
    chmod +x /home/dev/.docker/cli-plugins/docker-compose && \
    chown -R dev:dev /home/dev/.docker
`

	t.Run("working plugins preserved", func(t *testing.T) {
		t.Parallel()
		tag := "agents-sandbox/it-base-plugins-working"
		t.Cleanup(func() { removeTestImage(t, tag) })

		rendered := renderBytesVersion(t, a, version, baseWithPlugins(workingSetup), composeOn)
		buildDockerfileTagSetting(t, a, rendered, version, composeOn, tag)

		out, err := dockerRunOutput(t, tag, "docker", "buildx", "version")
		if err != nil {
			t.Fatalf("base-provided docker buildx failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "base-provided-buildx") {
			t.Errorf("docker buildx version = %q, want the base-provided plugin", out)
		}
		out, err = dockerRunOutput(t, tag, "docker", "compose", "version")
		if err != nil {
			t.Fatalf("base-provided docker compose failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "base-provided-compose") {
			t.Errorf("docker compose version = %q, want the base-provided plugin", out)
		}

		for _, plugin := range []struct {
			path   string
			stable string
			marker string
		}{
			{pluginDir + "/docker-buildx", buildxBinary, "base-provided-buildx"},
			{pluginDir + "/docker-compose", composeBinary, "base-provided-compose"},
		} {
			requireRegularFile(t, tag, plugin.path)
			requireRegularFile(t, tag, plugin.stable)
			content, err := dockerRunOutput(t, tag, "cat", plugin.path)
			if err != nil {
				t.Fatalf("cat %s: %v\n%s", plugin.path, err, content)
			}
			if !strings.Contains(content, plugin.marker) {
				t.Errorf("%s = %q, want the base-provided plugin marker %q", plugin.path, content, plugin.marker)
			}
		}
	})

	t.Run("symlink-target plugins preserved", func(t *testing.T) {
		t.Parallel()
		tag := "agents-sandbox/it-base-plugins-symlink-target"
		t.Cleanup(func() { removeTestImage(t, tag) })

		rendered := renderBytesVersion(t, a, version, baseWithPlugins(symlinkSetup), composeOn)
		buildDockerfileTagSetting(t, a, rendered, version, composeOn, tag)

		out, err := dockerRunOutput(t, tag, "docker", "buildx", "version")
		if err != nil {
			t.Fatalf("base-symlinked docker buildx failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "base-symlinked-buildx") {
			t.Errorf("docker buildx version = %q, want the base-symlinked plugin", out)
		}
		out, err = dockerRunOutput(t, tag, "docker", "compose", "version")
		if err != nil {
			t.Fatalf("base-symlinked docker compose failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "base-symlinked-compose") {
			t.Errorf("docker compose version = %q, want the base-symlinked plugin", out)
		}

		for _, plugin := range []struct {
			target string
			path   string
			stable string
			marker string
		}{
			{baseBuildxTarget, pluginDir + "/docker-buildx", buildxBinary, "base-symlinked-buildx"},
			{baseComposeTarget, pluginDir + "/docker-compose", composeBinary, "base-symlinked-compose"},
		} {
			requirePluginSymlink(t, tag, plugin.target, plugin.path)
			requireRegularFile(t, tag, plugin.target)
			requireRegularFile(t, tag, plugin.stable)
			content, err := dockerRunOutput(t, tag, "cat", plugin.target)
			if err != nil {
				t.Fatalf("cat %s: %v\n%s", plugin.target, err, content)
			}
			if !strings.Contains(content, plugin.marker) {
				t.Errorf(
					"%s = %q, want the base target content %q to survive COPY",
					plugin.target,
					content,
					plugin.marker,
				)
			}
		}
	})

	t.Run("home-local plugins do not suppress system links", func(t *testing.T) {
		t.Parallel()
		tag := "agents-sandbox/it-base-plugins-home-local"
		t.Cleanup(func() { removeTestImage(t, tag) })

		rendered := renderBytesVersion(t, a, version, baseWithPlugins(homeLocalSetup), composeOn)
		buildDockerfileTagSetting(t, a, rendered, version, composeOn, tag)

		for _, plugin := range []struct {
			name   string
			binary string
			dest   string
			home   string
		}{
			{"buildx", buildxBinary, pluginDir + "/docker-buildx", "/home/dev/.docker/cli-plugins/docker-buildx"},
			{"compose", composeBinary, pluginDir + "/docker-compose", "/home/dev/.docker/cli-plugins/docker-compose"},
		} {
			requirePluginSymlink(t, tag, plugin.binary, plugin.dest)
			requireRegularFile(t, tag, plugin.home)

			out, err := dockerRunOutput(
				t, tag, "sh", "-c",
				`d="$(mktemp -d)"; trap 'rm -rf "$d"' EXIT; DOCKER_CONFIG="$d" docker "$1" version`,
				"plugin", plugin.name,
			)
			if err != nil {
				t.Fatalf("system %s plugin failed with an empty DOCKER_CONFIG: %v\n%s", plugin.name, err, out)
			}
			want := buildxVersion
			if plugin.name == "compose" {
				want = composeVersion
			}
			if !strings.Contains(out, want) {
				t.Errorf(
					"system %s plugin with an empty DOCKER_CONFIG = %q, want %s",
					plugin.name,
					out,
					want,
				)
			}
		}

		out, err := dockerRunOutput(t, tag, "docker", "buildx", "version")
		if err != nil {
			t.Fatalf("home-local docker buildx failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "base-home-buildx") {
			t.Errorf("home-local docker buildx version = %q, want the base home-local plugin", out)
		}
	})

	t.Run("broken plugin fails the build", func(t *testing.T) {
		t.Parallel()
		tag := "agents-sandbox/it-base-plugins-broken"
		t.Cleanup(func() { removeTestImage(t, tag) })

		rendered := renderBytesVersion(t, a, version, baseWithPlugins(brokenSetup), dockerOn)
		ctx := imageBuildContext(t)
		requireDockerDaemon(t, ctx)
		req := testBuildRequest(rendered, version, "", "", imageIdentity{})
		req.plan.rendered, req.plan.dockerfileID = withTestImageLabel(req.plan.rendered, version)
		req.buildCACertificates = integrationBuildCACertificates(t)
		req.docker = dockerOn

		var lines []string
		buildErr := buildImage(ctx, docker.Get(), a, req, tag, false, func(s string) { lines = append(lines, s) })
		if buildErr == nil {
			t.Fatal("the build must fail when the base has a pre-existing broken buildx plugin entry")
		}
		want := "pre-existing docker buildx plugin is not working: " + pluginDir + "/docker-buildx"
		if combined := buildErr.Error() + "\n" + strings.Join(lines, "\n"); !strings.Contains(combined, want) {
			t.Errorf("failed build must name the broken plugin path %q; got:\n%s", want, combined)
		}
	})
}

func requireRenderedOmitsPluginStages(t *testing.T, rendered []byte) {
	t.Helper()
	text := string(rendered)
	for _, forbidden := range []string{
		buildxStageAlias, composeStageAlias, buildxBinary, composeBinary,
		stagedPluginDir, pluginDir, toolBin + "/docker-buildx", toolBin + "/docker-compose",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("Docker-disabled render must not contain %q:\n%s", forbidden, text)
		}
	}
}

// imageBuildTimeout bounds a daemon call that builds or inspects a runner
// image. A cold, uncached CI build of the integration suite takes about 10
// minutes, so 15 leaves headroom while failing a wedged call before the suite's
// 20-minute test timeout fires.
const imageBuildTimeout = 15 * time.Minute

// dockerCLITimeout bounds one host docker CLI child; dockerCLIWaitDelay closes
// its output pipes shortly after cancellation so a child that left a pipe open
// cannot hold the test past the deadline.
const (
	dockerCLITimeout   = 5 * time.Minute
	dockerCLIWaitDelay = 10 * time.Second
)

// imageBuildContext returns a context with a deadline for a Docker daemon call,
// cancelled when the test finishes.
func imageBuildContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), imageBuildTimeout)
	t.Cleanup(cancel)
	return ctx
}

// requireDockerDaemon pings the Docker daemon under the bounded build context.
// It skips the test only when the daemon is unreachable; when the context has
// expired the daemon is wedged rather than absent, so the test fails instead of
// passing a hung job green. It returns the ping for callers that inspect it.
func requireDockerDaemon(t *testing.T, ctx context.Context) client.PingResult {
	t.Helper()
	ping, err := docker.Get().Ping(ctx, client.PingOptions{})
	if err != nil {
		if dockerDaemonUnreachable(ctx) {
			t.Skipf("docker daemon not available: %v", err)
		}
		t.Fatalf("docker daemon did not answer within %s: %v", imageBuildTimeout, err)
	}
	return ping
}

// dockerDaemonUnreachable reports whether a failed Ping means the daemon is
// absent — the context is still live, so the test skips — rather than the bounded
// context having expired, which means the daemon is wedged and the test must
// fail.
func dockerDaemonUnreachable(ctx context.Context) bool {
	return ctx.Err() == nil
}

func TestDockerDaemonUnreachable(t *testing.T) {
	if !dockerDaemonUnreachable(t.Context()) {
		t.Error("dockerDaemonUnreachable(live context) = false, want true")
	}

	expired, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	<-expired.Done()
	if dockerDaemonUnreachable(expired) {
		t.Error("dockerDaemonUnreachable(expired context) = true, want false")
	}
}

// TestRequireDockerDaemonSkipsWhenDaemonUnreachable pins the skip branch: an
// unreachable daemon under a live context skips rather than fails. The fail
// branch (a wedged daemon, expired context) cannot be asserted here because a
// failing subtest fails the suite; TestDockerDaemonUnreachable pins that
// decision.
func TestRequireDockerDaemonSkipsWhenDaemonUnreachable(t *testing.T) {
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		PingFn: func(context.Context, client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, errors.New("cannot connect to the Docker daemon")
		},
	})

	var sub *testing.T
	ran := t.Run("ping", func(st *testing.T) {
		sub = st
		requireDockerDaemon(st, st.Context())
	})
	if !ran {
		t.Fatal("requireDockerDaemon() failed the test for an unreachable daemon, want a skip")
	}
	if !sub.Skipped() {
		t.Error("requireDockerDaemon() did not skip for an unreachable daemon")
	}
}

// dockerCLIResult is the captured command line, output and error of one docker
// CLI child.
type dockerCLIResult struct {
	command string
	stdout  []byte
	stderr  []byte
	err     error
}

func (r dockerCLIResult) combinedOutput() string {
	return string(r.stdout) + string(r.stderr)
}

// runDockerCLI runs the docker CLI with a deadline and WaitDelay so a wedged
// child cannot hang the suite. The returned error names the command line when
// the call timed out or its pipes were cut short, so a caller — including a
// cleanup that would otherwise discard the error — can report it.
func runDockerCLI(t *testing.T, args ...string) dockerCLIResult {
	t.Helper()
	return runDockerCLIWithin(t, dockerCLITimeout, dockerCLIWaitDelay, args...)
}

func runDockerCLIWithin(
	t *testing.T,
	timeout, waitDelay time.Duration,
	args ...string,
) dockerCLIResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", args...)
	command.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	commandLine := "docker " + strings.Join(args, " ")
	if ctxErr := ctx.Err(); ctxErr != nil {
		t.Logf("docker CLI command timed out after %s: %s", timeout, commandLine)
		timeoutErr := fmt.Errorf("%s timed out after %s: %w", commandLine, timeout, ctxErr)
		if err == nil {
			err = timeoutErr
		} else {
			err = errors.Join(err, timeoutErr)
		}
	} else if errors.Is(err, exec.ErrWaitDelay) {
		// The command exited but left an inherited pipe open; WaitDelay cut the
		// wait short before the context deadline, so name the command here.
		err = fmt.Errorf("%s: %w", commandLine, err)
	}
	return dockerCLIResult{
		command: commandLine,
		stdout:  stdout.Bytes(),
		stderr:  stderr.Bytes(),
		err:     err,
	}
}

// stalledCleanupError reports whether a docker CLI error means the call was cut
// short by its deadline or WaitDelay — a cleanup that never finished and must
// not pass silently — as opposed to an ordinary best-effort failure.
func stalledCleanupError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, exec.ErrWaitDelay)
}

// reportStalledCleanup fails the test when a cleanup docker CLI call was cut
// short by its deadline or WaitDelay, naming the command and its output. The
// t.Logf in runDockerCLIWithin is invisible without -v, so a stalled cleanup
// gets a real failure. Any other cleanup error stays best-effort.
func reportStalledCleanup(t *testing.T, result dockerCLIResult) {
	t.Helper()
	if result.err != nil && stalledCleanupError(result.err) {
		t.Errorf(
			"docker cleanup %s did not finish: %v\noutput:\n%s",
			result.command, result.err, result.combinedOutput(),
		)
	}
}

func TestStalledCleanupError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "deadline exceeded", err: context.DeadlineExceeded, want: true},
		{name: "wait delay", err: exec.ErrWaitDelay, want: true},
		{
			name: "wrapped deadline",
			err:  fmt.Errorf("docker rmi x: %w", context.DeadlineExceeded),
			want: true,
		},
		{name: "ordinary failure", err: errors.New("exit status 1"), want: false},
		{name: "no error", err: nil, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stalledCleanupError(tc.err); got != tc.want {
				t.Errorf("stalledCleanupError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestRunDockerCLIBoundsATimedOutChild pins the timeout and WaitDelay: a child
// that leaves an output pipe open cannot hold the test past the deadline, and
// the error names the command that timed out.
func TestRunDockerCLIBoundsATimedOutChild(t *testing.T) {
	binDir := t.TempDir()
	script := filepath.Join(binDir, "docker")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	start := time.Now()
	result := runDockerCLIWithin(t, 200*time.Millisecond, 100*time.Millisecond, "run", "fake-image")
	if result.err == nil {
		t.Fatal("runDockerCLIWithin() error = nil, want a deadline error")
	}
	if !errors.Is(result.err, context.DeadlineExceeded) {
		t.Errorf("runDockerCLIWithin() error = %v, want context.DeadlineExceeded", result.err)
	}
	if !strings.Contains(result.err.Error(), "docker run fake-image") {
		t.Errorf("runDockerCLIWithin() error = %q, want it to name the timed-out command", result.err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("runDockerCLIWithin() took %s after a 200ms deadline; WaitDelay is not bounding it", elapsed)
	}
}

// TestRunDockerCLIWrapsWaitDelayWithCommandLine pins that a command exiting
// while a background child still holds its output pipes is reported with the
// command line: exec returns a bare ErrWaitDelay before the context expires, so
// without the wrap the failure would not name the command that wedged.
func TestRunDockerCLIWrapsWaitDelayWithCommandLine(t *testing.T) {
	binDir := t.TempDir()
	script := filepath.Join(binDir, "docker")
	// The parent exits at once; the background child inherits the output pipes
	// and keeps them open, so WaitDelay cuts the wait short with ErrWaitDelay.
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// A deadline far beyond the wait delay: the context must stay live so only
	// the ErrWaitDelay path is exercised, not the timeout join.
	start := time.Now()
	result := runDockerCLIWithin(t, time.Minute, 200*time.Millisecond, "run", "fake-image")
	if !errors.Is(result.err, exec.ErrWaitDelay) {
		t.Fatalf("runDockerCLIWithin() error = %v, want exec.ErrWaitDelay", result.err)
	}
	if !strings.Contains(result.err.Error(), "docker run fake-image") {
		t.Errorf("runDockerCLIWithin() error = %q, want it to name the command", result.err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("runDockerCLIWithin() took %s; WaitDelay is not bounding the abandoned child", elapsed)
	}
}

func dockerRunOutput(t *testing.T, tag string, args ...string) (string, error) {
	t.Helper()
	return dockerRunOutputAs(t, "", tag, args...)
}

// dockerRunOutputAs runs a container command as user when user is non-empty.
// The identity flag goes before the image tag: docker treats flags after the
// tag as the command to execute.
func dockerRunOutputAs(t *testing.T, user, tag string, args ...string) (string, error) {
	t.Helper()
	dockerArgs := []string{"run", "--rm"}
	if user != "" {
		dockerArgs = append(dockerArgs, "--user", user)
	}
	dockerArgs = append(dockerArgs, tag)
	dockerArgs = append(dockerArgs, args...)
	result := runDockerCLI(t, dockerArgs...)
	return result.combinedOutput(), result.err
}

// requireToolTreeOwnership checks the tool-tree ownership contract in a built
// image: every rootOwned directory and file is root:root and refuses a dev
// write (including a launcher replacement), while every devOwned path is
// dev:dev and accepts a dev write. The permission probes run as dev, so a
// mis-moded directory fails even when its owner name is right.
func requireToolTreeOwnership(
	t *testing.T,
	tag, description string,
	rootOwnedDirs, rootOwnedFiles, devOwned []string,
) {
	t.Helper()
	for _, path := range rootOwnedDirs {
		requireRootOwnedPath(t, tag, description, path, true)
	}
	for _, path := range rootOwnedFiles {
		requireRootOwnedPath(t, tag, description, path, false)
	}
	for _, path := range devOwned {
		if out, err := dockerRunOutput(t, tag, "stat", "-c", "%U:%G", path); err != nil {
			t.Fatalf("%s: stat %s: %v\n%s", description, path, err, out)
		} else if got := strings.TrimSpace(out); got != "dev:dev" {
			t.Errorf("%s: %s owner is %q, want dev:dev", description, path, got)
		}
		if out, err := dockerRunOutputAs(
			t,
			"dev",
			tag,
			"sh",
			"-c",
			"touch "+strconv.Quote(
				path+"/.__write_probe",
			)+" && rm -f "+strconv.Quote(
				path+"/.__write_probe",
			),
		); err != nil {
			t.Errorf("%s: dev could not write %s: %v\n%s", description, path, err, out)
		}
	}
}

// requireRootOwnedPath checks that path is root-owned and refuses a write by
// dev. A directory is probed by creating an entry inside it; a file is probed
// by appending to it. The probe must fail specifically with a permission denial,
// so an unrelated error such as ENOTDIR or EISDIR cannot pass as a refusal.
func requireRootOwnedPath(t *testing.T, tag, description, path string, directory bool) {
	t.Helper()
	if out, err := dockerRunOutput(t, tag, "stat", "-c", "%U:%G", path); err != nil {
		t.Fatalf("%s: stat %s: %v\n%s", description, path, err, out)
	} else if got := strings.TrimSpace(out); got != "root:root" {
		t.Errorf("%s: %s owner is %q, want root:root", description, path, got)
	}
	var script, action string
	if directory {
		script = "touch " + strconv.Quote(path+"/.__write_probe")
		action = "create " + path + "/.__write_probe"
	} else {
		script = "printf x >> " + strconv.Quote(path)
		action = "append to " + path
	}
	out, err := dockerRunOutputAs(t, "dev", tag, "sh", "-c", script)
	switch {
	case err == nil:
		t.Errorf("%s: dev could %s:%s", description, action, out)
	case !writeProbeDeniedWithPermission(err, out):
		t.Errorf("%s: dev probe for %s failed without permission denial: %v\n%s", description, action, err, out)
	}
}

// requireNoCurlCommand fails when image (tag, described by description) can
// resolve curl, proving the curl-less acceptance uses a genuinely curl-free
// image.
func requireNoCurlCommand(t *testing.T, tag, description string) {
	t.Helper()
	result := runDockerCLI(t, "run", "--rm", tag, "sh", "-c", "command -v curl || true")
	if result.err != nil {
		t.Fatalf("check %s (%s) lacks curl: %v\nstdout:\n%s\nstderr:\n%s",
			description, tag, result.err, result.stdout, result.stderr)
	}
	if path := strings.TrimSpace(string(result.stdout)); path != "" {
		t.Fatalf("%s (%s) provides curl at %s, want curl absent", description, tag, path)
	}
}

func requirePluginSymlink(t *testing.T, tag, binary, pluginPath string) {
	t.Helper()
	out, err := dockerRunOutput(
		t, tag, "sh", "-c",
		`test -L "$1" && test -f "$2" && test "$(readlink -f "$1")" = "$2"`,
		"plugin", pluginPath, binary,
	)
	if err != nil {
		t.Fatalf("%s must be a symlink to the regular executable %s: %v\n%s", pluginPath, binary, err, out)
	}
}

func requireImagePluginAbsent(t *testing.T, tag, binary, pluginPath string) {
	t.Helper()
	out, err := dockerRunOutput(
		t, tag, "sh", "-c",
		`test ! -e "$1" && test ! -L "$1" && test ! -e "$2" && test ! -L "$2"`,
		"plugin", binary, pluginPath,
	)
	if err != nil {
		t.Fatalf("%s and %s must be absent from the image: %v\n%s", binary, pluginPath, err, out)
	}
}

func requireRegularFile(t *testing.T, tag, path string) {
	t.Helper()
	out, err := dockerRunOutput(t, tag, "sh", "-c", `test -f "$1" && test ! -L "$1"`, "file", path)
	if err != nil {
		t.Fatalf("%s must be a regular file: %v\n%s", path, err, out)
	}
}

// requirePlainDockerBuildUsesBuildKit runs a plain `docker build` from inside
// the built runner image against the host daemon socket, using a BuildKit-only
// heredoc Dockerfile. Success without the legacy-builder deprecation warning
// and with buildx's driver banner proves the in-image docker CLI used the
// bundled buildx plugin and BuildKit rather than the legacy builder. It skips
// on podman, which has no embedded BuildKit for the docker driver.
func requirePlainDockerBuildUsesBuildKit(t *testing.T, tag string) {
	t.Helper()
	// The mounted socket is not the podman under test, and podman's own would
	// make buildx start a BuildKit container instead.
	if engineIsPodman(t) {
		t.Skip("in-image plain docker build needs an engine with embedded BuildKit; podman has none")
	}
	const hostSocket = "/var/run/docker.sock"
	if _, err := os.Stat(hostSocket); err != nil {
		t.Skipf("in-image plain docker build needs the host docker socket at %s: %v", hostSocket, err)
	}

	contextDir := t.TempDir()
	dockerfile := "FROM scratch\nCOPY <<EOF /hello.txt\nhello from buildkit\nEOF\n"
	if err := os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatalf("write build context Dockerfile: %v", err)
	}
	inImageTag := "agents-sandbox/it-inimage-build"
	t.Cleanup(func() { removeTestImage(t, inImageTag) })

	// Run as root: on a rootless dev daemon the host socket's owner maps to
	// container root, so the image's dev user cannot reach the bind-mounted
	// socket even though it is the engine's runtime user in a real VM.
	result := runDockerCLI(
		t,
		"run", "--rm", "--user", "0:0",
		"-v", hostSocket+":"+hostSocket,
		"-v", contextDir+":/context:ro",
		tag,
		"docker", "build", "--progress=plain", "-t", inImageTag, "/context",
	)
	if result.err != nil {
		t.Fatalf("in-image plain docker build failed: %v\n%s", result.err, result.combinedOutput())
	}
	output := result.combinedOutput()
	if strings.Contains(output, "DEPRECATED: The legacy builder") {
		t.Errorf("plain docker build emitted the legacy-builder deprecation warning:\n%s", output)
	}
	if !strings.Contains(output, "building with") || !strings.Contains(output, "docker driver") {
		t.Errorf("plain docker build did not report the buildx BuildKit driver:\n%s", output)
	}
}

// engineIsPodman reports whether the engine under test is podman serving the
// Docker API.
func engineIsPodman(t *testing.T) bool {
	t.Helper()
	result := runDockerCLI(t, "version", "--format", "{{range .Server.Components}}{{.Name}};{{end}}")
	if result.err != nil {
		t.Fatalf("read the engine's components: %v", result.err)
	}
	return strings.Contains(string(result.stdout), "Podman")
}

// removeTestImage removes a test image by tag while preserving the shared build
// cache. --no-prune must stay: docker rmi without it deletes the untagged parent
// images the classic builder uses as its layer cache, forcing every later build
// (and every later run) to re-run the node/agent/docker installs. The leftover
// image is dangling and harmless.
func removeTestImage(t *testing.T, tag string) {
	t.Helper()
	reportStalledCleanup(t, runDockerCLI(t, "rmi", "--no-prune", "--force", tag))
}

// sanitizeTag renders a test name into a docker-tag-safe lowercase string.
func sanitizeTag(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r - 'A' + 'a')
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// cachedAgentVersion returns the newest release the launcher's real upgrade
// cache holds for the agent, read from the machine-global
// RootState.updates.agents map. The integration image tests read it before
// reaching for a live GitHub release, so a machine that has used the agent
// bakes a recent real release with no network dependency and no hard-coded
// version that goes stale. The boolean reports whether the cache held a
// release; a missing or unreadable root state reports false.
func cachedAgentVersion(a agent.Agent) (version string, cached bool) {
	root, err := state.ReadRootState()
	if err != nil {
		return "", false
	}
	version = root.AgentCheck(a.Name()).LatestVersion
	return version, version != ""
}
