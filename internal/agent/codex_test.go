package agent_test

import (
	"context"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestCodexLookup(t *testing.T) {
	a, ok := agent.Lookup("codex")
	if !ok {
		t.Fatal("Lookup(\"codex\") returned not-ok")
	}
	if a.Name() != "codex" {
		t.Errorf("Name() = %q, want codex", a.Name())
	}
	if a.ConfigDirName() != "codex" {
		t.Errorf("ConfigDirName = %q, want codex", a.ConfigDirName())
	}
	if !slices.Contains(agent.Names(), "codex") {
		t.Errorf("Names() = %v, want to include codex", agent.Names())
	}
}

func TestCodexImageSpec(t *testing.T) {
	a, _ := agent.Lookup("codex")
	spec := a.ImageSpec()
	if spec.VersionArg != "CODEX_VERSION" {
		t.Errorf("VersionArg = %q, want CODEX_VERSION", spec.VersionArg)
	}
	for _, want := range []string{
		`https://github.com/openai/codex/releases/download/rust-v${CODEX_VERSION}/codex-package-$(uname -m)-unknown-linux-musl.tar.gz`,
		"tar -xz -C /opt/agents-sandbox/codex",
		"ln -s ../codex/bin/codex /opt/agents-sandbox/bin/codex",
	} {
		if !strings.Contains(spec.InstallCommand, want) {
			t.Errorf("InstallCommand = %q, want it to contain %q", spec.InstallCommand, want)
		}
	}
	if spec.RequiresNode {
		t.Error("RequiresNode = true, want false (codex ships a static binary)")
	}
	if len(spec.AgentEnv) != 0 {
		t.Errorf("AgentEnv = %v, want none", spec.AgentEnv)
	}
}

func TestCodexAttachCommandRunsWithoutTheBackgroundServer(t *testing.T) {
	a, _ := agent.Lookup("codex")
	runner, ok := agent.AsAttachRunner(a)
	if !ok {
		t.Fatal("codex should implement AttachRunner")
	}
	got := runner.AttachCommand("/workspace", []string{"--model", "gpt-5"})
	want := "codex --no-daemon '--model' 'gpt-5'"
	if got != want {
		t.Errorf("AttachCommand = %q, want %q", got, want)
	}
}

func TestCodexProvisionRulesCopyConfigAndInstructions(t *testing.T) {
	assertProvisionedSet(t, "codex", ".codex",
		[]string{"config.toml", "AGENTS.md", "AGENTS.override.md", "skills/tdd/SKILL.md"},
		[]string{"auth.json", "sessions/2026/x.jsonl", "log/codex-tui.log", "history.jsonl"},
	)
}

func TestCodexVersion(t *testing.T) {
	a, _ := agent.Lookup("codex")
	provider, ok := agent.AsVersionProvider(a)
	if !ok {
		t.Fatal("codex should implement VersionProvider")
	}
	if provider.VersionCmd() != "codex --version" {
		t.Errorf("VersionCmd = %q", provider.VersionCmd())
	}
	got, err := provider.ParseVersion("codex-cli 0.164.0\n")
	if err != nil || got != "0.164.0" {
		t.Errorf("ParseVersion = %q, %v, want 0.164.0", got, err)
	}
}

func TestCodexUpgradeChecker(t *testing.T) {
	a, _ := agent.Lookup("codex")
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("codex should implement UpgradeChecker")
	}
	newer, err := checker.NewerThan("0.165.0", "0.164.0")
	if err != nil || !newer {
		t.Errorf("NewerThan(0.165.0, 0.164.0) = %v, %v, want true", newer, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checker.LatestVersion(ctx); err == nil {
		t.Error("LatestVersion with cancelled ctx should error")
	}
}

func TestCodexHasNoDaemonOrWorktree(t *testing.T) {
	a, _ := agent.Lookup("codex")
	if _, ok := agent.AsDaemonProvider(a); ok {
		t.Error("codex must not implement DaemonProvider")
	}
	if _, ok := agent.AsWorktreeProvider(a); ok {
		t.Error("codex must not implement WorktreeProvider")
	}
}

func TestCodexConfigMerger(t *testing.T) {
	a, _ := agent.Lookup("codex")
	merger, ok := agent.AsConfigMerger(a)
	if !ok {
		t.Fatal("codex should implement ConfigMerger")
	}
	if merger.SnippetPattern() != "config*.toml" {
		t.Errorf("SnippetPattern = %q, want config*.toml", merger.SnippetPattern())
	}
	if got := merger.VMConfigPath("/home/dev"); got != filepath.Join("/home/dev", ".codex", "config.toml") {
		t.Errorf("VMConfigPath = %q", got)
	}
	if names := merger.ConfigFileNames(); !slices.Equal(names, []string{"config.toml"}) {
		t.Errorf("ConfigFileNames = %v, want [config.toml]", names)
	}
}

func TestCodexAttachCommandPreservesShellSpecialPrompts(t *testing.T) {
	a, _ := agent.Lookup("codex")
	runner, _ := agent.AsAttachRunner(a)
	prompts := []string{"Explain this project's tests", "cost in $HOME; `id` && echo hi", ""}
	command := runner.AttachCommand("/workspace", prompts)
	// printf stands in for codex (after its --no-daemon flag) so the shell's word
	// splitting is observable.
	script := "codex() { shift 1; printf '[%s]' \"$@\"; }; " + command
	output, err := exec.Command("bash", "-c", script).Output()
	if err != nil {
		t.Fatalf("bash -c %q: %v", script, err)
	}
	want := "[Explain this project's tests][cost in $HOME; `id` && echo hi][]"
	if string(output) != want {
		t.Errorf("forwarded args = %s, want %s", output, want)
	}
}

// codex reads its hooks from the system config the launcher writes, so the file
// carries the launcher's defaults too. codex has no event for a failed turn, so
// it reports done and input only.
func TestCodexSystemConfigCarriesDefaultsAndHooks(t *testing.T) {
	file := reportingHooks(t, "codex")
	// The system layer's hooks are managed, so codex runs them without a trust
	// prompt. It is one file, so a base image's hooks.json is left alone.
	if file.Path != "/etc/codex/config.toml" {
		t.Errorf("path = %q", file.Path)
	}
	var config struct {
		CheckForUpdateOnStartup *bool  `toml:"check_for_update_on_startup"`
		SandboxMode             string `toml:"sandbox_mode"`
		Projects                map[string]struct {
			TrustLevel string `toml:"trust_level"`
		} `toml:"projects"`
		Hooks map[string][]struct {
			Matcher string `toml:"matcher"`
			Hooks   []struct {
				Type    string `toml:"type"`
				Command string `toml:"command"`
				Timeout int    `toml:"timeout"`
			} `toml:"hooks"`
		} `toml:"hooks"`
	}
	if err := toml.Unmarshal(file.Content, &config); err != nil {
		t.Fatalf("not valid TOML: %v\n%s", err, file.Content)
	}
	if config.CheckForUpdateOnStartup == nil || *config.CheckForUpdateOnStartup {
		t.Errorf("check_for_update_on_startup = %v, want false", config.CheckForUpdateOnStartup)
	}
	if config.SandboxMode != "danger-full-access" {
		t.Errorf("sandbox_mode = %q, want danger-full-access", config.SandboxMode)
	}
	if got := config.Projects["/workspace"].TrustLevel; got != "trusted" {
		t.Errorf(`projects."/workspace".trust_level = %q, want trusted`, got)
	}
	got := map[string]string{}
	for event, groups := range config.Hooks {
		for _, group := range groups {
			handler := group.Hooks[0]
			if handler.Timeout != 10 {
				t.Errorf("%s: timeout = %d, want 10", event, handler.Timeout)
			}
			_, verb, _ := strings.Cut(handler.Command, " notify-hook ")
			got[event+" "+group.Matcher] = handler.Type + " " + verb
		}
	}
	questionMatcher := "^request_user_input(_async)?$"
	want := map[string]string{
		"Stop ":                         "command done",
		"PermissionRequest ":            "command input",
		"PreToolUse " + questionMatcher: "command input",
	}
	if !maps.Equal(got, want) {
		t.Errorf("hooks = %v, want %v", got, want)
	}
	question := regexp.MustCompile(questionMatcher)
	for tool, matches := range map[string]bool{
		"request_user_input": true, "request_user_input_async": true, "exec_command": false,
	} {
		if question.MatchString(tool) != matches {
			t.Errorf("%s: matched = %v", tool, !matches)
		}
	}
}
