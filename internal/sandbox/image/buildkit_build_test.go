package image

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/docker/cli/cli/config"
	"github.com/google/go-cmp/cmp"
	buildkitclient "github.com/moby/buildkit/client"
	"github.com/moby/buildkit/client/llb"
	"github.com/moby/buildkit/session"
	"github.com/tonistiigi/fsutil"
	"google.golang.org/grpc"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
)

// TestBuildKitSolveOptFrontendAndExports pins the dockerfile.v0 frontend over
// the rendered Dockerfile and the moby exporter tagging the image, so the
// BuildKit path produces the same tagged image the classic path does.
func TestBuildKitSolveOptFrontendAndExports(t *testing.T) {
	const tag = "agents-sandbox/test:latest"
	opt, cleanup, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		tag,
		false,
	)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	if opt.Frontend != "dockerfile.v0" {
		t.Errorf("Frontend = %q, want dockerfile.v0", opt.Frontend)
	}
	if got := opt.FrontendAttrs["filename"]; got != "Dockerfile" {
		t.Errorf(`FrontendAttrs["filename"] = %q, want "Dockerfile"`, got)
	}
	wantExports := []buildkitclient.ExportEntry{{Type: "moby", Attrs: map[string]string{"name": tag}}}
	if diff := cmp.Diff(wantExports, opt.Exports); diff != "" {
		t.Errorf("Exports = %#v, want %#v (-want +got):\n%s", opt.Exports, wantExports, diff)
	}
}

// TestBuildKitSolveOptLocalMountsPointAtTheContextDir pins that the daemon
// receives the one context directory under both local source names the
// dockerfile.v0 frontend reads, and that the directory serves the written
// context.
func TestBuildKitSolveOptLocalMountsPointAtTheContextDir(t *testing.T) {
	opt, cleanup, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag",
		false,
	)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	contextFS, contextOK := opt.LocalMounts["context"]
	dockerfileFS, dockerfileOK := opt.LocalMounts["dockerfile"]
	if !contextOK || !dockerfileOK {
		t.Fatalf("LocalMounts = %v, want both context and dockerfile entries", opt.LocalMounts)
	}
	if contextFS != dockerfileFS {
		t.Error("LocalMounts context and dockerfile entries differ, want the same context directory")
	}
	names := buildKitFSNames(t, contextFS)
	if !slices.Contains(names, "Dockerfile") {
		t.Errorf("context FS serves %v, want it to include the Dockerfile", names)
	}
}

// TestBuildKitSolveOptNoCacheFollowsParameter pins that a no-cache build is
// expressed through the dockerfile frontend's no-cache attribute (empty when
// set, absent when the build may use the cache), since a SolveOpt carries no
// NoCache field.
func TestBuildKitSolveOptNoCacheFollowsParameter(t *testing.T) {
	for _, noCache := range []bool{true, false} {
		t.Run(strconv.FormatBool(noCache), func(t *testing.T) {
			opt, cleanup, err := buildKitSolveOpt(
				testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
				"tag",
				noCache,
			)
			if err != nil {
				t.Fatalf("buildKitSolveOpt: %v", err)
			}
			defer cleanup()

			value, present := opt.FrontendAttrs["no-cache"]
			if present != noCache {
				t.Errorf("FrontendAttrs[\"no-cache\"] present = %v, want %v", present, noCache)
			}
			if noCache && value != "" {
				t.Errorf(`FrontendAttrs["no-cache"] = %q, want ""`, value)
			}
		})
	}
}

// TestBuildKitSolveOptCacheEntriesEmptyWhenUnset pins the cache-neutral
// default: a build with no cache configuration carries no cache entries.
func TestBuildKitSolveOptCacheEntriesEmptyWhenUnset(t *testing.T) {
	opt, cleanup, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag",
		false,
	)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	if len(opt.CacheImports) != 0 || len(opt.CacheExports) != 0 {
		t.Errorf("CacheImports = %v, CacheExports = %v, want both empty", opt.CacheImports, opt.CacheExports)
	}
}

// TestBuildKitSolveOptCacheEntriesPassThroughVerbatim pins that a configured
// cache spec's type and attributes reach the solve options uninterpreted.
func TestBuildKitSolveOptCacheEntriesPassThroughVerbatim(t *testing.T) {
	// The gha entry gains the Actions cache env attrs when they are set; clear
	// them so this test asserts the verbatim pass-through only.
	clearActionsCacheEnv(t)

	req := testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{})
	req.cacheFrom = []string{"type=gha,scope=runner-image,mode=max"}
	req.cacheTo = []string{"type=registry,ref=example.com/cache:main"}
	opt, cleanup, err := buildKitSolveOpt(req, "tag", false)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	wantImports := []buildkitclient.CacheOptionsEntry{
		{Type: "gha", Attrs: map[string]string{"scope": "runner-image", "mode": "max"}},
	}
	if diff := cmp.Diff(wantImports, opt.CacheImports); diff != "" {
		t.Errorf("CacheImports = %#v, want %#v (-want +got):\n%s", opt.CacheImports, wantImports, diff)
	}
	wantExports := []buildkitclient.CacheOptionsEntry{
		{Type: "registry", Attrs: map[string]string{"ref": "example.com/cache:main"}},
	}
	if diff := cmp.Diff(wantExports, opt.CacheExports); diff != "" {
		t.Errorf("CacheExports = %#v, want %#v (-want +got):\n%s", opt.CacheExports, wantExports, diff)
	}
}

