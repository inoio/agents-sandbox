package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestReopenSetupProtectsTheEffectiveAgentConfig(t *testing.T) {
	for _, existing := range []string{"opencode2/opencode-extra.jsonc", "opencode2/config.json", "opencode/opencode.jsonc"} {
		t.Run(existing, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
			const slug = "widget-abc"
			facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
			require.NoError(t, err)
			facts.ReopenSetup(paths, hostHome, false)
			require.NoError(t, facts.seedConflict)

			// An existing config can appear in another scope while the menu is open.
			const otherConfig = `{"share":"manual"}`
			writeHostFile(t, paths.UserConfigDir(), existing, otherConfig)
			_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
			require.ErrorContains(t, err, filepath.Dir(filepath.Join(paths.UserConfigDir(), existing)))
			require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
			kept, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), existing))
			require.NoError(t, err)
			require.JSONEq(t, otherConfig, string(kept))
		})
	}
}

func TestReopenSetupKeepsExistingInstructionsAndImportsConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "Host instructions\n")
	writeHostFile(t, hostHome, ".config/opencode/commands/guest-only.md", "Do not displace a guest-owned file\n")
	const slug = "widget-abc"
	slugDir := paths.UserSlugConfigDir(slug)
	const instructions = "opencode2/AGENTS.md"
	const keptContent = "Existing instructions\n"
	writeHostFile(t, slugDir, instructions, keptContent)
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode.jsonc", `{"snapshot":false}`)
	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "commands", "guest-only.md"))
	kept, err := os.ReadFile(filepath.Join(slugDir, instructions))
	require.NoError(t, err)
	require.Equal(t, keptContent, string(kept))
	merged, err := configmerge.BuildMerged("opencode.jsonc", "opencode*.json*", []string{
		filepath.Join(paths.UserConfigDir(), "opencode2"), filepath.Join(slugDir, "opencode2"),
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"snapshot":false,"share":"disabled"}`, string(merged.Content))
}

func TestReopenSetupProtectsConfigFromHomeMapping(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	const slug = "widget-abc"
	slugDir := paths.UserSlugConfigDir(slug)
	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)

	writeHostFile(t, slugDir, "config.yaml", "home:\n  .config/opencode/config.json: current.json\n")
	writeHostFile(t, slugDir, "current.json", `{"share":"manual"}`)
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.ErrorContains(t, err, "home: mapping for")
	require.ErrorContains(t, err, ".config/opencode/config.json")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))

	facts.ReopenSetup(paths, hostHome, false)
	require.ErrorContains(t, facts.seedConflict, "current.json")
	require.False(t, facts.canOfferHostSeed())
}
