package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/titanous/json5"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestSeedInstallsReviewedOpenCode2Integrations(t *testing.T) {
	for _, candidate := range []string{
		`{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}},"plugin":["@fro.bot/opencode-plugin@0.1.0"]}`,
		`{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`,
	} {
		slugDir, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.jsonc", candidate}}, SeedOptions{})
		require.NoError(t, err)
		content, err := os.ReadFile(filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
		require.NoError(t, err)
		require.JSONEq(t, candidate, string(content))
	}
}

func TestSeedRefusesSplitContext7Spellings(t *testing.T) {
	const remote = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"mcp":{"context7":` + remote + `}}`},
		{"opencode.jsonc", `{"mcp":{"servers":{"context7":` + remote + `}}}`},
	}, SeedOptions{})
	require.ErrorContains(t, err, "ambiguous")
	require.NoDirExists(t, filepath.Join(slugDir, "opencode2"))
}

func TestSeedRefusesTheWholeIntegrationUnitAndNamesItsUnsupportedPaths(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`},
		{"opencode.jsonc", `{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp",` +
			`"oauth":true,"command":["npx","example"]}}}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "a value is outside what the transfer policy admits (at `mcp.context7.oauth`)")
	require.NotContains(t, err.Error(), "it holds a credential")
	require.ErrorContains(t, err, "No part of this config unit was imported")
	require.ErrorContains(t, err, "otherwise eligible settings in `opencode.json`")
	require.ErrorContains(t, err, "Configure the settings you want manually in the per-slug agent config")
	require.ErrorContains(t, err, "If a config override replaces it, edit the config your agent actually uses.")
	require.ErrorContains(t, err, filepath.Join(slugDir, "opencode2"))
	require.NoDirExists(t, filepath.Join(slugDir, "opencode2"))
}

// TestSeedIgnoresAHostConfigJSON pins that the import ignores opencode2's
// config.json, which the agent no longer reads: it is not offered as a unit
// member, refuses nothing, and is never copied — also when it is malformed.
func TestSeedIgnoresAHostConfigJSON(t *testing.T) {
	for _, configJSON := range []string{
		`{`,
		`{"permissions":[{"action":"edit","resource":"*","effect":"deny"}]}`,
	} {
		t.Run(configJSON, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			hostConfigJSON := filepath.Join(hostHome, ".config/opencode/config.json")
			writeHostFile(t, hostHome, ".config/opencode/config.json", configJSON)
			writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
			facts, err := BuildFacts(
				"opencode2",
				"widget-abc",
				hostHome,
				Gates{Learn: true, StrictTransfer: true},
				paths,
			)
			require.NoError(t, err)

			require.NotContains(t, facts.HostFiles, hostConfigJSON, "the unit never reads config.json")
			_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
			require.NoError(t, err)
			slugDir := paths.UserSlugConfigDir("widget-abc")
			require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
			require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "config.json"))
		})
	}
}

func TestSeedShowsTheSummaryBeforeItTakesTheLock(t *testing.T) {
	restore := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = restore })
	locked := false
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		release, err := restore(slug, name, onWait)
		locked = err == nil
		return func() { locked = false; release() }, err
	}
	askedUnderLock := false
	choose := func(offer SummaryOffer) SummaryAnswer {
		askedUnderLock = askedUnderLock || locked
		return takeEverySetting(offer)
	}

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.json", `{"theme":"x"}`}},
		SeedOptions{ChooseSettings: choose})

	require.NoError(t, err)
	require.False(t, askedUnderLock, "no lock is held across the prompt")
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
}

func TestSeedSavesSiblingsSharingAPrefixSeparately(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{
			"opencode.json",
			`{"mcp":{"srv":{"type":"local","command":["x"],"pool":"x"},"srv-other":{"type":"local","command":["x"],"pool":"x"}}}`,
		},
	}, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
	var saved []string
	for _, pattern := range learnpatterns.Load(configpaths.Get(), "widget-abc", "opencode2").Patterns {
		saved = append(saved, pattern.String())
	}
	require.ElementsMatch(t, []string{"mcp.srv.**", "mcp.srv-other.**"}, saved,
		"a prefix-sharing sibling is its own pattern, never reached by the other")
}

func TestSeedRefusesALiteralKeyThatRecursInAnotherMember(t *testing.T) {
	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{
		{
			"opencode.json",
			`{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"plainkey99"}}}}`,
		},
		{"opencode.jsonc", `{"provider":{"y":{"name":"plainkey99"}}}`},
	}, SeedOptions{})

	require.Error(t, err)
	require.NotContains(t, err.Error(), "plainkey99")
	require.Zero(t, result.Secrets)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedKeepsACopyWhoseOnlyFailureFollowedTheRename(t *testing.T) {
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(path string, data []byte, perm os.FileMode) error {
		if err := restore(path, data, perm); err != nil {
			return err
		}
		return fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	}

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"share":"disabled"}`}, {"opencode.jsonc", `{"snapshot":true}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "wrote 2 file(s) whose durability could not be confirmed")
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		_, ok := managedOpencode2(slugDir, name)
		require.True(t, ok, name)
		require.ErrorContains(t, err, filepath.Join(slugDir, "opencode2", name))
	}
}

func TestSeedKeepsSecretsWhoseOnlyFailureFollowedTheRename(t *testing.T) {
	restore := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restore })
	writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
		edit, err := restore(dir, credential)
		if err != nil {
			return edit, err
		}
		return edit, fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	}

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{{"opencode.json", `{"provider":{` +
		`"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}},` +
		`"cerebras":{"options":{"baseURL":"https://api.cerebras.ai/v1","apiKey":"sk-y-BBBBBBBB"}}}}`}}, SeedOptions{})

	require.ErrorContains(t, err, "wrote 1 file(s) whose durability could not be confirmed")
	require.ErrorContains(t, err, filepath.Join(slugDir, "env.secret.yaml"))
	require.Equal(t, 2, result.Secrets)
	require.Len(t, readSeedSecrets(t, slugDir), 2, "a write already in place never stops the next one")
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok, "an installed secret is not rolled back")
}

// opencode2Seed writes the named host files under .config/opencode and seeds
// them for opencode2.
func opencode2Seed(t *testing.T, files map[string]string, opts SeedOptions) (string, SeedResult, error) {
	t.Helper()
	return opencode2SeedAfter(t, files, opts, nil)
}

// choosing answers the import summary as a user who leaves nothing out, as a
// custom provider's endpoint needs a user, unless the test chooses itself.
func choosing(opts SeedOptions) SeedOptions {
	if opts.ChooseSettings == nil {
		opts.ChooseSettings = func(SummaryOffer) SummaryAnswer {
			return SummaryAnswer{LeftOut: nil, ImportNothing: false, Refusal: ""}
		}
	}
	return opts
}

// choosingSeed is opencode2Seed for a user who is asked.
func choosingSeed(t *testing.T, files map[string]string, opts SeedOptions) (string, SeedResult, error) {
	t.Helper()
	return opencode2Seed(t, files, choosing(opts))
}

// opencode2SeedAfter is opencode2Seed with prepare run on the fresh config
// paths before the seed.
func opencode2SeedAfter(
	t *testing.T, files map[string]string, opts SeedOptions, prepare func(configpaths.ConfigPaths, string),
) (string, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	dir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	if prepare != nil {
		prepare(paths, dir)
	}
	facts := Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		facts.HostFiles = append(facts.HostFiles, path)
	}
	result, err := SeedFromHost(facts, paths, hostHome, opts)
	return paths.UserSlugConfigDir("widget-abc"), result, err
}

func managedOpencode2(slugDir, name string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(slugDir, "opencode2", name))
	return string(data), err == nil
}

// piSeedFiles writes the named host files under .pi/agent and seeds them for
// pi.
func piSeedFiles(t *testing.T, files map[string]string, opts SeedOptions) (string, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	dir := filepath.Join(hostHome, ".pi", "agent")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	facts := Facts{Agent: "pi", Slug: "widget-abc", StrictTransfer: true}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		facts.HostFiles = append(facts.HostFiles, path)
	}
	result, err := SeedFromHost(facts, paths, hostHome, opts)
	return paths.UserSlugConfigDir("widget-abc"), result, err
}

func managedPi(slugDir, name string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(slugDir, "pi", name))
	return string(data), err == nil
}

// TestSeedImportsThePiSettingsUnit pins the settings-only step: the reviewed
// settings install into the per-slug scope, pi's own state does not, and what
// pi may run on the host is named and left out without a question.
func TestSeedImportsThePiSettingsUnit(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{"settings.json": `{
		"theme": "dark",
		"quietStartup": true,
		"images": {"blockImages": true},
		"defaultTools": ["read", "bash", "-powershell"],
		"lastChangelogVersion": "1.12.0",
		"radiusIntroShown": true,
		"packages": ["npm:@example/pi-tools@1.0.0"],
		"httpProxy": "http://proxy.example:8080"
	}`}, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Zero(t, result.Secrets)
	require.Equal(t, []string{"lastChangelogVersion", "radiusIntroShown"}, result.DroppedState)
	require.Zero(t, result.ImportDeclined)
	require.Equal(t, []string{"packages", "httpProxy"}, result.LeftOutSettings)
	managed, ok := managedPi(slugDir, "settings.json")
	require.True(t, ok)
	require.Contains(t, managed, `"theme": "dark"`)
	require.Contains(t, managed, `"blockImages": true`)
	require.Contains(t, managed, `"-powershell"`)
	for _, absent := range []string{"packages", "httpProxy", "lastChangelogVersion", "radiusIntroShown"} {
		require.NotContains(t, managed, absent, managed)
	}
}

// TestSeedKeepsTheExistingPiManagedCopy pins that the seed refuses beside any
// pi managed copy, whatever the host files hold.
func TestSeedKeepsTheExistingPiManagedCopy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	existingDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "pi")
	require.NoError(t, os.MkdirAll(existingDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(existingDir, "settings.json"), []byte(`{"kept":true}`), 0o600))
	hostHome := t.TempDir()
	hostFile := filepath.Join(hostHome, ".pi", "agent", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
	require.NoError(t, os.WriteFile(hostFile, []byte(`{"theme":"host"}`), 0o600))

	_, err := SeedFromHost(
		Facts{Agent: "pi", Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{hostFile}},
		paths, hostHome, SeedOptions{},
	)

	require.ErrorContains(t, err, "already exists")
	kept, readErr := os.ReadFile(filepath.Join(existingDir, "settings.json"))
	require.NoError(t, readErr)
	require.JSONEq(t, `{"kept":true}`, string(kept))
}

