package detached

import (
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

// capturedDaemonReadyTimeout and capturedDaemonPollInterval hold the production
// declarations, captured before TestMain overwrites the vars for fast unit tests.
var (
	capturedDaemonReadyTimeout = daemonReadyTimeout
	capturedDaemonPollInterval = daemonPollInterval
)

func TestMain(m *testing.M) {
	daemonReadyTimeout = 200 * time.Millisecond
	daemonPollInterval = 10 * time.Millisecond
	dockerdReadyTimeout = 200 * time.Millisecond
	dockerdPollInterval = 10 * time.Millisecond
	mocks.InitFailFastMocks(m)
}