// TestBuildKitCacheEntriesFillGitHubActionsEnv pins that a gha cache entry
// gains the cache-service url and token from the GitHub Actions environment:
// BuildKit reads them from the entry attributes only, and the daemon cannot see
// the step's environment, so the client has to carry them (as buildx does).
func TestBuildKitCacheEntriesFillGitHubActionsEnv(t *testing.T) {
	t.Setenv("ACTIONS_CACHE_URL", "https://cache.actions.example/")
	t.Setenv("ACTIONS_RESULTS_URL", "https://results.actions.example/")
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "runtime-token")

	req := testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{})
	req.cacheTo = []string{"type=gha,scope=runner-image,mode=max"}
	opt, cleanup, err := buildKitSolveOpt(req, "tag", false)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	want := []buildkitclient.CacheOptionsEntry{{
		Type: "gha",
		Attrs: map[string]string{
			"scope":  "runner-image",
			"mode":   "max",
			"url":    "https://cache.actions.example/",
			"url_v2": "https://results.actions.example/",
			"token":  "runtime-token",
		},
	}}
	if diff := cmp.Diff(want, opt.CacheExports); diff != "" {
		t.Errorf("CacheExports = %#v, want %#v (-want +got):\n%s", opt.CacheExports, want, diff)
	}
}

// TestBuildKitCacheEntriesExplicitAttrsBeatGitHubActionsEnv pins that an
// attribute the spec sets explicitly is not overwritten by the environment.
func TestBuildKitCacheEntriesExplicitAttrsBeatGitHubActionsEnv(t *testing.T) {
	clearActionsCacheEnv(t)
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "runtime-token")

	req := testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{})
	req.cacheTo = []string{"type=gha,token=explicit-token"}
	opt, cleanup, err := buildKitSolveOpt(req, "tag", false)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	want := []buildkitclient.CacheOptionsEntry{{
		Type:  "gha",
		Attrs: map[string]string{"token": "explicit-token"},
	}}
	if diff := cmp.Diff(want, opt.CacheExports); diff != "" {
		t.Errorf("CacheExports = %#v, want %#v (-want +got):\n%s", opt.CacheExports, want, diff)
	}
}

// TestBuildKitCacheEntriesLeaveNonGitHubActionsTypesAlone pins that the
// Actions environment is applied only to the gha backend.
func TestBuildKitCacheEntriesLeaveNonGitHubActionsTypesAlone(t *testing.T) {
	t.Setenv("ACTIONS_CACHE_URL", "https://cache.actions.example/")
	t.Setenv("ACTIONS_RESULTS_URL", "https://results.actions.example/")
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "runtime-token")

	req := testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{})
	req.cacheFrom = []string{"type=registry,ref=example.com/cache:main"}
	opt, cleanup, err := buildKitSolveOpt(req, "tag", false)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}
	defer cleanup()

	want := []buildkitclient.CacheOptionsEntry{
		{Type: "registry", Attrs: map[string]string{"ref": "example.com/cache:main"}},
	}
	if diff := cmp.Diff(want, opt.CacheImports); diff != "" {
		t.Errorf("CacheImports = %#v, want %#v (-want +got):\n%s", opt.CacheImports, want, diff)
	}
}

// TestBuildKitSolveOptCleanupRemovesTheContextDir pins the returned cleanup's
// contract: once called, the temporary directory the local mounts served no
// longer exists.
func TestBuildKitSolveOptCleanupRemovesTheContextDir(t *testing.T) {
	opt, cleanup, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag",
		false,
	)
	if err != nil {
		t.Fatalf("buildKitSolveOpt: %v", err)
	}

	contextFS, ok := opt.LocalMounts["context"]
	if !ok {
		t.Fatal("LocalMounts has no context entry")
	}
	if len(buildKitFSNames(t, contextFS)) == 0 {
		t.Fatal("context FS served no entries before cleanup")
	}
	cleanup()
	if got := len(buildKitFSNames(t, contextFS)); got != 0 {
		t.Errorf("context FS still serves %d entries after cleanup, want the directory removed", got)
	}
}

// TestBuildKitWriteContextWritesDockerfileAndContextFiles pins that the
// on-disk BuildKit context carries the rendered Dockerfile and every
// buildContextFiles() entry at the same mode the classic context tar gives it,
// so the two builders receive byte-identical sources. A restrictive umask runs
// for the duration of the test, so the modes must survive it — proving the
// write path chmods explicitly instead of relying on the creating umask.
// The test is not parallel because umask is process-global.
func TestBuildKitWriteContextWritesDockerfileAndContextFiles(t *testing.T) {
	previousUmask := syscall.Umask(0o077)
	defer syscall.Umask(previousUmask)

	dir := t.TempDir()
	dockerfile := []byte("FROM scratch\nRUN echo hi\n")
	if err := writeBuildKitContext(dir, dockerfile, ""); err != nil {
		t.Fatalf("writeBuildKitContext: %v", err)
	}

	dockerfilePath := filepath.Join(dir, "Dockerfile")
	gotDockerfile, err := os.ReadFile(dockerfilePath)
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	if !bytes.Equal(gotDockerfile, dockerfile) {
		t.Errorf("Dockerfile = %q, want the rendered %q", gotDockerfile, dockerfile)
	}
	assertMode(t, dockerfilePath, dockerfileMode)
	for _, file := range buildContextFiles() {
		path := filepath.Join(dir, file.name)
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read context file %s: %v", file.name, err)
		}
		if !bytes.Equal(content, file.content) {
			t.Errorf("context file %s carries %d bytes, want %d", file.name, len(content), len(file.content))
		}
		assertMode(t, path, os.FileMode(file.mode))
	}
}