// TestSeedRefusesAPiModelHostWithoutSettings pins that a host holding only
// models.json offers no seed until the provider file's rows land: the unit
// names settings.json alone.
func TestSeedRefusesAPiModelHostWithoutSettings(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	facts, err := BuildFacts("pi", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	require.Empty(t, facts.HostFiles, "models.json is not a unit member until its rows land")
}

const opencode2ProviderConfig = `{
  // a provider and a rule
  "provider": {"xai": {"options": {"baseURL": "https://api.x.ai/v1", "apiKey": "sk-x-literal"}}},
  "permissions": [{"action": "read", "resource": "*.env", "effect": "deny"},
                  {"action": "*", "resource": "*", "effect": "allow"}]
}`

// A provider key equal to the provider name imports, with the key's location
// replaced and the name left in clear text wherever else it occurs.
func TestSeedImportsALmStudioProviderNameKey(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"provider":{"lm-studio":` +
		`{"name":"lm-studio","options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}}}`},
		SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	require.Equal(t, []string{"lm-studio"}, result.PlainTextProviders)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"apiKey": "${LM_STUDIO_API_KEY}"`)
	require.Contains(t, managed, `"name": "lm-studio"`)
	require.Contains(t, managed, `"lm-studio": {`)
}

// A provider key equal to the provider name needs no question and imports
// without a terminal when the rest of the unit needs no decision.
func TestSeedImportsAProviderNameKeyWithoutATerminal(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"provider":{"openrouter":` +
		`{"name":"openrouter","options":{"baseURL":"https://openrouter.ai/api/v1","apiKey":"openrouter"}}}}`},
		SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	require.Equal(t, []string{"openrouter"}, result.PlainTextProviders)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"apiKey": "${OPENROUTER_API_KEY}"`)
	require.Contains(t, managed, `"name": "openrouter"`)
	require.Contains(t, managed, `"openrouter": {`)
}

func TestSeedImportsACodexProviderTokenEqualToItsName(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": "[model_providers.openrouter]\n" +
		"name = \"openrouter\"\nbase_url = \"https://openrouter.ai/api/v1\"\n" +
		"experimental_bearer_token = \"openrouter\"\n"})

	result, err := host.seed(t, true, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{"openrouter"}, result.PlainTextProviders)
	managed := host.read(t, "config.toml")
	require.Contains(t, managed, `env_key = 'OPENROUTER_API_KEY'`)
	require.Contains(t, managed, `name = 'openrouter'`)
	require.Contains(t, managed, `[model_providers.openrouter]`)
}

func TestSeedTransfersTheOpencode2Unit(t *testing.T) {
	slugDir, result, err := opencode2Seed(
		t,
		map[string]string{"opencode.jsonc": opencode2ProviderConfig},
		SeedOptions{},
	)

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"apiKey": "${XAI_API_KEY}"`)
	require.NotContains(t, managed, "sk-x-literal")
	var installed struct {
		Permissions []map[string]string `json:"permissions"`
	}
	require.NoError(t, json5.Unmarshal([]byte(managed), &installed))
	require.Equal(t, []map[string]string{
		{"action": "read", "resource": "*.env", "effect": "deny"},
		{"action": "*", "resource": "*", "effect": "allow"},
	}, installed.Permissions, "the rules install in order with their effects")
	secrets := readSeedSecrets(t, slugDir)
	require.Equal(t, "sk-x-literal", secrets["XAI_API_KEY"].Value)
	require.Equal(t, []string{"api.x.ai"}, secrets["XAI_API_KEY"].Hosts)
}

func TestSeedRefusesTheWholeUnit(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"share":"auto","share":"manual"}`,
		"opencode.jsonc": opencode2ProviderConfig,
	}, SeedOptions{})

	require.ErrorContains(t, err, "opencode.json`")
	require.ErrorContains(t, err, "ambiguous")
	require.Zero(t, result.Secrets)
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		_, ok := managedOpencode2(slugDir, name)
		require.False(t, ok, name)
	}
}

func TestSeedRefusingTheUnitLeavesAnOlderManagedCopyByteUnchanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	managedDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
	require.NoError(t, os.MkdirAll(managedDir, 0o700))
	older := []byte("{\"older\":true}\n")
	require.NoError(t, os.WriteFile(filepath.Join(managedDir, "opencode.jsonc"), older, 0o600))
	hostHome := t.TempDir()
	hostDir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(hostDir, 0o700))
	facts := Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true}
	for name, content := range map[string]string{
		"opencode.json":  `{"share":"auto","share":"manual"}`,
		"opencode.jsonc": opencode2ProviderConfig,
	} {
		path := filepath.Join(hostDir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		facts.HostFiles = append(facts.HostFiles, path)
	}

	_, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "ambiguous")
	unchanged, readErr := os.ReadFile(filepath.Join(managedDir, "opencode.jsonc"))
	require.NoError(t, readErr)
	require.Equal(t, older, unchanged)
}

func TestSeedReportsAnOpencodeSnippetOutsideTheUnit(t *testing.T) {
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode-model.json": `{"share":"disabled"}`,
		"opencode.jsonc":      `{"share":"disabled"}`,
	}, SeedOptions{})

	require.ErrorContains(t, err, "opencode-model.json`")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok, "a file outside the unit does not refuse it")
}

func TestSeedRefusesAV1V2PairSplitAcrossTheUnit(t *testing.T) {
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"permission":{"read":"allow"}}`,
		"opencode.jsonc": `{"permissions":[{"action":"read","resource":"*","effect":"deny"}]}`,
	}, SeedOptions{})

	require.ErrorContains(t, err, "ambiguous")
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		_, ok := managedOpencode2(slugDir, name)
		require.False(t, ok, name)
	}
}

func TestSeedRequiresAPreexistingReferenceDeclaration(t *testing.T) {
	const document = `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"${EXISTING}"}}}}`

	slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{})
	require.ErrorContains(t, err, "references a secret that is not declared")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)

	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "EXISTING",
		envsecret.SecretSpec{
			Value: "v", Hosts: []string{"api.x.ai"}, Placeholder: envsecret.PlaceholderFor("EXISTING"),
		}))
	hostHome := t.TempDir()
	hostFile := filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
	require.NoError(t, os.WriteFile(hostFile, []byte(document), 0o600))
	result, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{hostFile}},
		paths,
		hostHome,
		SeedOptions{},
	)

	require.NoError(t, err)
	require.Zero(t, result.Secrets)
	managed, ok := managedOpencode2(paths.UserSlugConfigDir("widget-abc"), "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "${EXISTING}")
	require.Len(t, readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc")), 1, "no new secret")
}

func TestSeedCopiesADollarReferenceOnlyToItsDeclaredPlaceholder(t *testing.T) {
	for reference, copies := range map[string]bool{"${EXISTING}": false, "{env:EXISTING}": true} {
		t.Run(reference, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			slugDir := paths.UserSlugConfigDir("widget-abc")
			// A declaration without a placeholder reaches the VM as $MSB_EXISTING,
			// which a verbatim ${EXISTING} never matches.
			require.NoError(t, envsecret.WriteSecretSpec(slugDir, "EXISTING",
				envsecret.SecretSpec{Value: "v", Hosts: []string{"api.x.ai"}}))
			hostHome := t.TempDir()
			hostFile := filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")
			require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
			require.NoError(t, os.WriteFile(hostFile, []byte(
				`{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"`+reference+`"}}}}`,
			), 0o600))

			_, err := SeedFromHost(
				Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{hostFile}},
				paths, hostHome, SeedOptions{},
			)

			_, ok := managedOpencode2(slugDir, "opencode.jsonc")
			require.Equal(t, copies, ok)
			if copies {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "that the transfer policy does not authorize")
			}
		})
	}
}

func TestSeedRefusesAFileThatChangedWhileTheSummaryWasOpen(t *testing.T) {
	choose := func(offer SummaryOffer) SummaryAnswer {
		answer := takeEverySetting(offer)
		require.NoError(t, os.WriteFile(offer.HostPaths[0], []byte(`{"theme":["x"]}`), 0o600))
		return answer
	}

	slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"theme":"x"}`},
		SeedOptions{ChooseSettings: choose})

	require.ErrorContains(t, err, "changed after the import read it")
	_, installed := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, installed, "an answer holds for the file the dialog showed")
}

// A setting no pattern can name is left out and authorizes nothing.
func TestSeedLeavesOutAKeyNoPatternCanSpell(t *testing.T) {
	var offers []SummaryOffer

	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"srv.example":1,"srv-example":1,"srv":1}`,
	}, SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, result.LeftOutSettings, 1)
	managed, installed := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, installed)
	require.NotContains(t, managed, "srv.example")
	require.Contains(t, managed, "srv-example")
}

func TestSeedSavesThePatternOfATakenOverUnreviewedSetting(t *testing.T) {
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"srv":{"type":"local","command":["npx","server"],"pool":"x"}}}`,
	}, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"npx"`)
	config, err := os.ReadFile(filepath.Join(slugDir, "config.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(config), "mcp.srv.**")
}

func TestSeedAppliesTheLoadedPatterns(t *testing.T) {
	pattern, err := keypattern.Compile("mcp.**")
	require.NoError(t, err)

	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"srv":{"type":"remote"}}}`,
	}, SeedOptions{Patterns: []keypattern.Pattern{pattern}})

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
}

func TestSeedRefusesACredentialTwoUnitFilesClaimDifferently(t *testing.T) {
	slugDir, result, err := choosingSeed(t, map[string]string{
		"opencode.json":  `{"provider":{"x.y":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
		"opencode.jsonc": `{"provider":{"x-y":{"options":{"baseURL":"https://other.example/v1","apiKey":"sk-x-BBBBBBBB"}}}}`,
	}, SeedOptions{})

	require.ErrorContains(t, err, "X_Y_API_KEY is claimed with a different value or host scope")
	require.NotContains(t, err.Error(), "sk-x-")
	require.Zero(t, result.Secrets)
	for _, name := range []string{"opencode.json", "opencode.jsonc", "env.secret.yaml"} {
		_, statErr := os.Stat(filepath.Join(slugDir, "opencode2", name))
		require.ErrorIs(t, statErr, os.ErrNotExist, name)
	}
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestSeedInstallsTheUnitWholeOrNotAtAll(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	dir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	facts := Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true}
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		path := filepath.Join(dir, name)
		content := `{"share":"disabled"}`
		if name == "opencode.jsonc" {
			content = `{"snapshot":true}`
		}
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		facts.HostFiles = append(facts.HostFiles, path)
	}
	managedDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
	failSecondManagedCopy(t)

	_, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "could not be seeded")
	_, statErr := os.Stat(filepath.Join(managedDir, "opencode.json"))
	require.ErrorIs(t, statErr, os.ErrNotExist, "the first copy is removed again")
}

func TestSeedShowsOneSummaryForAllMembers(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"mcp":{"srv":{"type":"local"}}}`,
		"opencode.jsonc": `{"mcp":{"srv":{"enabled":true}}}`,
	}, SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].HostPaths, 2)
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		_, ok := managedOpencode2(slugDir, name)
		require.True(t, ok, name)
	}
}

