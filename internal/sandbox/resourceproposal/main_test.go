package resourceproposal

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	testutil.ScrubRemovedLauncherEnv()
	mocks.InitFailFastMocks(m)
}