// TestBuildKitContextCarriesGuestHelperSources pins that the BuildKit context
// stages every guest helper production .go file under guestcmd/ with mode 0644.
func TestBuildKitContextCarriesGuestHelperSources(t *testing.T) {
	dir := t.TempDir()
	if err := writeBuildKitContext(dir, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeBuildKitContext: %v", err)
	}
	names := guestHelperProductionSourceNames(t)
	if len(names) == 0 {
		t.Fatal("guestcmd has no production .go sources to ship")
	}
	for _, name := range names {
		asset := "guestcmd/" + name
		path := filepath.Join(dir, asset)
		content, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read staged %s: %v", asset, err)
			continue
		}
		want, err := os.ReadFile(filepath.Join("guestcmd", name))
		if err != nil {
			t.Fatalf("read guestcmd/%s: %v", name, err)
		}
		if !bytes.Equal(content, want) {
			t.Errorf("staged %s = %d bytes, want %d", asset, len(content), len(want))
		}
		assertMode(t, path, 0o644)
	}
	staged, err := os.ReadDir(filepath.Join(dir, "guestcmd"))
	if err != nil {
		t.Fatalf("read staged guestcmd: %v", err)
	}
	for _, entry := range staged {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			t.Errorf("BuildKit context staged test file guestcmd/%s", entry.Name())
		}
	}
}

// TestBuildKitWriteContextReportsContextDirectoryFailure pins that failing to
// create a nested context directory names the directory's entry and keeps the
// filesystem cause.
func TestBuildKitWriteContextReportsContextDirectoryFailure(t *testing.T) {
	guestSource := guestHelperSourceFiles()[0].name
	if filepath.Dir(guestSource) == "." {
		t.Fatalf("guest helper source %q is not in a nested directory", guestSource)
	}
	dir := t.TempDir()
	obstruction := filepath.Join(dir, filepath.Dir(guestSource))
	if err := os.WriteFile(obstruction, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("create directory obstruction: %v", err)
	}

	err := writeBuildKitContext(dir, []byte("FROM scratch\n"), "")
	if err == nil || !strings.Contains(err.Error(), "create build context directory for "+guestSource) {
		t.Fatalf("writeBuildKitContext error = %v, want the context directory failure for %s", err, guestSource)
	}
	if _, ok := errors.AsType[*fs.PathError](err); !ok {
		t.Errorf("writeBuildKitContext error = %v, want it to wrap the filesystem error", err)
	}
}

// TestBuildKitWriteContextCreatesGuestHelperDirectoryWithMode pins the mode on
// the nested context directory; the umask is cleared so the requested mode is
// observable, and the test is not parallel because umask is process-global.
func TestBuildKitWriteContextCreatesGuestHelperDirectoryWithMode(t *testing.T) {
	previousUmask := syscall.Umask(0)
	defer syscall.Umask(previousUmask)

	dir := t.TempDir()
	if err := writeBuildKitContext(dir, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeBuildKitContext: %v", err)
	}
	guestSource := guestHelperSourceFiles()[0].name
	assertMode(t, filepath.Join(dir, filepath.Dir(guestSource)), 0o750)
}

// assertMode fails the test unless path's permission bits equal want.
func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}

// TestBuildKitClientDialers pins the two hijack endpoints the BuildKit client
// reaches the daemon's embedded builder through: the control connection dials
// /grpc with the h2c protocol and no metadata, and the session dialer forwards
// the requested protocol and its metadata to /session. A wrong endpoint here is
// what fails against an engine that does not serve the embedded builder.
func TestBuildKitClientDialers(t *testing.T) {
	dialedConn, dialedPeer := net.Pipe()
	t.Cleanup(func() {
		_ = dialedConn.Close()
		_ = dialedPeer.Close()
	})
	var gotURL, gotProto string
	var gotMeta map[string][]string
	m := &dockertest.MockDockerClient{
		DialHijackFn: func(_ context.Context, url, protocol string, meta map[string][]string) (net.Conn, error) {
			gotURL, gotProto, gotMeta = url, protocol, meta
			return dialedConn, nil
		},
	}

	if _, err := buildKitControlDialer(m)(context.Background(), "ignored"); err != nil {
		t.Fatalf("control dialer: %v", err)
	}
	if gotURL != "/grpc" || gotProto != "h2c" || gotMeta != nil {
		t.Errorf("control dialer hijacked (%q, %q, %v), want (/grpc, h2c, nil)", gotURL, gotProto, gotMeta)
	}

	meta := map[string][]string{"session-id": {"abc"}}
	if _, err := buildKitSessionDialer(m)(context.Background(), "h2c", meta); err != nil {
		t.Fatalf("session dialer: %v", err)
	}
	if gotURL != "/session" || gotProto != "h2c" {
		t.Errorf("session dialer hijacked (%q, %q), want (/session, h2c)", gotURL, gotProto)
	}
	if diff := cmp.Diff(meta, gotMeta); diff != "" {
		t.Errorf("session dialer meta = %v, want %v (-want +got):\n%s", gotMeta, meta, diff)
	}
}

// TestBuildImageBuildKitReportsSolveFailure pins the no-silent-downgrade
// invariant on the BuildKit path: a Solve error surfaces as a build failure and
// is never swallowed into a classic retry.
func TestBuildImageBuildKitReportsSolveFailure(t *testing.T) {
	stubBuildKitClient(t, &fakeBuildKitSolver{solveErr: errors.New("solve boom")})

	err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false, func(string) {},
	)
	if err == nil {
		t.Fatal("buildImageBuildKit error = nil, want a build failure")
	}
	if !strings.Contains(err.Error(), "docker image build failed") {
		t.Errorf("error = %v, want a buildFailureError wrap", err)
	}
	if !strings.Contains(err.Error(), "solve boom") {
		t.Errorf("error = %v, want it to carry the solve error", err)
	}
}

// lazyCacheBlobError is what a solve reports when a blob of the imported
// registry cache cannot be fetched after the build session's credentials
// lapsed.
const lazyCacheBlobError = "failed to solve: DeadlineExceeded: failed to compute cache key: failed to copy: " +
	"httpReadSeeker: failed open: failed to authorize: no active session for abc: context deadline exceeded"

// buildWithCacheFrom runs buildImageBuildKit with an imported cache entry and
// returns the lines it streamed and the build error.
func buildWithCacheFrom(t *testing.T, cacheFrom []string) ([]string, error) {
	t.Helper()
	request := testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{})
	request.cacheFrom = cacheFrom
	request.cacheTo = []string{"type=registry,ref=ghcr.io/o/r:cache,mode=max"}
	var lines []string
	err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t), request, "tag", false,
		func(line string) { lines = append(lines, line) },
	)
	return lines, err
}

