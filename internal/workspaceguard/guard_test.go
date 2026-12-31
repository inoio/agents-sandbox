package workspaceguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
)

func sampleAssessment() Assessment {
	return Assessment{
		BindRoot: "/home/ale",
		Findings: []Finding{{Path: "/home/ale/.ssh", Reason: "credential directory"}},
	}
}

func TestEnsureNoFindingsDoesNothing(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("prompted with no findings")
		return "", nil
	}
	if err := Ensure(Assessment{BindRoot: "/home/ale/project"}, PolicyAsk, false, ui, nil); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(ui.InfoCalls) != 0 || len(ui.WarnCalls) != 0 || len(ui.ConfirmCalls) != 0 {
		t.Errorf("unexpected output: info=%v warn=%v confirm=%v", ui.InfoCalls, ui.WarnCalls, ui.ConfirmCalls)
	}
}

func TestEnsureReportsSharedGitDir(t *testing.T) {
	ui := &termiotest.Mock{}
	assessment := sampleAssessment()
	assessment.SharedGitDir = "/srv/repo/.git"
	if err := Ensure(assessment, PolicyAllow, true, ui, nil); err != nil {
		t.Fatalf("Ensure preview: %v", err)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "/srv/repo/.git") {
		t.Errorf("warn calls = %v, want shared git dir", ui.WarnCalls)
	}
}

func TestEnsureInteractiveSelectErrorWraps(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "", errors.New("stdin closed")
	}
	err := Ensure(sampleAssessment(), PolicyAsk, false, ui, nil)
	if err == nil || !strings.Contains(err.Error(), "stdin closed") {
		t.Fatalf("Ensure error = %v, want wrapped select error", err)
	}
}

func TestEnsureAcceptWithoutRemember(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "y", nil }
	ui.ConfirmFn = func(string) bool {
		t.Fatal("should not offer remember when remember is nil")
		return false
	}
	if err := Ensure(sampleAssessment(), PolicyAsk, false, ui, nil); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
}

func TestEnsurePreviewWarnsOnly(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("preview must not prompt")
		return "", nil
	}
	if err := Ensure(sampleAssessment(), PolicyDeny, true, ui, nil); err != nil {
		t.Fatalf("Ensure preview with deny: %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "/home/ale/.ssh") {
		t.Errorf("warn calls = %v, want matched path", ui.WarnCalls)
	}
}

func TestEnsureAllowPrintsInfoLine(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("allow must not prompt")
		return "", nil
	}
	if err := Ensure(sampleAssessment(), PolicyAllow, false, ui, nil); err != nil {
		t.Fatalf("Ensure allow: %v", err)
	}
	if len(ui.InfoCalls) != 1 {
		t.Fatalf("info calls = %v, want one", ui.InfoCalls)
	}
	line := ui.InfoCalls[0]
	for _, part := range []string{launcherconfig.KeyWorkspaceOnSensitiveBind, "allow", "/home/ale", "/home/ale/.ssh"} {
		if !strings.Contains(line, part) {
			t.Errorf("info line %q missing %q", line, part)
		}
	}
}

func TestEnsureDenyRefuses(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("deny must not prompt")
		return "", nil
	}
	err := Ensure(sampleAssessment(), PolicyDeny, false, ui, nil)
	if err == nil {
		t.Fatal("Ensure deny succeeded, want error")
	}
	for _, part := range []string{launcherconfig.KeyWorkspaceOnSensitiveBind, "/home/ale/.ssh"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("deny error %q missing %q", err, part)
		}
	}
}

func TestEnsureAskNonInteractiveRefuses(t *testing.T) {
	ui := &termiotest.Mock{}
	err := Ensure(sampleAssessment(), PolicyAsk, false, ui, nil)
	if !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("error = %v, want ErrConfirmationRequired", err)
	}
	for _, part := range []string{launcherconfig.KeyWorkspaceOnSensitiveBind, "/home/ale/.ssh", "interactively"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("refusal %q missing %q", err, part)
		}
	}
}