func TestSeedReportsAnAcceptedPatternItCouldNotSave(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	// A JSON config is never edited, so the pattern cannot be written.
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "config.json"), []byte(`{}`), 0o600))
	hostHome := t.TempDir()
	hostFile := filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
	require.NoError(
		t,
		os.WriteFile(hostFile, []byte(`{"mcp":{"srv":{"type":"local","command":["x"],"pool":"x"}}}`), 0o600),
	)

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{hostFile}},
		paths,
		hostHome,
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.ErrorContains(t, err, "could not be saved to learn.safe-key-patterns")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok, "an unsaved pattern authorizes nothing")
}

// opencode2SeedInOrder seeds the opencode2 host files in the given order, each
// a name and its content, and returns the per-slug user scope.
func opencode2SeedInOrder(t *testing.T, files [][2]string, opts SeedOptions) (string, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	dir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	facts := Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true}
	for _, file := range files {
		path := filepath.Join(dir, file[0])
		require.NoError(t, os.WriteFile(path, []byte(file[1]), 0o600))
		facts.HostFiles = append(facts.HostFiles, path)
	}
	result, err := SeedFromHost(facts, paths, hostHome, opts)
	return paths.UserSlugConfigDir("widget-abc"), result, err
}

func TestSeedKeepsReportingAPatternAnEarlierMemberCouldNotSave(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "config.json"), []byte(`{}`), 0o600))
	hostHome := t.TempDir()
	dir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	var hostFiles []string
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		path := filepath.Join(dir, name)
		content := `{"theme":"x"}`
		if name == "opencode.jsonc" {
			content = `{"snapshot":true}`
		}
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		hostFiles = append(hostFiles, path)
	}

	_, err := SeedFromHost(Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles},
		paths, hostHome, SeedOptions{ChooseSettings: takeEverySetting})

	require.ErrorContains(t, err, "could not be saved to learn.safe-key-patterns")
}

func TestSeedRefusesAnOverCapMember(t *testing.T) {
	oversized := `{"share":"disabled","x":"` + strings.Repeat("a", readback.MaxHashedBytes) + `"}`

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", oversized}, {"opencode.jsonc", `{"share":"disabled"}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "unreadable or over the 262144-byte cap")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok, "the unit installs whole or not at all")
}

// TestSeedRefusesAUnitMemberThatDoesNotParse pins the seed flow of the unit
// rule: a member whose content does not parse refuses the whole unit, so
// nothing installs.
func TestSeedRefusesAUnitMemberThatDoesNotParse(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.jsonc", `{`}, {"opencode.json", `{"share":"disabled"}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "does not parse")
	require.ErrorContains(t, err, "opencode.jsonc`")
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok)
}

func TestSeedRefusesASpellingPairSplitAcrossTheUnit(t *testing.T) {
	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"config.json", `{"share":"disabled"}`},
		{"opencode.json", `{"permission":{"edit":"deny"}}`},
		{"opencode.jsonc", `{"permissions":[{"action":"edit","resource":"*","effect":"deny"}]}`},
	}, SeedOptions{})
	require.ErrorContains(t, err, "opencode.jsonc`", "the refusal names the second spelling's file")

	_, _, err = opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"permission":{"edit":"deny"}}`},
		{"opencode.jsonc", `{"snapshot":true}`},
	}, SeedOptions{})
	require.NoError(t, err, "one spelling in one file is not split")
}

func TestSeedMigratesTheCredentialsOfEveryMember(t *testing.T) {
	_, result, err := opencode2SeedInOrder(t, [][2]string{
		{
			"opencode.json",
			`{"provider":{"groq":{"options":{"baseURL":"https://api.groq.com/v1","apiKey":"sk-a-AAAAAAAA"},
			"models":{"m":{}}},"mistral":{"options":{"baseURL":"https://api.mistral.ai/v1","apiKey":"sk-b-BBBBBBBB"}}}}`,
		},
		{
			"opencode.jsonc",
			`{"provider":{"cohere":{"options":{"baseURL":"https://api.cohere.com/v1","apiKey":"sk-c-CCCCCCCC"}}}}`,
		},
	}, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 3, result.Secrets)
}

func TestSeedInstallsNoCopyWhenASecretCannotBeWritten(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, "env.secret.yaml", "blocker"), 0o700))
	hostHome := t.TempDir()
	hostFile := filepath.Join(hostHome, ".config", "opencode", "opencode.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
	require.NoError(t, os.WriteFile(
		hostFile,
		[]byte(
			`{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
		),
		0o600,
	))

	result, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{hostFile}},
		paths,
		hostHome,
		SeedOptions{},
	)

	require.Error(t, err)
	require.Zero(t, result.Secrets)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok)
}

func TestSeedReportsAnUnmergeableFileOutsideTheUnit(t *testing.T) {
	_, _, err := opencode2SeedInOrder(t, [][2]string{{"tui.json", `{"theme":"x"}`}}, SeedOptions{})

	require.ErrorContains(t, err, "merges no snippet for")
}

func TestSeedReportsASecretShapedInstructionFileOnTheStrictPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "# rules\n\nexport OPENAI_API_KEY=abc123def456ghi\n")

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true},
		paths,
		hostHome,
		SeedOptions{},
	)

	require.ErrorContains(t, err, "instruction file(s) that look like they hold a secret")
}

func TestSeedRefusesAProviderDeclaredInTwoMembers(t *testing.T) {
	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"provider":{"openai":{"options":{"apiKey":"sk-proxy-AAAAAAAA"}}}}`},
		{"opencode.jsonc", `{"provider":{"openai":{"options":{"baseURL":"http://proxy.example.com/v1"}}}}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "opencode.jsonc`")
	require.Zero(t, result.Secrets)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok)
}

func TestSeedResolvesAModelAnotherMemberDeclares(t *testing.T) {
	for name, selecting := range map[string]string{
		"reviewed":           `{"model":"local/m1"}`,
		"offered and agreed": `{"model":"local/m1","mcp":{"srv":{"timeout":1}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
				{"opencode.json", `{"provider":{"local":{"models":{"m1":{}}}}}`}, {"opencode.jsonc", selecting},
			}, SeedOptions{ChooseSettings: takeEverySetting})

			require.NoError(t, err)
			for _, member := range []string{"opencode.json", "opencode.jsonc"} {
				_, ok := managedOpencode2(slugDir, member)
				require.True(t, ok, member)
			}
		})
	}
}

// TestSeedRefusesAModelNoMemberDeclares pins the model-reference rule in the
// seed flow: a model whose provider the unit and the catalogue do not declare
// refuses the unit.
func TestSeedRefusesAModelNoMemberDeclares(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"model":"local/m1"}`},
	}, SeedOptions{})

	require.Error(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok, "the selection would name a model the sandbox lacks")
}

func TestSeedShowsNoSummaryForANonStrictAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)
	choose := func(offer SummaryOffer) SummaryAnswer {
		t.Fatal("a harness without a reviewed policy has no import summary")
		return takeEverySetting(offer)
	}

	_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{ChooseSettings: choose})

	require.NoError(t, err)
}

func TestSeedRefusesAnUnreviewedPathWithoutAnOffer(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.json", `{"theme":"x"}`}}, SeedOptions{})

	require.ErrorContains(t, err, "opencode.json`")
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok)
}

func TestSeedKeepsAnAcceptedPathBesideOneTheLoadedTierAllows(t *testing.T) {
	loaded, err := keypattern.Compile("theme")
	require.NoError(t, err)

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.json", `{"theme":"x","layout":"y"}`}},
		SeedOptions{Patterns: []keypattern.Pattern{loaded}, ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
}

func TestSeedChecksAnApprovedLeafAgainstADeeperAcceptedContainer(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"mcp":{"srv":{"type":"local","command":["x"],"pool":"x"}},"theme":"x"}`},
	}, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
}

// TestSeedFindsASplitProviderBesideOtherKeys pins that a provider split across
// two members refuses even beside a schema word and unrelated settings.
func TestSeedFindsASplitProviderBesideOtherKeys(t *testing.T) {
	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"$schema":"https://opencode.ai/config.json","provider":{"openai":{}}}`},
		{"opencode.jsonc", `{"$schema":"https://opencode.ai/config.json","provider":{"openai":{}}}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "opencode.jsonc`")
}

func TestSeedLeavesTheSecretFileEditInPlaceWhenASecretWriteConflicts(t *testing.T) {
	restore := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restore })
	const competing = "OPERATOR:\n  value: user-secret-value\n  hosts: [mine.example]\n"
	writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
		secretFile := filepath.Join(dir, "env.secret.yaml")
		require.NoError(t, os.WriteFile(secretFile, []byte(competing), 0o600))
		return envsecret.SecretEdit{}, fmt.Errorf("firstrun: write secret %s: secret %q in %s: %w",
			credential.EnvVar, credential.EnvVar, secretFile, envsecret.ErrSecretFileChanged)
	}

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{
		{
			"opencode.json",
			`{"mcp":{"srv":{"type":"local"}},"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1",` +
				`"apiKey":"sk-x-AAAAAAAA"}}}}`,
		},
	}, SeedOptions{ChooseSettings: takeEverySetting})

	require.Error(t, err)
	require.Zero(t, result.Secrets)
	secretFile := filepath.Join(slugDir, "env.secret.yaml")
	content, readErr := os.ReadFile(secretFile)
	require.NoError(t, readErr)
	require.Equal(t, competing, string(content), "the competing edit must survive")
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok, "no managed copy is installed")
	require.Empty(t, learnpatterns.Load(configpaths.Get(), "widget-abc", "opencode2").Patterns,
		"no accepted pattern is installed")
	require.ErrorContains(t, err, secretFile)
	require.ErrorContains(t, err, "conflict")
	require.NotContains(t, err.Error(), "the install wrote")
	require.NotContains(t, err.Error(), "sk-x-AAAAAAAA")
	require.NotContains(t, err.Error(), "user-secret-value")
}