// TestBuildImageBuildKitRetriesWithoutTheImportedCacheWhenItsBlobCannotBeFetched pins
// that a cache is an optimization: a solve that fails reading the imported
// cache runs once more without the import, keeping the export, and succeeds.
func TestBuildImageBuildKitRetriesWithoutTheImportedCacheWhenItsBlobCannotBeFetched(t *testing.T) {
	solver := &fakeBuildKitSolver{failWith: func(opt buildkitclient.SolveOpt) error {
		if len(opt.CacheImports) > 0 {
			return errors.New(lazyCacheBlobError)
		}
		return nil
	}}
	stubBuildKitClient(t, solver)

	lines, err := buildWithCacheFrom(t, []string{"type=registry,ref=ghcr.io/o/r:cache"})
	if err != nil {
		t.Fatalf("buildImageBuildKit error = %v, want the uncached retry to succeed", err)
	}
	if len(solver.solves) != 2 {
		t.Fatalf("solves = %d, want 2 (cached, then uncached)", len(solver.solves))
	}
	if len(solver.solves[0].CacheImports) != 1 || len(solver.solves[1].CacheImports) != 0 {
		t.Errorf("cache imports = %d then %d, want 1 then 0",
			len(solver.solves[0].CacheImports), len(solver.solves[1].CacheImports))
	}
	if !slices.Contains(lines, "building again without the imported cache after: "+lazyCacheBlobError) {
		t.Errorf("lines = %q, want the retry announced with the first error", lines)
	}
	if len(solver.solves[0].CacheExports) != 1 || len(solver.solves[1].CacheExports) != 1 {
		t.Errorf("cache exports = %d then %d, want the export kept",
			len(solver.solves[0].CacheExports), len(solver.solves[1].CacheExports))
	}
}

func TestBuildImageBuildKitReportsTheRetryFailureWhenTheUncachedBuildFailsToo(t *testing.T) {
	calls := 0
	stubBuildKitClient(t, &fakeBuildKitSolver{failWith: func(buildkitclient.SolveOpt) error {
		calls++
		if calls == 1 {
			return errors.New(lazyCacheBlobError)
		}
		return errors.New("step failed")
	}})

	_, err := buildWithCacheFrom(t, []string{"type=registry,ref=ghcr.io/o/r:cache"})

	if err == nil || !strings.Contains(err.Error(), "step failed") || strings.Contains(err.Error(), "httpReadSeeker") {
		t.Fatalf("error = %v, want the uncached build's failure", err)
	}
	if calls != 2 {
		t.Errorf("solves = %d, want exactly one retry", calls)
	}
}

func TestBuildImageBuildKitDoesNotRetryAfterTheContextEnded(t *testing.T) {
	solver := &fakeBuildKitSolver{solveErr: errors.New(lazyCacheBlobError)}
	stubBuildKitClient(t, solver)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{})
	request.cacheFrom = []string{"type=registry,ref=ghcr.io/o/r:cache"}

	err := buildImageBuildKit(
		ctx,
		&dockertest.MockDockerClient{},
		agentOpencode(t),
		request,
		"tag",
		false,
		func(string) {},
	)

	if err == nil || len(solver.solves) != 1 {
		t.Errorf("error = %v after %d solves, want the failure after one", err, len(solver.solves))
	}
}

func TestBuildImageBuildKitDoesNotRetryWithoutAnImportedCacheOrForAnotherFailure(t *testing.T) {
	for name, test := range map[string]struct {
		cacheFrom []string
		failure   string
	}{
		"no imported cache":    {nil, lazyCacheBlobError},
		"another failure":      {[]string{"type=registry,ref=ghcr.io/o/r:cache"}, "RUN exited with 1"},
		"a refused credential": {[]string{"type=registry,ref=ghcr.io/o/r:cache"}, "failed to authorize: 401"},
	} {
		solver := &fakeBuildKitSolver{solveErr: errors.New(test.failure)}
		stubBuildKitClient(t, solver)

		_, err := buildWithCacheFrom(t, test.cacheFrom)

		if err == nil || len(solver.solves) != 1 {
			t.Errorf("%s: error = %v after %d solves, want the failure after one", name, err, len(solver.solves))
		}
	}
}

// TestBuildImageBuildKitStreamsStatus pins that each SolveStatus the client
// emits reaches the line callback, so a BuildKit build reports its progress the
// way the classic build does.
func TestBuildImageBuildKitStreamsStatus(t *testing.T) {
	stubBuildKitClient(t, &fakeBuildKitSolver{solve: func(
		_ context.Context, _ *llb.Definition, _ buildkitclient.SolveOpt, ch chan *buildkitclient.SolveStatus,
	) {
		ch <- &buildkitclient.SolveStatus{
			Vertexes: []*buildkitclient.Vertex{{Name: "load build definition from Dockerfile"}},
			Logs:     []*buildkitclient.VertexLog{{Data: []byte("step output\n")}},
		}
	}})

	var lines []string
	if err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false, func(s string) { lines = append(lines, s) },
	); err != nil {
		t.Fatalf("buildImageBuildKit: %v", err)
	}
	for _, want := range []string{"load build definition from Dockerfile", "step output"} {
		if !slices.Contains(lines, want) {
			t.Errorf("streamed lines = %v, want them to include %q", lines, want)
		}
	}
}

