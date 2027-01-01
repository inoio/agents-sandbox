package journeys

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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
	t.Parallel()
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
	t.Parallel()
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
			t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
			t.Parallel()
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
	t.Parallel()
	c := &Context{TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Home: t.TempDir()}
	_, cause := journeyScopeDir(c)
	if err := StepAssertCompactionSavedOff().Run(c); cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("error = %v, want %v", err, cause)
	}
}

func TestStepAssertUnreviewedSettingLeftOut(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ content, want string }{
		"left out":  {content: `{"compaction":{"auto":false}}`, want: ""},
		"saved":     {content: `{"username":"journeys"}`, want: "opencode.jsonc holds the unreviewed username"},
		"no config": {content: "", want: "read the managed config"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := upgradeContext(t, opencode2AgentName, opencode2Harness)
			dir, err := journeyScopeDir(c)
			if err != nil {
				t.Fatal(err)
			}
			if tc.content != "" {
				writeTestFile(t, filepath.Join(dir, strictWriteBackManagedFile), tc.content)
			}
			err = StepAssertUnreviewedSettingLeftOut().Run(c)
			if tc.want == "" && err != nil {
				t.Errorf("error = %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// The command runs against a local copy of the guest config, so the sed that
// runs in the VM is what is asserted.
func TestStepChangeReviewedAndUnreviewedSettings(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "opencode.jsonc")
	writeTestFile(t, config, "{\n  \"compaction\": {\"auto\": true}\n}\n")
	step := stepChangeReviewedAndUnreviewedWithRunner(func(_ *Context, command string) (int, *driver.Session, error) {
		command = strings.ReplaceAll(command, strictWriteBackGuestConfig, config)
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", command)
		code, err := ses.WaitExit(10 * time.Second)
		return code, ses, err
	})
	if err := step.Run(&Context{TB: t}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("%v in %s", err, data)
	}
	if document[upgradeUnreviewedSetting] != "journeys" ||
		!reflect.DeepEqual(document["compaction"], strictWriteBackWant["compaction"]) {
		t.Errorf("config = %s", data)
	}
	if err := step.Run(&Context{TB: t}); err == nil || !strings.Contains(err.Error(), "exited 1") {
		t.Errorf("a config without the provisioned value: %v", err)
	}
}

func TestStepChangeReviewedAndUnreviewedSettingsReportsTheShellFailure(t *testing.T) {
	t.Parallel()
	failure := errors.New("no shell")
	step := stepChangeReviewedAndUnreviewedWithRunner(func(*Context, string) (int, *driver.Session, error) {
		return 0, nil, failure
	})
	if err := step.Run(&Context{TB: t}); !errors.Is(err, failure) {
		t.Errorf("error = %v", err)
	}
}
