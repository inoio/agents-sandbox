package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
)

func TestConfigAgentPrintsMergedAndHostFiles(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	snippetPath := filepath.Join(
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName())),
		"opencode-x.json5",
	)
	testutil.WritePath(t, snippetPath, `{"model":"x"}`)

	// A host opencode.jsonc plus a non-config file exercise both statuses.
	// The host home comes from the config-paths seam so the write stays in the
	// per-test temp tree instead of the developer's real ~/.config/opencode.
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	hostOcDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostOcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, filepath.Join(hostOcDir, "opencode.jsonc"), `{"model":"host"}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, `"model": "x"`) {
		t.Errorf("expected merged model in output, got:\n%s", joined)
	}
	if !strings.Contains(joined, "merged files:") {
		t.Errorf("expected merged files listing header, got:\n%s", joined)
	}
	if !strings.Contains(joined, snippetPath) {
		t.Errorf("expected merged source path %q in output, got:\n%s", snippetPath, joined)
	}
	if !strings.Contains(joined, "opencode.jsonc") {
		t.Errorf("expected host drop-in file in output, got:\n%s", joined)
	}
	if !strings.Contains(joined, "agent: opencode2") {
		t.Errorf("expected the agent header line, got:\n%s", joined)
	}
	sawSkipped := false
	for _, line := range ui.OutCalls {
		if strings.HasPrefix(line, "  skipped ") {
			sawSkipped = true
		}
	}
	if !sawSkipped {
		t.Errorf("expected a 'skipped' host-file status, got:\n%s", joined)
	}
}

// TestConfigAgentNoSnippetsMarksReconciledMainConfigMerged pins that the host
// drop-in at the agent's main config path is reported as merged even without
// snippets: it is reconciled with the agent's own settings, not copied verbatim,
// and the doc says so. The no-snippets notice must not claim no merged config is
// provisioned while that listing calls it merged.
func TestConfigAgentNoSnippetsMarksReconciledMainConfigMerged(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")

	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	hostDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, filepath.Join(hostDir, "opencode.jsonc"), `{"model":"host"}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "No snippet files found") {
		t.Errorf("expected the no-snippets notice, got:\n%s", joined)
	}
	mainConfig := filepath.Join(reprovision.VMHomeDir, ".config", "opencode", "opencode.jsonc")
	sawMerged := false
	for _, line := range ui.OutCalls {
		if strings.HasPrefix(line, "  merged ") && strings.Contains(line, mainConfig) {
			sawMerged = true
		}
	}
	if !sawMerged {
		t.Errorf("expected the reconciled main config %s to be 'merged', got:\n%s", mainConfig, joined)
	}
	if strings.Contains(joined, "no merged config is provisioned") {
		t.Errorf("the no-snippets notice contradicts the 'merged' listing:\n%s", joined)
	}
}

func TestConfigAgentWithSnippetsListsHostConfigFamilyAsSkipped(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")
	snippetDir := filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(snippetDir, 0o700))
	testutil.WritePath(t, filepath.Join(snippetDir, "opencode-model.json"),
		`{"model":"snippet"}`)
	hostHome, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	hostDir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(hostDir, 0o700))
	testutil.WritePath(t, filepath.Join(hostDir, "opencode.json"), `{"model":"host"}`)

	require.NoError(t, cmd.Execute())

	var statuses []string
	for _, line := range ui.OutCalls {
		if strings.Contains(line, "  ->  "+filepath.Join(reprovision.VMHomeDir, ".config", "opencode")) {
			statuses = append(statuses, strings.Fields(line)[0])
		}
	}
	require.Equal(t, []string{"skipped"}, statuses, strings.Join(ui.OutCalls, "\n"))
}

func TestConfigProvisionIntoTheHostHomeKeepsHostConfigFiles(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "provision")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")
	snippetDir := filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(snippetDir, 0o700))
	testutil.WritePath(t, filepath.Join(snippetDir, "opencode-model.json"),
		`{"model":"snippet"}`)
	hostHome, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	hostFile := filepath.Join(hostHome, ".config", "opencode", "opencode.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
	testutil.WritePath(t, hostFile, `{"theme":"host"}`)
	cmd.SetArgs([]string{"config", "provision", "--target", hostHome})

	require.NoError(t, cmd.Execute())

	content, err := os.ReadFile(hostFile)
	require.NoError(t, err)
	require.JSONEq(t, `{"theme":"host"}`, string(content))
}

func TestConfigHomeListsMappings(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "home")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "home:\n  .gitconfig:\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config home: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "/home/dev/.gitconfig") {
		t.Errorf("expected home target in output, got:\n%s", joined)
	}
	for _, line := range ui.OutCalls {
		parts := strings.SplitN(line, "  <-  ", 2)
		if len(parts) == 2 && (parts[0] == "" || parts[1] == "" || parts[0] == parts[1]) {
			t.Errorf("mapping line must join two distinct values, got %q", line)
		}
	}
}

func TestConfigHomeRejectsReservedMergedConfigTarget(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "home")
	testutil.WriteFile(
		t,
		configpaths.Get().UserConfigDir(),
		"config.yaml",
		"home:\n  .config/opencode/opencode.jsonc:\n",
	)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected an error for a reserved home target")
	}
	if !strings.Contains(err.Error(), "reserved") {
		t.Errorf("expected 'reserved' in error, got: %v", err)
	}
}

func TestConfigHomeNotFoundManifest(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "home")
	if err := os.MkdirAll(configpaths.Get().UserConfigDir(), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config home: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "No home configuration found.") {
		t.Errorf("expected not-found message, got:\n%s", joined)
	}
}

func TestConfigHomeEmptyManifest(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "home")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "home:\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config home: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "No home mappings.") {
		t.Errorf("expected empty-manifest message, got:\n%s", joined)
	}
	if strings.Contains(joined, "No home configuration found.") {
		t.Errorf("found misleading not-found message for an existing empty home config:\n%s", joined)
	}
}

func TestConfigHomeShowsGroupMappings(t *testing.T) {
	outerConfigDir, _ := configPathsGroupFixture(t)
	testutil.WriteFile(t, outerConfigDir, "group-target.txt", "group-home\n")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n  .group-target.txt: group-target.txt\n")
	approveGroupConfigs(t)
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdHome}, ui); err != nil {
		t.Fatalf("config home: %v", err)
	}

	want := fmt.Sprintf("%s  <-  %s", "/home/dev/.group-target.txt", filepath.Join(outerConfigDir, "group-target.txt"))
	if !slices.Contains(ui.OutCalls, want) {
		t.Errorf("config home output = %q, want %q", ui.OutCalls, want)
	}
}

func TestConfigHomeOmitsUnapprovedGroup(t *testing.T) {
	outerConfigDir, _ := configPathsGroupFixture(t)
	userConfigDir := configpathstest.CreateDir(configpaths.Get().UserConfigDir())
	testutil.WriteFile(t, userConfigDir, "generic-target.txt", "generic-home\n")
	testutil.WriteFile(t, userConfigDir, "config.yaml",
		"home:\n  .generic-target.txt: generic-target.txt\n")
	testutil.WriteFile(t, outerConfigDir, "group-target.txt", "group-home\n")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n  .group-target.txt: group-target.txt\n")
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdHome}, ui); err != nil {
		t.Fatalf("config home: %v", err)
	}

	genericWant := fmt.Sprintf(
		"%s  <-  %s",
		"/home/dev/.generic-target.txt",
		filepath.Join(userConfigDir, "generic-target.txt"),
	)
	if !slices.Contains(ui.OutCalls, genericWant) {
		t.Errorf("config home output = %q, want the generic mapping %q", ui.OutCalls, genericWant)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if strings.Contains(joined, "/home/dev/.group-target.txt") ||
		strings.Contains(joined, filepath.Join(outerConfigDir, "group-target.txt")) {
		t.Errorf("config home printed the unapproved group mapping:\n%s", joined)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, outerConfigDir) || !strings.Contains(warnings, "not approved yet") {
		t.Errorf("WarnCalls = %q, want the unapproved group named", ui.WarnCalls)
	}
}

func TestConfigAgentNoSnippetFiles(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	a, _ := agent.Lookup("opencode2")
	if err := os.MkdirAll(
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName())),
		0o755,
	); err != nil {
		t.Fatal(err)
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "No snippet files found; no snippets are merged into the agent's main config.") {
		t.Errorf("expected the no-snippets message to name what is not merged, got:\n%s", joined)
	}
	if strings.Contains(joined, "no merged config is provisioned") {
		t.Errorf("the no-snippets message claims no merged config while the main config is reconciled:\n%s", joined)
	}
	if strings.Contains(joined, "mirror files:") {
		t.Errorf("did not expect a mirror files section with no mirror files:\n%s", joined)
	}
}

// TestConfigAgentErrorsAboutUnparsableSnippet pins that a snippet which cannot
// be parsed is named in an error (not a warning) and the report does not claim
// no snippet exists.
func TestConfigAgentErrorsAboutUnparsableSnippet(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	a, _ := agent.Lookup("opencode2")
	snippetPath := filepath.Join(
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName())),
		"opencode-bad.json5",
	)
	testutil.WritePath(t, snippetPath, "{ this is not valid json5")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if strings.Contains(joined, "No snippet files found") {
		t.Errorf("report claims no snippet exists though one was found and skipped:\n%s", joined)
	}
	if !strings.Contains(joined, "No snippet file could be merged") {
		t.Errorf("expected the all-skipped message, got:\n%s", joined)
	}
	if !strings.Contains(joined, "see the errors above") {
		t.Errorf("expected the all-skipped message to point at the errors, got:\n%s", joined)
	}
	if !slices.ContainsFunc(ui.ErrorCalls, func(c termiotest.ErrorCall) bool {
		return strings.Contains(c.Msg, snippetPath)
	}) {
		t.Errorf("ErrorCalls = %v, want an error naming %s", ui.ErrorCalls, snippetPath)
	}
	if strings.Contains(strings.Join(ui.WarnCalls, "\n"), snippetPath) {
		t.Errorf("WarnCalls = %v, want no warning naming %s", ui.WarnCalls, snippetPath)
	}
}

// TestConfigAgentPrintsMergedDespiteSkippedSnippet pins the mixed case behind
// the docs claim: when one matching snippet parses and another does not, the
// unparsable one is reported as an error and skipped, and the merged config is
// still printed rather than reported as no snippet merged.
func TestConfigAgentPrintsMergedDespiteSkippedSnippet(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	snippetDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WriteFile(t, snippetDir, "opencode-model.json5", `{"model":"x"}`)
	badSnippet := filepath.Join(snippetDir, "opencode-bad.json5")
	testutil.WritePath(t, badSnippet, "{ this is not valid json5")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, `"model": "x"`) {
		t.Errorf("expected the merged config of the valid snippet, got:\n%s", joined)
	}
	if strings.Contains(joined, "No snippet file could be merged") {
		t.Errorf("report claims no snippet merged though one did:\n%s", joined)
	}
	if !slices.ContainsFunc(ui.ErrorCalls, func(c termiotest.ErrorCall) bool {
		return strings.Contains(c.Msg, badSnippet)
	}) {
		t.Errorf("ErrorCalls = %v, want an error naming %s", ui.ErrorCalls, badSnippet)
	}
}

// TestConfigAgentRejectsTwoArgs pins the config-agent arity bound with two
// otherwise-valid agent names, so the error can only be the arity check.
func TestConfigAgentRejectsTwoArgs(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "agent", "pi", "claude-code")
	if err := cmd.Execute(); err == nil {
		t.Error("expected an error for two positional args")
	}
}

// TestConfigAgentSameFlagAndPositionalNotAmbiguous pins that an identical
// --agent and positional argument is not treated as a conflict.
func TestConfigAgentSameFlagAndPositionalNotAmbiguous(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "agent", "--agent", "pi", "pi")
	if err := cmd.Execute(); err != nil {
		t.Errorf("identical --agent and positional must not be ambiguous, got %v", err)
	}
}

// TestProvisionHostConfigEnabledReadsResolver pins that a resolver's setting is
// returned rather than a hard-coded false.
func TestProvisionHostConfigEnabledReadsResolver(t *testing.T) {
	r := launcherconfig.NewResolverWithConfig(launcherconfig.Config{ProvisionHostConfig: true})
	cmd := &cobra.Command{}
	cmd.SetContext(context.WithValue(context.Background(), (*launcherConfigKey)(nil), r))
	if !provisionHostConfigEnabled(cmd) {
		t.Error("provisionHostConfigEnabled() = false, want the resolver's true")
	}
}

func TestConfigAgentFlag(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "--agent", "pi")
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent --agent pi: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "pi") {
		t.Errorf("expected output to reference pi, got %q", joined)
	}
}

func TestConfigAgentCodexPrintsMergedTOML(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "codex")
	a, _ := agent.Lookup("codex")
	testutil.WriteFile(
		t,
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName())),
		"config-model.toml",
		"model = \"gpt-5\"\n",
	)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent codex: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{"config-model.toml", "model = 'gpt-5'", "merged agent config:"} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

// TestConfigAgentOhMyPiMergesBothYAMLExtensions verifies that oh-my-pi
// snippets under either YAML extension merge into one YAML document.
func TestConfigAgentOhMyPiMergesBothYAMLExtensions(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "oh-my-pi")
	a, _ := agent.Lookup("oh-my-pi")
	dir := configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName()))
	testutil.WriteFile(t, dir, "config-model.yml", "modelRoles:\n  default: anthropic/claude\n")
	testutil.WriteFile(t, dir, "config-startup.yaml", "startup:\n  quiet: true\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent oh-my-pi: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"config-model.yml", "config-startup.yaml", "merged agent config:",
		"default: anthropic/claude", "quiet: true",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

// TestConfigAgentKimiCodeMergesTOMLSnippets verifies that kimi-code snippets
// merge into one TOML document.
func TestConfigAgentKimiCodeMergesTOMLSnippets(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "kimi-code")
	a, _ := agent.Lookup("kimi-code")
	dir := configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName()))
	testutil.WriteFile(t, dir, "config-model.toml", "default_model = \"kimi-code/k3\"\n")
	testutil.WriteFile(t, dir, "config-provider.toml",
		"[providers.moonshot]\ntype = \"kimi\"\napi_key_env = \"MOONSHOT_API_KEY\"\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent kimi-code: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"config-model.toml", "config-provider.toml", "merged agent config:",
		"default_model = 'kimi-code/k3'", "[providers.moonshot]", "api_key_env = 'MOONSHOT_API_KEY'",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

// TestConfigAgentQwenCodeMergesJSONSnippets verifies that qwen-code snippets
// merge into one settings.json document, with a provider key referenced from the
// environment instead of written inline.
func TestConfigAgentQwenCodeMergesJSONSnippets(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "qwen-code")
	a, _ := agent.Lookup("qwen-code")
	dir := configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName()))
	testutil.WriteFile(t, dir, "settings-ui.json", `{"general":{"vimMode":true}}`+"\n")
	testutil.WriteFile(t, dir, "settings-auth.json",
		`{"security":{"auth":{"selectedType":"openai"}},"model":{"name":"qwen3-coder-plus"}}`+"\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent qwen-code: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"settings-ui.json", "settings-auth.json", "merged agent config:",
		`"vimMode": true`, `"selectedType": "openai"`, `"name": "qwen3-coder-plus"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

func TestConfigAgentAmbiguousFlagAndPositional(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "agent", "--agent", "pi", "claude-code")
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("expected ambiguous error, got %v", err)
	}
}

func TestConfigAgentUnknownAgent(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "agent", "bogus")
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected an error for an unknown agent")
	}
	if want := "must be one of " + strings.Join(agent.AdvertisedNames(), ", "); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want the advertised agents %q", err, want)
	}
}

func TestConfigAgentRejectsRemovedOpencode(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "agent", "opencode")
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Fatalf("config agent opencode error = %v, want removed-profile error", err)
	}
}

// TestConfigProvisionMaterializesAgentConfigIntoTarget pins the host-target
// materializer at the command boundary: the agent's provisioned merged config
// lands as a real file under --target, mapped from the VM home.
func TestConfigProvisionMaterializesAgentConfigIntoTarget(t *testing.T) {
	target := t.TempDir()
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, target)
	snippetDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WriteFile(t, snippetDir, "opencode-model.json5", `{"model":"x"}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config provision: %v", err)
	}
	dest := filepath.Join(target, ".config", "opencode", "opencode.jsonc")
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read materialized merged config %s: %v", dest, err)
	}
	if !strings.Contains(string(got), `"model": "x"`) {
		t.Errorf("materialized config = %q, want the merged snippet", got)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "opencode2") || !strings.Contains(joined, target) {
		t.Errorf("InfoCalls = %v, want the agent and target named", ui.InfoCalls)
	}
}

