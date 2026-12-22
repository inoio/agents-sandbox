package prepare

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	testutil.ScrubRemovedLauncherEnv()
	// Pin the host's available memory so the memory-raise offer does not depend
	// on the machine running the suite; the mocks fail-fast installer re-pins the
	// host figures to sentinels under the hermetic sentinel pass.
	hostfigures.OverrideAvailableMemoryMiBForTest(func() (uint32, bool) { return 64 << 10, true })
	// Seal PrepareSandbox off from the developer's real legacy home: the default
	// offer is a no-op, and the tests that exercise it opt in explicitly.
	offerRuntimeHomeMigration = func(context.Context, msb.Client, runtimemigration.UI) error { return nil }
	// No existing runner image by default; recovery tests opt in explicitly.
	existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) { return "", false }
	// Host-derived env defaults are sealed so prepare tests never read the host
	// time zone, locale, or git config; tests that assert the merge opt in.
	hostEnvDefaults = func([]configpaths.ConfigScope) map[string]string { return nil }
	mocks.InitFailFastMocks(m)
}