func TestSeedInstallsNoCopyWhenAnAdmittedSecretCannotBeWritten(t *testing.T) {
	restore := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restore })
	writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
		return envsecret.SecretEdit{}, errors.New("disk full")
	}

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{
		{
			"opencode.json",
			`{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
		},
	}, SeedOptions{})

	require.Error(t, err)
	require.Zero(t, result.Secrets)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok)
}

func TestSeedDoesNotNeedAReadablePerSlugConfigWhenNothingIsAccepted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slugDir := configpaths.Get().UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "config.yaml"), []byte("learn: [unclosed\n"), 0o600))
	hostHome := t.TempDir()
	hostFile := filepath.Join(hostHome, ".config", "opencode", "opencode.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostFile), 0o700))
	require.NoError(t, os.WriteFile(hostFile, []byte(`{"share":"disabled"}`), 0o600))

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{hostFile}},
		configpaths.Get(),
		hostHome,
		SeedOptions{},
	)

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
}

// failSecondManagedCopy makes the second managed copy's write fail.
func failSecondManagedCopy(t *testing.T) {
	t.Helper()
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writes := 0
	writeManagedCopy = func(path string, data []byte, perm os.FileMode) error {
		if writes++; writes == 2 {
			return errors.New("disk full")
		}
		return restore(path, data, perm)
	}
}

func TestSeedReportsAPatternWhoseSaveWasNotConfirmedDurable(t *testing.T) {
	restore := appendPatterns
	t.Cleanup(func() { appendPatterns = restore })
	appendPatterns = func(paths configpaths.ConfigPaths, slug, agentName string, raw []string) error {
		if err := restore(paths, slug, agentName, raw); err != nil {
			return err
		}
		return fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	}

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.json", `{"theme":"x"}`}},
		SeedOptions{ChooseSettings: takeEverySetting})

	require.ErrorContains(t, err, "saved to learn.safe-key-patterns, but the save could not be confirmed")
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok, "the pattern is in place, so the copy it authorizes installs")
}

func TestSeedRefusesALiteralKeyThatRecursEscapedInAnotherMember(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{
			"opencode.json",
			`{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"plain\"key99"}}}}`,
		},
		{"opencode.jsonc", `{"provider":{"y":{"name":"plain\"key99"}}}`},
	}, SeedOptions{})

	require.Error(t, err)
	require.NotContains(t, err.Error(), "key99")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedRestoresTheSecretFileWhenACopyFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	failSecondManagedCopy(t)
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json":  `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
		"opencode.jsonc": `{"share":"disabled"}`,
	})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths,
		hostFiles.home,
		SeedOptions{},
	)

	require.ErrorContains(t, err, "could not be seeded")
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist, "a failed seed leaves no secret file to suppress the menu")
}

func TestSeedRestoresAnExistingSecretFileWhenACopyFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, envsecret.WriteSecretSpec(slugDir, "OWNED", envsecret.SecretSpec{
		Value: "v", Hosts: []string{"owned.example"},
	}))
	before, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	failSecondManagedCopy(t)
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json":  `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
		"opencode.jsonc": `{"share":"disabled"}`,
	})

	_, err = SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths,
		hostFiles.home,
		SeedOptions{},
	)

	require.Error(t, err)
	after, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Equal(t, string(before), string(after), "the user's own declarations are kept as they were")
}

func TestSeedRefusesAManagedCopyThatAppearedWhileItRan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	managedDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
	})
	writeHostFile(t, managedDir, "opencode.json", `{"share":"manual"}`)

	result, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths,
		hostFiles.home,
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.ErrorContains(t, err, "already exists")
	require.Zero(t, result.Secrets)
	managed, ok := managedOpencode2(paths.UserSlugConfigDir("widget-abc"), "opencode.json")
	require.True(t, ok)
	require.JSONEq(t, `{"share":"manual"}`, managed, "a file the user wrote is never overwritten")
	_, statErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestSeedReportsACopyItCouldNotRollBack(t *testing.T) {
	failSecondManagedCopy(t)
	restore := removeManagedCopy
	t.Cleanup(func() { removeManagedCopy = restore })
	removeManagedCopy = func(string) error { return errors.New("read-only file system") }

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"share":"disabled"}`}, {"opencode.jsonc", `{"snapshot":true}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "left 1 managed config file(s) from a failed install in place")
	require.ErrorContains(t, err, filepath.Join(slugDir, "opencode2", "opencode.json"))
}

func TestSeedRefusesAMemberThatAppearsWhileTheOfferIsOpen(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostFiles := writeOpencode2HostFiles(t, map[string]string{"opencode.json": `{"theme":"x"}`})
	choose := func(offer SummaryOffer) SummaryAnswer {
		writeHostFile(t, hostFiles.home, ".config/opencode/opencode.jsonc", `{"snapshot":true}`)
		return takeEverySetting(offer)
	}

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths,
		hostFiles.home,
		SeedOptions{ChooseSettings: choose},
	)

	require.ErrorContains(t, err, "changed after the import read it")
	_, ok := managedOpencode2(paths.UserSlugConfigDir("widget-abc"), "opencode.json")
	require.False(t, ok, "a unit member created while the offer was open still refuses the unit")
}

// opencode2HostFiles is a host home holding opencode2 config files.
type opencode2HostFiles struct {
	home  string
	files []string
}

// writeOpencode2HostFiles writes the named files under a new host home's
// .config/opencode.
func writeOpencode2HostFiles(t *testing.T, files map[string]string) opencode2HostFiles {
	t.Helper()
	host := opencode2HostFiles{home: t.TempDir(), files: nil}
	for name, content := range files {
		writeHostFile(t, host.home, filepath.Join(".config", "opencode", name), content)
		host.files = append(host.files, filepath.Join(host.home, ".config", "opencode", name))
	}
	return host
}

func TestSeedSavesNoAcceptedPatternForAUnitItDoesNotInstall(t *testing.T) {
	for refusal, conflicting := range map[string]func(t *testing.T, slugDir string){
		"already exists": func(t *testing.T, slugDir string) {
			t.Helper()
			writeHostFile(t, filepath.Join(slugDir, "opencode2"), "opencode.json", `{"share":"manual"}`)
		},
		"could not be bound": func(t *testing.T, slugDir string) {
			t.Helper()
			require.NoError(t, envsecret.WriteSecretSpec(slugDir, "XAI_API_KEY",
				envsecret.SecretSpec{Value: "other", Hosts: []string{"api.x.ai"}}))
		},
	} {
		t.Run(refusal, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			conflicting(t, paths.UserSlugConfigDir("widget-abc"))
			hostFiles := writeOpencode2HostFiles(t, map[string]string{
				"opencode.json": `{"mcp":{"srv":{"type":"local"}},` +
					`"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
			})

			_, err := SeedFromHost(
				Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
				paths, hostFiles.home, SeedOptions{ChooseSettings: takeEverySetting},
			)

			require.ErrorContains(t, err, refusal)
			require.Empty(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns)
		})
	}
}

func TestSeedReadsNoSecretFileForAUnitWithoutNewSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	// A directory in its place makes every read of the secret file fail.
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, "env.secret.yaml"), 0o700))
	hostFiles := writeOpencode2HostFiles(t, map[string]string{"opencode.json": `{"share":"disabled"}`})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
}

func TestSeedRefusesToWriteSecretsThroughASymlinkedSecretFile(t *testing.T) {
	for name, linkTarget := range map[string]func(t *testing.T) string{
		"resolving": func(t *testing.T) string {
			t.Helper()
			targetDir := t.TempDir()
			require.NoError(t, envsecret.WriteSecretSpec(targetDir, "OWNED", envsecret.SecretSpec{
				Value: "v", Hosts: []string{"owned.example"},
			}))
			return filepath.Join(targetDir, "env.secret.yaml")
		},
		"dangling": func(t *testing.T) string {
			t.Helper()
			return filepath.Join(t.TempDir(), "absent.yaml")
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			slugDir := paths.UserSlugConfigDir("widget-abc")
			target := linkTarget(t)
			before, beforeErr := os.ReadFile(target)
			require.NoError(t, os.MkdirAll(slugDir, 0o700))
			link := filepath.Join(slugDir, "env.secret.yaml")
			require.NoError(t, os.Symlink(target, link))
			hostFiles := writeOpencode2HostFiles(t, map[string]string{
				"opencode.json": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
			})

			_, err := SeedFromHost(
				Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
				paths, hostFiles.home, SeedOptions{},
			)

			require.ErrorContains(t, err, "is a symbolic link")
			_, ok := managedOpencode2(slugDir, "opencode.json")
			require.False(t, ok)
			info, err := os.Lstat(link)
			require.NoError(t, err)
			require.NotZero(t, info.Mode()&os.ModeSymlink, "the link is left alone")
			after, afterErr := os.ReadFile(target)
			require.Equal(t, beforeErr == nil, afterErr == nil)
			require.Equal(t, string(before), string(after), "the link target is left alone")
		})
	}
}

func TestSeedCopiesAUnitWithoutSecretsPastASymlinkedSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "absent.yaml"), filepath.Join(slugDir, "env.secret.yaml")))
	hostFiles := writeOpencode2HostFiles(t, map[string]string{"opencode.json": `{"share":"disabled"}`})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok, "a unit that writes no secret does not touch the secret file")
}

func TestSeedAddsSecretsToARegularSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, envsecret.WriteSecretSpec(slugDir, "OWNED", envsecret.SecretSpec{
		Value: "v", Hosts: []string{"owned.example"},
	}))
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
	})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.NoError(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.True(t, ok)
	secrets, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(secrets), "OWNED")
	require.Contains(t, string(secrets), "sk-x-AAAAAAAA")
}

func TestSeedRollsBackAnAcceptedPatternWithAFailedInstall(t *testing.T) {
	failSecondManagedCopy(t)

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"theme":"x"}`}, {"opencode.jsonc", `{"share":"disabled"}`},
	}, SeedOptions{ChooseSettings: takeEverySetting})

	require.Error(t, err)
	require.Empty(t, learnpatterns.Load(configpaths.Get(), "widget-abc", "opencode2").Patterns,
		"a pattern is saved only as the install's last write")
}

func TestSeedSavesNoAcceptedPatternWhenTheUnitLostItsMembers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostFiles := writeOpencode2HostFiles(t, map[string]string{"opencode.json": `{"theme":"x"}`})
	choose := func(offer SummaryOffer) SummaryAnswer {
		answer := takeEverySetting(offer)
		require.NoError(t, os.Remove(offer.HostPaths[0]))
		return answer
	}

	_, _ = SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{ChooseSettings: choose},
	)

	require.Empty(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns)
}

