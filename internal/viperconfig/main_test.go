package viperconfig

import (
	"os"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	testutil.ScrubRemovedLauncherEnv()
	mocks.InitFailFastMocks(m)
}

// isolateLauncherEnv clears every AGENTS_SANDBOX_* variable so no host
// launcher setting changes the resolved value under test.
func isolateLauncherEnv(t *testing.T) {
	t.Helper()
	//testenv:allow lists the host's launcher variables only to clear them
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AGENTS_SANDBOX_") {
			testutil.UnsetEnv(t, name)
		}
	}
}