func TestEnsureAskPromptDefaultIsNo(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		if defaultKey != "n" {
			t.Errorf("defaultKey = %q, want n", defaultKey)
		}
		for _, part := range []string{"/home/ale", "/home/ale/.ssh", "credential directory"} {
			if !strings.Contains(prompt, part) {
				t.Errorf("prompt %q missing %q", prompt, part)
			}
		}
		return "n", nil
	}
	err := Ensure(sampleAssessment(), PolicyAsk, false, ui, nil)
	if !errors.Is(err, ErrDeclined) || !errors.Is(err, termio.ErrCancelled) {
		t.Fatalf("error = %v, want ErrDeclined wrapping ErrCancelled", err)
	}
}

func TestEnsureAskAcceptOffersRemember(t *testing.T) {
	t.Run("declined remember keeps running", func(t *testing.T) {
		ui := &termiotest.Mock{IsInteractiveResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "y", nil }
		ui.ConfirmFn = func(prompt string) bool {
			if !strings.Contains(prompt, launcherconfig.KeyWorkspaceOnSensitiveBind) {
				t.Errorf("remember prompt %q missing key", prompt)
			}
			return false
		}
		called := false
		err := Ensure(sampleAssessment(), PolicyAsk, false, ui, func(string) (string, error) {
			called = true
			return "", nil
		})
		if err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		if called {
			t.Error("remember called after declining")
		}
	})

	t.Run("accepted remember writes allow", func(t *testing.T) {
		ui := &termiotest.Mock{IsInteractiveResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "y", nil }
		ui.ConfirmResult = true
		var got string
		err := Ensure(sampleAssessment(), PolicyAsk, false, ui, func(answer string) (string, error) {
			got = answer
			return "/tmp/config", nil
		})
		if err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		if got != "allow" {
			t.Errorf("remember answer = %q, want allow", got)
		}
		if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "/tmp/config") {
			t.Errorf("info calls %v missing saved dir", ui.InfoCalls)
		}
	})

	t.Run("remember failure warns", func(t *testing.T) {
		ui := &termiotest.Mock{IsInteractiveResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "y", nil }
		ui.ConfirmResult = true
		err := Ensure(sampleAssessment(), PolicyAsk, false, ui, func(string) (string, error) {
			return "", errors.New("read-only")
		})
		if err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "read-only") {
			t.Errorf("warn calls %v missing remember failure", ui.WarnCalls)
		}
	})
}

func TestParsePolicy(t *testing.T) {
	for input, want := range map[string]Policy{
		"":      PolicyAsk,
		"ask":   PolicyAsk,
		"allow": PolicyAllow,
		"deny":  PolicyDeny,
		"bogus": PolicyAsk,
	} {
		if got := ParsePolicy(input); got != want {
			t.Errorf("ParsePolicy(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRememberRefusesProjectOwnedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND")
	paths := configpaths.Get()
	if err := os.MkdirAll(paths.ProjectConfigDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	projectConfigFile := filepath.Join(paths.ProjectConfigDir(), "config.yaml")
	original := []byte("workspace:\n  on-sensitive-bind: deny\n")
	if err := os.WriteFile(projectConfigFile, original, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Remember(paths, "myslug", "checkslug", "allow")
	if err == nil {
		t.Fatal("Remember succeeded, want project-config refusal")
	}
	for _, part := range []string{launcherconfig.KeyWorkspaceOnSensitiveBind, paths.ProjectConfigDir()} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q missing %q", err, part)
		}
	}
	after, readErr := os.ReadFile(projectConfigFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != string(original) {
		t.Errorf("project config changed to %q, want unchanged %q", after, original)
	}
}

func TestRememberRefusesInvalidAnswer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := Remember(configpaths.Get(), "myslug", "checkslug", "bogus"); err == nil {
		t.Fatal("Remember invalid answer succeeded, want error")
	}
}

func TestRememberRefusesOverridingEnvironmentVariable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND", "ask")
	_, err := Remember(configpaths.Get(), "myslug", "checkslug", "allow")
	if err == nil || !strings.Contains(err.Error(), "AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND") {
		t.Errorf("Remember = %v, want the environment variable named", err)
	}
}

func TestRememberWritesUserSlugConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND")
	paths := configpaths.Get()
	dir, err := Remember(paths, "myslug", "checkslug", "allow")
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if dir == "" {
		t.Fatal("Remember returned empty dir")
	}
	value, ok := launcherconfig.SettingValue(paths, "myslug", launcherconfig.KeyWorkspaceOnSensitiveBind)
	if !ok || value != "allow" {
		t.Errorf("SettingValue = %v (ok %v), want allow", value, ok)
	}
}