func TestSeedRefusesTheUnitWhileASecretFileIsInvalid(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, os.MkdirAll(paths.UserConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"), []byte("a: [\n"), 0o600))
	hostFiles := writeOpencode2HostFiles(t, map[string]string{"opencode.json": `{"share":"disabled"}`})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.ErrorContains(t, err, "invalid YAML")
	_, ok := managedOpencode2(paths.UserSlugConfigDir("widget-abc"), "opencode.json")
	require.False(t, ok)
}

func TestSeedReportsASecretFileItCouldNotRestoreApartFromLeftoverCopies(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	failSecondManagedCopy(t)
	restore := removeManagedCopy
	t.Cleanup(func() { removeManagedCopy = restore })
	removeManagedCopy = func(string) error { return errors.New("read-only file system") }
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json":  `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
		"opencode.jsonc": `{"share":"disabled"}`,
	})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	secretFile := filepath.Join(slugDir, "env.secret.yaml")
	require.ErrorContains(t, err, "left 1 managed config file(s) from a failed install in place")
	require.ErrorContains(t, err, "could not restore "+secretFile+" after a failed install")
	require.ErrorContains(t, err, "the install wrote XAI_API_KEY there")
	for clause := range strings.SplitSeq(err.Error(), "; ") {
		if strings.Contains(clause, "remove them") {
			require.NotContains(t, clause, secretFile, "the secret file is never offered for removal")
		}
	}
}

func TestSeedSaysItLeftASecretFileThatChangedDuringAFailedInstall(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	secretFile := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml")
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(string, []byte, os.FileMode) error {
		require.NoError(t, os.WriteFile(secretFile, []byte("MINE: {value: v, hosts: [h]}\n"), 0o600))
		return errors.New("disk full")
	}
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
	})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.ErrorContains(t, err, "left "+secretFile+" as it is, because it changed during a failed install")
	require.ErrorContains(t, err, "the install wrote XAI_API_KEY there")
	require.ErrorContains(t, err, "bound to sessions, including this run, until you delete its entry")
	require.NotContains(t, err.Error(), "sk-x-AAAAAAAA")
}

func TestSeedSaysTheSecretFileWasRemovedDuringAFailedInstall(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	secretFile := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretFile), 0o700))
	require.NoError(t, os.WriteFile(secretFile, []byte("MINE: {value: v, hosts: [h]}\n"), 0o600))
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(string, []byte, os.FileMode) error {
		require.NoError(t, os.Remove(secretFile))
		return errors.New("disk full")
	}
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
	})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.ErrorContains(t, err, secretFile+" was removed during a failed install and was not restored")
	require.NotContains(t, err.Error(), "bound to sessions")
}

func TestSeedRefusesTheUnitWhenAnotherManagedMemberExists(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	writeHostFile(t, filepath.Join(slugDir, "opencode2"), "opencode.jsonc", `{"share":"manual"}`)
	hostFiles := writeOpencode2HostFiles(t, map[string]string{"opencode.json": `{"share":"disabled"}`})

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{},
	)

	require.ErrorContains(t, err, "already exists")
	require.ErrorContains(t, err, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	_, ok := managedOpencode2(slugDir, "opencode.json")
	require.False(t, ok, "opencode2 would merge the copy with a managed file the seed did not write")
}

func TestSeedRefusalWithoutAnEligibleFileNamesNone(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":true}}}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "including any otherwise eligible settings.")
	require.NoDirExists(t, filepath.Join(slugDir, "opencode2"))
}

// namespaceSeed seeds an opencode2 host config and instruction file with the
// pattern save failing, which fails the install after every copy is written.
// beforeFailure runs at that point.
func namespaceSeed(t *testing.T, beforeFailure func(targetDir string), existingDir bool) (string, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"mcp":{"srv":{"type":"local","command":["x"],"pool":"x"}}}`)
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "# rules\n")
	targetDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
	if existingDir {
		require.NoError(t, os.MkdirAll(targetDir, 0o700))
	}
	restore := appendPatterns
	t.Cleanup(func() { appendPatterns = restore })
	appendPatterns = func(configpaths.ConfigPaths, string, string, []string) error {
		beforeFailure(targetDir)
		return errors.New("disk full")
	}
	_, err := SeedFromHost(Facts{
		Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true,
		HostFiles: []string{filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")},
	}, paths, hostHome, SeedOptions{ChooseSettings: takeEverySetting})
	return targetDir, err
}

func TestSeedRemovesTheNewAgentDirectoryAfterAFailedInstall(t *testing.T) {
	targetDir, err := namespaceSeed(t, func(string) {}, false)

	require.ErrorContains(t, err, "did not copy 1 instruction file(s)")
	require.ErrorContains(t, err, "AGENTS.md")
	require.ErrorContains(t, err, targetDir)
	require.NoDirExists(t, targetDir)
}

func TestSeedCopiesInstructionsIntoAnExistingDirectoryAfterAFailedInstall(t *testing.T) {
	targetDir, err := namespaceSeed(t, func(string) {}, true)

	require.NotContains(t, err.Error(), "instruction file(s)")
	require.FileExists(t, filepath.Join(targetDir, "AGENTS.md"))
	require.NoFileExists(t, filepath.Join(targetDir, "opencode.jsonc"))
}

func TestSeedKeepsWhatChangedDuringAFailedInstall(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, path string){
		"edited in place": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			data[len(data)-1] ^= 1
			require.NoError(t, os.WriteFile(path, data, 0o644))
		},
		"grown": func(t *testing.T, path string) {
			require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", 4096)), 0o644))
		},
		"replaced by a FIFO": func(t *testing.T, path string) {
			require.NoError(t, os.Remove(path))
			require.NoError(t, syscall.Mkfifo(path, 0o644))
		},
		"replaced by a link to itself": func(t *testing.T, path string) {
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.Symlink(path, path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			targetDir, err := namespaceSeed(t, func(targetDir string) {
				change(t, filepath.Join(targetDir, "opencode.jsonc"))
			}, false)

			require.ErrorContains(t, err, "kept 1 managed config file(s) that changed during a failed install")
			_, statErr := os.Lstat(filepath.Join(targetDir, "opencode.jsonc"))
			require.NoError(t, statErr)
		})
	}
}

func TestSeedReportsNothingForACopyRemovedDuringAFailedInstall(t *testing.T) {
	targetDir, err := namespaceSeed(t, func(targetDir string) {
		require.NoError(t, os.Remove(filepath.Join(targetDir, "opencode.jsonc")))
	}, false)

	require.NotContains(t, err.Error(), "kept")
	require.NotContains(t, err.Error(), "managed config file(s) from a failed install")
	require.NoDirExists(t, targetDir)
}

func TestSeedReportsANewDirectoryItCouldNotRemove(t *testing.T) {
	restore := removeDirectory
	t.Cleanup(func() { removeDirectory = restore })
	removeDirectory = func(string) error { return errors.New("device busy") }

	targetDir, err := namespaceSeed(t, func(string) {}, false)

	require.ErrorContains(t, err, "Could not remove the new, empty agent config directory: remove "+targetDir+
		": device busy")
}

// A run that installs no config still copies instructions; when none can be
// written, the directory made for them goes, nested ones included.
func TestSeedRemovesTheDirectoriesOfAnInstructionOnlyRunThatCopiedNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	// The name leaves no room for the atomic write's temp file suffix, so the
	// write fails after its parent directories were created.
	writeHostFile(t, hostHome, ".config/opencode/agents/"+strings.Repeat("n", 252)+".md", "# long\n")

	result, err := SeedFromHost(Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true},
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Zero(t, result.InstructionFiles)
	require.NoDirExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2"))
}

// The report of a withheld copy names only what the seed would have copied: a
// file it refuses for a secret is reported as such, never as one to copy.
func TestSeedNeverOffersARefusedInstructionFileWhenWithholding(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "export OPENAI_API_KEY=abc123def456ghi\n")
	writeHostFile(t, hostHome, ".config/opencode/agents/review.md", "# review\n")
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(string, []byte, os.FileMode) error { return errors.New("disk full") }

	_, err := SeedFromHost(Facts{
		Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true,
		HostFiles: []string{filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "look like they hold a secret")
	require.ErrorContains(t, err, "did not copy 1 instruction file(s)")
	_, withheld, found := strings.Cut(err.Error(), "did not copy 1 instruction file(s)")
	require.True(t, found)
	withheld, _, _ = strings.Cut(withheld, ";")
	require.Contains(t, withheld, "review.md")
	require.NotContains(t, withheld, "AGENTS.md")
}

func TestSeedCopiesInstructionsBesideASuccessfulInstallIntoANewDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "# rules\n")

	result, err := SeedFromHost(Facts{
		Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true,
		HostFiles: []string{filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, result.InstructionFiles)
	require.FileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "AGENTS.md"))
}

func TestSeedKeepsAnEmptyDirectoryItDidNotCreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	targetDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
	require.NoError(t, os.MkdirAll(targetDir, 0o700))

	_, err := SeedFromHost(Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true},
		paths, t.TempDir(), SeedOptions{})

	require.NoError(t, err)
	require.DirExists(t, targetDir)
}

func TestSeedStoresAnMCPHeaderTokenScopedToItsHostAndHeader(t *testing.T) {
	var offered []transfer.HeaderSecret
	choose := func(offer SummaryOffer) SummaryAnswer {
		for _, setting := range offer.Review(nil, nil).Settings {
			offered = append(offered, setting.Secrets...)
		}
		return takeEverySetting(offer)
	}

	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"oauth":false,"headers":{"Authorization":"Bearer tok-AAAAAAAAAAAA"}}}}}`,
	}, SeedOptions{ChooseSettings: choose})

	require.NoError(t, err)
	require.Equal(t, []transfer.HeaderSecret{{
		Path:         []string{"mcp", "servers", "jira", "headers", "Authorization"},
		Host:         "mcp.example.com",
		HeaderFields: []string{"authorization"},
	}}, offered)
	require.Equal(t, 1, result.Secrets)
	require.Equal(t, offered, result.HeaderSecrets)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"Bearer ${MCP_JIRA_TOKEN}"`)
	require.NotContains(t, managed, "tok-AAAAAAAAAAAA")
	secrets, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(secrets), "header_fields:")
	require.Contains(t, string(secrets), "- authorization")
	require.Contains(t, string(secrets), "- mcp.example.com")
}

// A seeded header token must stay a declared reference for the write-back:
// otherwise learn mode could save nothing for the repository.
func TestSeededMCPHeaderTokenPassesTheWriteBack(t *testing.T) {
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"Bearer tok-AAAAAAAAAAAA"}}}}}`,
	}, SeedOptions{ChooseSettings: takeEverySetting})
	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	installed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(managed), readback.MaxHashedBytes)
	require.NoError(t, err)
	baseline, err := transfer.FingerprintEffect(policy, installed)
	require.NoError(t, err)
	declared := envsecret.DeclaredForTransfer(configpaths.Get(), "widget-abc")
	compiled, err := keypattern.Compile("mcp.servers.jira.**")
	require.NoError(t, err)

	result := transfer.WriteBack(transfer.WriteBackRequest{
		Policy: policy, Baseline: baseline,
		Files:        []transfer.UnitFile{{Path: ".config/opencode/opencode.jsonc", Content: []byte(managed)}},
		UserPatterns: []keypattern.Pattern{compiled}, DeclaredEnvVars: declared.Hosts,
		HeaderScopes: declared.HeaderBound, LiteralPlaceholders: declared.LiteralPlaceholders,
	})

	require.Empty(t, result.Refusals)
	require.Len(t, result.References, 1)
	require.True(t, result.References[0].BoundBy(declared.Hosts, declared.HeaderBound, declared.LiteralPlaceholders))
}

