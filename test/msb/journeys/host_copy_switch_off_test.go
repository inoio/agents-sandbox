package journeys

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestTheHostCopySecretPatternMatchesTheSecretButNotItself(t *testing.T) {
	pattern := regexp.MustCompile(hostCopySecretPattern)
	require.True(t, pattern.MatchString(hostCopySecret))
	require.False(t, pattern.MatchString(hostCopySecretPattern))
	require.NotContains(t, changeCopiedFilesCommand+assertCopyTakenBackCommand, hostCopySecret)
}

func TestTheHostCopyStepsSwitchTheCopyOnAndOff(t *testing.T) {
	c := &Context{TB: t, Home: t.TempDir()}
	config := filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName, "config.json")
	for want, step := range map[string]Step{"true": StepCopyHostConfig(), "false": StepSwitchHostCopyOff()} {
		require.NoError(t, StepCopyHostConfig().Run(c))
		require.NoError(t, step.Run(c))
		data, err := os.ReadFile(config)
		require.NoError(t, err)
		require.Contains(t, string(data), `"provision-host-config":`+want)
	}
}

func TestStepRunInGuestReportsAFailedCommand(t *testing.T) {
	failure := errors.New("no shell")
	for name, tc := range map[string]struct {
		code int
		err  error
		want string
	}{
		"passed": {0, nil, ""}, "exited": {3, nil, "exited 3"}, "no shell": {0, failure, "no shell"},
	} {
		t.Run(name, func(t *testing.T) {
			step := stepRunInGuest("step", "true", func(_ *Context, command string) (int, *driver.Session, error) {
				require.Equal(t, "true", command)
				return tc.code, &driver.Session{}, tc.err
			})
			err := step.Run(&Context{TB: t})
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestTheHostCopyJourneyChecksAfterTheSwitchOff(t *testing.T) {
	c := &Context{TB: t, Home: t.TempDir()}
	var names []string
	for _, step := range hostCopySwitchOffJourney.Steps {
		names = append(names, step.Name)
		if step.Name == "the host holds the harness's own config" {
			require.NoError(t, step.Run(c))
		}
	}
	for path, content := range hostCopyFiles {
		seeded, err := os.ReadFile(filepath.Join(c.Home, "home", path))
		require.NoError(t, err)
		require.Equal(t, content, string(seeded))
	}
	require.Contains(t, strings.Join(names, "\n"),
		"the user switches the host copy off\nthe VM holds only what the agent wrote")
	require.Len(t, hostCopyFiles, 4)
}
