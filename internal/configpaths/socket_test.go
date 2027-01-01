package configpaths_test

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

func TestUnixSocketPathCapacityMatchesThePlatform(t *testing.T) {
	want := map[string]int{"linux": 108, "darwin": 104}[goruntime.GOOS]
	if configpaths.UnixSocketPathCapacity != want {
		t.Errorf("UnixSocketPathCapacity = %d, want %d", configpaths.UnixSocketPathCapacity, want)
	}
}

func TestSocketPathTooLongBoundsTheHomeAtThePlatformCapacity(t *testing.T) {
	capacity := configpaths.UnixSocketPathCapacity
	suffixLength := len(configpaths.LongestSandboxSocketSuffix)
	homeOfLength := func(length int) string {
		return "/" + strings.Repeat("d", length-1)
	}
	longest := capacity - 1 - suffixLength

	if configpaths.SocketPathTooLong(homeOfLength(longest)) {
		t.Errorf("SocketPathTooLong(home of %d bytes) = true, want false", longest)
	}
	if !configpaths.SocketPathTooLong(homeOfLength(longest + 1)) {
		t.Errorf("SocketPathTooLong(home of %d bytes) = false, want true", longest+1)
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

	got := configpaths.ResolveBoundHome(home)
	if diff := cmp.Diff(bound, got); diff != "" {
		t.Errorf("ResolveBoundHome(%q) mismatch (-want +got):\n%s", home, diff)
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

	got := configpaths.ResolveBoundHome(home)
	if diff := cmp.Diff(home, got); diff != "" {
		t.Errorf("ResolveBoundHome(%q) mismatch (-want +got):\n%s", home, diff)
	}
}