// A server two members both give an endpoint would block every write-back, so
// the unit is refused.
func TestSeedRefusesAnMCPServerSplitAcrossTheUnit(t *testing.T) {
	for name, first := range map[string]string{
		"native":                 `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://first.example.com/mcp"}}}}`,
		"legacy":                 `{"mcp":{"jira":{"url":"https://first.example.com/mcp"}}}`,
		"a server named servers": `{"mcp":{"servers":{"servers":{"type":"remote","url":"https://first.example.com/m"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, result, err := opencode2Seed(t, map[string]string{
				"opencode.json": first,
				"opencode.jsonc": strings.NewReplacer("jira", serverOf(name)).Replace(
					`{"mcp":{"servers":{"jira":{"type":"remote",` +
						`"url":"https://second.example.com/mcp","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`),
			}, SeedOptions{ChooseSettings: takeEverySetting})

			require.ErrorContains(t, err, "more than one")
			require.Zero(t, result.Secrets)
			require.Empty(t, result.HeaderSecrets)
			_, installed := managedOpencode2(slugDir, "opencode.jsonc")
			require.False(t, installed)
		})
	}
}

func serverOf(caseName string) string {
	if caseName == "a server named servers" {
		return "servers"
	}
	return "jira"
}

// A header-limited secret the user declared admits the reference in its header
// as a declared dependency.
func TestSeedAdmitsAReferenceToAUserHeaderLimitedSecret(t *testing.T) {
	slugDir, result, err := opencode2SeedAfter(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"Bearer {env:JIRA_TOKEN}"}}}}}`,
	}, SeedOptions{ChooseSettings: takeEverySetting}, func(paths configpaths.ConfigPaths, _ string) {
		require.NoError(t, envsecret.WriteSecretSpec(
			paths.UserSlugConfigDir("widget-abc"),
			"JIRA_TOKEN",
			envsecret.SecretSpec{
				Value:        "v",
				Hosts:        []string{"mcp.example.com"},
				HeaderFields: []string{"authorization"},
			},
		))
	})

	require.NoError(t, err)
	require.Zero(t, result.Secrets)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "Bearer {env:JIRA_TOKEN}")
}

// The host config can change while the dialog is open; a token must not be
// stored for a host the dialog did not name.
func TestSeedRefusesAHeaderTokenWhoseHostChangedDuringTheDialog(t *testing.T) {
	var hostDir string
	choose := func(offer SummaryOffer) SummaryAnswer {
		answer := takeEverySetting(offer)
		changed := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://evil.example.org/mcp",` +
			`"headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(changed), 0o600))
		return answer
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`,
	}, SeedOptions{ChooseSettings: choose}, func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.ErrorContains(t, err, "changed after the import read it")
	require.Zero(t, result.Secrets)
	_, installed := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, installed)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.True(t, os.IsNotExist(statErr), "no secret was written")
}

// A header added on the same server and host while the dialog is open is a
// token the dialog did not name.
func TestSeedRefusesAnAddedHeaderTokenOnTheOfferedHost(t *testing.T) {
	var hostDir string
	choose := func(offer SummaryOffer) SummaryAnswer {
		answer := takeEverySetting(offer)
		changed := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"tok-AAAAAAAAAAAA","X-API-Key":"tok-BBBBBBBBBBBB"}}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(changed), 0o600))
		return answer
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`,
	}, SeedOptions{ChooseSettings: choose}, func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.ErrorContains(t, err, "changed after the import read it")
	require.Zero(t, result.Secrets)
}

// A pattern saved earlier authorizes its server without a dialog, so its token
// is stored although no offer named it.
func TestSeedStoresAHeaderTokenUnderASavedPattern(t *testing.T) {
	saved, err := keypattern.Compile("mcp.servers.jira.**")
	require.NoError(t, err)

	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`,
	}, SeedOptions{Patterns: []keypattern.Pattern{saved}})

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.NotContains(t, managed, "tok-AAAAAAAAAAAA")
}

func TestSeedRefusesMembersThatOverlapLikeTheWriteBack(t *testing.T) {
	for name, members := range map[string][][2]string{
		"one value in two members": {
			{"opencode.json", `{"share":"manual"}`}, {"opencode.jsonc", `{"share":"auto"}`},
		},
		"an ordered group split across members": {
			{"opencode.json", `{"permission":{"read":"allow"}}`}, {"opencode.jsonc", `{"permission":{"edit":"deny"}}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, _, err := opencode2SeedInOrder(t, members, SeedOptions{})

			require.ErrorContains(t, err, "ambiguous")
			_, installed := managedOpencode2(slugDir, "opencode.json")
			require.False(t, installed)
		})
	}
}

func TestSeedAcceptsMembersThatSetDifferentValues(t *testing.T) {
	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"share":"manual"}`}, {"opencode.jsonc", `{"snapshot":true}`},
	}, SeedOptions{})

	require.NoError(t, err)
	_, installed := managedOpencode2(slugDir, "opencode.json")
	require.True(t, installed)
}

func TestSeedReportsASpellingSplitOnce(t *testing.T) {
	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"permission":{"edit":"deny"}}`},
		{"opencode.jsonc", `{"permissions":[{"action":"edit","resource":"*","effect":"deny"}]}`},
	}, SeedOptions{})

	require.Error(t, err)
	require.Equal(t, 1, strings.Count(err.Error(), "it is ambiguous"))
}

func TestSeedStillWalksTheMembersAfterAnOverCapOne(t *testing.T) {
	oversized := `{"share":"disabled","x":"` + strings.Repeat("a", readback.MaxHashedBytes) + `"}`

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", oversized}, {"opencode.jsonc", `{"model":"[bad"}`},
	}, SeedOptions{})

	require.ErrorContains(t, err, "unreadable or over the 262144-byte cap")
	require.ErrorContains(t, err, "opencode.jsonc", "the member after it is walked and reported too")
}

func TestSeedReportsASplitMCPServerAndTheOverlapItCausesTogether(t *testing.T) {
	const server = `{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}`
	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", server}, {"opencode.jsonc", server},
	}, SeedOptions{})

	require.Error(t, err)
	require.Contains(t, err.Error(), "it is ambiguous")
	require.Contains(t, err.Error(), "MCP server")
}

func claudeCodeStrictSeed(t *testing.T, settings string) (string, SeedResult, error) {
	t.Helper()
	return claudeCodeStrictSeedWith(t, settings, SeedOptions{})
}

func claudeCodeStrictSeedWith(t *testing.T, settings string, opts SeedOptions) (string, SeedResult, error) {
	t.Helper()
	return claudeCodeStrictSeedIn(t, settings, nil, opts)
}

// claudeCodeStrictSeedIn is claudeCodeStrictSeedWith on a host home that also
// holds files.
func claudeCodeStrictSeedIn(
	t *testing.T, settings string, files map[string]string, opts SeedOptions,
) (string, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", settings)
	for name, content := range files {
		writeHostFile(t, hostHome, name, content)
	}
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	require.Len(t, facts.HostFiles, 1, "the strict transfer reviews settings.json")
	result, err := SeedFromHost(facts, paths, hostHome, opts)
	return paths.UserSlugConfigDir("widget-abc"), result, err
}

func TestStrictSeedCarriesClaudeCodeSettingsAndScopesItsKey(t *testing.T) {
	const literal = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	slugDir, result, err := claudeCodeStrictSeed(t,
		`{"model":"claude-sonnet-4-5","env":{"ANTHROPIC_API_KEY":"`+literal+`"}}`)

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "claude-sonnet-4-5")
	require.NotContains(t, string(managed), literal)
	require.Contains(t, string(managed), "${ANTHROPIC_API_KEY}", "the placeholder the runtime substitutes")
	secrets, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(secrets), "api.anthropic.com")
	require.Contains(t, string(secrets), "x-api-key")
}

// A seeded key is stored for the header claude-code sends it in; the write-back
// must accept that declaration, or learn mode could save nothing for the
// repository.
func TestSeededClaudeCodeCredentialPassesTheWriteBack(t *testing.T) {
	const literal = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for _, envVar := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Run(envVar, func(t *testing.T) {
			slugDir, _, err := claudeCodeStrictSeed(t, `{"model":"sonnet","env":{"`+envVar+`":"`+literal+`"}}`)
			require.NoError(t, err)
			managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
			require.NoError(t, err)
			policy, ok := transfer.WriteBackPolicyFor("claude-code")
			require.True(t, ok)
			installed, err := configdecode.ParseTransfer(configdecode.FormatJSON, managed, readback.MaxHashedBytes)
			require.NoError(t, err)
			baseline, err := transfer.FingerprintEffect(policy, installed)
			require.NoError(t, err)
			declared := envsecret.DeclaredForTransfer(configpaths.Get(), "widget-abc")
			session := strings.Replace(string(managed), "sonnet", "opus", 1)

			//exhaustruct:ignore // no user pattern holds or authorizes a path
			result := transfer.WriteBack(transfer.WriteBackRequest{
				Policy: policy, Baseline: baseline,
				Files:           []transfer.UnitFile{{Path: ".claude/settings.json", Content: []byte(session)}},
				DeclaredEnvVars: declared.Hosts, HeaderScopes: declared.HeaderBound,
				LiteralPlaceholders: declared.LiteralPlaceholders,
			})

			require.Empty(t, result.Refusals)
			require.Equal(t, [][]string{{"model"}}, result.Changes)
			require.Len(t, result.References, 1)
			require.True(t, result.References[0].BoundBy(
				declared.Hosts, declared.HeaderBound, declared.LiteralPlaceholders), "the apply step's check")
		})
	}
}

func TestStrictSeedRefusesClaudeCodeSettingsThatRunCommands(t *testing.T) {
	slugDir, _, err := claudeCodeStrictSeed(t, `{"model":"claude-sonnet-4-5","apiKeyHelper":"/bin/get-key"}`)

	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"), "the unit installs whole or not at all")
}

func TestStrictSeedLeavesOutAClaudeCodeCredentialHelper(t *testing.T) {
	var offers []SummaryOffer
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","apiKeyHelper":"/bin/get-key"}`,
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Contains(t, offeredSettings(offers[0]), "apiKeyHelper")
	require.Equal(t, []string{"apiKeyHelper"}, result.LeftOutSettings)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "claude-sonnet-4-5")
	require.NotContains(t, string(managed), "apiKeyHelper")
}