// TestBuildImageBuildKitReportsTheStreamedLogOnFailure pins that a BuildKit
// solve failure carries the log lines the failing step emitted, including a DNS
// signal split across two log chunks.
func TestBuildImageBuildKitReportsTheStreamedLogOnFailure(t *testing.T) {
	stubBuildKitClient(t, &fakeBuildKitSolver{
		solve: func(
			_ context.Context, _ *llb.Definition, _ buildkitclient.SolveOpt, ch chan *buildkitclient.SolveStatus,
		) {
			ch <- &buildkitclient.SolveStatus{
				Logs: []*buildkitclient.VertexLog{
					{Data: []byte("Temporary fail")},
					{Data: []byte("ure resolving 'deb.debian.org'\n")},
				},
			}
		},
		solveErr: errors.New("did not complete successfully: exit code: 100"),
	})
	err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false, func(string) {},
	)
	if err == nil {
		t.Fatal("buildImageBuildKit error = nil, want a build failure")
	}
	for _, want := range []string{"Temporary failure resolving 'deb.debian.org'", "image-build-fails"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
}

// TestStreamSolveStatusReportsCacheHits pins the BuildKit cache-hit signal: a
// cached vertex emits a CACHED line immediately after its name (BuildKit writes
// no log for a cached step), while a non-cached vertex emits none. This is what
// lets a consumer scanning the streamed output see the hit on a BuildKit engine,
// where the classic builder's "Using cache" line does not exist.
func TestStreamSolveStatusReportsCacheHits(t *testing.T) {
	var lines []string
	streamSolveStatus(&buildkitclient.SolveStatus{
		Vertexes: []*buildkitclient.Vertex{
			{Name: "install node", Cached: true},
			{Name: "install agent"},
		},
	}, func(s string) { lines = append(lines, s) }, func(string) {})

	index := slices.Index(lines, "CACHED")
	if index < 0 {
		t.Fatalf("streamed lines = %v, want a CACHED line for the cached vertex", lines)
	}
	if index == 0 || lines[index-1] != "install node" {
		t.Errorf("streamed lines = %v, want CACHED immediately after the cached vertex name", lines)
	}
	cachedLines := 0
	for _, l := range lines {
		if l == "CACHED" {
			cachedLines++
		}
	}
	if cachedLines != 1 {
		t.Errorf("streamed lines = %v, want exactly one CACHED line (only the cached vertex)", lines)
	}
}

// TestBuildImageBuildKitCarriesBuildArgs pins that the classic build args reach
// the BuildKit build as frontend `build-arg:` attributes, so the two builders
// produce the same image for the same render (Review Focus #1). An arg the
// render omits (here DOCKER_VERSION with docker disabled) must not become an
// attribute.
func TestBuildImageBuildKitCarriesBuildArgs(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3129")
	var captured map[string]string
	stubBuildKitClient(t, &fakeBuildKitSolver{solve: func(
		_ context.Context, _ *llb.Definition, opt buildkitclient.SolveOpt, _ chan *buildkitclient.SolveStatus,
	) {
		captured = opt.FrontendAttrs
	}})

	req := testBuildRequest(
		[]byte("FROM scratch\n"), "1.2.3", "debian:trixie-slim@sha256:abc", "dockerfile-id",
		imageIdentity{ProjectDockerfileHash: "hash", AgentVersion: "1.2.3", Docker: "false", User: "1000:1000"},
	)
	if err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		req, "tag", false, func(string) {},
	); err != nil {
		t.Fatalf("buildImageBuildKit: %v", err)
	}

	for name, want := range map[string]string{
		"USER_UID":          strconv.Itoa(os.Getuid()),
		"USER_GID":          strconv.Itoa(os.Getgid()),
		"OPENCODE2_VERSION": "1.2.3",
		"BASE_IMAGE":        "debian:trixie-slim@sha256:abc",
		"DOCKERFILE_ID":     "dockerfile-id",
		"HTTPS_PROXY":       "http://proxy.example:3129",
	} {
		if got := captured["build-arg:"+name]; got != want {
			t.Errorf("FrontendAttrs[build-arg:%s] = %q, want %q", name, got, want)
		}
	}
	if _, present := captured["build-arg:DOCKER_VERSION"]; present {
		t.Error("DOCKER_VERSION must stay absent when the request disables docker")
	}
}

// stubBuildKitClient replaces the BuildKit client seam with solver and the
// session seam with an empty attachable list for the test, restoring both when
// it ends, so the unit tests never reach the host's docker config or a real
// builder.
func stubBuildKitClient(t *testing.T, solver buildKitSolver) {
	t.Helper()
	origClient, origSession := newBuildKitClient, newBuildKitSession
	newBuildKitClient = func(context.Context, docker.Client) (buildKitSolver, error) { return solver, nil }
	newBuildKitSession = func() []session.Attachable { return nil }
	t.Cleanup(func() {
		newBuildKitClient = origClient
		newBuildKitSession = origSession
	})
}

// fakeBuildKitSolver is a buildKitSolver whose Solve runs the test-supplied
// callback (writing statuses or capturing the solve options) and then returns
// solveErr. Like the real client, it closes statusChan on every return path, so
// buildImageBuildKit's pump drains and the build does not deadlock. Close
// records that the build released the client.
type fakeBuildKitSolver struct {
	solve    func(context.Context, *llb.Definition, buildkitclient.SolveOpt, chan *buildkitclient.SolveStatus)
	solveErr error
	// failWith, when set, decides each solve's error from its options and
	// takes precedence over solveErr.
	failWith func(buildkitclient.SolveOpt) error
	closed   bool
	solves   []buildkitclient.SolveOpt
}

func (f *fakeBuildKitSolver) Solve(
	ctx context.Context,
	def *llb.Definition,
	opt buildkitclient.SolveOpt,
	statusChan chan *buildkitclient.SolveStatus,
) (*buildkitclient.SolveResponse, error) {
	defer close(statusChan)
	f.solves = append(f.solves, opt)
	if f.solve != nil {
		f.solve(ctx, def, opt, statusChan)
	}
	if f.failWith != nil {
		if err := f.failWith(opt); err != nil {
			return nil, err
		}
		return &buildkitclient.SolveResponse{}, nil
	}
	if f.solveErr != nil {
		return nil, f.solveErr
	}
	return &buildkitclient.SolveResponse{}, nil
}