// TestConfigProvisionRequiresTarget pins that the command refuses to run
// without a destination directory.
func TestConfigProvisionRequiresTarget(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdConfig, cmdProvision)
	err := cmd.Execute()
	if err == nil {
		t.Fatal("config provision without --target = nil error, want an error")
	}
	if !strings.Contains(err.Error(), flagTarget) {
		t.Errorf("config provision error = %v, want it to name --%s", err, flagTarget)
	}
}

func TestConfigProvisionKeepsARenewingLogin(t *testing.T) {
	target := t.TempDir()
	cmd, _ := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, target, "codex")
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(
		t,
		dir,
		"config.yaml",
		"home:\n  .codex/auth.json:\n    source: auth.json\n    keep-login: true\n",
	)
	testutil.WriteFile(t, dir, "auth.json", `{"auth_mode":"apikey","OPENAI_API_KEY":"placeholder"}`)
	current := `{"tokens":{"refresh_token":"renew-me"}}`
	testutil.WriteFile(t, configpathstest.CreateDir(filepath.Join(target, ".codex")), "auth.json", current)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(target, ".codex", "auth.json"))
	if err != nil || string(got) != current {
		t.Fatalf("config provision replaced the renewing login: %q, %v", got, err)
	}
}

// TestConfigProvisionRejectsUnknownAgent pins that config provision propagates
// an unresolvable agent rather than materializing a default's config.
func TestConfigProvisionRejectsUnknownAgent(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, t.TempDir(), "bogus")
	if err := cmd.Execute(); err == nil {
		t.Fatal("config provision with an unknown agent = nil error, want an error")
	}
}

// TestConfigProvisionRejectsTwoArgs pins the provision arity bound with two
// otherwise-valid agent names, so the error can only be the arity check.
func TestConfigProvisionRejectsTwoArgs(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, t.TempDir(), "pi", "claude-code")
	if err := cmd.Execute(); err == nil {
		t.Error("expected an error for two positional args")
	}
}

// TestConfigProvisionPropagatesAConfigLoadFailure pins that a config read
// failure (here an escaping home manifest) is returned rather than materializing
// a partial tree.
func TestConfigProvisionPropagatesAConfigLoadFailure(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, t.TempDir())
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "home:\n  ../escape:\n")

	err := cmd.Execute()
	if err == nil {
		t.Fatal("config provision over an escaping home manifest = nil error, want the load failure")
	}
	if !strings.Contains(err.Error(), "escapes the home directory") {
		t.Errorf("config provision error = %v, want the home-manifest failure", err)
	}
}

// TestConfigProvisionPropagatesAMaterializeFailure pins that a target the
// materializer cannot write into fails the command rather than reporting
// success.
func TestConfigProvisionPropagatesAMaterializeFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd, _ := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, filepath.Join(blocker, "sub"))
	snippetDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WriteFile(t, snippetDir, "opencode-model.json5", `{"model":"x"}`)

	if err := cmd.Execute(); err == nil {
		t.Fatal("config provision into a blocked target = nil error, want the materialize failure")
	}
}

// TestConfigProvisionAgentFlagSelectsTheAgent pins the --agent flag on the
// provision command: it selects the agent whose config is materialized rather
// than falling back to the default.
func TestConfigProvisionAgentFlagSelectsTheAgent(t *testing.T) {
	target := t.TempDir()
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagAgent, "pi", "--"+flagTarget, target)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config provision --agent pi: %v", err)
	}
	if joined := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(joined, "pi") {
		t.Errorf("InfoCalls = %v, want the selected agent named", ui.InfoCalls)
	}
}

// TestConfigProvisionPositionalAgentArg pins the single positional-agent form,
// so the arity bound accepts one argument rather than rejecting everything.
func TestConfigProvisionPositionalAgentArg(t *testing.T) {
	target := t.TempDir()
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdProvision, "--"+flagTarget, target, "pi")
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config provision pi: %v", err)
	}
	if joined := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(joined, "pi") {
		t.Errorf("InfoCalls = %v, want the positional agent named", ui.InfoCalls)
	}
}

func TestConfigHomeManifestError(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "home")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "home:\n  ../escape:\n")

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected an error for an escaping home target")
	}
	if !strings.Contains(err.Error(), "escapes the home directory") {
		t.Errorf("expected 'escapes the home directory' error, got: %v", err)
	}
}

func TestConfigAgentPrintsMirrorFiles(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "opencode2")
	agentDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WriteFile(t, agentDir, "tui.json", `{"theme":"dark"}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "mirror files:") {
		t.Errorf("expected mirror files section, got:\n%s", joined)
	}
	if !strings.Contains(joined, filepath.Join(agentDir, "tui.json")) {
		t.Errorf("expected mirror source path, got:\n%s", joined)
	}
	if !strings.Contains(joined, "/home/dev/.config/opencode/tui.json") {
		t.Errorf("expected mirror VM path, got:\n%s", joined)
	}
}

func TestProvisionHostConfigEnabledDefaultsFalseWithoutResolver(t *testing.T) {
	if provisionHostConfigEnabled(&cobra.Command{}) {
		t.Error("provisionHostConfigEnabled() = true, want false without a resolver")
	}
}

// mustOpencode2 returns the built-in opencode2 agent profile, failing the test
// if it is not registered.
func mustOpencode2(t *testing.T) agent.Agent {
	t.Helper()
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	return a
}

func TestConfigAgentOpencode2ShowsLegacyFallback(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "--agent", "opencode2")
	legacy := filepath.Join(configpaths.Get().UserConfigDir(), "opencode")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, legacy, "opencode-model.json", `{"model":"legacy"}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent --agent opencode2: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "legacy fallback") {
		t.Errorf("expected the config-agent output to flag the legacy fallback, got:\n%s", joined)
	}
}

