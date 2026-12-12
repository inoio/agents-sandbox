package keypattern_test

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostfigures/hostfigurestest"
	"github.com/inoio/agents-sandbox/internal/opener/openertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor/doctortest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// TestMain installs the fail-fast defaults directly: importing
// internal/testutil/mocks would cycle back through notify and the agent
// profiles, so this mirrors its body minus notify.
func TestMain(m *testing.M) {
	configpathstest.InstallFailFastConfigPaths()
	dockertest.InstallFailFastGet()
	doctortest.InstallFailFast()
	msbtest.InstallFailFastGet()
	openertest.InstallFailFast()
	hostfigurestest.InstallSentinelsFromEnv()
	m.Run()
}