func (f *fakeBuildKitSolver) Close() error {
	f.closed = true
	return nil
}

// buildKitFSNames walks an fsutil.FS and returns the entry names it serves; a
// removed root serves nothing, which is how the cleanup test observes deletion.
func buildKitFSNames(t *testing.T, f fsutil.FS) []string {
	t.Helper()
	var names []string
	err := f.Walk(context.Background(), ".", func(_ string, entry fs.DirEntry, _ error) error {
		if entry != nil {
			names = append(names, entry.Name())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk fsutil.FS: %v", err)
	}
	return names
}

// recordingAttachable is a session.Attachable sentinel so a test can tell which
// attachables reached the solve.
type recordingAttachable struct{}

func (*recordingAttachable) Register(*grpc.Server) {}

// stubContextChmod replaces the build-context chmod seam for the test and
// restores it when the test ends.
func stubContextChmod(t *testing.T, chmod func(string, os.FileMode) error) {
	t.Helper()
	orig := buildKitContextChmod
	buildKitContextChmod = chmod
	t.Cleanup(func() { buildKitContextChmod = orig })
}

// clearActionsCacheEnv blanks the GitHub Actions cache-service variables so a
// test asserting exact cache-entry attributes is not perturbed by the ambient
// environment. The CI integration job exposes them (via
// crazy-max/ghaction-github-runtime), and a gha entry picks up whatever is set.
func clearActionsCacheEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ACTIONS_CACHE_URL", "")
	t.Setenv("ACTIONS_RESULTS_URL", "")
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "")
}

// TestNewBuildKitClientConstructsAClient pins that the real client constructor
// builds a client over the hijack dialers (nothing is dialed until the first
// call), rather than the seam being stub-only. The dialer fails so no daemon is
// reached; the construction itself must still succeed.
func TestNewBuildKitClientConstructsAClient(t *testing.T) {
	dclient := &dockertest.MockDockerClient{
		DialHijackFn: func(context.Context, string, string, map[string][]string) (net.Conn, error) {
			return nil, errors.New("no daemon")
		},
	}
	solver, err := newBuildKitClient(context.Background(), dclient)
	if err != nil {
		t.Fatalf("newBuildKitClient: %v", err)
	}
	if solver == nil {
		t.Fatal("newBuildKitClient = nil, want a client")
	}
	if err := solver.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// TestNewBuildKitSessionProvidesRegistryAuth pins that the real session carries
// the docker-config auth provider, so a private base image resolves on the
// BuildKit path the way it does on the classic path. DOCKER_CONFIG points at an
// empty directory so the test reads no host config.
//
// The directory goes through config.SetDir, not t.Setenv: config.Dir() memoizes
// DOCKER_CONFIG (and $HOME) in a sync.Once, so a t.Setenv leaves the value
// pinned to this test's temp directory for every later test in the process.
// Under `-tags integration` that silently strips the registry credentials from
// every integration build's session — the daemon then resolves the cache ref
// anonymously and the registry rejects it.
func TestNewBuildKitSessionProvidesRegistryAuth(t *testing.T) {
	originalDir := config.Dir()
	config.SetDir(t.TempDir())
	t.Cleanup(func() { config.SetDir(originalDir) })

	attachable := newBuildKitSession()
	if len(attachable) != 1 {
		t.Fatalf("newBuildKitSession returned %d attachables, want the registry-auth provider", len(attachable))
	}
}

// TestBuildImageBuildKitReportsClientConstructionFailure pins that a failure to
// construct the BuildKit client surfaces as a build failure instead of being
// ignored.
func TestBuildImageBuildKitReportsClientConstructionFailure(t *testing.T) {
	orig := newBuildKitClient
	newBuildKitClient = func(context.Context, docker.Client) (buildKitSolver, error) {
		return nil, errors.New("no builder")
	}
	t.Cleanup(func() { newBuildKitClient = orig })

	err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false, func(string) {},
	)
	if err == nil || !strings.Contains(err.Error(), "no builder") {
		t.Fatalf("buildImageBuildKit error = %v, want the client-construction failure surfaced", err)
	}
}

// TestBuildImageBuildKitReportsContextStagingFailure pins that a failure to
// stage the build context surfaces as a build failure. A TMPDIR that does not
// exist makes the context directory creation fail.
func TestBuildImageBuildKitReportsContextStagingFailure(t *testing.T) {
	stubBuildKitClient(t, &fakeBuildKitSolver{})
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

	err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false, func(string) {},
	)
	if err == nil {
		t.Fatal("buildImageBuildKit error = nil, want the context-staging failure")
	}
}

// TestBuildImageBuildKitAttachesTheSession pins that the registry-auth session
// reaches the solve; without it a private base image cannot be resolved.
func TestBuildImageBuildKitAttachesTheSession(t *testing.T) {
	sentinel := &recordingAttachable{}
	var got []session.Attachable
	origClient, origSession := newBuildKitClient, newBuildKitSession
	newBuildKitClient = func(context.Context, docker.Client) (buildKitSolver, error) {
		return &fakeBuildKitSolver{solve: func(
			_ context.Context, _ *llb.Definition, opt buildkitclient.SolveOpt, _ chan *buildkitclient.SolveStatus,
		) {
			got = opt.Session
		}}, nil
	}
	newBuildKitSession = func() []session.Attachable { return []session.Attachable{sentinel} }
	t.Cleanup(func() {
		newBuildKitClient = origClient
		newBuildKitSession = origSession
	})

	if err := buildImageBuildKit(
		context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false, func(string) {},
	); err != nil {
		t.Fatalf("buildImageBuildKit: %v", err)
	}
	if len(got) != 1 || got[0] != sentinel {
		t.Errorf("opt.Session = %v, want the one attachable newBuildKitSession returned", got)
	}
}

