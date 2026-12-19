package learnapply

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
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
