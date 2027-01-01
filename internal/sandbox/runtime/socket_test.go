package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestSocketPathCheckBoundsThePrivateHomePerPlatformCapacity(t *testing.T) {
	const suffix = "/agents-sandbox/msb"
	for _, tc := range []struct{ capacity, longestHome, longestDataHome int }{
		{capacity: 108, longestHome: 55, longestDataHome: 36},
		{capacity: 104, longestHome: 51, longestDataHome: 32},
	} {
		home := func(length int) string { return "/" + strings.Repeat("d", length-len(suffix)-1) + suffix }

		if err := checkSocketPathLength(home(tc.longestHome), tc.capacity); err != nil {
			t.Errorf("capacity %d: home of %d bytes rejected: %v", tc.capacity, tc.longestHome, err)
		}
		err := checkSocketPathLength(home(tc.longestHome+1), tc.capacity)
		if err == nil {
			t.Fatalf("capacity %d: home of %d bytes accepted", tc.capacity, tc.longestHome+1)
		}
		for _, want := range []string{
			home(tc.longestHome + 1),
			fmt.Sprintf("shorter than %d bytes", tc.capacity),
			fmt.Sprintf("XDG_DATA_HOME to an absolute path of at most %d bytes", tc.longestDataHome),
			"troubleshooting.html#sandbox-runtime-socket-path-is-too-long",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("capacity %d: error %q does not contain %q", tc.capacity, err, want)
			}
		}
	}
}

func TestSocketCapacityMatchesThePlatform(t *testing.T) {
	want := map[string]int{"linux": 108, "darwin": 104}[goruntime.GOOS]
	if unixSocketPathCapacity != want {
		t.Errorf("unixSocketPathCapacity = %d, want %d", unixSocketPathCapacity, want)
	}
}

func TestCheckSocketPathLengthRejectsALongPrivateHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	useRealRuntimeClient(t, true)
	if len(PrivateHome())+len(longestSandboxSocketSuffix) < unixSocketPathCapacity {
		t.Fatalf("test home %q is not long enough; lengthen the test name", PrivateHome())
	}

	if err := CheckSocketPathLength(); err == nil {
		t.Fatalf("CheckSocketPathLength() accepted %q", PrivateHome())
	}
}

func TestCheckSocketPathLengthSkipsMockedClients(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	useRealRuntimeClient(t, false)

	if err := CheckSocketPathLength(); err != nil {
		t.Fatalf("CheckSocketPathLength() = %v, want nil without a real client", err)
	}
}

// symlinkedAncestorFixture resolves a base temp directory, creates a long-named
// real directory under it and a short symlink to it, and returns the home path
// below the symlink whose trailing components do not exist yet.
func symlinkedAncestorFixture(t *testing.T) (home, bound string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve fixture base: %v", err)
	}
	target := filepath.Join(base, strings.Repeat("r", 32))
	if err := os.MkdirAll(target, 0o750); err != nil {
		t.Fatalf("mkdir target directory: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	return filepath.Join(link, "agents-sandbox", "msb"), filepath.Join(target, "agents-sandbox", "msb")
}

func TestResolveBoundHomeResolvesSymlinkedAncestors(t *testing.T) {
	home, bound := symlinkedAncestorFixture(t)

	got := resolveBoundHome(home)
	if diff := cmp.Diff(bound, got); diff != "" {
		t.Errorf("resolveBoundHome(%q) mismatch (-want +got):\n%s", home, diff)
	}
}

func TestResolveBoundHomePassesANonDirectoryComponentThrough(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve fixture base: %v", err)
	}
	blocker := filepath.Join(base, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	home := filepath.Join(blocker, "agents-sandbox", "msb")

	got := resolveBoundHome(home)
	if diff := cmp.Diff(home, got); diff != "" {
		t.Errorf("resolveBoundHome(%q) mismatch (-want +got):\n%s", home, diff)
	}
}

// TestCheckSocketPathLengthMeasuresTheSymlinkResolvedHome pins that the check
// measures the path microsandbox binds under: a short configured home under a
// symlink whose target pushes the resolved path past the limit must be refused.
func TestCheckSocketPathLengthMeasuresTheSymlinkResolvedHome(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	useRealRuntimeClient(t, true)
	// A short base under /tmp: the configured home fits the socket budget, but
	// the long-named symlink target it resolves to does not, on either
	// platform's limit.
	//nolint:usetesting // a short root is required for the socket budget
	base, err := os.MkdirTemp("/tmp", "asb-sock-")
	if err != nil {
		t.Fatalf("create short base: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	target := filepath.Join(base, strings.Repeat("r", 48))
	if err := os.MkdirAll(target, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	link := filepath.Join(base, "l")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	t.Setenv("XDG_DATA_HOME", link)

	if err := CheckSocketPathLength(); err == nil {
		t.Errorf(
			"CheckSocketPathLength() accepted the home under the symlink %s; want the resolved path measured and refused",
			link,
		)
	}
}

func useRealRuntimeClient(t *testing.T, isReal bool) {
	t.Helper()
	original := runtimeClientIsReal
	runtimeClientIsReal = func() bool { return isReal }
	t.Cleanup(func() { runtimeClientIsReal = original })
}
