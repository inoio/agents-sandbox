//go:build msb

package image

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest/runtime"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// This msb-tagged test pins the v0.7 -> v0.8 image-cache crossing as a
// regression: a locally loaded runner image whose cached manifest lacks
// pull_auth is pulled from the registry by the v0.8 create path (the Docker Hub
// 401), and RefreshRunnerImages re-loads it so create resolves locally again. It
// is real-runtime (a docker daemon and the microsandbox runtime; KVM only matters
// for the post-refresh create, which is asserted to get past image resolution),
// so it is excluded from the default suite by the msb build tag. Run it with:
//
//	CGO_ENABLED=1 go test -tags msb ./internal/sandbox/image/ -run TestImageCacheCrossingRepro -v
//
// runtime.EnsureIsolatedRuntime converges an isolated microsandbox home on the
// SDK-pinned runtime, replacing a pair from another version (see TestMain), so
// the developer's real msb state is untouched. Set AGENTS_SANDBOX_MSB_TEST_HOME
// to reuse and keep that home.
const (
	// reproRunnerSlug is a launcher-shaped runner-image slug: it ends in the
	// 14-character base36 hash naming.IsRunnerImageRef requires.
	reproRunnerSlug = "myproj-1mjusbm3wikhb0"
	// reproRunnerAgent is the agent the reference names.
	reproRunnerAgent = "opencode2"
	// reproLabelValue tags the scratch image's config so the cached manifest can
	// be found by content, independent of the runtime's opaque manifest cache
	// key.
	reproLabelValue = "agents-sandbox-image-cache-crossing-repro"
)

// realMsbGet captures the production microsandbox client factory at package
// init, before TestMain installs the fail-fast mock, so this msb-tagged test can
// drive the real SDK while every untagged test keeps the fail-fast net.
var realMsbGet = msb.Get

// TestImageCacheCrossingRepro reproduces the v0.7 -> v0.8 crossing: a cached
// runner manifest without pull_auth makes the create path pull the local image
// from Docker Hub and fail with "Not authorized", and RefreshRunnerImages
// re-loads it so the next create resolves locally.
func TestImageCacheCrossingRepro(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	dclient := docker.RealClient()
	mclient := realMsbGet()

	dockerTag := naming.DockerImageRef(reproRunnerSlug, reproRunnerAgent)
	buildScratchImage(t, ctx, dclient, dockerTag)

	// The content-addressed ref must name the id the built image actually has,
	// or the refresh's content guard would retain the entry instead of reloading
	// it. Derive the content id from the image rather than a literal.
	inspect, err := dclient.ImageInspect(ctx, dockerTag)
	if err != nil {
		t.Fatalf("inspect scratch image %s: %v", dockerTag, err)
	}
	contentID := imageContentID(inspect.ID)
	ref := naming.ContentImageRef(reproRunnerSlug, reproRunnerAgent, contentID)
	if !naming.IsRunnerImageRef(ref) {
		t.Fatalf("test reference %q is not a runner image reference", ref)
	}
	if parsed := naming.ParseImageTag(ref); parsed.Slug != reproRunnerSlug || parsed.Agent != reproRunnerAgent ||
		parsed.ContentID != contentID {
		t.Fatalf(
			"ParseImageTag(%q) = %+v, want slug %q agent %q content %q",
			ref,
			parsed,
			reproRunnerSlug,
			reproRunnerAgent,
			contentID,
		)
	}

	loadDockerImageIntoCache(t, ctx, dclient, mclient, dockerTag, ref)
	if !cachedRunnerImageManifestCurrent(ref) {
		t.Fatalf(
			"the current runtime's cached manifest for %s was not recognized at %s",
			ref,
			microsandboxManifestPath(ref),
		)
	}

	stripped := stripPullAuthForReproManifest(t, runtime.IsolatedRuntimeHome())
	if stripped == 0 {
		t.Fatal("no cached manifest carried the repro label after ImageLoad")
	}
	if cachedRunnerImageManifestCurrent(ref) {
		t.Fatalf("a manifest stripped of pull_auth must not read as current")
	}
	// A reused home (AGENTS_SANDBOX_MSB_TEST_HOME) may already carry a marker
	// naming the pinned runtime, which would make RefreshRunnerImages a no-op.
	// Remove it so the refresh runs as it would on a freshly crossed install.
	if err := os.Remove(markerPath()); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove image-cache marker: %v", err)
	}

	spec := msb.SandboxSpec{
		Image:       ref,
		IdleTimeout: runtime.TestIdleTimeout,
		Detached:    true,
	}

	preName := reproSandboxName()
	_, preErr := mclient.CreateSandbox(ctx, preName, spec)
	t.Cleanup(func() { destroyNamedSandbox(t, mclient, preName) })
	if preErr == nil || !strings.Contains(preErr.Error(), "Not authorized") {
		t.Fatalf("pre-refresh CreateSandbox = %v, want an error containing %q", preErr, "Not authorized")
	}

	ui := termiotest.NewTestMock(t)
	report, err := RefreshRunnerImages(ctx, dclient, mclient, &ui, msb.PinnedRuntimeVersion())
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v (report %+v)", err, report)
	}
	if !slices.Contains(report.Reloaded, ref) {
		t.Fatalf("RefreshRunnerImages reloaded %v, want it to include %q", report.Reloaded, ref)
	}
	if !cachedRunnerImageManifestCurrent(ref) {
		t.Fatalf("RefreshRunnerImages must leave a current local-archive manifest for %s", ref)
	}

	// The second create proves the repair only by getting past image resolution:
	// the scratch rootfs has no init or entrypoint, so it cannot boot, and a
	// boot failure unrelated to the image is not this test's concern. Accept
	// success, or a failure that is neither a registry-resolution error nor a
	// timeout/cancellation; a registry error or a timeout would not show the
	// image resolved.
	postName := reproSandboxName()
	postCtx, postCancel := context.WithTimeout(ctx, 3*time.Minute)
	defer postCancel()
	_, postErr := mclient.CreateSandbox(postCtx, postName, spec)
	t.Cleanup(func() { destroyNamedSandbox(t, mclient, postName) })
	if postErr != nil && (isRegistryResolutionError(postErr) || errors.Is(postErr, context.DeadlineExceeded) ||
		errors.Is(postErr, context.Canceled)) {
		t.Fatalf("post-refresh CreateSandbox = %v, want it to get past image resolution", postErr)
	}
}