func TestConfigAgentOpencode2UsesOwnDir(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "--agent", "opencode2")
	srcDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WriteFile(t, srcDir, "opencode-model.json", `{"model":"v2"}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent --agent opencode2: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, `"model": "v2"`) {
		t.Errorf("opencode2 config agent did not read its own dir, got:\n%s", joined)
	}
	if !strings.Contains(joined, srcDir) {
		t.Errorf("expected the opencode2 source dir %q in output, got:\n%s", srcDir, joined)
	}
	projDir := filepath.Join(configpaths.Get().ProjectConfigDirAbs(), "opencode2")
	if !strings.Contains(joined, projDir) {
		t.Errorf("expected the absolute opencode2 project dir %q in output, got:\n%s", projDir, joined)
	}
}

// TestConfigSlugFromContextReturnsResolverSlug pins the populated branch: a
// context carrying a resolver yields exactly the resolver's effective per-slug
// config slug, so the run boundary forwards the slug the resolver read.
func TestConfigSlugFromContextReturnsResolverSlug(t *testing.T) {
	r := launcherconfig.NewResolverWithConfig(launcherconfig.Config{ConfigSlug: "widget-bbb"})
	ctx := context.WithValue(context.Background(), (*launcherConfigKey)(nil), r)

	if got := configSlugFromContext(ctx); got != "widget-bbb" {
		t.Errorf("configSlugFromContext = %q, want %q", got, "widget-bbb")
	}
}

// TestConfigSlugFromContextEmptyWithoutResolver covers the no-resolver fallback:
// a context that never carried a resolver yields an empty slug rather than
// panicking, so a caller can treat "no resolver" as "no per-slug scope".
func TestConfigSlugFromContextEmptyWithoutResolver(t *testing.T) {
	if got := configSlugFromContext(context.Background()); got != "" {
		t.Errorf("configSlugFromContext(no resolver) = %q, want empty", got)
	}
}

func TestConfigAgentMarksMissingConfigDirs(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "--agent", "opencode2")
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent --agent opencode2: %v", err)
	}
	cp := configpaths.Get()
	userDir := filepath.Join(cp.UserConfigDir(), "opencode2")
	projectDir := filepath.Join(cp.ProjectConfigDirAbs(), "opencode2")
	want := []string{
		"config dirs (primary):",
		fmt.Sprintf("  user: %q (missing)", userDir),
		fmt.Sprintf("  project: %q (missing)", projectDir),
	}
	for _, line := range want {
		if !slices.Contains(ui.OutCalls, line) {
			t.Errorf("expected line %q, got:\n%s", line, strings.Join(ui.OutCalls, "\n"))
		}
	}
	for _, line := range ui.OutCalls {
		if strings.HasPrefix(line, "  group:") {
			t.Errorf("no-group output must not label a dir group: %q", line)
		}
	}
}

func TestConfigAgentShowsGroupAndUserDirs(t *testing.T) {
	outerConfigDir, innerConfigDir := configPathsGroupFixture(t)
	cp := configpaths.Get()
	slug := git.MustRepoSlug()
	genericDir := configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), "opencode2"))
	outerDir := configpathstest.CreateDir(filepath.Join(outerConfigDir, "opencode2"))
	innerDir := configpathstest.CreateDir(filepath.Join(innerConfigDir, "opencode2"))
	perSlugDir := configpathstest.CreateDir(filepath.Join(cp.UserSlugConfigDir(slug), "opencode2"))
	projectDir := configpathstest.CreateDir(filepath.Join(cp.ProjectConfigDirAbs(), "opencode2"))
	testutil.WriteFile(t, outerDir, "opencode-model.json", `{"model":"group-model"}`)
	approveGroupConfigs(t)
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdAgent, "opencode2"}, ui); err != nil {
		t.Fatalf("config agent opencode2: %v", err)
	}

	want := []string{
		fmt.Sprintf("  user: %q", genericDir),
		fmt.Sprintf("  group: %q", outerDir),
		fmt.Sprintf("  group: %q", innerDir),
		fmt.Sprintf("  user: %q", perSlugDir),
		fmt.Sprintf("  project: %q", projectDir),
	}
	cursor := 0
	for _, line := range want {
		offset := slices.Index(ui.OutCalls[cursor:], line)
		if offset < 0 {
			t.Fatalf("stdout missing %q in order; got:\n%s", line, strings.Join(ui.OutCalls, "\n"))
		}
		cursor += offset + 1
	}
	if joined := strings.Join(ui.OutCalls, "\n"); !strings.Contains(joined, `"model": "group-model"`) {
		t.Errorf("expected the group snippet merged, got:\n%s", joined)
	}
}

func TestConfigDirLabelDefaultsToUser(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kinds []configpaths.ScopeKind
		index int
		want  string
	}{
		{name: "no kinds", index: 0, want: "user"},
		{name: "short kinds", kinds: []configpaths.ScopeKind{configpaths.ScopeGroup}, index: 1, want: "user"},
		{name: "generic user", kinds: []configpaths.ScopeKind{configpaths.ScopeGenericUser}, index: 0, want: "user"},
		{name: "group", kinds: []configpaths.ScopeKind{configpaths.ScopeGroup}, index: 0, want: "group"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := configDirLabel(tc.kinds, tc.index); got != tc.want {
				t.Errorf("configDirLabel = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConfigAgentOmitsUnapprovedGroup(t *testing.T) {
	_, groupConfig := newGroupGateFixture(t)
	agentDir := configpathstest.CreateDir(filepath.Join(groupConfig, "opencode2"))
	testutil.WriteFile(t, agentDir, "opencode-model.json", `{"model":"group-model"}`)
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdAgent}, ui); err != nil {
		t.Fatalf("config agent: %v", err)
	}

	for _, line := range ui.OutCalls {
		if strings.HasPrefix(line, "  group:") {
			t.Errorf("unapproved group dir must not be listed: %q", line)
		}
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, groupConfig) || !strings.Contains(warnings, "not approved yet") {
		t.Errorf("WarnCalls = %q, want the unapproved group named", ui.WarnCalls)
	}
}

func TestConfigProvisionMaterializesApprovedGroupAgentConfig(t *testing.T) {
	outerConfigDir, _ := configPathsGroupFixture(t)
	outerDir := configpathstest.CreateDir(filepath.Join(outerConfigDir, "opencode2"))
	testutil.WriteFile(t, outerDir, "opencode-model.json", `{"model":"group-model"}`)
	approveGroupConfigs(t)
	target := t.TempDir()
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdProvision, "--" + flagTarget, target, "opencode2"}, ui); err != nil {
		t.Fatalf("config provision: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(target, ".config", "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("read materialized merged config: %v", err)
	}
	if !strings.Contains(string(got), "group-model") {
		t.Errorf("materialized config = %q, want the group value", got)
	}
}

func TestConfigProvisionOmitsUnapprovedGroupAgentConfig(t *testing.T) {
	outerConfigDir, _ := configPathsGroupFixture(t)
	outerDir := configpathstest.CreateDir(filepath.Join(outerConfigDir, "opencode2"))
	testutil.WriteFile(t, outerDir, "opencode-model.json", `{"model":"group-model"}`)
	target := t.TempDir()
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdProvision, "--" + flagTarget, target, "opencode2"}, ui); err != nil {
		t.Fatalf("config provision: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(target, ".config", "opencode", "opencode.jsonc"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read materialized merged config: %v", err)
	}
	if strings.Contains(string(got), "group-model") {
		t.Errorf("materialized config = %q, must omit the unapproved group value", got)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, outerConfigDir) || !strings.Contains(warnings, "not approved yet") {
		t.Errorf("WarnCalls = %q, want the unapproved group named", ui.WarnCalls)
	}
}

func TestConfigProvisionMaterializesApprovedGroupHomeFile(t *testing.T) {
	outerConfigDir, _ := configPathsGroupFixture(t)
	groupConfigPath := filepath.Join(outerConfigDir, "config.yaml")
	groupSourcePath := filepath.Join(outerConfigDir, "group-target.txt")
	testutil.WriteFile(t, outerConfigDir, "group-target.txt", "group-home\n")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n  .group-target.txt: group-target.txt\n")
	approveGroupConfigs(t)
	configBefore, err := os.ReadFile(groupConfigPath)
	require.NoError(t, err)
	sourceBefore, err := os.ReadFile(groupSourcePath)
	require.NoError(t, err)
	target := t.TempDir()
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdProvision, "--" + flagTarget, target}, ui); err != nil {
		t.Fatalf("config provision: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(target, ".group-target.txt"))
	if err != nil {
		t.Fatalf("read materialized group home file: %v", err)
	}
	if string(got) != "group-home\n" {
		t.Errorf("materialized group home file = %q, want %q", got, "group-home\n")
	}
	configAfter, err := os.ReadFile(groupConfigPath)
	require.NoError(t, err)
	if !bytes.Equal(configBefore, configAfter) {
		t.Errorf("group config bytes changed: before %q after %q", configBefore, configAfter)
	}
	sourceAfter, err := os.ReadFile(groupSourcePath)
	require.NoError(t, err)
	if !bytes.Equal(sourceBefore, sourceAfter) {
		t.Errorf("group source bytes changed: before %q after %q", sourceBefore, sourceAfter)
	}
}

func TestConfigProvisionOmitsUnapprovedGroupHomeFile(t *testing.T) {
	outerConfigDir, _ := configPathsGroupFixture(t)
	userConfigDir := configpathstest.CreateDir(configpaths.Get().UserConfigDir())
	testutil.WriteFile(t, userConfigDir, "generic-target.txt", "generic-home\n")
	testutil.WriteFile(t, userConfigDir, "config.yaml",
		"home:\n  .generic-target.txt: generic-target.txt\n")
	groupConfigPath := filepath.Join(outerConfigDir, "config.yaml")
	groupSourcePath := filepath.Join(outerConfigDir, "group-target.txt")
	testutil.WriteFile(t, outerConfigDir, "group-target.txt", "group-home\n")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n  .group-target.txt: group-target.txt\n")
	configBefore, err := os.ReadFile(groupConfigPath)
	require.NoError(t, err)
	sourceBefore, err := os.ReadFile(groupSourcePath)
	require.NoError(t, err)
	target := t.TempDir()
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdProvision, "--" + flagTarget, target}, ui); err != nil {
		t.Fatalf("config provision: %v", err)
	}

	genericGot, err := os.ReadFile(filepath.Join(target, ".generic-target.txt"))
	if err != nil {
		t.Fatalf("read materialized generic home file: %v", err)
	}
	if string(genericGot) != "generic-home\n" {
		t.Errorf("materialized generic home file = %q, want %q", genericGot, "generic-home\n")
	}
	if _, err := os.Stat(filepath.Join(target, ".group-target.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unapproved group home file stat error = %v, want not exist", err)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, outerConfigDir) || !strings.Contains(warnings, "not approved yet") {
		t.Errorf("WarnCalls = %q, want the unapproved group named", ui.WarnCalls)
	}
	configAfter, err := os.ReadFile(groupConfigPath)
	require.NoError(t, err)
	if !bytes.Equal(configBefore, configAfter) {
		t.Errorf("group config bytes changed: before %q after %q", configBefore, configAfter)
	}
	sourceAfter, err := os.ReadFile(groupSourcePath)
	require.NoError(t, err)
	if !bytes.Equal(sourceBefore, sourceAfter) {
		t.Errorf("group source bytes changed: before %q after %q", sourceBefore, sourceAfter)
	}
}

func TestConfigAgentDoesNotMarkExistingConfigDir(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "--agent", "opencode2")
	userDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent --agent opencode2: %v", err)
	}
	projectDir := filepath.Join(configpaths.Get().ProjectConfigDirAbs(), "opencode2")
	want := []string{
		"config dirs (primary):",
		fmt.Sprintf("  user: %q", userDir),
		fmt.Sprintf("  project: %q (missing)", projectDir),
	}
	for _, line := range want {
		if !slices.Contains(ui.OutCalls, line) {
			t.Errorf("expected line %q, got:\n%s", line, strings.Join(ui.OutCalls, "\n"))
		}
	}
}

// TestResolveConfigAgentName pins that `config agent` without an argument
// shows the configured agent, and the default agent when none is configured.
func TestResolveConfigAgentName(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config launcherconfig.Config
		want   string
	}{
		{name: "configured agent", config: launcherconfig.Config{Agent: "pi"}, want: "pi"},
		{name: "no agent configured", want: defaultAgentName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := buildConfigAgentCmd(&termiotest.Mock{})
			cmd.SetContext(context.WithValue(context.Background(), (*launcherConfigKey)(nil),
				launcherconfig.NewResolverWithConfig(tc.config)))

			name, err := resolveConfigAgentName(cmd, nil)
			if err != nil || name != tc.want {
				t.Errorf("resolveConfigAgentName = %q, %v; want %q", name, err, tc.want)
			}
		})
	}
}

// TestReservedHomeConfigTargets pins the home-relative path an agent's merged
// config occupies, which home provisioning must not overwrite: none for an
// agent without merged config, none when the path does not relate to the home.
func TestReservedHomeConfigTargets(t *testing.T) {
	opencode, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	for _, tc := range []struct {
		name  string
		agent agent.Agent
		home  string
		want  []string
	}{
		{name: "merged config", agent: opencode, home: "/home/dev", want: []string{".config/opencode/opencode.jsonc"}},
		{name: "no merged config", agent: noDaemonAgent{name: "nod"}, home: "/home/dev"},
		{name: "path not under the home", agent: relErrConfigMerger{noDaemonAgent{name: "x"}}, home: "/different/home"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reservedHomeConfigTargets(tc.agent, tc.home); !slices.Equal(got, tc.want) {
				t.Errorf("reservedHomeConfigTargets = %v, want %v", got, tc.want)
			}
		})
	}
}

// relErrConfigMerger is an Agent that implements ConfigMerger but whose
// VMConfigPath returns a relative path, so filepath.Rel fails against an
// absolute home.
type relErrConfigMerger struct{ noDaemonAgent }

func (relErrConfigMerger) SnippetPattern() string { return "" }

func (relErrConfigMerger) VMConfigPath(_ string) string { return "relative/path" }

func (relErrConfigMerger) ConfigFileNames() []string { return nil }

// TestConfigAgentRejectsAHomeTargetOutsideTheHome pins that `config agent`
// refuses a home manifest entry that would escape the home directory.
func TestConfigAgentRejectsAHomeTargetOutsideTheHome(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "config", "agent", "opencode2")
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "home:\n  ../escape:\n")

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `home manifest target "../escape" escapes the home directory`) {
		t.Fatalf("error = %v, want the escaping target refused", err)
	}
}

// stubPrepareMSBRuntime replaces the runtime preparer, so a command the preflight
// treats as runtime-needing (config learn inspects a volume) does not install the
// runtime in a test.
func stubPrepareMSBRuntime(t *testing.T) {
	t.Helper()
	old := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return nil }
	t.Cleanup(func() { prepareMSBRuntime = old })
}

// enableLearnMode switches the experimental.learn-mode gate on for a command
// test, so a learn surface runs its real path instead of the gate refusal. It
// sets the derived env var, which the resolver reads when it is built.
func enableLearnMode(t *testing.T) {
	t.Helper()
	t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE", "true")
}

// enableStrictConfigTransfer switches experimental.strict-config-transfer on
// through its derived env var, so the first-run seed of an agent with a
// reviewed transfer policy takes the strict path.
func enableStrictConfigTransfer(t *testing.T) {
	t.Helper()
	t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER", "true")
}

// setupConfigLearnFixtures builds the root command for a `config learn` test
// with an interactive terminal and experimental.learn-mode left unset.
func setupConfigLearnFixtures(t *testing.T) (*cobra.Command, *termiotest.Mock) {
	t.Helper()
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdLearn)
	ui.IsInteractiveResult = true
	return cmd, ui
}

// TestConfigLearnReviewsARecordedSessionWithoutTheSetting pins that a session
// recorded by `run --learn` is reviewable while experimental.learn-mode is off,
// through the strict transfer when the user set it.
func TestConfigLearnReviewsARecordedSessionWithoutTheSetting(t *testing.T) {
	initTestProjectDir(t)
	t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE", "false")
	t.Setenv("AGENTS_SANDBOX_AGENT", defaultAgentName)
	enableStrictConfigTransfer(t)
	cmd, _ := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)
	seedLearnState(t, learnTestKey(t), state.LearnSession{HomeVolume: "vol-1"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !captured.called || !captured.analysis.StrictTransfer {
		t.Errorf("analysis called = %v, StrictTransfer = %v; want a strict review",
			captured.called, captured.analysis.StrictTransfer)
	}
}

// learnTestKey returns the state key config learn resolves for this test's
// project.
func learnTestKey(t *testing.T) state.Key {
	t.Helper()
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		t.Fatalf("resolve identity: %v", err)
	}
	return state.Key{Slug: identity.CheckoutSlug, Agent: defaultAgentName}
}

// seedLearnState writes the current home volume and, on top of it, a recorded
// learning session.
func seedLearnState(t *testing.T, key state.Key, record state.LearnSession) {
	t.Helper()
	if err := state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = record.HomeVolume
		return true, nil
	}); err != nil {
		t.Fatalf("seed home volume: %v", err)
	}
	if err := learn.RecordSession(key, record); err != nil {
		t.Fatalf("record learn session: %v", err)
	}
}

// stubLearnHomeVolume points config learn's home-volume lookup at a fixed path.
func stubLearnHomeVolume(t *testing.T, path string) {
	t.Helper()
	orig := learnHomeVolume
	learnHomeVolume = func(context.Context, string) (string, error) { return path, nil }
	t.Cleanup(func() { learnHomeVolume = orig })
}

// analyseCapture records whether config learn ran the analysis and with what,
// and holds the summary the stubbed analysis returns.
type analyseCapture struct {
	analysis learn.Analysis
	called   bool
	summary  learn.Summary
}

// stubLearnAnalyse replaces the analysis seam, so the command's wiring can be
// asserted without applying anything.
func stubLearnAnalyse(t *testing.T) *analyseCapture {
	t.Helper()
	captured := &analyseCapture{}
	orig := learnAnalyse
	learnAnalyse = func(
		_ context.Context,
		a learn.Analysis,
		_ learn.PromptUI,
		_ options.Mode,
		_ func(string) bool,
	) (learn.Summary, error) {
		captured.analysis = a
		captured.called = true
		return captured.summary, nil
	}
	t.Cleanup(func() { learnAnalyse = orig })
	return captured
}

func TestConfigLearnNoRecordedSession(t *testing.T) {
	initTestProjectDir(t)
	// Pin the selector so the message is independent of the developer's
	// exported AGENTS_SANDBOX_AGENT.
	t.Setenv("AGENTS_SANDBOX_AGENT", defaultAgentName)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !slices.Contains(ui.InfoCalls, "No learning session to review for opencode2.") {
		t.Errorf("InfoCalls = %v, want the no-session line", ui.InfoCalls)
	}
}

func TestConfigLearnSelectsPendingAgent(t *testing.T) {
	for _, test := range []struct {
		name     string
		args     []string
		pending  []string
		owned    string
		selected string
		wantErr  string
		wantInfo string
	}{
		{
			name: "infer only pending agent", pending: []string{"claude-code"}, selected: "claude-code",
		},
		{
			name: "require a flag for multiple agents", pending: []string{"pi", "claude-code"},
			wantErr: "learning sessions are pending for claude-code, pi; use --agent to choose one",
		},
		{
			name: "a claimed record still counts for disambiguation", pending: []string{"pi", "claude-code"},
			owned: "pi", wantErr: "learning sessions are pending for claude-code, pi; use --agent to choose one",
		},
		{
			name: "explicit flag overrides configuration", args: []string{"--agent", "claude-code"},
			pending: []string{"pi", "claude-code"}, selected: "claude-code",
		},
		{
			name: "explicit flag does not fall back", args: []string{"--agent", "claude-code"},
			pending: []string{"pi"}, wantInfo: "No learning session to review for claude-code.",
		},
		{
			name: "unknown flag value", args: []string{"--agent", "typo"}, wantErr: `unknown agent "typo"`,
		},
		{
			name: "no pending session names the configured agent", wantInfo: "No learning session to review for pi.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			t.Setenv("AGENTS_SANDBOX_AGENT", "pi")
			cmd, ui := setupCommandFixtures(t, append([]string{cmdConfig, cmdLearn}, test.args...)...)
			ui.IsInteractiveResult = true
			stubPrepareMSBRuntime(t)
			stubLearnHomeVolume(t, "/home/vol")
			captured := stubLearnAnalyse(t)
			checkoutSlug := learnCheckoutSlug(t)
			seedLearnState(t, state.Key{Slug: checkoutSlug + "-other", Agent: "codex"},
				state.LearnSession{HomeVolume: "other-home"})
			for _, name := range test.pending {
				seedLearnState(t, state.Key{Slug: checkoutSlug, Agent: name}, state.LearnSession{HomeVolume: "vol-1"})
			}
			if test.owned != "" {
				release, err := learn.ClaimSession(state.Key{Slug: checkoutSlug, Agent: test.owned})
				if err != nil {
					t.Fatalf("claim active session: %v", err)
				}
				t.Cleanup(release)
			}

			err := cmd.Execute()
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Errorf("config learn error = %v, want %q", err, test.wantErr)
				}
			} else if err != nil {
				t.Errorf("config learn: %v", err)
			}
			if test.wantInfo != "" && !slices.Contains(ui.InfoCalls, test.wantInfo) {
				t.Errorf("InfoCalls = %v, want %q", ui.InfoCalls, test.wantInfo)
			}
			if captured.called != (test.selected != "") || captured.analysis.Agent != test.selected {
				t.Errorf("analysis called = %v, agent = %q, want selection %q",
					captured.called, captured.analysis.Agent, test.selected)
			}
			for _, name := range test.pending {
				_, pending, err := learn.ReadSession(state.Key{Slug: checkoutSlug, Agent: name})
				if err != nil || pending != (name != test.selected) {
					t.Errorf(
						"read %s session: pending = %v, err = %v, selected agent = %q",
						name,
						pending,
						err,
						test.selected,
					)
				}
			}
		})
	}
}

func TestRunAndConfigLearnPreserveAReviewThroughHomeRecovery(t *testing.T) {
	for _, reviewFirst := range []string{"interactive", "non-interactive", "no", "saved after onboarding"} {
		t.Run(reviewFirst, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			stubPrepareMSBRuntime(t)
			const recovered = "live-home"
			home := t.TempDir()
			client := &msbtest.MockMsbClient{
				Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: recovered, Path_: home}},
				CreateVolumeFn: func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
					t.Fatal("created a volume instead of recovering the live home")
					return nil, errors.New("unexpected volume creation")
				},
			}
			run, runUI := setupRunMocks(t, client, &msbtest.MockSandbox{}, cmdRun, "--agent", defaultAgentName)
			runUI.IsInteractiveResult = true
			var offeredFirstRun bool
			runUI.SelectFn = func(_ string, _ []termio.Choice, defaultKey string) (string, error) {
				offeredFirstRun = offeredFirstRun || defaultKey == string(firstrun.ChoiceLearnByUsing)
				return defaultKey, nil
			}
			key := learnTestKey(t)
			client.GetSandboxFn = func(_ context.Context, name string) (msb.SandboxHandle, error) {
				require.Equal(t, vm.ProjectVMName(key), name)
				return &msbtest.MockSandboxHandle{
					Name_: name, Status_: msb.SandboxStatusRunning, Cfg: &msb.SandboxConfig{},
					Mounts: map[string]msb.MountConfig{
						mounts.VMHomeDir: msb.Mount.Named(recovered, msb.MountOptions{}),
					},
				}, nil
			}
			started := time.Now().UTC().Truncate(time.Second)
			observation := channel.Observation{
				Destinations: []channel.Destination{{Host: "api.example.com", Protocol: "https", Count: 1}},
			}
			capture, err := channel.Save(key.Slug, started.Unix(), observation)
			require.NoError(t, err)
			record := state.LearnSession{
				StartedAt: started, HomeVolume: recovered, ArtefactPath: capture,
				Baseline: []state.LearnManifestEntry{{Key: "opencode.jsonc", Hash: "baseline"}},
			}
			saveAfterOnboarding := reviewFirst == "saved after onboarding"
			require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
				cur.HomeVolume = "missing-home"
				if !saveAfterOnboarding {
					cur.Learn = &record
				}
				return true, nil
			}))
			if saveAfterOnboarding {
				originalRun := sessionRun
				t.Cleanup(func() { sessionRun = originalRun })
				sessionRun = func(ctx context.Context, opts options.RunOptions, mode options.Mode, ui session.UI) error {
					require.True(
						t,
						opts.Learn,
						"accepting the eligible first-run default should start implicit learning",
					)
					require.NoError(t, learn.RecordSession(key, record))
					return originalRun(ctx, opts, mode, ui)
				}
			}
			captured := stubLearnAnalyse(t)
			runReview := func(interactive bool) *termiotest.Mock {
				ui := &termiotest.Mock{IsInteractiveResult: interactive}
				cmd := buildRootCmd(ui)
				cmd.SetArgs([]string{cmdConfig, cmdLearn, "--agent", key.Agent})
				require.NoError(t, cmd.Execute())
				return ui
			}
			setupUI := &termiotest.Mock{IsInteractiveResult: true}
			var setupOffered bool
			setupUI.SelectFn = func(_ string, _ []termio.Choice, defaultKey string) (string, error) {
				setupOffered = true
				return defaultKey, nil
			}
			runSetup := func() error {
				cmd := buildRootCmd(setupUI)
				cmd.SetArgs([]string{cmdRun, "--agent", key.Agent, "--setup"})
				return cmd.Execute()
			}
			if !saveAfterOnboarding {
				require.ErrorContains(t, runSetup(), "pending learning session's home volume is unresolved")
				require.False(t, setupOffered)
			}
			if reviewFirst == "interactive" || reviewFirst == "non-interactive" {
				ui := runReview(reviewFirst == "interactive")
				require.Contains(t, strings.Join(ui.InfoCalls, "\n"), "home volume is unresolved; the session is kept")
				require.False(t, captured.called)
				persisted, err := state.ReadState(key)
				require.NoError(t, err)
				require.Equal(t, &record, persisted.Learn)
				require.FileExists(t, capture)
			}

			require.NoError(t, run.Execute())
			require.Equal(t, saveAfterOnboarding, offeredFirstRun, "a pending review must suppress first-run learning")
			persisted, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, recovered, persisted.HomeVolume)
			require.Equal(t, &record, persisted.Learn)
			require.FileExists(t, capture)
			require.ErrorContains(t, runSetup(), "review the pending learning session before reopening setup")
			require.False(t, setupOffered)

			runReview(true)
			require.True(t, captured.called)
			require.Equal(t, home, captured.analysis.Home)
			require.Equal(t, learn.ManifestFromState(record.Baseline), captured.analysis.Baseline)
			require.Equal(t, observation, captured.analysis.Observation)
			_, found, err := learn.ReadSession(key)
			require.NoError(t, err)
			require.False(t, found)
			require.NoFileExists(t, capture)

			setupOptions := captureSessionRun(t)
			require.NoError(t, runSetup())
			require.True(t, setupOptions().Setup)
			require.True(t, setupOffered)
		})
	}
}

func TestConfigLearnReplaysTheRecordedSession(t *testing.T) {
	initTestProjectDir(t)
	cmd, _ := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)

	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{
		Destinations: []channel.Destination{{Host: "api.example.com", Protocol: "https", Success: true, Count: 2}},
	})
	if err != nil {
		t.Fatalf("save artefact: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{
		HomeVolume:   "vol-1",
		ArtefactPath: artefactPath,
		Baseline:     []state.LearnManifestEntry{{Key: ".config/opencode/opencode.jsonc", Hash: "h1"}},
	})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !captured.called {
		t.Fatal("config learn did not run the analysis")
	}
	if captured.analysis.Home != "/home/vol" {
		t.Errorf("analysis.Home = %q, want /home/vol", captured.analysis.Home)
	}
	if len(captured.analysis.Baseline.Entries) != 1 ||
		captured.analysis.Baseline.Entries[0].Key != ".config/opencode/opencode.jsonc" {
		t.Errorf("analysis.Baseline = %+v, want the recorded entry", captured.analysis.Baseline)
	}
	if len(captured.analysis.Observation.Destinations) != 1 ||
		captured.analysis.Observation.Destinations[0].Host != "api.example.com" {
		t.Errorf("analysis.Observation = %+v, want the loaded artefact", captured.analysis.Observation)
	}
}

func TestConfigLearnSelectionWritesOnlyTheSelectedManagedConfigLine(t *testing.T) {
	cmd, ui, key, home, managedPath, capture := setupStrictConfigLearnReplay(t, true)
	var prompts []string
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		if len(prompts) == 1 {
			return "c", nil
		}
		return "a", nil
	}
	ui.InputFn = func(prompt, _ string) (string, error) {
		require.Contains(t, prompt, "Numbers to switch")
		return "1", nil
	}

	require.NoError(t, cmd.Execute())

	require.Len(t, prompts, 2, "warnings: %v; info: %v", ui.WarnCalls, ui.InfoCalls)
	require.Contains(t, prompts[0], "1  compaction.auto")
	require.Contains(t, prompts[0], "2  compaction.buffer")
	require.Contains(t, prompts[1], "Leave out:")
	require.Contains(t, prompts[1], "compaction.auto")
	require.Contains(t, prompts[1], "Save:")
	require.Contains(t, prompts[1], "compaction.buffer")
	content, err := os.ReadFile(managedPath)
	require.NoError(t, err)
	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, string(content))
	assertMissingPath(
		t,
		filepath.Join(configpaths.Get().UserSlugConfigDir(key.Slug), configpaths.EnvSecretFileName+".yaml"),
	)
	_, pending, err := learn.ReadSession(key)
	require.NoError(t, err)
	require.False(t, pending)
	require.NoFileExists(t, capture)
	// The replay writes into the per-slug scope, never back into the sandbox home.
	homeContent, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(strictConfigLearnReplayPath)))
	require.NoError(t, err)
	require.JSONEq(t, strictConfigLearnReplayCandidate, string(homeContent))
}

func TestConfigLearnSelectionWithoutATerminalOrWithAnErrorWritesNothing(t *testing.T) {
	for _, test := range []struct {
		name           string
		interactive    bool
		selectionError error
	}{
		{name: "no terminal"},
		{name: "selection error", interactive: true, selectionError: errors.New("selection closed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			cmd, ui, key, _, managedPath, capture := setupStrictConfigLearnReplay(t, test.interactive)
			selectorCalls := 0
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				selectorCalls++
				return "a", test.selectionError
			}

			require.NoError(t, cmd.Execute())

			require.Equal(t, test.interactive, selectorCalls > 0, "warnings: %v; info: %v", ui.WarnCalls, ui.InfoCalls)
			assertMissingPath(t, managedPath)
			assertMissingPath(
				t,
				filepath.Join(configpaths.Get().UserSlugConfigDir(key.Slug), configpaths.EnvSecretFileName+".yaml"),
			)
			_, pending, err := learn.ReadSession(key)
			require.NoError(t, err)
			require.True(t, pending)
			require.FileExists(t, capture)
		})
	}
}

func TestConfigLearnSavesOnlyASelectedUnknownSettingLine(t *testing.T) {
	cmd, ui, key, _, managedPath, capture := setupStrictConfigLearnReplayFor(t, true,
		`{"fooPolicy":{"a":1}}`)
	var prompts []string
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		if len(prompts) == 1 {
			require.Contains(t, prompt, "fooPolicy")
			require.Contains(t, prompt, "a table with 1 entry")
			require.Contains(t, prompt, "the agent wrote it")
			require.NotContains(t, prompt, `"a": 1`)
			return "c", nil
		}
		require.Contains(t, prompt, "fooPolicy")
		return "a", nil
	}
	ui.InputFn = func(prompt, _ string) (string, error) {
		require.Contains(t, prompt, "Numbers to switch")
		return "1", nil
	}

	require.NoError(t, cmd.Execute())

	require.Len(t, prompts, 2, "warnings: %v", ui.WarnCalls)
	content, err := os.ReadFile(managedPath)
	require.NoError(t, err)
	require.JSONEq(t, `{"fooPolicy":{"a":1}}`, string(content))
	assertMissingPath(
		t,
		filepath.Join(configpaths.Get().UserSlugConfigDir(key.Slug), configpaths.EnvSecretFileName+".yaml"),
	)
	_, pending, err := learn.ReadSession(key)
	require.NoError(t, err)
	require.False(t, pending)
	require.NoFileExists(t, capture)
}

func TestConfigLearnUnknownSettingWritesNothingWithoutATerminal(t *testing.T) {
	cmd, ui, key, _, managedPath, capture := setupStrictConfigLearnReplayFor(t, false,
		`{"fooPolicy":{"a":1}}`)
	selectorCalls := 0
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		selectorCalls++
		return "a", nil
	}

	require.NoError(t, cmd.Execute())

	require.Zero(t, selectorCalls)
	assertMissingPath(t, managedPath)
	assertMissingPath(
		t,
		filepath.Join(configpaths.Get().UserSlugConfigDir(key.Slug), configpaths.EnvSecretFileName+".yaml"),
	)
	_, pending, err := learn.ReadSession(key)
	require.NoError(t, err)
	require.True(t, pending)
	require.FileExists(t, capture)
}

const (
	strictConfigLearnReplayPath      = ".config/opencode/opencode.jsonc"
	strictConfigLearnReplayCandidate = `{"compaction":{"auto":true,"buffer":"2%"}}`
)

func setupStrictConfigLearnReplay(
	t *testing.T, interactive bool,
) (*cobra.Command, *termiotest.Mock, state.Key, string, string, string) {
	t.Helper()
	return setupStrictConfigLearnReplayFor(t, interactive, strictConfigLearnReplayCandidate)
}

func setupStrictConfigLearnReplayFor(
	t *testing.T, interactive bool, candidate string,
) (*cobra.Command, *termiotest.Mock, state.Key, string, string, string) {
	t.Helper()
	initTestProjectDir(t)
	enableStrictConfigTransfer(t)
	t.Setenv("AGENTS_SANDBOX_AGENT", defaultAgentName)
	cmd, ui := setupConfigLearnFixtures(t)
	ui.IsInteractiveResult = interactive
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	home := t.TempDir()
	configPath := filepath.Join(home, filepath.FromSlash(strictConfigLearnReplayPath))
	require.NoError(t, os.MkdirAll(filepath.Dir(configPath), 0o700))
	require.NoError(t, os.WriteFile(configPath, []byte(candidate), 0o600))

	policy, supported := transfer.WriteBackPolicyFor(defaultAgentName)
	require.True(t, supported)
	launcherFiles := map[string][]byte{}
	generation, err := learn.GuardProvisioning(key, policy, func() learn.ProvisionReport {
		return learn.ProvisionReport{LauncherFiles: launcherFiles, Complete: true, RefusedBeforeWrite: false}
	})
	require.ErrorIs(t, err, learn.ErrManagedBaselineMissing)
	require.NotZero(t, generation)
	require.NoError(t, (&learn.Run{}).RecordManagedBaseline(
		key, launcherFiles, true, generation, policy, nil,
	))

	capture, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
	require.NoError(t, err)
	seedLearnState(t, key, state.LearnSession{
		HomeVolume: "vol-1", ArtefactPath: capture,
	})
	stubLearnHomeVolume(t, home)
	managedPath := filepath.Join(configpaths.Get().UserSlugConfigDir(key.Slug), "opencode2", "opencode.jsonc")
	return cmd, ui, key, home, managedPath, capture
}

func assertMissingPath(t *testing.T, path string) {
	t.Helper()
	_, err := os.Lstat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestConfigLearnRechecksTheReviewAfterOpeningItsNamedHome(t *testing.T) {
	for _, change := range []string{"home changed", "record removed"} {
		t.Run(change, func(t *testing.T) {
			initTestProjectDir(t)
			configpathstest.WithMockConfigPaths(t)
			key := learnTestKey(t)
			capture, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
			require.NoError(t, err)
			seedLearnState(t, key, state.LearnSession{HomeVolume: "review-home", ArtefactPath: capture})
			captured := stubLearnAnalyse(t)

			original := learnHomeVolume
			t.Cleanup(func() { learnHomeVolume = original })
			learnHomeVolume = func(_ context.Context, name string) (string, error) {
				require.Equal(t, "review-home", name)
				err := state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
					if change == "home changed" {
						cur.HomeVolume = "replacement"
					} else {
						cur.Learn = nil
					}
					return true, nil
				})
				return "/home/review", err
			}
			err = runConfigLearn(learnGateCmd(), &termiotest.Mock{IsInteractiveResult: true})
			require.ErrorContains(t, err, "changed while opening")
			require.False(t, captured.called)
			require.FileExists(t, capture)
		})
	}
}

func TestConfigLearnDefersMissingOrPendingHomeReferences(t *testing.T) {
	for _, test := range []struct {
		name string
		home state.HomeState
	}{
		{name: "missing home"},
		{name: "pending adoption", home: state.HomeState{HomeVolume: "review-home", RecoveredHomeVolume: "pending-home"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			initTestProjectDir(t)
			configpathstest.WithMockConfigPaths(t)
			key := learnTestKey(t)
			home := test.home
			home.Learn = &state.LearnSession{HomeVolume: home.HomeVolume}
			require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
				*cur = home
				return true, nil
			}))
			original := learnHomeVolume
			t.Cleanup(func() { learnHomeVolume = original })
			learnHomeVolume = func(context.Context, string) (string, error) {
				t.Fatal("an unresolved home must not be opened for review")
				return "", errors.New("unexpected home lookup")
			}
			ui := &termiotest.Mock{IsInteractiveResult: true}
			require.NoError(t, runConfigLearn(learnGateCmd(), ui))
			require.Contains(t, strings.Join(ui.InfoCalls, "\n"), "home volume is unresolved")
			persisted, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, &home, persisted)
		})
	}
}

// TestConfigLearnCarriesTheHostConfigSwitch pins that the replay decides with
// the configured provision-host-config whether a first snippet may be saved.
func TestConfigLearnCarriesTheHostConfigSwitch(t *testing.T) {
	for _, provision := range []bool{false, true} {
		t.Run(strconv.FormatBool(provision), func(t *testing.T) {
			initTestProjectDir(t)
			t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", strconv.FormatBool(provision))
			cmd, _ := setupConfigLearnFixtures(t)
			stubPrepareMSBRuntime(t)
			key := learnTestKey(t)
			artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
			if err != nil {
				t.Fatalf("save artefact: %v", err)
			}
			seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
			stubLearnHomeVolume(t, "/home/vol")
			captured := stubLearnAnalyse(t)

			if err := cmd.Execute(); err != nil {
				t.Fatalf("config learn: %v", err)
			}
			if captured.analysis.ProvisionHostConfig != provision {
				t.Errorf("analysis.ProvisionHostConfig = %v, want %v", captured.analysis.ProvisionHostConfig, provision)
			}
		})
	}
}

// TestConfigLearnCarriesTheStrictTransferSwitch pins that the replay compares
// the agent's config through the strict write-back exactly when the switch is on.
func TestConfigLearnCarriesTheStrictTransferSwitch(t *testing.T) {
	for _, strict := range []bool{false, true} {
		t.Run(strconv.FormatBool(strict), func(t *testing.T) {
			initTestProjectDir(t)
			t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER", strconv.FormatBool(strict))
			cmd, _ := setupConfigLearnFixtures(t)
			stubPrepareMSBRuntime(t)
			key := learnTestKey(t)
			artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
			if err != nil {
				t.Fatalf("save artefact: %v", err)
			}
			seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
			stubLearnHomeVolume(t, "/home/vol")
			captured := stubLearnAnalyse(t)

			if err := cmd.Execute(); err != nil {
				t.Fatalf("config learn: %v", err)
			}
			if captured.analysis.StrictTransfer != strict {
				t.Errorf("analysis.StrictTransfer = %v, want %v", captured.analysis.StrictTransfer, strict)
			}
		})
	}
}

// TestConfigLearnReplaysAgainstTheAgentsOwnPolicy pins that the replay diffs
// the observation against the policy the session's agent runs under, its own
// network section included.
func TestConfigLearnReplaysAgainstTheAgentsOwnPolicy(t *testing.T) {
	initTestProjectDir(t)
	cmd, _ := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	slugConfig := hardenPerSlugConfigFile(t, hardenSlug(t, cmd))
	if err := os.MkdirAll(filepath.Dir(slugConfig), 0o700); err != nil {
		t.Fatalf("create the per-slug config dir: %v", err)
	}
	if err := os.WriteFile(slugConfig, []byte("agents:\n  "+defaultAgentName+
		":\n    network:\n      profile: none\n      egress-allow: [agent.example]\n"), 0o600); err != nil {
		t.Fatalf("write the per-slug config: %v", err)
	}

	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{
		Destinations: []channel.Destination{{Host: "api.example.com", Protocol: "https", Success: true, Count: 2}},
	})
	if err != nil {
		t.Fatalf("save artefact: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}

	current := captured.analysis.Current
	if diff := cmp.Diff([]network.Profile{network.ProfileNone}, current.Profiles); diff != "" {
		t.Errorf("analysis.Current.Profiles (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"agent.example"}, current.EgressAllow); diff != "" {
		t.Errorf("analysis.Current.EgressAllow (-want +got):\n%s", diff)
	}
}

// TestConfigLearnWarnsWithAReportedFinding pins that the replay prints a
// report-only finding (a plain-text login key), which the applier asks nothing
// about: config learn is where a non-interactive or "Later" session is sent.
func TestConfigLearnWarnsWithAReportedFinding(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)
	//exhaustruct:ignore // only the outcome and the rendered text matter
	captured.summary.Results = []learnapply.ApplyResult{{
		Outcome: learnapply.OutcomeNotApplicable,
		Finding: analyser.Finding{
			Evidence: analyser.Evidence{Summary: "An API key is stored in plain text in ~/.codex/auth.json."},
			Writes:   []analyser.Write{{Text: "Keep it on the host."}},
		},
	}}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	want := "An API key is stored in plain text in ~/.codex/auth.json. Keep it on the host."
	if !slices.Contains(ui.WarnCalls, want) {
		t.Errorf("WarnCalls = %v, want %q", ui.WarnCalls, want)
	}
}

func TestConfigLearnWarnsWithTheUndeterminedSources(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)
	captured.summary.Undetermined = []string{".kimi-code/credentials/*.json"}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
		return strings.Contains(warning, "could not fully read ~/.kimi-code/credentials/*.json")
	}) {
		t.Errorf("WarnCalls = %v, want the undetermined source named", ui.WarnCalls)
	}
}

// TestConfigLearnConsumesTheRecord pins that a successful replay clears the
// session record and deletes the capture, so a second `config learn` does not
// re-prompt and the artefact does not linger.
func TestConfigLearnConsumesTheRecord(t *testing.T) {
	initTestProjectDir(t)
	cmd, _ := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)

	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{
		Destinations: []channel.Destination{{Host: "api.example.com", Protocol: "https", Success: true, Count: 1}},
	})
	if err != nil {
		t.Fatalf("save artefact: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
	stubLearnHomeVolume(t, "/home/vol")
	stubLearnAnalyse(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if _, ok, err := learn.ReadSession(key); err != nil || ok {
		t.Errorf("ReadLearnSession = ok=%v err=%v, want the record cleared", ok, err)
	}
	if _, err := os.Stat(artefactPath); !os.IsNotExist(err) {
		t.Errorf("artefact still present after config learn (err = %v)", err)
	}
}

// TestConfigLearnNonInteractiveKeepsTheSession pins that a review without a
// terminal saves nothing, keeps the record and its capture, and names the
// interactive command that reviews the session.
func TestConfigLearnNonInteractiveKeepsTheSession(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	ui.IsInteractiveResult = false
	t.Setenv("AGENTS_SANDBOX_AGENT", "pi")
	stubPrepareMSBRuntime(t)
	key := state.Key{Slug: learnCheckoutSlug(t), Agent: "claude-code"}
	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
	if err != nil {
		t.Fatalf("save artefact: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !slices.Contains(
		ui.InfoCalls,
		"The terminal is not interactive, so this review saves nothing; the session is kept. "+
			"Review it in an interactive terminal with:\n  "+learn.ReviewCommand("claude-code"),
	) {
		t.Errorf("InfoCalls = %v, want the interactive-replay guidance", ui.InfoCalls)
	}
	if captured.called {
		t.Error("config learn analysed a session on a non-interactive terminal")
	}
	if _, exists, err := learn.ReadSession(key); err != nil || !exists {
		t.Errorf("non-interactive review lost the session: exists = %v, err = %v", exists, err)
	}
	if _, err := os.Stat(artefactPath); err != nil {
		t.Errorf("non-interactive review lost the capture: %v", err)
	}
}

// TestConfigLearnKeepsTheSessionWhenAFindingFails pins that a review whose
// finding write failed keeps the record and its capture, so the retry the spec
// promises can complete against the same observation.
func TestConfigLearnKeepsTheSessionWhenAFindingFails(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
	if err != nil {
		t.Fatalf("save artefact: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)
	captured.summary = learn.Summary{Results: []learnapply.ApplyResult{{Outcome: learnapply.OutcomeFailed}}}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !warnsAbout(ui, "could not be applied") {
		t.Errorf("WarnCalls = %v, want the failed-finding notice", ui.WarnCalls)
	}
	if _, exists, err := learn.ReadSession(key); err != nil || !exists {
		t.Errorf("a failed finding consumed the session: exists = %v, err = %v", exists, err)
	}
	if _, err := os.Stat(artefactPath); err != nil {
		t.Errorf("a failed finding consumed the capture: %v", err)
	}
}

// TestConfigLearnDiscoveryReadFailure pins that a session read during agent
// discovery is returned wrapped, naming the agent.
func TestConfigLearnDiscoveryReadFailure(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	sentinel := errors.New("discovery read boom")
	orig := learnReadSession
	learnReadSession = func(state.Key) (state.LearnSession, bool, error) {
		return state.LearnSession{}, false, sentinel
	}
	t.Cleanup(func() { learnReadSession = orig })

	err := runConfigLearn(learnGateCmd(), &termiotest.Mock{IsInteractiveResult: true})
	if !errors.Is(err, sentinel) || err == nil || !strings.Contains(err.Error(), "read learning session for") {
		t.Fatalf("runConfigLearn error = %v, want the wrapped discovery read failure naming the agent", err)
	}
}

// learnBareCmd returns a bare command with a background context, so
// resolverFromContext yields nil (the no-config path).
func learnBareCmd() *cobra.Command {
	return &cobra.Command{}
}

// learnGateCmd returns a bare command carrying a gate-on resolver with no other
// config, so a config-learn test passes the experimental gate before reaching
// the behaviour under test.
func learnGateCmd() *cobra.Command {
	return learnCmdWithResolver(launcherconfig.Config{})
}

// learnCmdWithResolver returns a bare command whose context carries a gate-on
// resolver built from cfg, as the root command installs it. The gate is forced
// on: these tests exercise the replay path, not the gate-off refusal (which has
// its own test).
func learnCmdWithResolver(cfg launcherconfig.Config) *cobra.Command {
	cfg.Experimental.LearnMode = true
	cmd := &cobra.Command{}
	cmd.SetContext(context.WithValue(
		context.Background(),
		(*launcherConfigKey)(nil),
		launcherconfig.NewResolverWithConfig(cfg),
	))
	return cmd
}

// learnCheckoutSlug returns the checkout slug config learn resolves for this
// test's project.
func learnCheckoutSlug(t *testing.T) string {
	t.Helper()
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		t.Fatalf("resolve identity: %v", err)
	}
	return identity.CheckoutSlug
}

// TestConfigLearnResolveIdentityFailure pins that an unresolvable project
// directory is reported rather than deriving a degraded slug.
func TestConfigLearnResolveIdentityFailure(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove cwd: %v", err)
	}

	if err := runConfigLearn(learnGateCmd(), &termiotest.Mock{}); err == nil {
		t.Fatal("runConfigLearn over a removed cwd = nil error, want the identity failure")
	}
}

// TestConfigLearnUsesResolverPolicy pins that replay uses the pre-overlay policy.
func TestConfigLearnUsesResolverPolicy(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	stubLearnHomeVolume(t, "/home/vol")

	key := state.Key{Slug: learnCheckoutSlug(t), Agent: "pi"}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	captured := stubLearnAnalyse(t)

	cfg := launcherconfig.Config{
		Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	}
	if err := runConfigLearn(learnCmdWithResolver(cfg), &termiotest.Mock{IsInteractiveResult: true}); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !captured.called {
		t.Fatal("config learn did not run the analysis")
	}
	if captured.analysis.Agent != "pi" {
		t.Errorf("analysis.Agent = %q, want pi from the pending session", captured.analysis.Agent)
	}
	if captured.analysis.Key.Agent != "pi" {
		t.Errorf("analysis.Key.Agent = %q, want pi from the pending session", captured.analysis.Key.Agent)
	}
	if captured.analysis.Current.Fingerprint() != cfg.Network.Effective().Fingerprint() {
		t.Errorf("analysis.Current = %q, want the resolver's effective policy",
			captured.analysis.Current.Fingerprint())
	}
}

// TestConfigLearnReadSessionFailure pins that a session-read failure of an
// explicitly selected agent is returned, not read as an empty session.
func TestConfigLearnReadSessionFailure(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	orig := learnReadSession
	learnReadSession = func(state.Key) (state.LearnSession, bool, error) {
		return state.LearnSession{}, false, errors.New("read session boom")
	}
	t.Cleanup(func() { learnReadSession = orig })

	cmd := buildConfigLearnCmd(&termiotest.Mock{IsInteractiveResult: true})
	cmd.SetContext(learnGateCmd().Context())
	if err := cmd.Flags().Set(flagAgent, defaultAgentName); err != nil {
		t.Fatal(err)
	}
	err := runConfigLearn(cmd, &termiotest.Mock{IsInteractiveResult: true})
	if err == nil || !strings.Contains(err.Error(), "read session boom") {
		t.Fatalf("runConfigLearn error = %v, want the session-read failure", err)
	}
}

// TestConfigLearnNamesTheDefaultAgentWithoutASession pins that no pending
// session and no configured agent is reported as the default agent.
func TestConfigLearnNamesTheDefaultAgentWithoutASession(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	if err := runConfigLearn(learnGateCmd(), ui); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !slices.Contains(ui.InfoCalls, "No learning session to review for "+defaultAgentName+".") {
		t.Errorf("InfoCalls = %v, want the no-session line naming the default agent", ui.InfoCalls)
	}
}

// TestConfigLearnStateReadFailure pins that a state read failure is reported,
// naming the key.
func TestConfigLearnStateReadFailure(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	orig := learnReadSession
	learnReadSession = func(state.Key) (state.LearnSession, bool, error) {
		return state.LearnSession{HomeVolume: "vol-1"}, true, nil
	}
	t.Cleanup(func() { learnReadSession = orig })

	cmd := buildConfigLearnCmd(&termiotest.Mock{IsInteractiveResult: true})
	cmd.SetContext(learnGateCmd().Context())
	if err := cmd.Flags().Set(flagAgent, defaultAgentName); err != nil {
		t.Fatal(err)
	}
	err := runConfigLearn(cmd, &termiotest.Mock{IsInteractiveResult: true})
	if err == nil || !strings.Contains(err.Error(), "read state for") {
		t.Fatalf("runConfigLearn error = %v, want the wrapped state read failure", err)
	}
}

// TestConfigLearnHomeVolumeFailure pins that a home-volume resolution failure is
// returned rather than analysing against a missing home.
func TestConfigLearnHomeVolumeFailure(t *testing.T) {
	for _, lookupErr := range []error{context.DeadlineExceeded, os.ErrPermission, os.ErrNotExist} {
		t.Run(lookupErr.Error(), func(t *testing.T) {
			initTestProjectDir(t)
			configpathstest.WithMockConfigPaths(t)
			key := learnTestKey(t)
			record := state.LearnSession{HomeVolume: "vol-1"}
			seedLearnState(t, key, record)

			orig := learnHomeVolume
			learnHomeVolume = func(context.Context, string) (string, error) {
				return "", fmt.Errorf("inspect home volume: %w", lookupErr)
			}
			t.Cleanup(func() { learnHomeVolume = orig })

			ui := &termiotest.Mock{IsInteractiveResult: true}
			require.ErrorIs(t, runConfigLearn(learnGateCmd(), ui), lookupErr)
			require.NotContains(t, strings.Join(ui.InfoCalls, "\n"), learn.HomeResolutionHint(key.Agent))
			saved, found, err := learn.ReadSession(key)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, record, saved)
		})
	}
}

func TestConfigLearnSuggestsOrdinaryRunWhenRecordedVolumeIsGone(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	record := state.LearnSession{HomeVolume: "gone-home", ArtefactPath: "capture.json"}
	seedLearnState(t, key, record)

	lookup, analyse := learnHomeVolume, learnAnalyse
	t.Cleanup(func() { learnHomeVolume, learnAnalyse = lookup, analyse })
	learnHomeVolume = func(_ context.Context, name string) (string, error) {
		require.Equal(t, record.HomeVolume, name)
		return "", fmt.Errorf("inspect home volume: %w", &msbSdk.Error{Kind: msbSdk.ErrVolumeNotFound})
	}
	learnAnalyse = func(context.Context, learn.Analysis, learn.PromptUI, options.Mode, func(string) bool) (learn.Summary, error) {
		t.Fatal("must not analyse a missing home")
		return learn.Summary{}, nil
	}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	require.NoError(t, runConfigLearn(learnGateCmd(), ui))
	require.Contains(t, strings.Join(ui.InfoCalls, "\n"), learn.HomeResolutionHint(key.Agent))
	saved, found, err := learn.ReadSession(key)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, record, saved)
}

// TestConfigLearnLoadCaptureFailure pins that a recorded capture that exists but
// cannot be decoded is reported rather than analysed as an empty session.
func TestConfigLearnLoadCaptureFailure(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	corrupt := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt capture: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: corrupt})
	stubLearnHomeVolume(t, "/home/vol-learn")

	err := runConfigLearn(learnGateCmd(), &termiotest.Mock{IsInteractiveResult: true})
	if err == nil || !strings.Contains(err.Error(), "decode observation") {
		t.Fatalf("runConfigLearn error = %v, want the capture decode failure", err)
	}
}

// TestConfigLearnReviewsTheHomeWhenTheCaptureIsGone pins the recovery path of a
// retained session whose capture has since been swept: the review covers the
// home and names the run that learns the network again, rather than failing.
func TestConfigLearnReviewsTheHomeWhenTheCaptureIsGone(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{
		HomeVolume:   "vol-1",
		ArtefactPath: filepath.Join(t.TempDir(), "swept.json"),
	})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !captured.called {
		t.Fatal("config learn did not review the home changes")
	}
	info := strings.Join(ui.InfoCalls, "\n")
	for _, want := range []string{"saved capture is gone", learn.RelearnCommand(key.Agent)} {
		if !strings.Contains(info, want) {
			t.Errorf("InfoCalls = %q, want it to contain %q", info, want)
		}
	}
}

// TestConfigLearnAnalyseFailure pins that a failed analysis is returned.
func TestConfigLearnAnalyseFailure(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	stubLearnHomeVolume(t, "/home/vol")

	orig := learnAnalyse
	learnAnalyse = func(context.Context, learn.Analysis, learn.PromptUI, options.Mode, func(string) bool) (learn.Summary, error) {
		return learn.Summary{}, errors.New("analyse boom")
	}
	t.Cleanup(func() { learnAnalyse = orig })

	err := runConfigLearn(learnGateCmd(), &termiotest.Mock{IsInteractiveResult: true})
	if err == nil || !strings.Contains(err.Error(), "analyse boom") {
		t.Fatalf("runConfigLearn error = %v, want the analysis failure", err)
	}
}

func TestConfigLearnPrintsProxyDiagnosticsBeforeAnalyseFailure(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{
		Destinations: []channel.Destination{{
			Host: "pinned.example", Protocol: channel.ConnectProtocol, Success: true, Count: 1, Failed: 1,
		}},
		ProxyLog:      "/state/learn/proxy-logs/1763458200-session.log",
		ProxyWarnings: 2,
	})
	if err != nil {
		t.Fatalf("save diagnostic capture: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
	stubLearnHomeVolume(t, "/home/vol")

	orig := learnAnalyse
	learnAnalyse = func(context.Context, learn.Analysis, learn.PromptUI, options.Mode, func(string) bool) (learn.Summary, error) {
		return learn.Summary{}, errors.New("analyse boom")
	}
	t.Cleanup(func() { learnAnalyse = orig })

	ui := &termiotest.Mock{IsInteractiveResult: true}
	if err := runConfigLearn(learnGateCmd(), ui); err == nil || !strings.Contains(err.Error(), "analyse boom") {
		t.Fatalf("runConfigLearn error = %v, want the analysis failure", err)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	for _, want := range []string{"pinned.example", "successful use was not verified", "1763458200-session.log"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("WarnCalls = %v, want diagnostic text %q despite the analysis failure", ui.WarnCalls, want)
		}
	}
}

// TestConfigLearnWarnsWhenClearingTheRecordFails pins that a failed clear is a
// warning, not a failed command.
func TestConfigLearnWarnsWhenClearingTheRecordFails(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	stubLearnHomeVolume(t, "/home/vol")
	stubLearnAnalyse(t)

	orig := learnClearSession
	learnClearSession = func(state.Key, state.LearnSession) (bool, error) { return false, errors.New("clear boom") }
	t.Cleanup(func() { learnClearSession = orig })

	ui := &termiotest.Mock{IsInteractiveResult: true}
	if err := runConfigLearn(learnGateCmd(), ui); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !warnsAbout(ui, "clearing the session record failed") {
		t.Errorf("WarnCalls = %v, want the clear-failure warning", ui.WarnCalls)
	}
}

// TestConfigLearnWarnsWhenDeletingTheCaptureFails pins that a failed capture
// delete is a warning, not a failed command.
func TestConfigLearnWarnsWhenDeletingTheCaptureFails(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	artefactPath, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
	if err != nil {
		t.Fatalf("save artefact: %v", err)
	}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: artefactPath})
	stubLearnHomeVolume(t, "/home/vol")
	stubLearnAnalyse(t)

	orig := learnDeleteArtefact
	learnDeleteArtefact = func(string) error { return errors.New("delete boom") }
	t.Cleanup(func() { learnDeleteArtefact = orig })

	ui := &termiotest.Mock{IsInteractiveResult: true}
	if err := runConfigLearn(learnGateCmd(), ui); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !warnsAbout(ui, "deleting the capture failed") {
		t.Errorf("WarnCalls = %v, want the delete-failure warning", ui.WarnCalls)
	}
}

// warnsAbout reports whether any warning contains want.
func warnsAbout(ui *termiotest.Mock, want string) bool {
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, want) {
			return true
		}
	}
	return false
}

// hardenSlug returns the effective config slug config harden resolves for this
// test's project, as the launcher-config resolver exposes it.
func hardenSlug(t *testing.T, cmd *cobra.Command) string {
	t.Helper()
	if slug := configSlugFromContext(cmd.Context()); slug != "" {
		return slug
	}
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		t.Fatalf("resolve identity: %v", err)
	}
	return effectiveConfigSlug(identity)
}

// hardenPerSlugConfigFile returns the per-slug user config file a config-key
// finding writes, so a test asserts nothing was written.
func hardenPerSlugConfigFile(t *testing.T, slug string) string {
	t.Helper()
	return filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "config.yaml")
}

// TestConfigHardenNonInteractiveWritesNothing pins that a config harden run on a
// non-interactive terminal reaches the applier, prints its one-line notice
// naming `run --learn`, and writes no file.
func TestConfigHardenNonInteractiveWritesNothing(t *testing.T) {
	initTestProjectDir(t)
	// The default `public` network profile with no allow list yields a finding,
	// so the finder is non-empty and Apply is reached.
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	if len(ui.AcknowledgeCalls) != 1 {
		t.Fatalf("AcknowledgeCalls = %v, want the one-line notice", ui.AcknowledgeCalls)
	}
	if !strings.Contains(ui.AcknowledgeCalls[0], "run --learn") {
		t.Errorf("notice %q, want it to name `run --learn`", ui.AcknowledgeCalls[0])
	}
	// Only the one notice prints: the summary is skipped non-interactively, so a
	// caller does not see both.
	if joined := strings.Join(ui.InfoCalls, "\n"); strings.Contains(joined, "config harden:") {
		t.Errorf("InfoCalls = %v, want no summary beside the non-interactive notice", ui.InfoCalls)
	}
	configFile := hardenPerSlugConfigFile(t, hardenSlug(t, cmd))
	if _, err := os.Stat(configFile); !os.IsNotExist(err) {
		t.Errorf("config harden wrote %s (stat err = %v), want nothing written", configFile, err)
	}
}

// TestConfigHardenDryRunWritesNothing pins that --dry-run makes no change and
// asks nothing, even where a finding exists.
func TestConfigHardenDryRunWritesNothing(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden, "--"+flagDryRun)
	stubPrepareMSBRuntime(t)
	// Provisioning is opt-in; enable it so C6 is among the previewed findings.
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")
	selects := 0
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		selects++
		return "", nil
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden --dry-run: %v", err)
	}
	if selects != 0 {
		t.Errorf("Select calls = %d, want none under --dry-run", selects)
	}
	// The preview must reach Apply and render each finding's proposed change
	// (its Write.Text), not just report that nothing was written.
	preview := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(preview, "would change") || !strings.Contains(preview, "turns host-config provisioning off") {
		t.Errorf("OutCalls = %v, want the previewed finding and its Write.Text", ui.OutCalls)
	}
	configFile := hardenPerSlugConfigFile(t, hardenSlug(t, cmd))
	if _, err := os.Stat(configFile); !os.IsNotExist(err) {
		t.Errorf("config harden --dry-run wrote %s (stat err = %v), want nothing written", configFile, err)
	}
}

// TestConfigHardenNoFindingsIsQuiet pins that a clean config yields zero
// findings, so the command prints nothing and never reaches the applier.
func TestConfigHardenNoFindingsIsQuiet(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	// A clean posture: the terminal none profile with no egress allow list and
	// host-config provisioning off. The public profile would report (C3) even
	// with no allow list.
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml",
		"network:\n  profile: none\nprovision-host-config: false\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	if len(ui.AcknowledgeCalls) != 0 {
		t.Errorf("AcknowledgeCalls = %v, want silence with no findings", ui.AcknowledgeCalls)
	}
	if joined := strings.Join(ui.InfoCalls, "\n"); joined != "" {
		t.Errorf("InfoCalls = %v, want silence with no findings", ui.InfoCalls)
	}
	if len(ui.OutCalls) != 0 {
		t.Errorf("OutCalls = %v, want silence with no findings", ui.OutCalls)
	}
}

// TestConfigHardenHelpAndTree pins that config harden is present in the config
// help and in `tree`.
func TestConfigHardenHelpAndTree(t *testing.T) {
	out := commandOut(t, cmdConfig, cmdHarden, "--help")
	if !strings.Contains(out, cmdHarden) {
		t.Errorf("config harden help does not name the command:\n%s", out)
	}

	treeOut := strings.Join(buildTree(t).InfoCalls, "\n")
	row := "── " + cmdHarden + "  "
	if !strings.Contains(treeOut, row) {
		t.Fatalf("expected a %q row in tree output:\n%s", row, treeOut)
	}
}

// acceptEveryFinding makes the mock UI interactive and answers every finding
// prompt with "Apply".
func acceptEveryFinding(ui *termiotest.Mock) {
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "a", nil
	}
}

// TestConfigHardenAppliesAFindingInteractively pins that an accepted finding is
// written: the host-config provisioning finding turns the key off at the
// per-slug user scope.
func TestConfigHardenAppliesAFindingInteractively(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	// Provisioning is opt-in; enable it so C6 (turning it off) is the finding
	// the applier writes.
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")
	acceptEveryFinding(ui)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	configFile := hardenPerSlugConfigFile(t, hardenSlug(t, cmd))
	written, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatalf("config harden did not write %s: %v", configFile, err)
	}
	if !strings.Contains(string(written), "provision-host-config: false") {
		t.Errorf("per-slug config = %q, want provision-host-config false", written)
	}
}

// hardenScopeSecretFile returns the per-slug user scope's env.secret.yaml.
func hardenScopeSecretFile(t *testing.T, slug string) string {
	t.Helper()
	return filepath.Join(configpaths.Get().UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml")
}

// TestConfigHardenMovesASecretWhoseCustomPlaceholderIsReferenced pins that the
// activation check does not refuse a move: a per-slug agent config that already
// references the project entry's custom placeholder resolved it against the
// project entry, and after the move resolves it against the per-slug copy, the
// same value on the same hosts. The move applies and keeps the placeholder.
func TestConfigHardenMovesASecretWhoseCustomPlaceholderIsReferenced(t *testing.T) {
	for name, snippet := range map[string]string{
		"referenced in a sibling config": "\"auth\": \"msb-custom\"",
		"not referenced":                 "\"model\": \"o3\"",
	} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
			stubPrepareMSBRuntime(t)
			acceptEveryFinding(ui)
			slug := hardenSlug(t, cmd)
			projectSecret := filepath.Join(configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
			testutil.WritePath(t, projectSecret,
				"WIDGET_TOKEN:\n  value: sk-project\n  host: api.widget.example\n  placeholder: msb-custom\n")
			agentDir := configpathstest.CreateDir(
				filepath.Join(configpaths.Get().UserSlugConfigDir(slug), mustOpencode2(t).ConfigDirName()),
			)
			testutil.WritePath(t, filepath.Join(agentDir, "opencode.jsonc"), "{"+snippet+"}")
			approveProjectConfig(t)

			if err := cmd.Execute(); err != nil {
				t.Fatalf("config harden: %v", err)
			}
			written, err := os.ReadFile(hardenScopeSecretFile(t, slug))
			if err != nil {
				t.Fatalf("config harden did not write the per-slug secret file: %v (%v)", err, ui.InfoCalls)
			}
			if !strings.Contains(string(written), "placeholder: msb-custom") {
				t.Errorf("per-slug secret file = %q, want the custom placeholder kept", written)
			}
			if remaining, _ := os.ReadFile(projectSecret); strings.Contains(string(remaining), "sk-project") {
				t.Errorf("project secret file = %q, want the entry moved out", remaining)
			}
		})
	}
}

// TestConfigHardenMovesAnInlineConfigSecret pins the load-bearing secret-value
// source: an inline credential in a managed agent config file resolves in memory
// (without it every C7 add is refused) and lands in the per-slug env.secret.yaml.
func TestConfigHardenMovesAnInlineConfigSecret(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	acceptEveryFinding(ui)
	slug := hardenSlug(t, cmd)
	agentDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserSlugConfigDir(slug), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WritePath(t, filepath.Join(agentDir, "opencode.jsonc"),
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	written, err := os.ReadFile(hardenScopeSecretFile(t, slug))
	if err != nil {
		t.Fatalf("config harden did not write the secret file: %v", err)
	}
	if !strings.Contains(string(written), "OPENAI_API_KEY") ||
		!strings.Contains(string(written), "sk-inline") {
		t.Errorf("secret file = %q, want the inline value moved under OPENAI_API_KEY", written)
	}
}

// TestConfigHardenMovesAProjectSecretAndReportsItsInlineCopy pins the C1/C7
// interaction under the project-declaration report: the project entry's move
// applies with its custom placeholder, and the inline copy of the same
// credential is reported, not moved, with the project file named and the key
// left in the config in plain text.
func TestConfigHardenMovesAProjectSecretAndReportsItsInlineCopy(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	var prompts []string
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		return "a", nil
	}
	slug := hardenSlug(t, cmd)
	projectSecret := filepath.Join(configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
	testutil.WritePath(t, projectSecret,
		"CUSTOM_KEY:\n  value: sk-inline\n  host: api.openai.com\n  placeholder: msb-custom\n")
	agentDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserSlugConfigDir(slug), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WritePath(t, filepath.Join(agentDir, "opencode.jsonc"),
		`{"provider":{"openai":{"env":{"CUSTOM_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}}}}`)
	approveProjectConfig(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n") + "\n" + strings.Join(prompts, "\n")
	if strings.Contains(joined, "different value, placeholder") ||
		strings.Contains(joined, "already references") {
		t.Errorf("harden reported a binding conflict:\n%s", joined)
	}
	if !strings.Contains(joined, projectSecret) ||
		!strings.Contains(joined, "the key stays in the config in plain text") {
		t.Errorf("the inline copy is not reported with the project file named:\n%s", joined)
	}
	if strings.Contains(joined, "replace the literal value with the reference msb-custom") {
		t.Errorf("the inline copy was offered a reference step, want a report that keeps it:\n%s", joined)
	}
	// Only the project move is prompted; the inline copy's report is not.
	if len(prompts) != 1 {
		t.Errorf("harden asked %d prompts: %v; want the project move only", len(prompts), prompts)
	}
	written, err := os.ReadFile(hardenScopeSecretFile(t, slug))
	if err != nil {
		t.Fatalf("config harden did not write the per-slug secret file: %v", err)
	}
	if !strings.Contains(string(written), "placeholder: msb-custom") {
		t.Errorf("per-slug secret file = %q, want the custom placeholder kept", written)
	}
	if strings.Contains(string(written), "placeholder: ${CUSTOM_KEY}") {
		t.Errorf("per-slug secret file = %q, want no default placeholder", written)
	}
}

// TestConfigHardenReportsItsInlineCopyWhenTheProjectMoveIsDeclined pins that the
// inline copy of a project-defined credential stays untouched while the project
// move is declined: its report is not prompted, declined, or declined-for, and
// the per-slug secret file keeps recording nothing until the move is accepted.
func TestConfigHardenReportsItsInlineCopyWhenTheProjectMoveIsDeclined(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	slug := hardenSlug(t, cmd)
	projectSecret := filepath.Join(configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
	testutil.WritePath(t, projectSecret,
		"CUSTOM_KEY:\n  value: sk-inline\n  host: api.openai.com\n  placeholder: msb-custom\n")
	agentDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserSlugConfigDir(slug), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WritePath(t, filepath.Join(agentDir, "opencode.jsonc"),
		`{"provider":{"openai":{"env":{"CUSTOM_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}}}}`)
	approveProjectConfig(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "committed in the project scope") {
			return "s", nil
		}
		return "a", nil
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "reported static secret CUSTOM_KEY is inline") ||
		!strings.Contains(joined, "the key stays in the config in plain text") {
		t.Errorf("InfoCalls = %v, want the inline copy reported with the project file named", ui.InfoCalls)
	}
	if _, err := os.Stat(hardenScopeSecretFile(t, slug)); !os.IsNotExist(err) {
		t.Errorf("config harden wrote a per-slug secret for a limited acceptance (stat err = %v)", err)
	}
}

// TestConfigHardenReportsAnInlineSecretInTheSharedAgentConfig pins the
// user-wide config report: an inline credential in the plain user agent config
// is reported, never moved to the per-slug scope, and the report names the hand
// move into the user-wide env.secret.yaml. No other finding is prompted.
func TestConfigHardenReportsAnInlineSecretInTheSharedAgentConfig(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	acceptEveryFinding(ui)
	agentDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserConfigDir(), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WritePath(t, filepath.Join(agentDir, "opencode.jsonc"),
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "reported static secret OPENAI_API_KEY is inline") ||
		!strings.Contains(joined, "leaves other repositories without the key") ||
		!strings.Contains(
			joined,
			filepath.Join(configpaths.Get().UserConfigDir(), configpaths.EnvSecretFileName+".yaml"),
		) {
		t.Errorf("InfoCalls = %v, want the shared-config report with the hand move named", ui.InfoCalls)
	}
	if _, err := os.Stat(hardenScopeSecretFile(t, hardenSlug(t, cmd))); !os.IsNotExist(err) {
		t.Errorf("config harden wrote a per-slug secret file (stat err = %v)", err)
	}
}

// TestConfigHardenMovesAProjectSecret pins the other secret-value source: a
// static secret committed in the approved project scope resolves from the
// scope's env.secret.yaml and is moved to the per-slug user scope (removed from
// the project file, added to the per-slug one).
func TestConfigHardenMovesAProjectSecret(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	projectSecret := filepath.Join(configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
	testutil.WritePath(t, projectSecret,
		"WIDGET_TOKEN:\n  value: sk-project-secret\n  hosts:\n    - api.widget.example\n")
	approveProjectConfig(t)
	acceptEveryFinding(ui)
	slug := hardenSlug(t, cmd)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	written, err := os.ReadFile(hardenScopeSecretFile(t, slug))
	if err != nil {
		t.Fatalf("config harden did not write the per-slug secret file: %v", err)
	}
	if !strings.Contains(string(written), "WIDGET_TOKEN") ||
		!strings.Contains(string(written), "sk-project-secret") {
		t.Errorf("per-slug secret file = %q, want the project secret moved under WIDGET_TOKEN", written)
	}
	remaining, err := os.ReadFile(projectSecret)
	if err == nil && strings.Contains(string(remaining), "WIDGET_TOKEN") {
		t.Errorf("project secret file still names WIDGET_TOKEN:\n%s", remaining)
	}
}

// TestConfigHardenKeepsACustomPlaceholderWhenNarrowing pins that a per-slug
// secret narrowed in place keeps the placeholder it declares: an agent config
// that sends that placeholder still matches the rewritten declaration, so the
// rewrite never falls back to the env-var placeholder.
func TestConfigHardenKeepsACustomPlaceholderWhenNarrowing(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	acceptEveryFinding(ui)
	slug := hardenSlug(t, cmd)
	secretFile := hardenScopeSecretFile(t, slug)
	testutil.WritePath(t, secretFile,
		"CUSTOM_TOKEN:\n  value: sk-custom\n  host: api.widget.example\n  placeholder: msb-custom-token\n"+
			"  allow_any_host_dangerous: true\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	written, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("config harden did not leave the secret file: %v", err)
	}
	for _, want := range []string{"placeholder: msb-custom-token", "value: sk-custom"} {
		if !strings.Contains(string(written), want) {
			t.Errorf("secret file = %q, want %q", written, want)
		}
	}
	if strings.Contains(string(written), "allow_any_host_dangerous") {
		t.Errorf("secret file = %q, want the deprecated field dropped", written)
	}
	if strings.Contains(string(written), "placeholder: ${CUSTOM_TOKEN}") {
		t.Errorf("secret file = %q, want the custom placeholder kept rather than the env-var one", written)
	}
}

// TestConfigHardenReResolvesThePlaceholderUnderTheLock pins that a rewritten
// secret resolves its placeholder from the source at apply time, not from the
// finding captured before the prompt: a placeholder changed while the prompt was
// open would otherwise be written stale and break the agent config just updated.
func TestConfigHardenKeepsACustomPlaceholderWhenMovingAProjectSecret(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	projectSecret := filepath.Join(configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
	testutil.WritePath(t, projectSecret,
		"WIDGET_TOKEN:\n  value: sk-project-secret\n  hosts:\n    - api.widget.example\n  placeholder: msb-widget\n")
	approveProjectConfig(t)
	acceptEveryFinding(ui)
	slug := hardenSlug(t, cmd)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	written, err := os.ReadFile(hardenScopeSecretFile(t, slug))
	if err != nil {
		t.Fatalf("config harden did not write the per-slug secret file: %v", err)
	}
	if !strings.Contains(string(written), "placeholder: msb-widget") {
		t.Errorf("per-slug secret file = %q, want the project entry's placeholder kept", written)
	}
}

// TestConfigHardenDoesNotFillAnEmptySecretFromAnotherScope pins that an empty
// per-slug secret with the deprecated field is reported, not rewritten: the empty
// value is valid and passed through unchanged, so harden never substitutes a
// same-named generic secret's value for it, and the file stays as it was.
func TestConfigHardenDoesNotFillAnEmptySecretFromAnotherScope(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  value: sk-generic\n  host: api.generic.example\n")
	slug := hardenSlug(t, cmd)
	secretFile := hardenScopeSecretFile(t, slug)
	const original = "CUSTOM_TOKEN:\n  hosts:\n    - api.widget.example\n  allow_any_host_dangerous: true\n"
	testutil.WritePath(t, secretFile, original)
	acceptEveryFinding(ui)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	written, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("config harden removed the per-slug secret file: %v", err)
	}
	if string(written) != original {
		t.Errorf("per-slug secret file = %q, want it unchanged (%q)", written, original)
	}
	if strings.Contains(string(written), "sk-generic") {
		t.Errorf("per-slug secret file = %q, want no generic-scope value substituted", written)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "skipped") || !strings.Contains(joined, "no resolvable value") {
		t.Errorf("InfoCalls = %v, want the finding reported as having no resolvable value", ui.InfoCalls)
	}
}

// TestConfigHardenLeavesAnUnapprovedProjectLayerAlone pins that a project
// secret whose layer is unapproved is reported once and never read or moved:
// the trust gate excludes the layer, and config harden writes nothing for it.
func TestConfigHardenLeavesAnUnapprovedProjectLayerAlone(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	projectSecret := filepath.Join(configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
	testutil.WritePath(t, projectSecret,
		"WIDGET_TOKEN:\n  value: sk-project-secret\n  hosts:\n    - api.widget.example\n")
	acceptEveryFinding(ui)
	slug := hardenSlug(t, cmd)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	// The gate reports the unapproved layer once; harden adds no second notice.
	if len(ui.WarnCalls) != 1 {
		t.Errorf("WarnCalls = %v, want the gate's one notice", ui.WarnCalls)
	}
	if _, err := os.Stat(hardenScopeSecretFile(t, slug)); !os.IsNotExist(err) {
		t.Errorf("config harden wrote a per-slug secret for an unapproved layer (stat err = %v)", err)
	}
	if remaining, err := os.ReadFile(
		projectSecret,
	); err != nil ||
		!strings.Contains(string(remaining), "WIDGET_TOKEN") {
		t.Errorf("the unapproved project secret file changed (err = %v)", err)
	}
}

// TestConfigHardenAllWildcardEgressReportsWithoutPrompting pins the C3/C4
// interaction at the command boundary: an egress-allow list holding only
// wildcards yields a report-only finding that is neither prompted nor applied,
// so harden never silently denies egress.
func TestConfigHardenAllWildcardEgressReportsWithoutPrompting(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml",
		"network:\n  profile: none\n  egress-allow: [\"*\", \"0.0.0.0/0\"]\nprovision-host-config: false\n")
	selects := 0
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		selects++
		return "a", nil
	}
	slug := hardenSlug(t, cmd)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	if selects != 0 {
		t.Errorf("Select calls = %d, want no prompt for a report-only finding", selects)
	}
	if _, err := os.Stat(hardenPerSlugConfigFile(t, slug)); !os.IsNotExist(err) {
		t.Errorf("config harden wrote a per-slug config for a report-only finding (stat err = %v)", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "reported") || !strings.Contains(joined, "wildcard") {
		t.Errorf("InfoCalls = %v, want the report-only finding reported", ui.InfoCalls)
	}
}

// TestSecretValueFromScopesUsesHighestPrecedence pins that a secret value is
// resolved in effective-config precedence order: the higher-precedence scope
// wins when the same env var is declared in two scopes.
func TestSecretValueFromScopesUsesHighestPrecedence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserConfigDir(), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-generic\n  host: api.widget.example\n")
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-per-slug\n  host: api.widget.example\n")

	value, ok := secretValueFromScopes(
		configpaths.ConfigScopes(paths, slug),
		"WIDGET_TOKEN",
		&termiotest.Mock{},
	)
	if !ok || value != "sk-per-slug" {
		t.Fatalf("secretValueFromScopes = %q, %v; want the highest-precedence value", value, ok)
	}
}

// TestConfigHardenResolveIdentityFailure pins that an unresolvable project
// directory is reported rather than deriving a degraded slug; config harden
// resolves the identity itself, so it is reached even off the root command.
func TestConfigHardenResolveIdentityFailure(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove cwd: %v", err)
	}

	if err := runConfigHarden(learnBareCmd(), &termiotest.Mock{}); err == nil {
		t.Fatal("runConfigHarden over a removed cwd = nil error, want the identity failure")
	}
}

// TestConfigHardenBareCommandFallsBackToIdentitySlug pins the no-resolver path:
// the effective slug falls back to the identity-derived one and, with no
// resolver config, the finder audits the secret scopes alone, so a clean tree is
// quiet rather than prompting or writing.
func TestConfigHardenBareCommandFallsBackToIdentitySlug(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	if err := runConfigHarden(learnBareCmd(), ui); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	if len(ui.AcknowledgeCalls) != 0 || len(ui.InfoCalls) != 0 || len(ui.OutCalls) != 0 {
		t.Errorf("bare-run output = %v / %v / %v, want quiet",
			ui.AcknowledgeCalls, ui.InfoCalls, ui.OutCalls)
	}
}

// TestAgentNameForHardenUsesResolverAgent pins that the resolver supplies the
// agent whose config dirs the finder and the value lookup scan, with the default
// when no resolver is present.
func TestAgentNameForHardenUsesResolverAgent(t *testing.T) {
	if got := agentNameForHarden(learnCmdWithResolver(launcherconfig.Config{Agent: "pi"})); got != "pi" {
		t.Errorf("agentNameForHarden = %q, want pi", got)
	}
	if got := agentNameForHarden(learnCmdWithResolver(launcherconfig.Config{})); got != defaultAgentName {
		t.Errorf("agentNameForHarden(empty resolver agent) = %q, want %q", got, defaultAgentName)
	}
	if got := agentNameForHarden(learnBareCmd()); got != defaultAgentName {
		t.Errorf("agentNameForHarden(bare) = %q, want %q", got, defaultAgentName)
	}
}

// TestAgentConfigDirNamesReturnsTheProfilesDirs pins that a resolved profile
// yields its config dir names for the value scan.
func TestAgentConfigDirNamesReturnsTheProfilesDirs(t *testing.T) {
	if names := agentConfigDirNames("opencode2"); len(names) == 0 {
		t.Error("agentConfigDirNames(opencode2) = nil, want the profile's dir names")
	}
}

// TestConfigHardenBareCommandUsesTheIdentitySlug pins the no-resolver fallback:
// with no context slug, harden derives the slug from the project identity, so a
// per-slug secret for that slug is found.
func TestConfigHardenBareCommandUsesTheIdentitySlug(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	dir := configpaths.Get().UserSlugConfigDir(effectiveConfigSlug(identity))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, dir, configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  value: sk\n  host: api.example\n  allow_any_host_dangerous: true\n")
	ui := &termiotest.Mock{}

	if err := runConfigHarden(learnBareCmd(), ui); err != nil {
		t.Fatalf("config harden: %v", err)
	}
	if len(ui.AcknowledgeCalls) == 0 {
		t.Fatalf("harden found nothing at the identity slug; output = %v/%v", ui.InfoCalls, ui.OutCalls)
	}
}

// TestSecretValueFromScopesSkipsAnEmptyValue pins that a scope declaring the env
// var with no value yields no value, not an empty one.
func TestSecretValueFromScopesSkipsAnEmptyValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.UserSlugConfigDir("widget-abc"), configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  host: api.example\n")

	value, ok := secretValueFromScopes(
		configpaths.ConfigScopes(paths, "widget-abc"),
		"CUSTOM_TOKEN",
		&termiotest.Mock{},
	)
	if ok || value != "" {
		t.Fatalf("secretValueFromScopes over an empty value = %q, %v; want no value", value, ok)
	}
}

// TestSecretValueFromSourceResolvesADeclaredEmptyValue pins that a scope
// directory that declares the env var with no value resolves it as an empty
// value, so a caller never substitutes a same-named value from another scope.
func TestSecretValueFromSourceResolvesADeclaredEmptyValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := t.TempDir()
	testutil.WriteFile(t, dir, configpaths.EnvSecretFileName+".yaml", "CUSTOM_TOKEN:\n  host: api.example\n")

	value, ok := secretValueFromSource(dir, "CUSTOM_TOKEN", &termiotest.Mock{})
	if !ok || value != "" {
		t.Fatalf("secretValueFromSource over a declared empty value = %q, %v; want (\"\", true)", value, ok)
	}
	if _, ok := secretValueFromSource(dir, "MISSING_TOKEN", &termiotest.Mock{}); ok {
		t.Fatal("secretValueFromSource over an absent env var resolved a value")
	}
}

// TestSecretValueFromAgentConfigsFindsAValueAcrossScopesAndDirs pins that the
// scan walks every scope and every dir name until it finds the credential, so a
// value in the lowest-precedence scope's second dir name is still resolved.
func TestSecretValueFromAgentConfigsFindsAValueAcrossScopesAndDirs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := filepath.Join(paths.UserConfigDir(), "opencode")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-generic","baseURL":"https://api.openai.com/v1"}}}}`)

	value, ok := secretValueFromAgentConfigs(
		configpaths.ConfigScopes(paths, "widget-abc"),
		[]string{"absent", "opencode"},
		"OPENAI_API_KEY",
	)
	if !ok || value != "sk-generic" {
		t.Fatalf("secretValueFromAgentConfigs = %q, %v; want the generic-scope value", value, ok)
	}
}

// TestInlineCredentialValueFindsAValueAfterASkippedDirectory pins that the scan
// passes a directory entry and reads the files that follow it.
func TestInlineCredentialValueFindsAValueAfterASkippedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "0-nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	value, ok := inlineCredentialValue(dir, "OPENAI_API_KEY")
	if !ok || value != "sk-inline" {
		t.Fatalf("inlineCredentialValue = %q, %v; want sk-inline", value, ok)
	}
}

