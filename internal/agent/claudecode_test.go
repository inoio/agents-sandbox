package agent_test

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cmp "github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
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

// TestClaudeCodePreApprovesTheEnvKeyPlaceholder: claude-code asks once whether
// to use an API key from its environment and remembers the answer by the key's
// last 20 characters, so the recorded form for the injected placeholder is the
// placeholder itself, which is exactly 20 characters. The placeholder is the
// only value ANTHROPIC_API_KEY takes in the VM and no real key can match it, so
// the launcher pre-approves it unconditionally: every run's defaults carry the
// approval beside the trust.
// TestClaudeCodeDeclaresItsLauncherMCPTable pins that claude-code's state
// default names the launcher file and state-file key whose entries are merged
// into ~/.claude.json.
func TestClaudeCodeDeclaresItsLauncherMCPTable(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	defaulter, ok := agent.AsStateDefaulter(a)
	if !ok {
		t.Fatal("claude-code should implement StateDefaulter")
	}
	defaults := defaulter.StateDefaults()
	if len(defaults) != 1 || defaults[0].LauncherTable == nil {
		t.Fatalf("StateDefaults = %+v, want one default with a launcher table", defaults)
	}
	if *defaults[0].LauncherTable != (agent.LauncherTable{File: "mcp.json", Key: "mcpServers"}) {
		t.Errorf("LauncherTable = %+v, want mcp.json's mcpServers table", *defaults[0].LauncherTable)
	}
}

func TestClaudeCodePreApprovesTheEnvKeyPlaceholder(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	defaulter, ok := agent.AsStateDefaulter(a)
	if !ok {
		t.Fatal("claude-code should implement StateDefaulter")
	}
	defaults := defaulter.StateDefaults()
	if len(defaults) != 1 || defaults[0].Path != ".claude.json" {
		t.Fatalf("StateDefaults = %+v, want one default for .claude.json", defaults)
	}
	responses, ok := defaults[0].Keys["customApiKeyResponses"].(agent.IfAbsent)
	if !ok {
		t.Fatalf("Keys = %v, want the env-key approval beside the trust", defaults[0].Keys)
	}
	approved, _ := map[string]any(responses)["approved"].([]string)
	// claude-code records the last 20 characters: of the reference form, and of
	// the default placeholder a secret without its own gets.
	for _, injected := range []string{"${ANTHROPIC_API_KEY}", envsecret.DefaultPlaceholderPrefix + "ANTHROPIC_API_KEY"} {
		if record := injected[len(injected)-20:]; !slices.Contains(approved, record) {
			t.Errorf("approved = %q, want the record %q of %q", approved, record, injected)
		}
	}
	projects, _ := defaults[0].Keys["projects"].(map[string]any)
	workspace, _ := projects["/workspace"].(map[string]any)
	if workspace["hasTrustDialogAccepted"] != true {
		t.Errorf("Keys = %v, want the workspace trust beside the env key approval", defaults[0].Keys)
	}
}

func TestOnlyAgentsWithStateDefaultsImplementStateDefaulter(t *testing.T) {
	codex, _ := agent.Lookup("codex")
	if _, ok := agent.AsStateDefaulter(codex); ok {
		t.Error("codex declares no state defaults")
	}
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

// TestClaudeCodePreAnswersItsOnboardingState pins the remaining launcher keys
// in claude-code's state file: hasCompletedOnboarding (its theme and security
// setup re-runs on every fresh sandbox home it otherwise starts in) and
// installMethod ("native", the record its install checks read, and the fact —
// the image installs the native build). Both fill missing keys only, like the
// other defaults in this file.
func TestClaudeCodePreAnswersItsOnboardingState(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	defaulter, ok := agent.AsStateDefaulter(a)
	if !ok {
		t.Fatal("claude-code should implement StateDefaulter")
	}
	defaults := defaulter.StateDefaults()
	if len(defaults) != 1 || defaults[0].Path != ".claude.json" {
		t.Fatalf("StateDefaults = %+v, want one default for .claude.json", defaults)
	}
	if defaults[0].Keys["hasCompletedOnboarding"] != true {
		t.Errorf("Keys = %v, want hasCompletedOnboarding true", defaults[0].Keys)
	}
	if defaults[0].Keys["installMethod"] != "native" {
		t.Errorf("Keys = %v, want installMethod \"native\"", defaults[0].Keys)
	}
}

// TestClaudeCodeNamesItsInstallWrapper pins the guest home link the launcher
// lays for claude-code: its own install checks look for its command at
// ~/.local/bin/claude (reported as missing or broken otherwise), and the
// launcher's pinned binary lives in the tool tree.
func TestClaudeCodeNamesItsInstallWrapper(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	linker, ok := agent.AsGuestHomeLinker(a)
	if !ok {
		t.Fatal("claude-code should implement GuestHomeLinker")
	}
	want := []agent.GuestHomeLink{{Target: "/opt/agents-sandbox/bin/claude", Link: ".local/bin/claude"}}
	if diff := cmp.Diff(want, linker.GuestHomeLinks()); diff != "" {
		t.Errorf("GuestHomeLinks (-want +got):\n%s", diff)
	}
}

// TestGuestHomeLinksStayWithClaudeCode pins that no other profile declares a
// guest home link: the next agent that needs one adds it beside this test.
func TestGuestHomeLinksStayWithClaudeCode(t *testing.T) {
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		_, ok := agent.AsGuestHomeLinker(profile)
		if ok != (name == "claude-code") {
			t.Errorf("%s implements GuestHomeLinker = %v", name, ok)
		}
	}
}