// isRegistryResolutionError reports whether err is the Docker Hub registry
// failure the unrefreshed cache produces, i.e. a failure to resolve the image.
func isRegistryResolutionError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "Not authorized") || strings.Contains(msg, "registry error")
}

// buildScratchImage builds a minimal FROM scratch image tagged dockerTag. Its
// config carries reproLabelValue so the cached manifest can be found by content.
func buildScratchImage(t *testing.T, ctx context.Context, dclient docker.Client, dockerTag string) {
	t.Helper()
	resp, err := dclient.ImageBuild(ctx, scratchBuildContext(t), client.ImageBuildOptions{
		Tags:    []string{dockerTag},
		Remove:  true,
		NoCache: true,
	})
	if err != nil {
		t.Fatalf("build scratch image %s: %v", dockerTag, err)
	}
	defer resp.Body.Close()
	if err := scanBuildOutput(resp.Body, func(string) {}, func(string) {}); err != nil {
		t.Fatalf("build scratch image %s: %v", dockerTag, err)
	}
}

// scratchBuildContext returns the build context tar for the repro image.
func scratchBuildContext(t *testing.T) *bytes.Buffer {
	t.Helper()
	dockerfile := fmt.Sprintf(
		"FROM scratch\nLABEL agents-sandbox-test=%s\nLABEL %s=%s\nCOPY marker /marker\n",
		reproLabelValue, testImageLabelKey, testImageLabelValue,
	)
	var contextTar bytes.Buffer
	tw := tar.NewWriter(&contextTar)
	write := func(name, content string) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatalf("write build-context header %s: %v", name, err)
		}
		if _, err := io.WriteString(tw, content); err != nil {
			t.Fatalf("write build-context file %s: %v", name, err)
		}
	}
	write("Dockerfile", dockerfile)
	write("marker", reproLabelValue+"\n")
	if err := tw.Close(); err != nil {
		t.Fatalf("close build context: %v", err)
	}
	return &contextTar
}

// loadDockerImageIntoCache saves dockerTag and loads it into the microsandbox
// cache under ref, mirroring the launcher's EnsureLoaded save/close/load order.
func loadDockerImageIntoCache(
	t *testing.T,
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	dockerTag, ref string,
) {
	t.Helper()
	saved, err := dclient.ImageSave(ctx, []string{dockerTag})
	if err != nil {
		t.Fatalf("save docker image %s: %v", dockerTag, err)
	}
	defer saved.Close()
	if err := mclient.ImageLoad(ctx, ref, saved); err != nil {
		t.Fatalf("load image %s into microsandbox cache: %v", ref, err)
	}
}

// stripPullAuthForReproManifest removes the pull_auth field from the cached
// manifest of the image just loaded, reproducing the manifest a v0.7 runtime
// wrote. Only the repro image's own manifest is touched: the image carries
// reproLabelValue, so the file is identified by content rather than by the
// runtime's opaque manifest cache key. It returns the number of manifests
// rewritten.
func stripPullAuthForReproManifest(t *testing.T, home string) int {
	t.Helper()
	dir := filepath.Join(home, "cache", "manifests")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read microsandbox manifest cache %s: %v", dir, err)
	}
	stripped := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read cached manifest %s: %v", path, err)
		}
		if !bytes.Contains(data, []byte(reproLabelValue)) {
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(data, &object); err != nil {
			t.Fatalf("decode cached manifest %s: %v", path, err)
		}
		if _, ok := object["pull_auth"]; !ok {
			continue
		}
		delete(object, "pull_auth")
		rewritten, err := json.Marshal(object)
		if err != nil {
			t.Fatalf("encode cached manifest %s: %v", path, err)
		}
		if err := os.WriteFile(path, rewritten, 0o644); err != nil {
			t.Fatalf("write cached manifest %s: %v", path, err)
		}
		stripped++
	}
	return stripped
}

// reproSandboxName returns a unique sandbox name for one create attempt.
func reproSandboxName() string {
	return "image-cache-repro-" + strconv.FormatInt(time.Now().UnixNano(), 10)
}

// destroyNamedSandbox best-effort destroys a sandbox a create attempt may have
// left; cleanup logs rather than fails.
func destroyNamedSandbox(t *testing.T, client msb.Client, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runtime.DestroyTimeout)
	defer cancel()
	handle, err := client.GetSandbox(ctx, name)
	if err != nil {
		return
	}
	if err := handle.Destroy(ctx, msb.LifecycleOptions{}); err != nil && !msb.IsNotFound(err) {
		t.Logf("cleanup: destroy sandbox %s: %v", name, err)
	}
}