// TestInlineCredentialValueReturnsNothingForAMissingDir pins that an unreadable
// directory yields no value.
func TestInlineCredentialValueReturnsNothingForAMissingDir(t *testing.T) {
	value, ok := inlineCredentialValue(filepath.Join(t.TempDir(), "missing"), "OPENAI_API_KEY")
	if ok || value != "" {
		t.Fatalf("inlineCredentialValue over a missing dir = %q, %v; want no value", value, ok)
	}
}

// TestInlineCredentialValueInFileSkipsALoginStore pins that a path the shared
// exclusion rejects is never read, even when its content would classify.
func TestInlineCredentialValueInFileSkipsALoginStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".codex", "auth.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	// The content is a classifiable inline credential, so only the login-store
	// skip keeps the scan from reading it.
	testutil.WritePath(t, path,
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	value, ok := inlineCredentialValueInFile(path, "OPENAI_API_KEY")
	if ok || value != "" {
		t.Fatalf("inlineCredentialValueInFile over a login store = %q, %v; want no value", value, ok)
	}
}

// TestInlineCredentialValueInFileIgnoresAnotherEnvVar pins that a file whose
// credential names a different env var yields no value for the requested one.
func TestInlineCredentialValueInFileIgnoresAnotherEnvVar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.jsonc")
	testutil.WritePath(t, path,
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	value, ok := inlineCredentialValueInFile(path, "OTHER_TOKEN")
	if ok || value != "" {
		t.Fatalf("inlineCredentialValueInFile for another env var = %q, %v; want no value", value, ok)
	}
}

