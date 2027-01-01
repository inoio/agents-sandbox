package runtime

import (
	"fmt"
	goruntime "runtime"
	"strings"
	"testing"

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

func useRealRuntimeClient(t *testing.T, isReal bool) {
	t.Helper()
	original := runtimeClientIsReal
	runtimeClientIsReal = func() bool { return isReal }
	t.Cleanup(func() { runtimeClientIsReal = original })
}