// TestBuildImageBuildKitWaitsForTheStatusPump pins that the build does not
// return until the status pump has drained: the pump is fed after Solve returns
// (the real client closes the channel itself) and blocks inside line, so a
// removed pump.Wait() lets the build return before its last status is reported.
func TestBuildImageBuildKitWaitsForTheStatusPump(t *testing.T) {
	solveReturned := make(chan struct{})
	releaseLine := make(chan struct{})
	lineEntered := make(chan struct{})
	stubBuildKitClient(t, &fakeBuildKitSolver{solve: func(
		_ context.Context, _ *llb.Definition, _ buildkitclient.SolveOpt, ch chan *buildkitclient.SolveStatus,
	) {
		ch <- &buildkitclient.SolveStatus{Vertexes: []*buildkitclient.Vertex{{Name: "step"}}}
		close(solveReturned)
	}})

	var once sync.Once
	line := func(string) {
		once.Do(func() { close(lineEntered) })
		<-releaseLine
	}

	buildReturned := make(chan error, 1)
	go func() {
		buildReturned <- buildImageBuildKit(
			context.Background(), &dockertest.MockDockerClient{}, agentOpencode(t),
			testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
			"tag", false, line,
		)
	}()

	awaitSignal(t, solveReturned, "Solve")
	awaitSignal(t, lineEntered, "the status pump")

	// Solve has returned and the pump is inside line; the build must still be
	// blocked in pump.Wait(). A removed pump.Wait() has returned already.
	select {
	case err := <-buildReturned:
		t.Fatalf("buildImageBuildKit returned before the status pump drained: %v", err)
	default:
	}

	close(releaseLine)
	select {
	case err := <-buildReturned:
		if err != nil {
			t.Fatalf("buildImageBuildKit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("buildImageBuildKit did not return after the status pump drained")
	}
}

// awaitSignal fails the test unless ch closes within the deadline.
func awaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestBuildKitSolveOptReportsContextDirFailure pins that buildKitSolveOpt
// surfaces the context-directory creation error.
func TestBuildKitSolveOptReportsContextDirFailure(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

	_, _, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false,
	)
	if err == nil {
		t.Fatal("buildKitSolveOpt error = nil, want the temp-dir failure")
	}
}

// TestBuildKitSolveOptReportsContextWriteFailure pins that a context staging
// write error is surfaced and the temp directory removed: a chmod failure is the
// only way a write into the freshly created temp directory fails.
func TestBuildKitSolveOptReportsContextWriteFailure(t *testing.T) {
	var stagedDir string
	stubContextChmod(t, func(name string, _ os.FileMode) error {
		stagedDir = filepath.Dir(name)
		return errors.New("chmod boom")
	})

	_, cleanup, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false,
	)
	if cleanup != nil {
		t.Error("cleanup is non-nil on a staging failure, want the directory already removed")
	}
	if err == nil || !strings.Contains(err.Error(), "chmod build context Dockerfile") {
		t.Fatalf("buildKitSolveOpt error = %v, want the context-write failure", err)
	}
	if stagedDir == "" {
		t.Fatal("the chmod seam was not reached, no staged directory to check")
	}
	if _, statErr := os.Stat(stagedDir); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("staged directory %s still exists after a staging failure, want it removed", stagedDir)
	}
}

// TestBuildKitSolveOptReportsContextFSOpenFailure pins that a failure to open
// the staged directory as an fsutil filesystem is surfaced and the temp
// directory removed.
func TestBuildKitSolveOptReportsContextFSOpenFailure(t *testing.T) {
	wantErr := errors.New("fs boom")
	var stagedDir string
	orig := buildKitContextFS
	buildKitContextFS = func(dir string) (fsutil.FS, error) {
		stagedDir = dir
		return nil, wantErr
	}
	t.Cleanup(func() { buildKitContextFS = orig })

	_, cleanup, err := buildKitSolveOpt(
		testBuildRequest([]byte("FROM scratch\n"), "", "", "", imageIdentity{}),
		"tag", false,
	)
	if cleanup != nil {
		t.Error("cleanup is non-nil on an open failure, want the directory already removed")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("buildKitSolveOpt error = %v, want %v", err, wantErr)
	}
	if _, statErr := os.Stat(stagedDir); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("staged directory %s still exists after an open failure, want it removed", stagedDir)
	}
}

// TestBuildKitWriteContextReportsDockerfileWriteFailure pins that a Dockerfile
// write failure is reported and wraps the write error. A directory already
// sitting at the Dockerfile path makes os.WriteFile fail deterministically.
func TestBuildKitWriteContextReportsDockerfileWriteFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "Dockerfile"), 0o755); err != nil {
		t.Fatalf("mkdir Dockerfile dir: %v", err)
	}

	err := writeBuildKitContext(dir, []byte("FROM scratch\n"), "")
	if err == nil || !strings.Contains(err.Error(), "write build context Dockerfile") {
		t.Fatalf("writeBuildKitContext error = %v, want the Dockerfile write failure", err)
	}
	if _, ok := errors.AsType[*fs.PathError](err); !ok {
		t.Errorf("writeBuildKitContext error = %v, want it to wrap the write error", err)
	}
}

// TestBuildKitWriteContextCreatesDockerfilePrivateBeforeChmod pins that the
// Dockerfile is created owner-only and only widened to dockerfileMode by the
// explicit chmod, so the rendered Dockerfile never grants group or other access
// between its write and its chmod. The umask is cleared so the create mode
// reaches the filesystem unmasked. The test is not parallel because umask is
// process-global.
func TestBuildKitWriteContextCreatesDockerfilePrivateBeforeChmod(t *testing.T) {
	previousUmask := syscall.Umask(0)
	defer syscall.Umask(previousUmask)

	// Only the Dockerfile's mode is captured; the later context-file chmods
	// would otherwise overwrite it.
	var preChmodMode os.FileMode
	stubContextChmod(t, func(name string, mode os.FileMode) error {
		if filepath.Base(name) == "Dockerfile" {
			info, err := os.Stat(name)
			if err != nil {
				t.Fatalf("stat %s before chmod: %v", name, err)
			}
			preChmodMode = info.Mode().Perm()
		}
		return os.Chmod(name, mode)
	})

	if err := writeBuildKitContext(t.TempDir(), []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeBuildKitContext: %v", err)
	}
	if preChmodMode != 0o600 {
		t.Errorf("Dockerfile mode before chmod = %o, want 600", preChmodMode)
	}
}