// TestInlineCredentialValueInFileIgnoresAnEmptyValue pins that an inline key
// whose value is empty yields no value, so an empty credential is never written
// as a secret.
func TestInlineCredentialValueInFileIgnoresAnEmptyValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.jsonc")
	testutil.WritePath(t, path,
		`{"provider":{"openai":{"options":{"apiKey":"","baseURL":"https://api.openai.com/v1"}}}}`)

	value, ok := inlineCredentialValueInFile(path, "OPENAI_API_KEY")
	if ok || value != "" {
		t.Fatalf("inlineCredentialValueInFile over an empty value = %q, %v; want no value", value, ok)
	}
}

// TestSecretValueFromAgentConfigsFindsNoMatch pins that a scan over an
// agent-config tree with no matching credential resolves nothing rather than
// inventing a value.
func TestSecretValueFromAgentConfigsFindsNoMatch(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "widget-abc")

	value, ok := secretValueFromAgentConfigs(scopes, []string{"opencode"}, "MISSING_TOKEN")
	if ok || value != "" {
		t.Fatalf("secretValueFromAgentConfigs = %q, %v; want no match", value, ok)
	}
}

// TestHardenSecretValuePrefersTheFindingsSource pins that a finding's value
// comes from the source it names, not from a same-named secret in a
// higher-precedence scope: the inline credential's own file supplies sk-inline,
// not the per-slug scope's sk-scope.
func TestHardenSecretValuePrefersTheFindingsSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"OPENAI_API_KEY:\n  value: sk-scope\n  host: api.corp.example\n")
	agentFile := filepath.Join(
		configpathstest.CreateDir(filepath.Join(paths.UserSlugConfigDir(slug), "opencode")),
		"opencode.jsonc",
	)
	testutil.WritePath(t, agentFile,
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	resolve := hardenSecretValue(configpaths.ConfigScopes(paths, slug), "opencode", &termiotest.Mock{})
	value, ok := resolve(analyser.SecretWrite{
		EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"}, Source: agentFile,
	})

	if !ok || value != "sk-inline" {
		t.Fatalf("inline source value = %q, %v; want the inline value sk-inline", value, ok)
	}
}

