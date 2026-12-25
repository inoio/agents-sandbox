package agent_test

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestClaudeCodeLookup(t *testing.T) {
	a, ok := agent.Lookup("claude-code")
	if !ok {
		t.Fatal("Lookup(\"claude-code\") returned not-ok")
	}
	if a.Name() != "claude-code" {
		t.Errorf("Lookup(\"claude-code\").Name() = %q, want claude-code", a.Name())
	}
	if a.ConfigDirName() != "claude" {
		t.Errorf("ConfigDirName = %q, want claude", a.ConfigDirName())
	}
}

func TestClaudeCodeNamesIncludesClaudeCode(t *testing.T) {
	if !slices.Contains(agent.Names(), "claude-code") {
		t.Errorf("Names() = %v, want to include claude-code", agent.Names())
	}
}

func TestClaudeCodeImageSpec(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	spec := a.ImageSpec()
	if spec.VersionArg != "CLAUDE_CODE_VERSION" {
		t.Errorf("VersionArg = %q, want CLAUDE_CODE_VERSION", spec.VersionArg)
	}
	if _, ok := spec.AgentEnv["DISABLE_AUTOUPDATER"]; !ok {
		t.Errorf("AgentEnv = %v, want DISABLE_AUTOUPDATER key", spec.AgentEnv)
	}
	wantInstall := `curl -fsSL https://claude.ai/install.sh | bash -s -- "$CLAUDE_CODE_VERSION" && cp -L /root/.local/bin/claude /opt/agents-sandbox/bin/claude`
	if spec.InstallCommand != wantInstall {
		t.Errorf("InstallCommand = %q, want %q", spec.InstallCommand, wantInstall)
	}
	if spec.RequiresNode {
		t.Error("RequiresNode = true, want false (claude-code ships a native binary)")
	}
}

func TestClaudeCodeAttachCommand(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	runner, ok := agent.AsAttachRunner(a)
	if !ok {
		t.Fatal("claude-code should implement AttachRunner")
	}
	got := runner.AttachCommand("/workspace", []string{"--dangerously-skip-permissions"})
	want := "claude '--dangerously-skip-permissions'"
	if got != want {
		t.Errorf("AttachCommand = %q, want %q", got, want)
	}
}

func TestClaudeCodeConfigMerger(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	merger, ok := agent.AsConfigMerger(a)
	if !ok {
		t.Fatal("claude-code should implement ConfigMerger")
	}
	if merger.SnippetPattern() != "settings*.json*" {
		t.Errorf("SnippetPattern = %q, want settings*.json*", merger.SnippetPattern())
	}
	if got := merger.VMConfigPath("/home/user"); got != filepath.Join("/home/user", ".claude", "settings.json") {
		t.Errorf("VMConfigPath = %q", got)
	}
	if names := merger.ConfigFileNames(); len(names) != 1 || names[0] != "settings.json" {
		t.Errorf("ConfigFileNames = %v, want [settings.json]", names)
	}
}

func TestClaudeCodeProvisionRulesCopySettingsAndInstructions(t *testing.T) {
	assertProvisionedSet(t, "claude-code", ".claude",
		[]string{"settings.json", "CLAUDE.md", "commands/review.md", "agents/reviewer.md", "skills/tdd/SKILL.md"},
		[]string{".credentials.json", "settings.local.json", "projects/x/session.jsonl", "todos/a.json", "statsig/s"},
	)
}

func TestClaudeCodeLatestVersionCancelledCtx(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("claude-code should implement UpgradeChecker")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checker.LatestVersion(ctx); err == nil {
		t.Error("LatestVersion with cancelled ctx should error")
	}
}

func TestClaudeCodeNewerThan(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("claude-code should implement UpgradeChecker")
	}
	gt, err := checker.NewerThan("v2.0.0", "1.9.9")
	if err != nil || !gt {
		t.Errorf("NewerThan(v2.0.0, 1.9.9) = %v, %v, want true, nil", gt, err)
	}
	lt, err := checker.NewerThan("1.0.0", "2.0.0")
	if err != nil || lt {
		t.Errorf("NewerThan(1.0.0, 2.0.0) = %v, %v, want false, nil", lt, err)
	}
	if _, err := checker.NewerThan("notaversion", "1.0.0"); err == nil {
		t.Error("NewerThan(invalid) should error")
	}
}

func TestClaudeCodeHasUpgradeCheckerNoDaemonNoWorktree(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	if _, ok := agent.AsUpgradeChecker(a); !ok {
		t.Error("claude-code should implement UpgradeChecker")
	}
	if _, ok := agent.AsDaemonProvider(a); ok {
		t.Error("claude-code must not implement DaemonProvider")
	}
	if _, ok := agent.AsWorktreeProvider(a); ok {
		t.Error("claude-code must not implement WorktreeProvider")
	}
}

func TestClaudeCodePreAcceptsTheWorkspaceTrust(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	defaulter, ok := agent.AsStateDefaulter(a)
	if !ok {
		t.Fatal("claude-code should implement StateDefaulter")
	}
	defaults := defaulter.StateDefaults()
	if len(defaults) != 1 || defaults[0].Path != ".claude.json" {
		t.Fatalf("StateDefaults = %+v, want one default for .claude.json", defaults)
	}
	projects, _ := defaults[0].Keys["projects"].(map[string]any)
	workspace, _ := projects["/workspace"].(map[string]any)
	if workspace["hasTrustDialogAccepted"] != true {
		t.Errorf("Keys = %v, want projects./workspace.hasTrustDialogAccepted true", defaults[0].Keys)
	}
}

func TestOnlyAgentsWithStateDefaultsImplementStateDefaulter(t *testing.T) {
	codex, _ := agent.Lookup("codex")
	if _, ok := agent.AsStateDefaulter(codex); ok {
		t.Error("codex declares no state defaults")
	}
}

// jsonHooks renders each matcher group of a claude-style hooks file as
// "<event> <matcher>" to "<type> <notify-hook argument>".
func jsonHooks(t *testing.T, content []byte) map[string]string {
	t.Helper()
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(content, &settings); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for event, groups := range settings.Hooks {
		for _, group := range groups {
			handler := group.Hooks[0]
			// A hook that hangs must not hold the agent for the default ten minutes.
			if handler.Timeout != 10 {
				t.Errorf("%s: timeout = %d, want 10", event, handler.Timeout)
			}
			_, verb, _ := strings.Cut(handler.Command, " notify-hook ")
			got[event+" "+group.Matcher] = handler.Type + " " + verb
		}
	}
	return got
}

func TestClaudeCodeHooksReportEachEvent(t *testing.T) {
	file := reportingHooks(t, "claude-code")
	want := map[string]string{
		"Stop ":                           "command done",
		"StopFailure ":                    "command error",
		"PermissionRequest ":              "command input",
		"Notification elicitation_dialog": "command input",
	}
	if got := jsonHooks(t, file.Content); !maps.Equal(got, want) {
		t.Errorf("hooks = %v, want %v", got, want)
	}
	if !strings.HasPrefix(file.Path, "/etc/claude-code/managed-settings.d/") {
		t.Errorf("path = %q", file.Path)
	}
}