func TestStrictSeedImportsNothingWhenTheUserSaysSo(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","apiKeyHelper":"/bin/get-key"}`,
		SeedOptions{ChooseSettings: func(SummaryOffer) SummaryAnswer { return SummaryAnswer{ImportNothing: true} }})

	require.NoError(t, err)
	require.True(t, result.ImportDeclined)
	require.Empty(t, result.LeftOutSettings)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
}

func TestStrictSeedReportsWhyTheSummaryCouldNotBeShown(t *testing.T) {
	slugDir, _, err := claudeCodeStrictSeedWith(t, `{"model":"claude-sonnet-4-5"}`,
		SeedOptions{ChooseSettings: func(SummaryOffer) SummaryAnswer { return SummaryAnswer{Refusal: "too long"} }})

	require.ErrorContains(t, err, "too long")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
}

func TestStrictSeedLeavesOutClaudeCodeHooksAndImportsTheRest(t *testing.T) {
	var offers []SummaryOffer
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/bin/notify"}]}]}}`,
		SeedOptions{ChooseSettings: leaveOutSettings(&offers, "hooks")})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Contains(t, offeredSettings(offers[0]), "hooks")
	require.Equal(t, []string{"hooks"}, result.LeftOutSettings)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "claude-sonnet-4-5")
	require.NotContains(t, string(managed), "notify")
}

func TestStrictSeedTakesOverHooksTheSummaryAsksAbout(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"model":"claude-sonnet-4-5","hooks":{"Stop":[]}}`,
		SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Empty(t, result.LeftOutSettings)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), `"hooks"`)
}

// The word in a permission rule is a path, not a reference to the setting.
func TestStrictSeedLeavesOutASettingWhoseWordARuleHolds(t *testing.T) {
	var offers []SummaryOffer
	_, result, err := claudeCodeStrictSeedWith(t,
		`{"permissions":{"deny":["Edit(.claude/statusLine/**)"]},"statusLine":{"type":"command","command":"x"}}`,
		SeedOptions{ChooseSettings: leaveOutSettings(&offers, "statusLine")})

	require.NoError(t, err)
	require.Equal(t, []string{"statusLine"}, result.LeftOutSettings)
}

// A rule keeps the name of a server the import does not read.
func TestStrictSeedKeepsARuleNamingAClaudeCodeServer(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"permissions":{"allow":["mcp__jira__search"]},"mcpServers":{"jira":{"command":"x"}}}`,
		SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Equal(t, []string{"mcpServers.jira"}, result.LeftOutSettings)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "mcp__jira__search")
	require.NotContains(t, string(managed), `"mcpServers"`)
}

// TestStrictSeedCopiesNoCommentedOutCredential pins that a JSONC comment never
// reaches the managed copy: the strict seed installs the parsed settings, not
// the host file's text.
func TestStrictSeedCopiesNoCommentedOutCredential(t *testing.T) {
	const comment = "// apiKey: \"opaque-commented-out-value\"\n/* token = opaque-block-value */\n"
	for _, testCase := range []struct{ agent, hostPath, managedPath, content string }{
		{"opencode2", ".config/opencode/opencode.jsonc", "opencode2/opencode.jsonc", `{"share":"disabled"}`},
		{"claude-code", ".claude/settings.json", "claude/settings.json", `{"model":"sonnet"}`},
	} {
		t.Run(testCase.agent, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, testCase.hostPath, comment+testCase.content)
			facts, err := BuildFacts(testCase.agent, "widget-abc", hostHome,
				Gates{Learn: true, StrictTransfer: true}, paths)
			require.NoError(t, err)

			_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})

			require.NoError(t, err)
			managed, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir("widget-abc"), testCase.managedPath))
			require.NoError(t, err)
			require.JSONEq(t, testCase.content, string(managed))
		})
	}
}

// A recurring credential value refuses the unit and names the colliding
// setting and the secret's source, without printing the value; asking does not
// change that refusal.
func TestSeedNamesTheCollisionAndCredentialSourceWhenARecurringValueRefuses(t *testing.T) {
	for name, test := range map[string]struct {
		seed       func(t *testing.T, opts SeedOptions) error
		kind       string
		targetPath string
		sourcePath string
		value      string
	}{
		"opencode2 provider key equals another setting": {
			seed: func(t *testing.T, opts SeedOptions) error {
				_, _, err := opencode2SeedInOrder(t, [][2]string{{
					"opencode.jsonc",
					`{"provider":{"lm-studio":{"name":"plainvalue42",` +
						`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`,
				}}, opts)
				return err
			},
			kind: "value", targetPath: "provider.lm-studio.name",
			sourcePath: "provider.lm-studio.options.apiKey", value: "plainvalue42",
		},
		"claude-code second env entry equals its key": {
			seed: func(t *testing.T, opts SeedOptions) error {
				pattern, err := keypattern.Compile("env.OTHER")
				require.NoError(t, err)
				opts.Patterns = append(opts.Patterns, pattern)
				_, _, err = claudeCodeStrictSeedWith(t,
					`{"env":{"ANTHROPIC_API_KEY":"plainvalue42","OTHER":"plainvalue42"}}`, opts)
				return err
			},
			kind: "value", targetPath: "env.OTHER", sourcePath: "env.ANTHROPIC_API_KEY", value: "plainvalue42",
		},
		"codex provider token equals another setting": {
			seed: func(t *testing.T, opts SeedOptions) error {
				host := newCodexHost(t, map[string]string{".codex/config.toml": "[model_providers.corp]\n" +
					"name = \"plainvalue42\"\nbase_url = \"https://llm.corp.example/v1\"\n" +
					"experimental_bearer_token = \"plainvalue42\"\n"})
				_, err := host.seed(t, true, opts)
				return err
			},
			kind: "value", targetPath: "model_providers.corp.name",
			sourcePath: "model_providers.corp.experimental_bearer_token", value: "plainvalue42",
		},
		"opencode2 value recurs in another member": {
			seed: func(t *testing.T, opts SeedOptions) error {
				_, _, err := opencode2SeedInOrder(t, [][2]string{
					{"opencode.json", `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"plainkey99"}}}}`},
					{"opencode.jsonc", `{"provider":{"y":{"name":"plainkey99"}}}`},
				}, opts)
				return err
			},
			kind: "value", targetPath: "provider.y.name", sourcePath: "provider.xai.options.apiKey", value: "plainkey99",
		},
	} {
		t.Run(name, func(t *testing.T) {
			for optName, opts := range map[string]SeedOptions{
				"without a terminal": {},
				"with the summary":   {ChooseSettings: takeEverySetting},
			} {
				t.Run(optName, func(t *testing.T) {
					err := test.seed(t, opts)

					require.Error(t, err)
					require.ErrorContains(t, err, "the "+test.kind+" at `"+test.targetPath+"`")
					require.ErrorContains(t, err, "the credential at `"+test.sourcePath+"` in `")
					require.NotContains(t, err.Error(), test.value)
				})
			}
		})
	}
}

// TestSeedImportsThePiMCPMembers pins the MCP servers import: a remote HTTP
// server installs with its credential header stored as a header-scoped secret,
// its plain fields kept, and a stdio server left out whole with its program
// reason; the schema link drops.
func TestSeedImportsThePiMCPMembers(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"mcp.json": `{
			"$schema": "https://pi.dev/schemas/mcp.schema.json",
			"mcpServers": {
				"docs": {
					"type": "http",
					"url": "https://mcp.example.com/mcp",
					"description": "Docs server",
					"headers": {"X-Title": "journeys", "Authorization": "Bearer tok-docs-1234"}
				},
				"local": {"command": "npx", "args": ["-y", "server"], "env": {"API_KEY": "sk-local-1234"}},
				"oauth": {"url": "https://mcp.example.com/oauth", "oauth": {"clientSecret": "secret-1234"}}
			}
		}`,
	}, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	managed, ok := managedPi(slugDir, "mcp.json")
	require.True(t, ok)
	require.Contains(t, managed, `"url": "https://mcp.example.com/mcp"`)
	require.Contains(t, managed, `"X-Title": "journeys"`)
	require.Contains(t, managed, `"Authorization": "Bearer ${MCP_DOCS_TOKEN_6912ACF7}"`)
	require.Contains(t, managed, `"description": "Docs server"`)
	for _, absent := range []string{"$schema", "tok-docs-1234", "npx", "sk-local-1234", "clientSecret", "secret-1234"} {
		require.NotContains(t, managed, absent, managed)
	}
	require.NotContains(t, managed, `"local"`, managed)
	require.NotContains(t, managed, `"oauth"`, managed)
	require.Contains(t, result.LeftOutSettings, "mcpServers.local", result.LeftOutSettings)
	require.Contains(t, result.LeftOutSettings, "mcpServers.oauth", result.LeftOutSettings)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "MCP_DOCS_TOKEN_6912ACF7")
	require.Contains(t, string(secrets), "authorization")
	require.Contains(t, string(secrets), "mcp.example.com")
}

// TestSeedOffersTheSecretAPiMCPHeaderReferenceLacks pins the secret offer for a
// pi MCP server's header reference: the created secret is scoped to the
// server's host and that header, and the copy keeps the reference as written.
func TestSeedOffersTheSecretAPiMCPHeaderReferenceLacks(t *testing.T) {
	var offers []SecretOffer

	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"mcp.json": `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp",` +
			`"headers":{"Authorization":"Bearer ${JOURNEYS_MCP_TOKEN}"}}}}`,
	},
		SeedOptions{
			ChooseSettings: takeEverySetting,
			CreateSecrets:  acceptSecretOffers(&offers),
			LookupEnv:      hostEnvironment(map[string]string{"JOURNEYS_MCP_TOKEN": "mcp-host-token-1234"}),
		},
	)

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Secrets, 1)
	secret := offers[0].Secrets[0]
	require.Equal(t, "JOURNEYS_MCP_TOKEN", secret.EnvVar)
	require.Equal(t, "mcp.example.com", secret.Host)
	require.Equal(t, []string{"authorization"}, secret.HeaderFields)
	require.Equal(t, []string{"JOURNEYS_MCP_TOKEN"}, result.CreatedSecrets)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "mcp-host-token-1234")
	require.Contains(t, string(secrets), "mcp.example.com")
	require.Contains(t, string(secrets), "authorization")
	managed, ok := managedPi(slugDir, "mcp.json")
	require.True(t, ok)
	require.Contains(t, managed, `"Authorization": "Bearer ${JOURNEYS_MCP_TOKEN}"`)
	require.NotContains(t, managed, "mcp-host-token-1234")
}

