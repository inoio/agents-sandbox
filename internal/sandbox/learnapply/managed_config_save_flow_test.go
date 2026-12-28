package learnapply

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// saveAnthropicReference runs the analysis of a session that added an
// Anthropic key reference, prepared by declare, and applies the one finding it
// offers. The analysis and the commit must agree on the declarations: what is
// offered saves.
func saveAnthropicReference(t *testing.T, declare func(paths configpaths.ConfigPaths)) {
	t.Helper()
	facts, logger := strictFacts(t, `{}`,
		`{"provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}}`)
	declare(facts.Paths)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", logger.WarnCalls)
	require.Equal(t, []string{"ANTHROPIC_API_KEY"}, findings[0].Writes[0].ManagedConfig().RequiresEnvVars)
	ui, _ := interactiveUI()
	results := Apply(findings, ApplyOptions{
		Paths: facts.Paths, Slug: strictSlug, Agent: "opencode2", UI: ui, Mode: options.ModeRun,
	})
	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.FileExists(t, filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))
}

func TestManagedConfigSaveAcceptsAReferenceTheLegacySecretFileDeclares(t *testing.T) {
	for name, scopeDir := range map[string]func(configpaths.ConfigPaths) string{
		"user scope":     configpaths.ConfigPaths.UserConfigDir,
		"per-slug scope": func(paths configpaths.ConfigPaths) string { return paths.UserSlugConfigDir(strictSlug) },
	} {
		t.Run(name, func(t *testing.T) {
			saveAnthropicReference(t, func(paths configpaths.ConfigPaths) {
				testutil.WriteFile(t, scopeDir(paths), configpaths.EnvSecretFileName,
					"ANTHROPIC_API_KEY=v@api.anthropic.com\n")
			})
		})
	}
}

// TestManagedConfigSaveReadsAnUnreadableLegacySecretFileAsDeclaringNothing pins
// that a legacy env.secret the runtime cannot read does not block a save the
// YAML declaration backs: the runtime and the analysis read it as empty too.
func TestManagedConfigSaveReadsAnUnreadableLegacySecretFileAsDeclaringNothing(t *testing.T) {
	saveAnthropicReference(t, func(paths configpaths.ConfigPaths) {
		require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "ANTHROPIC_API_KEY",
			envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))
		require.NoError(t, os.MkdirAll(filepath.Join(paths.UserConfigDir(), configpaths.EnvSecretFileName), 0o750))
	})
}

// A host file that appears while the proposal is open would be displaced by the
// first snippet, so the host is asked again before the write.
func TestManagedConfigSaveRefusesAFirstSnippetOnceAHostFileIsCopied(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	facts.ProvisionHostConfig = true
	findings := managedConfigFindings(t, facts)
	require.Len(t, findings, 1)
	hostHome, err := facts.Paths.UserHomeDir()
	require.NoError(t, err)
	hostDir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(hostDir, 0o700))
	testutil.WriteFile(t, hostDir, "opencode.json", `{"share":"manual"}`)

	ui, _ := interactiveUI()
	results := Apply(findings, ApplyOptions{
		Paths: facts.Paths, Slug: strictSlug, Agent: "opencode2", UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "would replace")
	require.NoFileExists(t, filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))
}

// Only a first snippet depends on the host, so any other write is applied even
// while the host cannot be checked.
func TestManagedConfigSaveChecksTheHostOnlyForAFirstSnippet(t *testing.T) {
	configpathstest.WithMockConfigPathsHomeError(t, errors.New("home unavailable"))
	paths := configpaths.Get()
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{managedConfigFinding("opencode.jsonc", `{}`)}, ApplyOptions{
		Paths: paths, Slug: strictSlug, Agent: "opencode2", UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
}
