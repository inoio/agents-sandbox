package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	msbtest "github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const unchangedHostConfigWarning = "copied into the sandbox unchanged"

func TestRunFirstRunSeedWarnsThatTheHostConfigIsCopiedUnchanged(t *testing.T) {
	for name, test := range map[string]struct {
		leaveOut, provision bool
		warnings            int
	}{
		"refused import":                   {provision: true, warnings: 1},
		"refused import, provisioning off": {},
		"imported":                         {leaveOut: true, provision: true},
	} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)
			t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", strconv.FormatBool(test.provision))

			captureSessionRun(t)
			root, ui := setupRunMocks(
				t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2",
			)
			hostHome, err := configpaths.Get().UserHomeDir()
			if err != nil {
				t.Fatalf("UserHomeDir: %v", err)
			}
			hostConfig := filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")
			if err := os.MkdirAll(filepath.Dir(hostConfig), 0o700); err != nil {
				t.Fatal(err)
			}
			testutil.WritePath(t, hostConfig,
				`{"share":"disabled","mcp":{"jira":{"type":"remote","url":"https://jira.example.com/m",`+
					`"headers":{"Cookie":"session-AAAAAAAA"}}}}`)
			ui.IsInteractiveResult = true
			ui.ConfirmResult = test.leaveOut
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				return string(firstrun.ChoiceLearnFromHost), nil
			}

			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			var warned []string
			for _, warning := range ui.WarnCalls {
				if strings.Contains(warning, unchangedHostConfigWarning) {
					warned = append(warned, warning)
				}
			}
			if len(warned) != test.warnings {
				t.Fatalf("warnings = %q, want %d about the unchanged copy", ui.WarnCalls, test.warnings)
			}
			for _, warning := range warned {
				if !strings.Contains(warning, hostConfig) || strings.Contains(warning, "session-AAAAAAAA") {
					t.Errorf("warning = %q, want the host file named and no value", warning)
				}
			}
		})
	}
}

func TestWarnUnchangedHostConfigReportsAFailedCheck(t *testing.T) {
	ui := &termiotest.Mock{}

	warnUnchangedHostConfig(ui, "nope", "", t.TempDir(), true)

	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "unknown agent") {
		t.Errorf("warnings = %q, want the failed check reported", ui.WarnCalls)
	}
}
