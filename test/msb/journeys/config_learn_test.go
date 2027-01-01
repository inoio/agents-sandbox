package journeys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStepAssertNoStrictManagedConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		agent   string
		harness Harness
		written bool
		want    string
	}{
		"reviewed, none written": {agent: opencode2AgentName, harness: opencode2Harness, written: false, want: ""},
		"reviewed, one written": {
			agent: opencode2AgentName, harness: opencode2Harness, written: true, want: "wrote a managed config",
		},
		"not reviewed": {
			agent: ohMyPiAgentName, harness: ohMyPiHarness(), written: true, want: "",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := upgradeContext(t, tc.agent, tc.harness)
			dir, err := journeyScopeDir(c)
			if err != nil {
				t.Fatal(err)
			}
			if tc.written {
				writeTestFile(t, filepath.Join(dir, tc.agent, "settings.json"), "{}")
			}
			err = StepAssertNoStrictManagedConfig().Run(c)
			if tc.want == "" && err != nil {
				t.Errorf("error = %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStepAssertNoStrictManagedConfigNeedsAProject(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Home: t.TempDir()}
	_, cause := journeyScopeDir(c)
	if err := StepAssertNoStrictManagedConfig().Run(c); cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("error = %v, want %v", err, cause)
	}
}

func TestStepAssertNoStrictManagedConfigReportsAnUnreadableConfigDir(t *testing.T) {
	t.Parallel()
	c := upgradeContext(t, opencode2AgentName, opencode2Harness)
	dir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(dir, strictWriteBackManagedFile)
	if err := os.MkdirAll(filepath.Dir(managed), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absent", managed); err != nil {
		t.Fatal(err)
	}
	if err := StepAssertNoStrictManagedConfig().Run(c); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want the read failure", err)
	}
}
