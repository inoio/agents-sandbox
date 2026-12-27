package journeys

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func upgradeContext(t *testing.T, agentName string, harness Harness) *Context {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
		t.Fatal(err)
	}
	return &Context{
		TB: t, Root: root, Agent: agentName, Harness: harness, Home: t.TempDir(), Stub: fakeStubProvider{},
	}
}

func TestUpgradeHostConfigAddsCompactionBesideTheProvider(t *testing.T) {
	c := upgradeContext(t, opencode2AgentName, opencode2Harness)
	files, err := upgradeHostConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Provider   map[string]any `json:"provider"`
		Compaction map[string]any `json:"compaction"`
	}
	if err := json.Unmarshal([]byte(files[opencodeHostConfigRelPath]), &document); err != nil {
		t.Fatal(err)
	}
	if document.Provider[stubProviderID] == nil || document.Compaction["auto"] != true {
		t.Errorf("host config = %s", files[opencodeHostConfigRelPath])
	}
}

func TestUpgradeHostConfigNeedsAJSONHostConfig(t *testing.T) {
	cases := map[string]struct {
		learn *LearnFacts
		want  string
	}{
		"no learn facts": {learn: nil, want: "learn facts"},
		"not JSON": {
			learn: &LearnFacts{HostConfig: func(string) map[string]string {
				return map[string]string{opencodeHostConfigRelPath: "x = 1"}
			}},
			want: "parse the host config",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := upgradeContext(t, opencode2AgentName, Harness{Learn: tc.learn})
			_, err := upgradeHostConfig(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			var syntax *json.SyntaxError
			if name == "not JSON" && !errors.As(err, &syntax) {
				t.Errorf("error = %v, want the parse failure wrapped", err)
			}
		})
	}
}

func TestStepProvideNoProviderFileDropsTheHomeSeeds(t *testing.T) {
	home := t.TempDir()
	seeds := driver.Seeds{HomeManifest: map[string]string{opencodeStubConfigTarget: "{}"}}
	if err := seeds.Apply(home, ""); err != nil {
		t.Fatal(err)
	}
	if err := StepProvideNoProviderFile().Run(&Context{Home: home}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), opencodeStubConfigTarget) {
		t.Errorf("config = %s", data)
	}
}

func TestStepAssertCompactionSavedOff(t *testing.T) {
	var syntax *json.SyntaxError
	cases := map[string]struct {
		content string
		want    string
		cause   func(error) bool
	}{
		"saved":   {content: `{"compaction":{"auto":false},"model":"stub/stub"}`, want: "", cause: nil},
		"unsaved": {content: `{"compaction":{"auto":true}}`, want: "want map[auto:false]", cause: nil},
		"not JSON": {content: "x", want: "parse", cause: func(err error) bool {
			return errors.As(err, &syntax)
		}},
		"no config": {content: "", want: "read the managed config", cause: func(err error) bool {
			return errors.Is(err, fs.ErrNotExist)
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := upgradeContext(t, opencode2AgentName, opencode2Harness)
			dir, err := journeyScopeDir(c)
			if err != nil {
				t.Fatal(err)
			}
			if tc.content != "" {
				writeTestFile(t, filepath.Join(dir, strictWriteBackManagedFile), tc.content)
			}
			err = StepAssertCompactionSavedOff().Run(c)
			if tc.want == "" && err != nil {
				t.Errorf("error = %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if tc.cause != nil && !tc.cause(err) {
				t.Errorf("error = %v, want its cause wrapped", err)
			}
		})
	}
}

func TestStepAssertCompactionSavedOffNeedsAProject(t *testing.T) {
	c := &Context{TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Home: t.TempDir()}
	_, cause := journeyScopeDir(c)
	if err := StepAssertCompactionSavedOff().Run(c); cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("error = %v, want %v", err, cause)
	}
}