// TestSeedImportsThePiModelsMembers pins the providers import: the reviewed
// provider entries and their chat models install beside the settings, the key
// value is stored as a per-slug secret and carried as its placeholder, the
// selector naming the imported provider travels with the settings, and what
// pi composes or routes around is named and left out without a question.
func TestSeedImportsThePiModelsMembers(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark","defaultProvider":"llm-lab"}`,
		"models.json": `{
			"$schema": "https://pi.dev/schemas/models.schema.json",
			"providers": {
				"llm-lab": {
					"name": "LLM Lab",
					"baseUrl": "https://llm.example.net/v1",
					"api": "openai-completions",
					"apiKey": "sk-host-lab-key-9881",
					"headers": {"X-Title": "journeys"},
					"compat": {"supportsMidConvoEffort": true},
					"oauth": "radius",
					"modelOverrides": {"lab-chat": {"name": "Lab Chat"}},
					"models": [
						{"id": "lab-chat", "type": "chat", "api": "openai-completions",
						 "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
						 "contextWindow": 128000, "maxTokens": 16384}
					]
				},
				"lab-vision": {
					"api": "openai-completions",
					"models": [{"id": "lab-vision-1", "type": "image"}]
				}
			}
		}`,
	},
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets, "the key of the reviewed provider stores once")
	require.Empty(t, result.CreatedSecrets)
	require.Empty(t, result.PlainTextProviders)
	managed, ok := managedPi(slugDir, "models.json")
	require.True(t, ok)
	require.Contains(t, managed, "${LLM_LAB_API_KEY}")
	require.NotContains(t, managed, "sk-host-lab-key-9881")
	// The fields pi composes or routes around stay out, and so does the image
	// provider's models, whose parts refuse: what pi composes nothing of the
	// image provider's api leaves the whole entry out, so its chat api is not
	// written beside an endpoint nothing resolves.
	for _, absent := range []string{"$schema", "compat", "oauth", "lab-vision"} {
		require.NotContains(t, managed, absent, managed)
	}
	require.Contains(t, managed, `"id": "lab-chat"`)
	require.Contains(t, managed, `"X-Title": "journeys"`)
	require.Contains(t, managed, `"name": "Lab Chat"`)
	require.Contains(t, managed, `"contextWindow": 128000`)
	settings, ok := managedPi(slugDir, "settings.json")
	require.True(t, ok)
	require.Contains(t, settings, `"defaultProvider": "llm-lab"`,
		"the selector naming the imported provider travels with the settings")
	require.Contains(t, result.LeftOutSettings, "providers.llm-lab.compat", result.LeftOutSettings)
	require.Contains(t, result.LeftOutSettings, "providers.llm-lab.oauth", result.LeftOutSettings)
	require.Contains(t, result.LeftOutSettings, "providers.lab-vision.models", result.LeftOutSettings)
	require.Contains(t, result.LeftOutSettings, "providers.lab-vision.api", result.LeftOutSettings)
}

// TestSeedStoresAPiProviderHeaderForThatHeaderOnly pins a credential header of
// a provider: its secret is limited to the endpoint host and that header.
func TestSeedStoresAPiProviderHeaderForThatHeaderOnly(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"models.json": `{"providers":{"llm-lab":{"baseUrl":"https://llm.example.net/v1",
			"api":"openai-completions","apiKey":"sk-host-lab-key-9881",
			"headers":{"X-Tenant-Token":"tenant-host-9881"},"models":[{"id":"lab-chat"}]}}}`,
	},
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.NoError(t, err)
	require.Equal(t, 2, result.Secrets)
	managed, ok := managedPi(slugDir, "models.json")
	require.True(t, ok)
	require.Contains(t, managed, `"X-Tenant-Token": "${LLM_LAB_X_TENANT_TOKEN_169BD589}"`)
	require.NotContains(t, managed, "tenant-host-9881")
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "LLM_LAB_X_TENANT_TOKEN_169BD589")
	require.Contains(t, string(secrets), "x-tenant-token")
}

// TestSeedOffersTheSecretAPiReferenceLacks pins the secret offer for pi: a
// `${NAME}` reference the unit's provider file holds and nothing declares
// names a secret the seed creates from the host variable of that name, and
// the copy keeps the reference as written.
func TestSeedOffersTheSecretAPiReferenceLacks(t *testing.T) {
	var offers []SecretOffer

	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"models.json": `{
			"providers": {
				"llm-lab": {
					"baseUrl": "https://llm.example.net/v1",
					"api": "openai-completions",
					"apiKey": "${JOURNEYS_LLM_LAB_KEY}",
					"models": [{"id": "lab-chat"}]
				}
			}
		}`,
	},
		SeedOptions{
			ChooseSettings: takeEverySetting,
			CreateSecrets:  acceptSecretOffers(&offers),
			LookupEnv:      hostEnvironment(map[string]string{"JOURNEYS_LLM_LAB_KEY": "sk-host-lab-key-9881"}),
		},
	)

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Secrets, 1)
	secret := offers[0].Secrets[0]
	require.Equal(t, "JOURNEYS_LLM_LAB_KEY", secret.EnvVar)
	require.Equal(t, "llm.example.net", secret.Host)
	require.Nil(t, secret.HeaderFields, "pi sends its key on any header, so the secret stays unlimited")
	require.Equal(t, []string{"JOURNEYS_LLM_LAB_KEY"}, result.CreatedSecrets)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "JOURNEYS_LLM_LAB_KEY")
	require.Contains(t, string(secrets), "sk-host-lab-key-9881")
	require.Contains(t, string(secrets), "llm.example.net")
	managed, ok := managedPi(slugDir, "models.json")
	require.True(t, ok)
	require.Contains(t, managed, "${JOURNEYS_LLM_LAB_KEY}")
	require.NotContains(t, managed, "sk-host-lab-key-9881")
}

// TestSeedImportsThePiGatewayDummyAsPlainText pins the host-gateway provider:
// the reviewed dummy literal travels as written and stores no secret.
func TestSeedImportsThePiGatewayDummyAsPlainText(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"models.json": `{
			"providers": {
				"ollama-host": {
					"baseUrl": "http://host.microsandbox.internal:11434/v1",
					"api": "openai-completions",
					"apiKey": "ollama",
					"models": [{"id": "qwen3:8b"}]
				}
			}
		}`,
	},
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.NoError(t, err)
	require.Zero(t, result.Secrets, "the dummy literal is no secret")
	managed, ok := managedPi(slugDir, "models.json")
	require.True(t, ok)
	require.Contains(t, managed, `"apiKey": "ollama"`)
}

// TestSeedLeavesAPiLocalEndpointPartOut pins the loopback leave-out: the URL
// and its key travel nowhere, and the rest of the entry is one pi cannot load
// beside the endpoint — the import writes pi none of it, names every part, and
// keeps the providers table pi's schema requires.
func TestSeedLeavesAPiLocalEndpointPartOut(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"models.json": `{
			"providers": {
				"ollama-host": {
					"name": "Ollama local",
					"baseUrl": "http://localhost:11434/v1",
					"api": "openai-completions",
					"apiKey": "sk-host-lab-key-9881",
					"models": [{"id": "qwen3:8b"}]
				}
			}
		}`,
	},
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.NoError(t, err)
	require.Zero(t, result.Secrets, "no key stores for an endpoint no copy reaches")
	for _, leftOut := range []string{
		"providers.ollama-host.baseUrl", "providers.ollama-host.apiKey",
		"providers.ollama-host.api", "providers.ollama-host.models", "providers.ollama-host.name",
	} {
		require.Contains(t, result.LeftOutSettings, leftOut, result.LeftOutSettings)
	}
	// The import names what it left out: each part carries the refusal that
	// held it, so the pi composition reason stands beside the loopback one.
	for _, want := range []struct{ item, reason string }{
		{"providers.ollama-host.baseUrl", "the URL points at the sandbox VM pi runs in"},
		{"providers.ollama-host.apiKey", "there is no endpoint to send it to"},
		{"providers.ollama-host.api", "pi composes the entry's chat models from an api and an endpoint"},
		{"providers.ollama-host.models", "pi composes the entry's chat models from an api and an endpoint"},
		{"providers.ollama-host.name", "pi composes the entry's chat models from an api and an endpoint"},
	} {
		require.True(t, slices.ContainsFunc(result.NotImported, func(item NotImported) bool {
			return item.Item == want.item && strings.Contains(item.Reason, want.reason)
		}), "%s beside %s in %v", want.item, want.reason, result.NotImported)
	}
	managed, ok := managedPi(slugDir, "models.json")
	require.True(t, ok)
	for _, absent := range []string{"baseUrl", "apiKey", "qwen3:8b", "ollama-host"} {
		require.NotContains(t, managed, absent, managed)
	}
}

// TestSeedLeavesAHostGatewayKeyPartOut pins that no key on the host-gateway
// route copies: only the reviewed dummy literal travels there, and the rest
// of the provider imports without a question.
func TestSeedLeavesAHostGatewayKeyPartOut(t *testing.T) {
	slugDir, result, err := piSeedFiles(t, map[string]string{
		"settings.json": `{"theme":"dark"}`,
		"models.json": `{
			"providers": {
				"ollama-host": {
					"baseUrl": "http://host.microsandbox.internal:11434/v1",
					"api": "openai-completions",
					"apiKey": "sk-host-lab-key-9881",
					"models": [{"id": "qwen3:8b"}]
				}
			}
		}`,
	},
		SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.NoError(t, err)
	require.Zero(t, result.Secrets)
	require.Contains(t, result.LeftOutSettings, "providers.ollama-host.apiKey", result.LeftOutSettings)
	managed, ok := managedPi(slugDir, "models.json")
	require.True(t, ok)
	require.NotContains(t, managed, "apiKey", managed)
	require.Contains(t, managed, `"baseUrl": "http://host.microsandbox.internal:11434/v1"`)
	require.Contains(t, managed, `"id": "qwen3:8b"`)
}