// TestHardenSecretValueReadsAScopeSource pins that a scope-sourced finding
// resolves from its own scope directory.
func TestHardenSecretValueReadsAScopeSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-per-slug\n  host: api.widget.example\n")

	resolve := hardenSecretValue(configpaths.ConfigScopes(paths, slug), "opencode", &termiotest.Mock{})
	value, ok := resolve(analyser.SecretWrite{
		EnvVar: "WIDGET_TOKEN", Hosts: []string{"api.widget.example"}, Source: paths.UserSlugConfigDir(slug),
	})

	if !ok || value != "sk-per-slug" {
		t.Fatalf("scope source value = %q, %v; want the scope value sk-per-slug", value, ok)
	}
}

// TestConfigHardenToleratesAMalformedScopeSecret pins that a scope secret file the
// parser cannot read never aborts the audit: the inline credential still yields
// its finding with the default placeholder, and an unrelated finding is reported.
func TestConfigHardenToleratesAMalformedScopeSecret(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdHarden)
	stubPrepareMSBRuntime(t)
	acceptEveryFinding(ui)
	slug := hardenSlug(t, cmd)
	testutil.WriteFile(t, configpaths.Get().UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"BROKEN_KEY: [unterminated\n")
	agentDir := configpathstest.CreateDir(
		filepath.Join(configpaths.Get().UserSlugConfigDir(slug), mustOpencode2(t).ConfigDirName()),
	)
	testutil.WritePath(t, filepath.Join(agentDir, "opencode.jsonc"),
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config harden aborted on a malformed scope secret: %v", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "the network profile public admits broad egress") {
		t.Errorf("InfoCalls = %v, want the unrelated finding still reported", ui.InfoCalls)
	}
	if !strings.Contains(joined, "skipped static secret OPENAI_API_KEY") {
		t.Errorf("InfoCalls = %v, want the inline finding still reported", ui.InfoCalls)
	}
}