// TestBuildKitWriteContextReportsDockerfileChmodFailure pins that a Dockerfile
// chmod failure is reported and wraps the chmod error.
func TestBuildKitWriteContextReportsDockerfileChmodFailure(t *testing.T) {
	wantErr := errors.New("chmod boom")
	stubContextChmod(t, func(string, os.FileMode) error { return wantErr })

	err := writeBuildKitContext(t.TempDir(), []byte("FROM scratch\n"), "")
	if err == nil || !strings.Contains(err.Error(), "chmod build context Dockerfile") {
		t.Fatalf("writeBuildKitContext error = %v, want the Dockerfile chmod failure", err)
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("writeBuildKitContext error = %v, want it to wrap %v", err, wantErr)
	}
}

// TestBuildKitWriteContextReportsContextFileWriteFailure pins that a build
// context file write failure is reported after the Dockerfile is written and
// wraps the write error.
func TestBuildKitWriteContextReportsContextFileWriteFailure(t *testing.T) {
	first := buildContextFiles()[0].name
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, first), 0o755); err != nil {
		t.Fatalf("mkdir %s dir: %v", first, err)
	}

	err := writeBuildKitContext(dir, []byte("FROM scratch\n"), "")
	if err == nil || !strings.Contains(err.Error(), "write build context "+first) {
		t.Fatalf("writeBuildKitContext error = %v, want the %s write failure", err, first)
	}
	if _, ok := errors.AsType[*fs.PathError](err); !ok {
		t.Errorf("writeBuildKitContext error = %v, want it to wrap the write error", err)
	}
}

// TestBuildKitWriteContextReportsContextFileChmodFailure pins that a build
// context file chmod failure is reported after the Dockerfile is written and
// wraps the chmod error.
func TestBuildKitWriteContextReportsContextFileChmodFailure(t *testing.T) {
	first := buildContextFiles()[0].name
	wantErr := errors.New("chmod boom")
	stubContextChmod(t, func(name string, _ os.FileMode) error {
		if filepath.Base(name) == first {
			return wantErr
		}
		return nil
	})

	err := writeBuildKitContext(t.TempDir(), []byte("FROM scratch\n"), "")
	if err == nil || !strings.Contains(err.Error(), "chmod build context "+first) {
		t.Fatalf("writeBuildKitContext error = %v, want the %s chmod failure", err, first)
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("writeBuildKitContext error = %v, want it to wrap %v", err, wantErr)
	}
}

// TestParseBuildKitCacheSpecSkipsPartsWithoutEqual pins that a part carrying no
// "=" is skipped rather than becoming an empty-named attribute.
func TestParseBuildKitCacheSpecSkipsPartsWithoutEqual(t *testing.T) {
	clearActionsCacheEnv(t)
	got := parseBuildKitCacheSpec("type=gha,malformed,mode=max")
	want := buildkitclient.CacheOptionsEntry{Type: "gha", Attrs: map[string]string{"mode": "max"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("parseBuildKitCacheSpec = %#v, want %#v (-want +got):\n%s", got, want, diff)
	}
}

// TestParseBuildKitCacheSpecQuotedValueKeepsComma pins that a comma inside a
// quoted attribute value stays part of that value instead of splitting the spec:
// cache specs are CSV, so buildx quotes a value that carries a comma, and the
// parser must honor the quote.
func TestParseBuildKitCacheSpecQuotedValueKeepsComma(t *testing.T) {
	got := parseBuildKitCacheSpec(`type=local,"dest=/tmp/cache,run"`)
	want := buildkitclient.CacheOptionsEntry{
		Type:  "local",
		Attrs: map[string]string{"dest": "/tmp/cache,run"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("parseBuildKitCacheSpec = %#v, want %#v (-want +got):\n%s", got, want, diff)
	}
}

// TestParseBuildKitCacheSpecMalformedQuoteFallsBackToCommaSplit pins that a spec
// the CSV parser rejects — here an unterminated quote — still parses with the
// plain comma split, so a malformed spec stays as lenient as before instead of
// panicking or dropping the whole spec.
func TestParseBuildKitCacheSpecMalformedQuoteFallsBackToCommaSplit(t *testing.T) {
	got := parseBuildKitCacheSpec(`type=local,"dest=/tmp/cache`)
	want := buildkitclient.CacheOptionsEntry{Type: "local", Attrs: map[string]string{`"dest`: "/tmp/cache"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("parseBuildKitCacheSpec = %#v, want %#v (-want +got):\n%s", got, want, diff)
	}
}

// TestParseBuildKitCacheSpecOnlyLeadingTypeIsTheType pins that only a leading
// `type=` names the entry's type: a later `type` is an attribute, and a leading
// non-type key leaves the entry typeless (the daemon then rejects the entry).
func TestParseBuildKitCacheSpecOnlyLeadingTypeIsTheType(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want buildkitclient.CacheOptionsEntry
	}{
		{
			spec: "scope=x,type=gha",
			want: buildkitclient.CacheOptionsEntry{Type: "", Attrs: map[string]string{"scope": "x", "type": "gha"}},
		},
		{
			spec: "scope=x",
			want: buildkitclient.CacheOptionsEntry{Type: "", Attrs: map[string]string{"scope": "x"}},
		},
	} {
		if got := parseBuildKitCacheSpec(tc.spec); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseBuildKitCacheSpec(%q) = %#v, want %#v", tc.spec, got, tc.want)
		}
	}
}
