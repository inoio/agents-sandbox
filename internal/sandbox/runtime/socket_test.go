package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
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

func TestCheckSocketPathLengthRejectsALongPrivateHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	useRealRuntimeClient(t, true)
	if len(PrivateHome())+len(configpaths.LongestSandboxSocketSuffix) < configpaths.UnixSocketPathCapacity {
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

func TestCheckSocketPathLengthAdvisesTheDataHomeLimitWhenTheShortHomeIsTooLong(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	useRealRuntimeClient(t, true)
	longHome := "/" + strings.Repeat("h", 60)
	t.Setenv("HOME", longHome)
	t.Setenv("XDG_DATA_HOME", "")

	err := CheckSocketPathLength()
	if err == nil {
		t.Fatalf("CheckSocketPathLength() accepted the too-long short home under %q", longHome)
	}
	shortHome := filepath.Join(longHome, ".asb", "msb")
	longestDataHome := configpaths.UnixSocketPathCapacity - 1 -
		len(configpaths.LongestSandboxSocketSuffix) - len("/agents-sandbox/msb")
	for _, want := range []string{
		shortHome,
		fmt.Sprintf("XDG_DATA_HOME to an absolute path of at most %d bytes", longestDataHome),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func useRealRuntimeClient(t *testing.T, isReal bool) {
	t.Helper()
	original := runtimeClientIsReal
	runtimeClientIsReal = func() bool { return isReal }
	t.Cleanup(func() { runtimeClientIsReal = original })
}