// TestHardenSecretPlaceholderStopsAtTheSourceDeclaration pins that a token from
// another scope never joins a value from the source: a per-slug declaration
// without a placeholder keeps the env-var default even when a same-named generic
// declaration carries a custom token, and only a source that declares nothing
// falls through to the scopes.
func TestHardenSecretPlaceholderStopsAtTheSourceDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserConfigDir(), configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  value: sk-generic\n  host: api.example\n  placeholder: msb-generic\n")
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  value: sk-per-slug\n  host: api.widget.example\n")

	resolve := hardenSecretPlaceholder(configpaths.ConfigScopes(paths, slug), &termiotest.Mock{})

	source := analyser.SecretWrite{
		EnvVar: "CUSTOM_TOKEN", Hosts: []string{"api.widget.example"}, Source: paths.UserSlugConfigDir(slug),
	}
	if placeholder, ok := resolve(source); ok || placeholder != "" {
		t.Errorf("source-declared token = %q, %v; want the env-var default (no token)", placeholder, ok)
	}
	if placeholder, ok := resolve(analyser.SecretWrite{EnvVar: "CUSTOM_TOKEN"}); ok || placeholder != "" {
		t.Errorf("source-less token = %q, %v; want no token from the generic scope", placeholder, ok)
	}
}

// TestHardenSecretPlaceholderWalksProjectThenPerSlug pins the scope walk a
// source-less write falls through to: harden rewrites the project or per-slug
// scope, so those supply a token, project before per-slug as the merge
// precedence orders them, and the generic user scope never does.
func TestHardenSecretPlaceholderWalksProjectThenPerSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserConfigDir(), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-generic\n  host: api.example\n  placeholder: msb-generic\n")
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-per-slug\n  host: api.widget.example\n  placeholder: msb-per-slug\n")
	testutil.WriteFile(t, paths.ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-project\n  host: api.widget.example\n  placeholder: msb-project\n")

	resolve := hardenSecretPlaceholder(configpaths.ConfigScopes(paths, slug), &termiotest.Mock{})

	if placeholder, ok := resolve(analyser.SecretWrite{EnvVar: "WIDGET_TOKEN"}); !ok || placeholder != "msb-project" {
		t.Errorf("token = %q, %v; want the project scope's msb-project first", placeholder, ok)
	}
	if placeholder, ok := resolve(analyser.SecretWrite{EnvVar: "OTHER_TOKEN"}); ok || placeholder != "" {
		t.Errorf("token = %q, %v; want none for a name no rewrite scope declares", placeholder, ok)
	}
}

// TestHardenSecretPlaceholderReResolvesTheSource pins that the placeholder a
// rewrite keeps is read from the source at apply time: the resolver returns the
// placeholder the source declares now, so the plan rebuilt under the lock never
// writes the one the finding captured before the prompt.
func TestHardenSecretPlaceholderReResolvesTheSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	dir := paths.UserSlugConfigDir(slug)
	testutil.WriteFile(t, dir, configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  value: sk-custom\n  host: api.widget.example\n  placeholder: msb-before\n")

	resolve := hardenSecretPlaceholder(configpaths.ConfigScopes(paths, slug), &termiotest.Mock{})
	write := analyser.SecretWrite{
		EnvVar: "CUSTOM_TOKEN", Hosts: []string{"api.widget.example"}, Placeholder: "msb-stale",
		Source: dir,
	}

	placeholder, ok := resolve(write)
	if !ok || placeholder != "msb-before" {
		t.Fatalf("hardenSecretPlaceholder = %q, %v; want the source's current msb-before", placeholder, ok)
	}
	if write.Placeholder != "msb-stale" {
		t.Errorf("the resolver changed the finding's write (placeholder %q)", write.Placeholder)
	}
}

// TestHardenSecretPlaceholderFallsBackToTheScopes pins that a write whose source
// carries no placeholder resolves the declaration by precedence, and that an
// inline credential's source (a site-controlled file) supplies none.
func TestHardenSecretPlaceholderFallsBackToTheScopes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"CUSTOM_TOKEN:\n  value: sk-custom\n  host: api.widget.example\n")

	resolve := hardenSecretPlaceholder(configpaths.ConfigScopes(paths, slug), &termiotest.Mock{})
	if placeholder, ok := resolve(analyser.SecretWrite{EnvVar: "CUSTOM_TOKEN"}); ok || placeholder != "" {
		t.Errorf("source-less declared secret = %q, %v; want no placeholder (the default applies)", placeholder, ok)
	}

	inline := filepath.Join(t.TempDir(), "opencode.jsonc")
	testutil.WritePath(t, inline, "placeholder: msb-inline\n")
	if placeholder, ok := resolve(analyser.SecretWrite{EnvVar: "TOKEN", Source: inline}); ok || placeholder != "" {
		t.Errorf("inline source = %q, %v; want no placeholder read from an agent config file", placeholder, ok)
	}
}

// TestHardenSecretValueFallsBackWithoutASource pins that a write naming no source
// (a session proposal uses its own resolver, so this path is config harden's
// safety net) still resolves by precedence.
func TestHardenSecretValueFallsBackWithoutASource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slug := "widget-abc"
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
		"WIDGET_TOKEN:\n  value: sk-precedence\n  host: api.widget.example\n")

	resolve := hardenSecretValue(configpaths.ConfigScopes(paths, slug), "opencode", &termiotest.Mock{})
	if value, ok := resolve(analyser.SecretWrite{EnvVar: "WIDGET_TOKEN"}); !ok || value != "sk-precedence" {
		t.Fatalf("source-less value = %q, %v; want the precedence value", value, ok)
	}
	if _, ok := resolve(analyser.SecretWrite{EnvVar: "MISSING_TOKEN"}); ok {
		t.Error("a source-less write with no matching secret resolved a value")
	}
}

// TestSecretValueFromSource covers each shape a source can take: an empty
// source, a path that does not exist, a scope directory with and without the
// env var, and an agent config file with and without the credential.
func TestSecretValueFromSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	dir := t.TempDir()
	testutil.WriteFile(t, dir, configpaths.EnvSecretFileName+".yaml",
		"TOKEN:\n  value: sk-dir\n  host: api.example\n")
	agentFile := filepath.Join(dir, "opencode.jsonc")
	testutil.WritePath(t, agentFile,
		`{"provider":{"openai":{"options":{"apiKey":"sk-file","baseURL":"https://api.openai.com/v1"}}}}`)

	for _, tc := range []struct {
		name   string
		source string
		envVar string
		want   string
		ok     bool
	}{
		{name: "empty source", envVar: "TOKEN"},
		{name: "missing path", source: filepath.Join(dir, "nope"), envVar: "TOKEN"},
		{name: "scope dir", source: dir, envVar: "TOKEN", want: "sk-dir", ok: true},
		{name: "scope dir without the env var", source: dir, envVar: "OTHER"},
		{name: "agent config file", source: agentFile, envVar: "OPENAI_API_KEY", want: "sk-file", ok: true},
		{name: "agent config file without the credential", source: agentFile, envVar: "OTHER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, ok := secretValueFromSource(tc.source, tc.envVar, ui)
			if ok != tc.ok || value != tc.want {
				t.Fatalf("secretValueFromSource(%q, %q) = %q, %v; want %q, %v",
					tc.source, tc.envVar, value, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestInlineCredentialValueSkipsDirsAndLoginStores pins that a directory entry
// and a skipped file (the dotenv) contribute no value.
func TestInlineCredentialValueSkipsDirsAndLoginStores(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o750); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	testutil.WriteFile(t, dir, ".env", "OPENAI_API_KEY=sk-dotenv\n")

	value, ok := inlineCredentialValue(dir, "OPENAI_API_KEY")
	if ok || value != "" {
		t.Fatalf("inlineCredentialValue = %q, %v; want no value", value, ok)
	}
}

// TestInlineCredentialValueSkipsAnUnreadableFile pins that a file the read
// cannot open contributes no value; a dangling symlink stands in for any read
// error.
func TestInlineCredentialValueSkipsAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "opencode.jsonc")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	value, ok := inlineCredentialValue(dir, "OPENAI_API_KEY")
	if ok || value != "" {
		t.Fatalf("inlineCredentialValue = %q, %v; want no value", value, ok)
	}
}

// TestAgentConfigDirNamesUnknownAgent pins that an unknown agent scans no dirs.
func TestAgentConfigDirNamesUnknownAgent(t *testing.T) {
	if names := agentConfigDirNames("no-such-agent"); names != nil {
		t.Errorf("agentConfigDirNames = %v, want nil for an unknown agent", names)
	}
}

// TestPrintHardenSummaryCountsEveryOutcome pins that each outcome is counted and
// a non-applied one is detailed, so an interactive run shows what it wrote and
// why a finding stayed.
func TestPrintHardenSummaryCountsEveryOutcome(t *testing.T) {
	ui := &termiotest.Mock{}
	results := []learnapply.ApplyResult{
		{
			Finding: analyser.Finding{Evidence: analyser.Evidence{Summary: "applied one"}},
			Outcome: learnapply.OutcomeApplied,
		},
		{
			Finding: analyser.Finding{Evidence: analyser.Evidence{Summary: "declined one"}},
			Outcome: learnapply.OutcomeDeclined,
		},
		{
			Finding: analyser.Finding{Evidence: analyser.Evidence{Summary: "skipped one"}},
			Outcome: learnapply.OutcomeSkipped,
			Note:    "a reason",
		},
		{
			Finding: analyser.Finding{Evidence: analyser.Evidence{Summary: "reported one"}},
			Outcome: learnapply.OutcomeNotApplicable,
			Note:    "reported only",
		},
		{
			Finding: analyser.Finding{Evidence: analyser.Evidence{Summary: "failed one"}},
			Outcome: learnapply.OutcomeFailed,
			Err:     "boom",
		},
	}

	printHardenSummary(ui, results)

	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "5 findings: 1 applied, 1 declined, 1 skipped, 1 reported, 1 failed") {
		t.Errorf("summary = %q, want every outcome counted", joined)
	}
	if !strings.Contains(joined, "skipped skipped one: a reason") {
		t.Errorf("summary = %q, want the skipped detail line", joined)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "failed one failed: boom") {
		t.Errorf("warnings = %v, want the failed detail line", ui.WarnCalls)
	}
}

// TestFindingNounFallsBackToKind pins that a finding without an evidence summary
// is named by its kind.
func TestFindingNounFallsBackToKind(t *testing.T) {
	got := findingNoun(analyser.Finding{Kind: analyser.KindConfig})
	if got != string(analyser.KindConfig) {
		t.Errorf("findingNoun = %q, want %q", got, analyser.KindConfig)
	}
}

// TestConfigAgentGooseMergesYAMLSnippets verifies that goose snippets under
// either YAML extension merge into one config.yaml document.
func TestConfigAgentGooseMergesYAMLSnippets(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "goose")
	a, _ := agent.Lookup("goose")
	dir := configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName()))
	testutil.WriteFile(t, dir, "config-provider.yaml", "GOOSE_PROVIDER: anthropic\nGOOSE_MODEL: claude-sonnet-4-5\n")
	testutil.WriteFile(t, dir, "config-ui.yml", "GOOSE_CLI_THEME: dark\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent goose: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"config-provider.yaml", "config-ui.yml", "merged agent config:",
		"GOOSE_PROVIDER: anthropic", "GOOSE_MODEL: claude-sonnet-4-5", "GOOSE_CLI_THEME: dark",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

// TestConfigAgentGrokBuildMergesTOMLSnippets verifies that grok-build snippets
// merge into one TOML document.
func TestConfigAgentGrokBuildMergesTOMLSnippets(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "grok-build")
	a, _ := agent.Lookup("grok-build")
	dir := configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName()))
	testutil.WriteFile(t, dir, "config-ui.toml", "[ui]\nscreen_mode = \"minimal\"\n")
	testutil.WriteFile(t, dir, "config-cli.toml",
		"[cli]\nchannel = \"stable\"\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent grok-build: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"config-ui.toml", "config-cli.toml", "merged agent config:",
		"[ui]", "screen_mode = 'minimal'", "[cli]", "channel = 'stable'",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

// TestConfigAgentMistralVibeMergesTOMLSnippets verifies that mistral-vibe
// snippets merge into one TOML document.
func TestConfigAgentMistralVibeMergesTOMLSnippets(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "config", "agent", "mistral-vibe")
	a, _ := agent.Lookup("mistral-vibe")
	dir := configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), a.ConfigDirName()))
	testutil.WriteFile(t, dir, "config-model.toml", "active_model = \"devstral-2\"\n")
	testutil.WriteFile(t, dir, "config-ui.toml", "vim_keybindings = true\nenable_telemetry = false\n")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config agent mistral-vibe: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"config-model.toml", "config-ui.toml", "merged agent config:",
		"active_model = 'devstral-2'", "vim_keybindings = true", "enable_telemetry = false",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q, got:\n%s", want, joined)
		}
	}
}

// TestConfigLearnLeavesASessionAnotherLauncherOwns pins that config learn does
// not review, and so does not consume, a session whose launcher still runs: that
// launcher's own after-run owns it.
func TestConfigLearnLeavesASessionAnotherLauncherOwns(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	release, err := learn.ClaimSession(key)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	t.Cleanup(release)
	captured := stubLearnAnalyse(t)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "still running") {
		t.Errorf("InfoCalls = %v, want the still-running line", ui.InfoCalls)
	}
	if captured.called {
		t.Error("config learn analysed a session another launcher owns")
	}
	if _, ok, _ := learn.ReadSession(key); !ok {
		t.Error("config learn cleared a session another launcher owns")
	}
}

// TestConfigLearnNamesTheLostObservation pins that reviewing a session whose
// launcher ended before saving the observation says so, reviews the home
// changes, and names the run that learns the network again.
func TestConfigLearnNamesTheLostObservation(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	cmd, ui := setupCommandFixtures(t, cmdConfig, cmdLearn, "--agent", defaultAgentName)
	ui.IsInteractiveResult = true
	stubPrepareMSBRuntime(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
	stubLearnHomeVolume(t, "/home/vol")
	captured := stubLearnAnalyse(t)
	heldWhileReading := false
	origRead := learnReadSession
	learnReadSession = func(k state.Key) (state.LearnSession, bool, error) {
		release, claimErr := learn.ClaimSession(k)
		if claimErr == nil {
			release()
		}
		heldWhileReading = errors.Is(claimErr, learn.ErrSessionOwned)
		return origRead(k)
	}
	t.Cleanup(func() { learnReadSession = origRead })
	heldDuringReview := false
	stubbed := learnAnalyse
	learnAnalyse = func(
		ctx context.Context, a learn.Analysis, ui learn.PromptUI, mode options.Mode, setByFlag func(string) bool,
	) (learn.Summary, error) {
		release, claimErr := learn.ClaimSession(key)
		if claimErr == nil {
			release()
		}
		heldDuringReview = errors.Is(claimErr, learn.ErrSessionOwned)
		return stubbed(ctx, a, ui, mode, setByFlag)
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config learn: %v", err)
	}
	if !heldWhileReading || !heldDuringReview {
		t.Errorf("config learn owned the session while reading %v, during the review %v; want both",
			heldWhileReading, heldDuringReview)
	}
	info := strings.Join(ui.InfoCalls, "\n")
	for _, want := range []string{"network observation was not saved", learn.RelearnCommand(key.Agent)} {
		if !strings.Contains(info, want) {
			t.Errorf("InfoCalls = %q, want it to contain %q", info, want)
		}
	}
	if !captured.called {
		t.Error("config learn did not review the home changes")
	}
}

// TestConfigLearnSaysWhenThereIsNothingToReview pins that a review with no
// finding and no undetermined source says so instead of printing nothing.
func TestConfigLearnSaysWhenThereIsNothingToReview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		summary learn.Summary
		want    bool
	}{
		{"empty", learn.Summary{}, true},
		{"undetermined", learn.Summary{Undetermined: []string{"opencode2-sqlite"}}, false},
		{"finding", learn.Summary{Results: []learnapply.ApplyResult{{}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initTestProjectDir(t)
			cmd, ui := setupConfigLearnFixtures(t)
			stubPrepareMSBRuntime(t)
			seedLearnState(t, learnTestKey(t), state.LearnSession{HomeVolume: "vol-1"})
			stubLearnHomeVolume(t, "/home/vol")
			stubLearnAnalyse(t).summary = tc.summary

			if err := cmd.Execute(); err != nil {
				t.Fatalf("config learn: %v", err)
			}
			if got := slices.Contains(ui.InfoCalls, "The learning session found nothing to review."); got != tc.want {
				t.Errorf("nothing-to-review line = %v, want %v (InfoCalls %v)", got, tc.want, ui.InfoCalls)
			}
		})
	}
}

// TestConfigLearnFailsWhenTheSessionCannotBeClaimed pins that a lock failure
// other than contention is an error, not a "still running" report.
func TestConfigLearnFailsWhenTheSessionCannotBeClaimed(t *testing.T) {
	initTestProjectDir(t)
	cmd, ui := setupConfigLearnFixtures(t)
	stubPrepareMSBRuntime(t)
	lockDir := state.ProjectVMLockDir(learnTestKey(t))
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	err := cmd.Execute()

	if err == nil || !strings.Contains(err.Error(), "create learn owner lock dir") {
		t.Errorf("config learn error = %v, want the claim failure", err)
	}
	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "still running") {
		t.Errorf("InfoCalls = %v, want no still-running report", ui.InfoCalls)
	}
}

func TestConfigLearnReportsAStateThatBreaksWhileOpeningTheHome(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "review-home"})
	captured := stubLearnAnalyse(t)
	original := learnHomeVolume
	t.Cleanup(func() { learnHomeVolume = original })
	learnHomeVolume = func(context.Context, string) (string, error) {
		path := filepath.Join(state.KeyDir(key), "state.yaml")
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Mkdir(path, 0o700))
		return "/home/review", nil
	}

	err := runConfigLearn(learnGateCmd(), &termiotest.Mock{IsInteractiveResult: true})

	require.ErrorContains(t, err, "read state for "+key.Slug)
	require.ErrorIs(t, err, syscall.EISDIR)
	require.False(t, captured.called)
}

func TestConfigLearnDeletesOnlyTheCaptureOfAClearedSession(t *testing.T) {
	for name, testCase := range map[string]struct {
		cleared bool
		saved   bool
		deletes bool
	}{
		"cleared with capture":    {cleared: true, saved: true, deletes: true},
		"not cleared":             {saved: true},
		"cleared without capture": {cleared: true},
	} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			configpathstest.WithMockConfigPaths(t)
			key := learnTestKey(t)
			record := state.LearnSession{HomeVolume: "review-home"}
			if testCase.saved {
				capture, err := channel.Save(key.Slug, 1763458200, channel.Observation{})
				require.NoError(t, err)
				record.ArtefactPath = capture
			}
			seedLearnState(t, key, record)
			stubLearnHomeVolume(t, "/home/review")
			stubLearnAnalyse(t)
			originalClear, originalDelete := learnClearSession, learnDeleteArtefact
			t.Cleanup(func() { learnClearSession, learnDeleteArtefact = originalClear, originalDelete })
			learnClearSession = func(state.Key, state.LearnSession) (bool, error) { return testCase.cleared, nil }
			var deleted []string
			learnDeleteArtefact = func(path string) error {
				deleted = append(deleted, path)
				return nil
			}

			require.NoError(t, runConfigLearn(learnGateCmd(), &termiotest.Mock{IsInteractiveResult: true}))

			if testCase.deletes {
				require.Equal(t, []string{record.ArtefactPath}, deleted)
			} else {
				require.Empty(t, deleted)
			}
		})
	}
}
