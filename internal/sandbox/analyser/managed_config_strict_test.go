package analyser

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const strictSlug = "widget-abc"

// strictFacts builds the facts of an opencode2 session whose home holds
// candidate as opencode.jsonc, started from baseline.
func strictFacts(t *testing.T, baseline, candidate string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, candidate)
	ui := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "opencode2",
		ReadBack: changedConfigBack(managedConfigTestPath), Logger: ui, StrictTransfer: true,
		Baseline: strictBaseline(t, baseline),
	}, ui
}

func strictBaseline(t *testing.T, content string) transfer.EffectFingerprint {
	t.Helper()
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	return fingerprint
}

func perSlugAgentDir(paths configpaths.ConfigPaths) string {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir(strictSlug)}
	return scope.AgentConfigDir("opencode2")
}

func writePerSlugConfig(t *testing.T, paths configpaths.ConfigPaths, content string) {
	t.Helper()
	dir := perSlugAgentDir(paths)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(content), 0o600))
}

func managedContent(t *testing.T, findings []Finding) string {
	t.Helper()
	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, "opencode.jsonc", managed.Name)
	return string(managed.Content)
}

func TestStrictWriteBackPatchesTheChangedSettingsIntoThePerSlugConfig(t *testing.T) {
	facts, ui := strictFacts(t,
		`{"share":"manual","compaction":{"buffer":"1%"}}`,
		`{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"lsp":false,"compaction":{"auto":true,"buffer":"1%"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"lsp":false,"compaction":{"auto":true,"buffer":"2%"}}`, managedContent(t, findings))
	require.Equal(t, ScopePerSlugUser, findings[0].Writes[0].Scope)
	require.False(t, findings[0].AlwaysAsk)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackWritesANewPerSlugConfig(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackProposesNothingForAnUnchangedUnit(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts), "an equal effect changes nothing")
	facts.ReadBack.Changed = nil
	facts.Baseline = nil
	require.Empty(t, managedConfigFindings(t, facts), "a missing baseline is not reported for an unchanged unit")
	require.Empty(t, ui.WarnCalls)
}

// TestStrictWriteBackProposesAnEditAnEarlierSessionLeft pins that the
// comparison does not depend on this session changing the unit: a setting an
// earlier session left in the home differs from the launcher's baseline.
func TestStrictWriteBackProposesAnEditAnEarlierSessionLeft(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	facts.ReadBack.Changed = nil

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, managedConfigFindings(t, facts)))
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesWithoutABaseline(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	facts.Baseline = nil

	require.Empty(t, managedConfigFindings(t, facts))
	require.Equal(t, []string{transfer.RenderBaseline("opencode2", transfer.ReasonBaselineMissing)}, ui.WarnCalls)
}

func TestStrictWriteBackRefusesAChangedFixedSettingByLocation(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"auto"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "(at `share`)")
	require.NotContains(t, ui.WarnCalls[0], "auto")
}

func TestStrictWriteBackAsksIndividuallyForANewProviderKey(t *testing.T) {
	const secret = "sk-ant-abc123def456"
	facts, ui := strictFacts(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"`+secret+`"}}}}`)
	facts.SecretEnvVars = []string{"ANTHROPIC_API_KEY"}

	findings := managedConfigFindings(t, facts)

	content := managedContent(t, findings)
	require.NotContains(t, content, secret)
	require.Contains(t, content, "${ANTHROPIC_API_KEY}")
	require.True(t, findings[0].AlwaysAsk, "a new provider and key are never saved by Save all")
	require.Equal(t, []string{"ANTHROPIC_API_KEY"}, findings[0].Writes[0].ManagedConfig().RequiresEnvVars)
	require.Contains(t, findings[0].Evidence.Summary, "an API key for anthropic (secret ANTHROPIC_API_KEY)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackKeepsConsentForMCPBesideAnEmptyObject(t *testing.T) {
	const mcp = `{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}`
	const candidate = `{"mcp":` + mcp + `}`
	t.Run("empty object in another unit member", func(t *testing.T) {
		for _, sibling := range []string{`{"mcp":{}}`, `{"mcp":{"servers":{}}}`} {
			t.Run(sibling, func(t *testing.T) {
				facts, ui := strictFacts(t, sibling, candidate)
				writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", sibling)
				genericSnippet(t, facts, "opencode.jsonc", `{}`)

				findings := managedConfigFindings(t, facts)
				require.JSONEq(t, candidate, managedContent(t, findings))
				require.True(t, findings[0].AlwaysAsk)
				require.Contains(t, findings[0].Evidence.Summary, "https://mcp.context7.com/mcp")
				require.Empty(t, ui.WarnCalls)
			})
		}
	})
	t.Run("empty object in project snippet", func(t *testing.T) {
		facts, ui := strictFacts(t, `{"mcp":{"servers":{}}}`, candidate)
		project := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
		require.NoError(t, os.MkdirAll(project, 0o700))
		require.NoError(
			t,
			os.WriteFile(filepath.Join(project, "opencode.jsonc"), []byte(`{"mcp":{"servers":{}}}`), 0o600),
		)

		findings := managedConfigFindings(t, facts)
		require.JSONEq(t, candidate, managedContent(t, findings))
		require.True(t, findings[0].AlwaysAsk)
		require.Empty(t, ui.WarnCalls)
	})
}

func TestStrictWriteBackDoesNotAskForAnIntegrationOnlyAnotherMemberHolds(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	writeManagedConfig(
		t,
		facts.Home,
		".config/opencode/opencode.json",
		`{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`,
	)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.NotContains(t, findings[0].Evidence.Summary, "plugin")
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "only settings in `opencode.jsonc` are saved")
}

func TestStrictWriteBackReportsACompetingIntegrationWithoutItsValue(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"],"compaction":{"auto":true}}`)
	const existing = "// locally configured\n" + `{"plugin":["existing@1.2.3"]}`
	writePerSlugConfig(t, facts.Paths, existing)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Equal(t, []string{"Did not update the managed config: current agent config already sets `plugin`. " +
		"Start a new learning session to review the current configuration."}, ui.WarnCalls)
	content, err := os.ReadFile(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))
	require.NoError(t, err)
	require.Equal(t, []byte(existing), content)
}

func TestStrictWriteBackRefusesALiteralThatWillNotBeASecret(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "ANTHROPIC_API_KEY")
	require.NotContains(t, ui.WarnCalls[0], "sk-ant-abc123def456")
}

func TestStrictWriteBackLeavesOutASettingTheProjectSets(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%","auto":true}}`)
	projectDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(`{"compaction":{"buffer":"5%"}}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "the project config overrides")
}

func TestStrictWriteBackRefusesAPerSlugConfigItCannotUpdate(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"lsp":`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "is not a JSON object")
}

// errManagedContentRead is the read failure failManagedContentReads injects.
var errManagedContentRead = errors.New("read fault")

// failManagedContentReads makes every read of an opened managed config fail.
func failManagedContentReads(t *testing.T) {
	t.Helper()
	orig := readManagedContent
	readManagedContent = func(io.Reader) ([]byte, error) { return nil, errManagedContentRead }
	t.Cleanup(func() { readManagedContent = orig })
}

// TestStrictWriteBackRefusesWhileTheProjectConfigIsInTheLegacyDir pins that
// the legacy directory is one decision for every scope: a project config there
// keeps the user scopes on it too, so a new per-slug primary file would
// displace it.
func TestStrictWriteBackRefusesWhileTheProjectConfigIsInTheLegacyDir(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%","auto":true}}`)
	fallbackDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode")
	require.NoError(t, os.MkdirAll(fallbackDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(fallbackDir, "opencode.jsonc"),
		[]byte(`{"compaction":{"buffer":"5%"}}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "legacy `opencode` directory")
}

func TestStrictWriteBackNeedsNoSecretForAnUnchangedLiteral(t *testing.T) {
	const config = `{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`
	facts, ui := strictFacts(t, config,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}},"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"lsp":false}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"lsp":false,"compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

// The seed refuses a literal key for an endpoint on another port, but one the
// user keeps in the managed config must not block saving an unrelated change.
func TestStrictWriteBackSavesAChangeBesideALiteralKeyForAnotherPort(t *testing.T) {
	const provider = `"provider":{"p":{"options":{"baseURL":"https://llm.example.com:8443/v1",` +
		`"apiKey":"sk-literal-abc123def456"}}}`
	facts, ui := strictFacts(t, `{`+provider+`}`, `{`+provider+`,"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{`+provider+`}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{`+provider+`,"compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

// TestStrictWriteBackWritesTheWholeEffectWithoutASnippet pins the drop-in
// case: the launcher provisioned the host's own file, which the written
// snippet replaces on the next run, so it carries every checked setting.
func TestStrictWriteBackWritesTheWholeEffectWithoutASnippet(t *testing.T) {
	const dropIn = `{"share":"manual","compaction":{"buffer":"1%"}}`
	facts, ui := strictFacts(t, dropIn, `{"share":"manual","compaction":{"buffer":"2%"}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackWithoutASnippetNeedsASecretForEveryLiteral(t *testing.T) {
	const config = `{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`
	facts, ui := strictFacts(t, config,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}},"compaction":{"buffer":"2%"}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "ANTHROPIC_API_KEY")
}

// otherMemberFacts is strictFacts for a unit that also holds opencode.json,
// as a launcher home: entry or the agent writes it.
func otherMemberFacts(t *testing.T, other, managed string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":false}}`, managed)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", other)
	return facts, ui
}

func TestStrictWriteBackSkipsAChangeInAnotherUnitFile(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":true}}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"share":"manual"}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Did not save 1 changed setting(s) in `.config/opencode/opencode.json`")
	require.NotContains(t, ui.WarnCalls[0], "true")
}

func TestStrictWriteBackWithoutASnippetLeavesOutAnotherUnitFile(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":false}}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackWritesNothingWhenOnlyAnotherUnitFileChanged(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":true}}`, `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
}

func TestWithoutMemberSettingsDropsAContainerLeftEmpty(t *testing.T) {
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}
	effect := parse(
		`{"share":"manual","compaction":{"buffer":"2%"},"agent":{"build":{"model":"a"},"plan":{"model":"b"}},` +
			`"instructions":["a.md"]}`,
	)
	member := memberDocument{
		file:     "opencode.json",
		document: parse(`{"compaction":{"buffer":"2%"},"agent":{"plan":{"model":"b"}},"lsp":false}`),
	}

	stripped := withoutMemberSettings(effect, []memberDocument{member})

	encoded, err := configdecode.Encode(stripped)
	require.NoError(t, err)
	require.JSONEq(t, `{"share":"manual","agent":{"build":{"model":"a"}},"instructions":["a.md"]}`, string(encoded))
	original, err := configdecode.Encode(effect)
	require.NoError(t, err)
	require.Contains(t, string(original), "compaction", "the effect itself is left as it was")
}

func TestStrictWriteBackRefusesWhileTheConfigIsInTheLegacyDir(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	legacy := filepath.Join(facts.Paths.UserConfigDir(), "opencode")
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "opencode.jsonc"), []byte(`{"lsp":false}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "legacy `opencode` directory")
	_, err := os.Stat(perSlugAgentDir(facts.Paths))
	require.ErrorIs(t, err, os.ErrNotExist, "no primary directory may displace the legacy one")
}

func TestStrictWriteBackRefusesAPerSlugSnippetThatMergesLater(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	require.NoError(t, os.WriteFile(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.local.jsonc"),
		[]byte(`{"compaction":{"buffer":"1%"}}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`opencode.local.jsonc` merges after `opencode.jsonc`")
}

// TestStrictWriteBackNamesOnlyTheConsentsOfWrittenChanges pins that a
// provider added in a file the write-back leaves out asks for no consent.
func TestStrictWriteBackNamesOnlyTheConsentsOfWrittenChanges(t *testing.T) {
	facts, ui := otherMemberFacts(t,
		`{"provider":{"anthropic":{"options":{"baseURL":"https://api.anthropic.com/v1"}}}}`,
		`{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.NotContains(t, findings[0].Evidence.Summary, "adds")
	require.Len(t, ui.WarnCalls, 1)
}

func TestStrictWriteBackRestampsTheEvidenceOfAConsent(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual"}`,
		`{"share":"manual","provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)
	facts.SecretEnvVars = []string{"ANTHROPIC_API_KEY"}

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Equal(t, findings[0].withEvidenceHash().EvidenceHash, findings[0].EvidenceHash)
}

func TestStrictWriteBackRequiresTheSecretAWrittenReferenceNames(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual"}`,
		`{"share":"manual","provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}}`)
	require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))
	writePerSlugConfig(t, facts.Paths, `{}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.Equal(t, []string{"ANTHROPIC_API_KEY"}, managed.RequiresEnvVars)
	require.Equal(t, []transfer.CredentialReference{{
		Path: []string{"provider", "anthropic", "options", "apiKey"}, Provider: "anthropic",
		EnvVar: "ANTHROPIC_API_KEY", Hosts: []string{"api.anthropic.com"}, Host: "api.anthropic.com",
		Form: transfer.ReferenceEnv, HeaderFields: modelsdev.KeyHeaders(),
	}}, managed.References)
}

// TestStrictWriteBackWithoutASnippetCarriesEveryReference: without a snippet
// the whole effect is written, so a reference under an unchanged setting is
// written too and its binding is checked at commit.
func TestStrictWriteBackWithoutASnippetCarriesEveryReference(t *testing.T) {
	const anthropic = `"provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}`
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%"},`+anthropic+`}`,
		`{"compaction":{"buffer":"2%"},`+anthropic+`}`)
	require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	references := findings[0].Writes[0].ManagedConfig().References
	require.Len(t, references, 1)
	require.Equal(t, "ANTHROPIC_API_KEY", references[0].EnvVar)
}

// TestStrictWriteBackCarriesOnlyTheReferencesItWrites: a reference under a
// setting the session left unchanged is not written, so the commit does not
// check its binding.
func TestStrictWriteBackCarriesOnlyTheReferencesItWrites(t *testing.T) {
	const anthropic = `"provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}`
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%"},`+anthropic+`}`,
		`{"compaction":{"buffer":"2%"},`+anthropic+`}`)
	require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"buffer":"1%"}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	require.Empty(t, findings[0].Writes[0].ManagedConfig().References)
}

// TestStrictWriteBackKeysTheDeclineMemoryByTheWrittenContent pins that a
// decline holds only for the same write: every strict write-back of the agent
// shares the summary, so two sessions with different changes must not share an
// evidence hash.
func TestStrictWriteBackKeysTheDeclineMemoryByTheWrittenContent(t *testing.T) {
	hashOf := func(candidate string) string {
		facts, _ := strictFacts(t, `{"share":"manual"}`, candidate)
		findings := managedConfigFindings(t, facts)
		require.Len(t, findings, 1)
		require.Equal(t, findings[0].withEvidenceHash().EvidenceHash, findings[0].EvidenceHash)
		return findings[0].EvidenceHash
	}

	first := hashOf(`{"share":"manual","compaction":{"buffer":"2%"}}`)

	require.Equal(t, first, hashOf(`{"share":"manual","compaction":{"buffer":"2%"}}`))
	require.NotEqual(t, first, hashOf(`{"share":"manual","compaction":{"buffer":"3%"}}`))
}

func TestStrictWriteBackWithoutASnippetSavesARemovalOnly(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{"share":"manual"}`)

	require.JSONEq(t, `{"share":"manual"}`, managedContent(t, managedConfigFindings(t, facts)))
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSavesNoRemovalAloneBesideAnotherMember(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts), "the removed setting may have been the other member's")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackKeepsASnippetSettingTheSessionRemoved(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{"share":"manual"}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":true}}`)

	require.Empty(t, managedConfigFindings(t, facts), "a snippet is patched leaf by leaf")
}

// TestStrictWriteBackReplacesTheOtherSpellingOfASetting pins that a session
// switching a setting's spelling leaves one spelling in the per-slug file:
// both would make the next strict transfer refuse it as ambiguous.
func TestStrictWriteBackReplacesTheOtherSpellingOfASetting(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":1000,"auto":true}}`)

	require.JSONEq(t, `{"compaction":{"auto":true,"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackLeavesOutASettingBelowAValueTheProjectSets(t *testing.T) {
	const interleaved = `{"provider":{"openrouter":{"models":{"m":{"interleaved":%s}}}}`
	facts, ui := strictFacts(t, `{}`,
		fmt.Sprintf(interleaved, `{"field":"reasoning_content"}`)+`,"model":"openai/gpt-4o"}`)
	projectDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(fmt.Sprintf(interleaved, `true`)+`}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"model":"openai/gpt-4o"}`, managedContent(t, findings))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "the project config overrides")
}

func TestStrictWriteBackRefusesAUnitItCannotRead(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.NotContains(t, ui.WarnCalls[0], "xxx")
}

func TestSnippetLayersRefuseAnUnknownAgent(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	facts.Agent = "unknown"

	require.Nil(t, facts.snippetLayers("opencode.jsonc"))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackRefusesAPerSlugConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"username":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "byte cap")
}

func TestStrictWriteBackReplacesAPerSlugValueTheChangeNestsUnder(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":true}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":true}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackWithoutASnippetNeedsNoSecretForAnotherUnitFilesLiteral(t *testing.T) {
	facts, ui := otherMemberFacts(t,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`,
		`{"share":"manual","compaction":{"buffer":"2%"}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1, "only the other file's change is reported, no secret is asked for")
	require.Contains(t, ui.WarnCalls[0], "in `.config/opencode/opencode.json`")
}

func TestEncodedConfigReportsAConfigItCannotEncode(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)

	_, ok := encodedConfig(
		facts,
		&configdecode.TransferDocument{Format: configdecode.Format(-1), Root: newTransferObject()},
	)

	require.False(t, ok)
	require.Equal(t, []string{"Did not update the managed config: it could not be encoded."}, ui.WarnCalls)
}

func TestLookupTransferPathStopsAtANonObject(t *testing.T) {
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"a":1}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.Nil(t, lookupTransferPath(document, []string{"a", "b"}))
}

func TestStrictWriteBackKeepsTheSettingsOfAnObjectTheSessionEmptied(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":true}}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":true}}`)

	require.Empty(t, managedConfigFindings(t, facts), "a snippet is patched leaf by leaf")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesASpellingAnotherSnippetStillSets(t *testing.T) {
	for name, tc := range map[string]struct{ start, end, replaced, kept string }{
		"to buffer":   {`{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`, "reserved", "buffer"},
		"to reserved": {`{"compaction":{"buffer":"2%"}}`, `{"compaction":{"reserved":1000}}`, "buffer", "reserved"},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, tc.start, tc.end)
			generic := configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()}.
				AgentConfigDir("opencode2")
			require.NoError(t, os.MkdirAll(generic, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(generic, "opencode.jsonc"), []byte(tc.start), 0o600))

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0],
				"replaced `compaction."+tc.replaced+"` with `compaction."+tc.kept+"`")
			require.Contains(t, ui.WarnCalls[0], "which another config snippet of the agent still sets")
		})
	}
}

func TestEncodedConfigRefusesAConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	big := &configdecode.TransferValue{
		Kind:   configdecode.TransferString,
		Scalar: strings.Repeat("x", readback.MaxHashedBytes),
	}
	root := newTransferObject()
	root.Members = []configdecode.TransferMember{{Key: "username", Value: big}}

	_, ok := encodedConfig(facts, &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root})

	require.False(t, ok)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "byte cap")
}

func TestStrictWriteBackRecordsTheFileItPatched(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	newFile := managedConfigFindings(t, facts)
	const existing = `{"lsp":false}`
	writePerSlugConfig(t, facts.Paths, existing)
	patched := managedConfigFindings(t, facts)

	require.Len(t, newFile, 1)
	require.Equal(t, ManagedConfigAbsent, newFile[0].Writes[0].ManagedConfig().Replaces)
	require.Len(t, patched, 1)
	require.Equal(t, ManagedConfigDigest([]byte(existing)), patched[0].Writes[0].ManagedConfig().Replaces)
}

func TestStrictWriteBackReplacesAPerSlugValueTheSessionChanged(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"buffer":"1%"}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"buffer":"1%"}}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackBuildsTheObjectsAboveANewEmptyObject(t *testing.T) {
	facts, _ := strictFacts(t, `{"provider":{"openrouter":{"name":"OR"}}}`,
		`{"provider":{"openrouter":{"name":"OR","models":{}}}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.JSONEq(t, `{"provider":{"openrouter":{"models":{}}}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackPatchesAnEmptiedObjectTheFileHoldsEmpty(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":true}}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{}}`)

	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "another config snippet of the agent overrides")
}

func TestStrictWriteBackPatchesTheChangesAfterAnEmptiedObjectItKeeps(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"auto":true}}`,
		`{"compaction":{},"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":true}}`)

	require.JSONEq(t, `{"compaction":{"auto":true},"model":"anthropic/claude-fable-5"}`,
		managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackPatchesANewEmptyObject(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.JSONEq(t, `{"compaction":{}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackRefusesAPerSlugConfigItCannotParse(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{lsp: false,}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "is not a JSON object")
}

// genericSnippet writes a generic-user snippet of the agent named name.
func genericSnippet(t *testing.T, facts ManagedConfigFacts, name, content string) {
	t.Helper()
	dir := configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestStrictWriteBackChecksOnlyTheSpellingTheSessionReplaced(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"model":"anthropic/claude-fable-5"}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"reserved":1000}}`)

	require.Len(t, managedConfigFindings(t, facts), 1, "a pair the effect holds neither spelling of is no switch")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackLooksForAReplacedSpellingOnlyInSnippets(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "aaa.txt", `{"compaction":{"reserved":1000}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":1000}}`)

	require.Len(t, managedConfigFindings(t, facts), 1)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackFindsAReplacedSpellingAfterAnotherFile(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "aaa.txt", `{}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"reserved":1000}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "still sets")
}

func TestStrictWriteBackIgnoresWhatIsNoLaterSnippet(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	require.NoError(t, os.MkdirAll(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.zz.jsonc"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(perSlugAgentDir(facts.Paths), "zz-notes.txt"), nil, 0o600))

	require.Len(t, managedConfigFindings(t, facts), 1)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesASnippetDirItCannotResolve(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	slugDir := facts.Paths.UserSlugConfigDir(strictSlug)
	require.NoError(t, os.RemoveAll(slugDir))
	require.NoError(t, os.MkdirAll(filepath.Dir(slugDir), 0o700))
	require.NoError(t, os.WriteFile(slugDir, nil, 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackRefusesAProjectConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	projectDir := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(`{"username":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackWithoutAProjectChangeReportsNothingDropped(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	projectDir := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"), []byte(`{"lsp":false}`), 0o600))

	require.Len(t, managedConfigFindings(t, facts), 1)
	require.Empty(t, ui.WarnCalls)
}

func TestWithoutLayerOwnedCountsWhatItDrops(t *testing.T) {
	ui := &termiotest.Mock{}
	//exhaustruct:ignore // only the logger matters here
	facts := ManagedConfigFacts{Logger: ui}
	project, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"lsp":false,"share":"manual"}`),
		readback.MaxHashedBytes)
	require.NoError(t, err)

	kept := withoutLayerOwned(facts, project, [][]string{{"lsp"}, {"model"}, {"share"}})

	require.Equal(t, [][]string{{"model"}}, kept)
	require.Equal(t, []string{"Did not save 2 changed setting(s) the project's agent config sets: the project " +
		"config overrides the managed one."}, ui.WarnCalls)
}

func TestWrittenCredentialsKeepsTheLiteralsUnderAChange(t *testing.T) {
	first := readback.Credential{Path: []string{"provider", "a", "options", "apiKey"}, EnvVar: "A"}
	second := readback.Credential{Path: []string{"provider", "b", "options", "apiKey"}, EnvVar: "B"}
	credentials := []readback.Credential{first, second}

	require.Equal(
		t,
		[]readback.Credential{second},
		writtenItems(credentials, credentialPath, [][]string{{"provider", "b"}}),
	)
	require.Equal(t, []readback.Credential{first},
		writtenItems(credentials, credentialPath, [][]string{{"provider", "a", "options", "apiKey"}}))
	require.Empty(t, writtenItems(credentials, credentialPath, [][]string{{"provider", "a", "options", "apiKey", "x"}}))
	require.Empty(t, writtenItems(credentials, credentialPath, [][]string{{"model"}}))
}

func TestRequiredSecretsNamesEachProposedSecretOnce(t *testing.T) {
	//exhaustruct:ignore // only the proposed secrets matter here
	facts := ManagedConfigFacts{SecretEnvVars: []string{"A", "B"}, Logger: &termiotest.Mock{}}

	names, ok := facts.requiredSecrets([]readback.Credential{{EnvVar: "B"}, {EnvVar: "A"}, {EnvVar: "B"}})

	require.True(t, ok)
	require.Equal(t, []string{"A", "B"}, names)
}

func TestDescribeConsentsNamesEachConsent(t *testing.T) {
	require.Equal(
		t,
		"the provider custom reaching proxy.example, an API key for anthropic (secret ANTHROPIC_API_KEY) reaching api.anthropic.com, "+
			"the executable plugin @fro.bot/opencode-plugin@0.1.0 (provides session-history tools)",
		describeConsents([]transfer.Consent{
			{Kind: transfer.ConsentProvider, Provider: "custom", Host: "proxy.example"},
			{
				Kind:     transfer.ConsentAPIKey,
				Provider: "anthropic",
				Host:     "api.anthropic.com",
				EnvVar:   "ANTHROPIC_API_KEY",
			},
			{Kind: transfer.ConsentPlugin, Integration: "@fro.bot/opencode-plugin@0.1.0"},
		}),
	)
}

func TestStrictWriteBackAsksForASingleConsent(t *testing.T) {
	facts, _ := strictFacts(t, `{"model":"openai/gpt-4o"}`, `{"model":"anthropic/claude-fable-5"}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	require.Equal(t, "the session authored .config/opencode/opencode.jsonc; it adds the provider anthropic",
		findings[0].Evidence.Summary)
}

func TestStrictWriteBackModelConsentDoesNotClaimAnInheritedEndpoint(t *testing.T) {
	const model = "openrouter/anthropic/claude-fable-5"
	facts, _ := strictFacts(t, `{"model":"openai/gpt-4o"}`, `{"model":"`+model+`"}`)
	genericSnippet(t, facts, "opencode.jsonc",
		`{"model":"openai/gpt-4o",`+
			`"provider":{"openrouter":{"options":{"baseURL":"https://proxy.example/api/v1"}}}}`)

	findings := managedConfigFindings(t, facts)
	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)

	layers := facts.snippetLayers("opencode.jsonc")
	provisioned := facts.provisionedWith(layers, managedContent(t, findings))
	endpoint := lookupTransferPath(provisioned, []string{"provider", "openrouter", "options", "baseURL"})
	require.NotNil(t, endpoint)
	require.Equal(t, "https://proxy.example/api/v1", endpoint.Scalar)
	require.Contains(t, findings[0].Evidence.Summary, "the provider openrouter")
	require.NotContains(t, findings[0].Evidence.Summary, "openrouter.ai")
	require.NotContains(t, findings[0].Evidence.Summary, "proxy.example")
}

func TestStrictWriteBackProviderEntryConsentNamesItsEndpoint(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"provider":{"custom":{"options":{"baseURL":"https://proxy.example/v1"}}}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary, "the provider custom reaching proxy.example")
}

func TestStrictWriteBackWithoutASnippetRequiresTheSecretsOfUnchangedReferences(t *testing.T) {
	const config = `{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`
	facts, _ := strictFacts(t, config,
		`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}},"compaction":{"buffer":"2%"}}`)
	require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), "OPENROUTER_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"openrouter.ai"}}))

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Equal(t, []string{"OPENROUTER_API_KEY"}, findings[0].Writes[0].ManagedConfig().RequiresEnvVars)
}

func TestStrictWriteBackWithoutASnippetNeedsASecretForALiteralNoOtherFileHolds(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":false}}`,
		`{"share":"manual","provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "ANTHROPIC_API_KEY")
}

func TestStrictWriteBackLeavesTheUncopiedMemberOutOfTheOtherFiles(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%","auto":false}}`, `{"compaction":{"buffer":"2%"}}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/config.json", `{"compaction":{"buffer":"1%"}}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", `{"compaction":{"auto":false}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"buffer":"1%"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

func TestRemoveSettingsRemovesEveryLeafTheSourceHolds(t *testing.T) {
	parse := func(content string) *configdecode.TransferValue {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document.Root
	}
	target := parse(`{"compaction":{"auto":true,"buffer":"2%"},"share":"manual"}`)

	removeSettings(target, parse(`{"absent":1,"compaction":{"auto":true},"share":"manual"}`))

	encoded, err := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: target})
	require.NoError(t, err)
	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, string(encoded))
}

func TestEncodedConfigWritesAConfigAtTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	encode := func(length int) (string, bool) {
		root := newTransferObject()
		root.Members = []configdecode.TransferMember{{Key: "username", Value: &configdecode.TransferValue{
			Kind: configdecode.TransferString, Scalar: strings.Repeat("x", length),
		}}}
		return encodedConfig(facts, &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root})
	}
	empty, ok := encode(0)
	require.True(t, ok)

	atTheCap, ok := encode(readback.MaxHashedBytes - len(empty))

	require.True(t, ok)
	require.Len(t, atTheCap, readback.MaxHashedBytes)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSkipsAChangeInAnotherUnitFileBesideTheUncopiedOne(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":true}}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/config.json", `{"theme":"x"}`)
	writePerSlugConfig(t, facts.Paths, `{"share":"manual"}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Did not save 1 changed setting(s) in `.config/opencode/opencode.json`")
}

func TestStrictWriteBackRefusesAMalformedSnippet(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackRefusesAPatchedConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"username":"`+strings.Repeat("x", readback.MaxHashedBytes-30)+`"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "byte cap")
}

func TestStrictWriteBackRecordsAnAbsentPerSlugFileBesideAnotherSnippet(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Equal(t, ManagedConfigAbsent, findings[0].Writes[0].ManagedConfig().Replaces)
}

func TestStrictWriteBackRefusesAMalformedProjectSnippet(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	projectDir := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"), []byte(`{`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackKeepsASpellingThePatchDoesNotReplace(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"2%"}}`,
		`{"compaction":{"buffer":"2%"},"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":1000}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"reserved":1000}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"compaction":{"reserved":1000},"model":"anthropic/claude-fable-5"}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesAPerSlugConfigThatIsNoObject(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `null`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "is not a JSON object")
}

func TestStrictWriteBackSeesTheSpellingASnippetOverTheReadCapSets(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc",
		`{"compaction":{"reserved":1000}}`+strings.Repeat(" ", readback.MaxHashedBytes))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "which another config snippet of the agent still sets")
}

// TestStrictWriteBackFailsOnAPerSlugConfigItCannotRead pins that a per-slug
// managed config the analysis cannot read is an error, which keeps a replayed
// session for a retry, rather than a refusal.
func TestStrictWriteBackFailsOnAPerSlugConfigItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		block func(t *testing.T, path string)
		cause error
	}{
		"a symlink loop": {cause: syscall.ELOOP, block: func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.Symlink("opencode.jsonc", path))
		}},
		"a read that fails": {cause: errManagedContentRead, block: func(t *testing.T, path string) {
			t.Helper()
			writeAt(`{}`)(t, path)
			failManagedContentReads(t)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			tc.block(t, filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))

			findings, err := ManagedConfigFindings(facts)

			require.ErrorContains(t, err, "read the managed agent config")
			require.ErrorIs(t, err, tc.cause)
			require.Empty(t, findings)
		})
	}
}

// writeAt writes content at the path a test is given, creating its directory.
func writeAt(content string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func projectSnippet(t *testing.T, facts ManagedConfigFacts, name, content string) {
	t.Helper()
	dir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestStrictWriteBackLeavesOutASettingALaterSnippetReplacesTheObjectOf(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true,"buffer":"2%"}}`)
	projectSnippet(t, facts, "opencode-a.jsonc", `{"compaction":true}`)
	projectSnippet(t, facts, "opencode-b.jsonc", `{"compaction":{"auto":true}}`)

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings, "the project merge holds compaction.auto and replaces the rest")
	require.NotEmpty(t, ui.WarnCalls)
}

func TestStrictWriteBackReportsASettingTheProvisioningMergeOverrides(t *testing.T) {
	facts, ui := strictFacts(
		t,
		`{}`,
		`{"$schema":"https://opencode.ai/config.json","compaction":{"auto":true,"buffer":"2%"}}`,
	)
	projectSnippet(t, facts, "opencode-a.jsonc", `{"compaction":true}`)
	projectSnippet(t, facts, "opencode-b.jsonc", `{"compaction":{"auto":true}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"$schema":"https://opencode.ai/config.json"}`, content)
	require.Len(t, ui.WarnCalls, 2)
	require.Contains(t, ui.WarnCalls[1], "`compaction.buffer`")
	require.NotContains(t, ui.WarnCalls[1], "2%")
}

func TestStrictWriteBackKeepsEverySettingTheProvisioningMergeKeeps(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"$schema":"https://opencode.ai/config.json","compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"$schema":"https://opencode.ai/config.json","compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackCarriesTheDigestOfTheOtherSnippets(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"$schema":"https://opencode.ai/config.json"}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)

	findings := managedConfigFindings(t, facts)
	digest, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")

	require.True(t, ok)
	require.NotEmpty(t, digest)
	require.Equal(t, digest, findings[0].Writes[0].ManagedConfig().Layers)

	genericSnippet(t, facts, "opencode0.jsonc", `{"compaction":{"auto":false}}`)
	changed, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")
	require.True(t, ok)
	require.NotEqual(t, digest, changed)
}

func TestManagedConfigLayersDigestOfNoSnippetsIsNone(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"share":"manual"}`)

	digest, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")

	require.True(t, ok)
	require.Equal(t, "none", digest)
}

func TestManagedConfigLayersDigestIsNotKnownForAnUnknownAgent(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"share":"manual"}`)
	facts.Agent = "no-such-agent"

	_, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")

	require.False(t, ok)
}

func TestStrictWriteBackDoesNotRecreateAnIntegrationFromTheWholeEffect(t *testing.T) {
	for _, initial := range []string{
		`{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`,
		`{"plugin":["@fro.bot/opencode-plugin@0.1.0"]}`,
		`{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}`,
		`{}`,
	} {
		candidate := strings.TrimSuffix(initial, "}") + `,"compaction":{"auto":true}}`
		if initial == `{}` {
			candidate = `{"plugins":["@fro.bot/opencode-plugin@0.1.0"],"compaction":{"auto":true}}`
		}
		facts, ui := strictFacts(t, initial, candidate)
		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "would copy an MCP server or plugin from the session")
	}
}

func TestStrictWriteBackIgnoresIntegrationConsentForAnOmittedSibling(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	writeManagedConfig(
		t,
		facts.Home,
		".config/opencode/opencode.json",
		`{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}}`,
	)
	genericSnippet(t, facts, "opencode.jsonc", `{"mcp":{"servers":{"existing":{"command":["npx","x"]}}}}`)

	findings := managedConfigFindings(t, facts)
	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "only settings in `opencode.jsonc` are saved")
}

func TestStrictWriteBackRequiresVerifiableIntegrationProvisioning(t *testing.T) {
	const candidate = `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	t.Run("separately provisioned config", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		configDir := facts.Paths.UserConfigDir()
		writeManagedConfig(t, configDir, "config.yaml",
			"home:\n  .config/opencode/opencode.json:\n    source: sibling.json\n")
		writeManagedConfig(t, configDir, "sibling.json", `{}`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "separately provisioned `opencode.json`")
	})
	t.Run("bad provisioning manifest", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		writeManagedConfig(t, facts.Paths.UserConfigDir(), "config.yaml", `home: [broken`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "next agent config could not be verified")
	})
	t.Run("inline override supplied as a secret", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env.secret.yaml",
			"OPENCODE_CONFIG_CONTENT:\n  value: hidden-value\n  hosts: [example.com]\n")

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "config override `OPENCODE_CONFIG_CONTENT`")
		require.NotContains(t, ui.WarnCalls[0], "hidden-value")
	})
	t.Run("unapproved project environment change", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		projectDir := facts.Paths.ProjectConfigDir()
		envFile := filepath.Join(projectDir, "env")
		t.Cleanup(projectguard.Install([]string{projectDir}, map[string]projectguard.Approval{
			envFile: projectguard.ApprovalOf([]byte("OTHER=value\n")),
		}))
		writeManagedConfig(t, projectDir, "env", "OPENCODE_CONFIG=/home/dev/alternate.json\n")

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "next agent environment could not be verified")
	})
	t.Run("host home unknown", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		configpathstest.WithMockConfigPathsHomeError(t, errors.New("home unavailable"))
		facts.Paths = configpaths.Get()
		writePerSlugConfig(t, facts.Paths, `{}`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "host config directory could not be resolved")
	})
}

func TestCurrentIntegrationProvisioningChecksTheFinalPatch(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	findings := managedConfigFindings(t, facts)
	require.Len(t, findings, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotEmpty(t, managed.IntegrationProvisioning)
	require.Equal(t, managed.IntegrationProvisioning, CurrentIntegrationProvisioning(facts, managed))

	projectSnippet(t, facts, "opencode.jsonc", `{"plugins":[]}`)
	require.NotEqual(t, managed.IntegrationProvisioning, CurrentIntegrationProvisioning(facts, managed))
	effect, ok := jsonObjectWithinCap(managed.Content)
	require.True(t, ok)
	require.Empty(t, facts.reviewedProvisioningDigest(facts.snippetLayers(managed.Name),
		&strictWrite{content: string(managed.Content), changes: [][]string{{"plugins"}}}, effect))
	require.Contains(t, ui.WarnCalls[0], "overrides: `plugins`")

	managed.Content = []byte(`{"share":"` + strings.Repeat("a", readback.MaxHashedBytes) + `"}`)
	require.Empty(t, CurrentIntegrationProvisioning(facts, managed))
	require.Contains(t, ui.WarnCalls[1], "next agent config could not be verified")

	facts.Agent = "no-such-agent"
	require.Empty(t, CurrentIntegrationProvisioning(facts, managed))
}

func TestStrictWriteBackLeavesOutAProvisionedSettingWhoseMemberTheSessionDeleted(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":false}}`, `{"compaction":{"auto":true,"buffer":"2%"}}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], ".config/opencode/opencode.json")
	require.Contains(t, ui.WarnCalls[0], "`compaction.auto`")
}

func TestStrictWriteBackWritesNothingWithoutASnippetWhenAProvisionedMemberIsMissing(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":false}}`, `{"compaction":{"auto":true,"buffer":"2%"}}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], ".config/opencode/opencode.json")
	require.Contains(t, ui.WarnCalls[0], "start a new learning session")
}

func TestStrictWriteBackSavesNoRemovalAloneWhenAProvisionedMemberIsMissing(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual","compaction":{"auto":false}}`, `{"compaction":{"auto":false}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}

	require.Empty(t, managedConfigFindings(t, facts))
}

func TestMissingMembersNamesTheProvisionedMembersWithoutAFile(t *testing.T) {
	files := []transfer.UnitFile{{Path: "a.json"}}

	require.Equal(t, []string{"b.json"}, missingMembers([]string{"a.json", "b.json"}, files))
	require.Empty(t, missingMembers(nil, files))
}

func substituteProvisionedMerge(t *testing.T, merged configmerge.MergedConfig, err error) {
	t.Helper()
	original := mergeProvisioned
	t.Cleanup(func() { mergeProvisioned = original })
	mergeProvisioned = func(string, string, []string, string, map[string][]byte) (configmerge.MergedConfig, error) {
		return merged, err
	}
}

func TestStrictWriteBackRefusesWhenTheProvisionedMergeCannotBeRead(t *testing.T) {
	for name, tc := range map[string]struct {
		merged configmerge.MergedConfig
		err    error
	}{
		"a merge error": {
			merged: configmerge.MergedConfig{Content: []byte(`{"compaction":{"buffer":"2%"}}`)}, err: errors.New("merge failed"),
		},
		"a skipped snippet": {merged: configmerge.MergedConfig{
			Content: []byte(`{"compaction":{"buffer":"2%"}}`), Skipped: []configmerge.SkippedSnippet{{Path: "x"}},
		}},
		"a non-object merge": {merged: configmerge.MergedConfig{Content: []byte(`[]`), HasSnippets: true}},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)
			substituteProvisionedMerge(t, tc.merged, tc.err)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "a config snippet of the agent cannot be read")
		})
	}
}

func TestSameTransferValueNeedsBothValues(t *testing.T) {
	value := newTransferObject()

	require.True(t, sameTransferValue(value, newTransferObject()))
	require.False(
		t,
		sameTransferValue(value, &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "x"}),
	)
	require.False(t, sameTransferValue(
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "a"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "b"}))
	require.False(t, sameTransferValue(value, nil))
	require.False(t, sameTransferValue(nil, value))
}

func TestStrictWriteBackSaysNothingAboutAMissingMemberWhenNoProvisionedSettingChanged(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":false}}`, `{"compaction":{"auto":false,"buffer":"2%"}}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestWholeEffectWriteProposesNothingForAnEffectItCannotEncode(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	//exhaustruct:ignore // only the effect is read
	result := transfer.WriteBackResult{
		Effect: &configdecode.TransferDocument{Format: configdecode.Format(-1), Root: newTransferObject()},
	}

	require.Nil(t, facts.wholeEffectWrite(result, nil))
	require.Len(t, ui.WarnCalls, 1)
}

func TestIsIntegrationConsentNamesOnlyMCPAndPlugins(t *testing.T) {
	require.True(t, isIntegrationConsent(transfer.Consent{Kind: transfer.ConsentMCP}))
	require.True(t, isIntegrationConsent(transfer.Consent{Kind: transfer.ConsentPlugin}))
	require.False(t, isIntegrationConsent(transfer.Consent{}))
}

func TestOwnsSettingIgnoresAnEmptyMCPContainer(t *testing.T) {
	for content, owned := range map[string]bool{
		`{"mcp":{}}`:                     false,
		`{"mcp":{"servers":{}}}`:         false,
		`{"mcp":{"servers":{"one":{}}}}`: true,
	} {
		document, ok := jsonObjectWithinCap([]byte(content))
		require.True(t, ok)
		require.Equal(t, owned, ownsSetting(document, []string{"mcp"}), content)
	}
}

func TestOpencode2ConfigOverrideNamesVariablesAndSecrets(t *testing.T) {
	require.Equal(t, "HOME", opencode2ConfigOverride(envsecret.EnvSecrets{Vars: map[string]string{"HOME": "/x"}}))
	require.Equal(t, "OPENCODE_CONFIG_DIR", opencode2ConfigOverride(envsecret.EnvSecrets{
		Secrets: []msb.SecretEntry{{EnvVar: "OPENCODE_CONFIG_DIR"}},
	}))
	require.Empty(t, opencode2ConfigOverride(envsecret.EnvSecrets{
		Vars:    map[string]string{"OTHER": "x"},
		Secrets: []msb.SecretEntry{{EnvVar: "TOKEN"}},
	}))
}

func TestCurrentIntegrationProvisioningRefusesAnUnverifiableNextLaunch(t *testing.T) {
	for name, testCase := range map[string]struct {
		breakLaunch func(t *testing.T, facts ManagedConfigFacts, write *ManagedConfigWrite)
		warning     string
	}{
		"the reviewed write no longer parses": {
			breakLaunch: func(_ *testing.T, _ ManagedConfigFacts, write *ManagedConfigWrite) {
				write.Content = []byte(`{broken`)
			},
			warning: "next agent config could not be verified",
		},
		"environment secrets are unreadable": {
			breakLaunch: func(t *testing.T, facts ManagedConfigFacts, _ *ManagedConfigWrite) {
				writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env.secret.yaml", `[broken`)
			},
			warning: "next agent environment could not be verified",
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)
			writePerSlugConfig(t, facts.Paths, `{}`)
			findings := managedConfigFindings(t, facts)
			require.Len(t, findings, 1)
			write := findings[0].Writes[0].ManagedConfig()
			testCase.breakLaunch(t, facts, write)

			require.Empty(t, CurrentIntegrationProvisioning(facts, write))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], testCase.warning)
		})
	}
}

// A snippet can break between the analysis reading the layers and previewing
// the next launch, so the preview is checked on its own.
func TestIntegrationProvisioningRefusesAPlanThatDroppedASnippet(t *testing.T) {
	const candidate = `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	for name, breakPlan := range map[string]func(t *testing.T, facts ManagedConfigFacts, layers *snippetLayers){
		"another snippet no longer parses": func(t *testing.T, facts ManagedConfigFacts, _ *snippetLayers) {
			projectSnippet(t, facts, "opencode.jsonc", `{broken`)
		},
		// The merge records a snippet gone since approval and carries on, so
		// only the guard check after the preview refuses it.
		"a project snippet is gone since approval": func(t *testing.T, facts ManagedConfigFacts, _ *snippetLayers) {
			dir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
				AgentConfigDir("opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			t.Cleanup(projectguard.Install([]string{facts.Paths.ProjectConfigDir()}, map[string]projectguard.Approval{
				filepath.Join(dir, "opencode-extra.jsonc"): projectguard.ApprovalOf([]byte(`{}`)),
			}))
		},
		"the managed file is not merged": func(_ *testing.T, _ ManagedConfigFacts, layers *snippetLayers) {
			layers.perSlugFile = filepath.Join(filepath.Dir(layers.perSlugFile), "not-a-snippet.txt")
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, candidate)
			writePerSlugConfig(t, facts.Paths, `{}`)
			layers := facts.snippetLayers("opencode.jsonc")
			require.NotNil(t, layers)
			breakPlan(t, facts, layers)

			planned, digest := facts.integrationProvisioning(layers, []byte(candidate))

			require.Nil(t, planned)
			require.Empty(t, digest)
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "next agent config could not be verified")
		})
	}
}

func TestPatchPerSlugConfigWritesAnObjectThatHasMembers(t *testing.T) {
	existing, ok := jsonObjectWithinCap([]byte(`{"compaction":{"auto":true}}`))
	require.True(t, ok)
	effect, ok := jsonObjectWithinCap([]byte(`{"compaction":{"buffer":"2%"}}`))
	require.True(t, ok)

	content, ok := ManagedConfigFacts{}.patchPerSlugConfig(
		&snippetLayers{}, existing, effect, [][]string{{"compaction"}}, nil)

	require.True(t, ok)
	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, content)
}

// An integration the next launch cannot be verified for is left out on its own;
// the session's other settings are still offered.
func TestStrictWriteBackSavesTheRestWhenAnIntegrationCannotBeProvisioned(t *testing.T) {
	const candidate = `{"compaction":{"auto":true},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	facts, ui := strictFacts(t, `{}`, candidate)
	writePerSlugConfig(t, facts.Paths, `{}`)
	writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env", "XDG_CONFIG_HOME=/x\n")

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.Empty(t, findings[0].Writes[0].ManagedConfig().IntegrationProvisioning)
	require.False(t, findings[0].AlwaysAsk)
	require.NotContains(t, findings[0].Evidence.Summary, "it adds")
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Did not add the integration")
}

// Only an integration waits for a verified next launch; other settings are
// written without asking what that launch looks like.
func TestStrictWriteBackDoesNotVerifyTheLaunchWithoutAnIntegration(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env", "XDG_CONFIG_HOME=/x\n")

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

// warnHook runs onWarn at each warning, the one point a test reaches between
// the two times the write-back reads the per-slug config.
type warnHook struct {
	*termiotest.Mock

	onWarn func()
}

func (h warnHook) Warnf(format string, args ...any) {
	h.Mock.Warnf(format, args...)
	h.onWarn()
}

func TestStrictWriteBackReportsAConfigThatBreaksWhileDroppingTheIntegration(t *testing.T) {
	const candidate = `{"compaction":{"auto":true},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	facts, ui := strictFacts(t, `{}`, candidate)
	writePerSlugConfig(t, facts.Paths, `{}`)
	writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env", "XDG_CONFIG_HOME=/x\n")
	perSlug := filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc")
	facts.Logger = warnHook{Mock: ui, onWarn: func() {
		require.NoError(t, os.Remove(perSlug))
		require.NoError(t, os.Symlink("opencode.jsonc", perSlug))
	}}

	findings, err := ManagedConfigFindings(facts)

	require.ErrorContains(t, err, "read the managed agent config")
	require.Empty(t, findings)
}

const claudeSettingsRel = ".claude/settings.json"

// claudeStrictFacts builds the facts of a claude-code session whose home holds
// candidate as settings.json, started from baseline.
func claudeStrictFacts(t *testing.T, baseline, candidate string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, claudeSettingsRel, candidate)
	policy, ok := transfer.WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(baseline), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	ui := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "claude-code",
		ReadBack: changedConfigBack(claudeSettingsRel), Logger: ui, StrictTransfer: true, Baseline: fingerprint,
	}, ui
}

func claudeManagedContent(t *testing.T, findings []Finding) string {
	t.Helper()
	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, "settings.json", managed.Name)
	return string(managed.Content)
}

func TestStrictWriteBackCarriesAClaudeCodeSettingChange(t *testing.T) {
	facts, ui := claudeStrictFacts(t, `{"model":"sonnet","theme":"dark"}`, `{"model":"opus","theme":"dark"}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(
		t,
		`{"model":"opus","theme":"dark"}`,
		claudeManagedContent(t, findings),
		"no snippet: the whole effect",
	)
	require.False(t, findings[0].AlwaysAsk)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackPatchesAClaudeCodeSettingIntoTheSnippet(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"model":"sonnet","permissions":{"allow":["Bash(ls)"]}}`,
		`{"model":"opus","permissions":{"allow":["Bash(ls)","Edit(src/**)"]}}`)
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: facts.Paths.UserSlugConfigDir(strictSlug)}
	dir := scope.AgentConfigDir("claude")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"theme":"dark","model":"sonnet","permissions":{"allow":["Bash(ls)"]}}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"theme":"dark","model":"opus","permissions":{"allow":["Bash(ls)","Edit(src/**)"]}}`,
		claudeManagedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary, "the permission rule Edit(src/**)")
	require.NotContains(t, findings[0].Evidence.Summary, "Bash(ls)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackNamesTheClaudeCodePermissionsASessionWidened(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"permissions":{"allow":["Bash(ls)"],"defaultMode":"default"}}`,
		`{"permissions":{"allow":["Bash(ls)","Bash(curl:*)"],"defaultMode":"acceptEdits"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"permissions":{"allow":["Bash(ls)","Bash(curl:*)"],"defaultMode":"acceptEdits"}}`,
		claudeManagedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary,
		"the permission rule Bash(curl:*) (the agent may use it without asking)")
	require.Contains(t, findings[0].Evidence.Summary,
		"the default permission mode acceptEdits (the agent edits files without asking)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSaysWhatClaudeCodesDontAskModeDoes(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"permissions":{"defaultMode":"plan"}}`, `{"permissions":{"defaultMode":"dontAsk"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"permissions":{"defaultMode":"dontAsk"}}`, claudeManagedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary, "the default permission mode dontAsk "+
		"(the agent denies what it would ask for and runs what your allow rules permit)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesAClaudeCodeSessionThatDroppedARestriction(t *testing.T) {
	facts, ui := claudeStrictFacts(
		t,
		`{"permissions":{"deny":["Read(.env)"]}}`,
		`{"model":"opus","permissions":{"deny":[]}}`,
	)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "(at `permissions.deny`)")
}

func writeClaudeSnippet(t *testing.T, kind configpaths.ScopeKind, dir, content string) {
	t.Helper()
	snippetDir := configpaths.ConfigScope{Kind: kind, Dir: dir}.AgentConfigDir("claude")
	require.NoError(t, os.MkdirAll(snippetDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(snippetDir, "settings.json"), []byte(content), 0o600))
}

// TestStrictWriteBackKeepsAListChangedSinceTheSessionStarted pins that a list,
// saved as one value, never drops a rule added to the snippets meanwhile.
func TestStrictWriteBackKeepsAListChangedSinceTheSessionStarted(t *testing.T) {
	const (
		baseline  = `{"model":"sonnet","permissions":{"deny":["Read(.env)"]}}`
		candidate = `{"model":"opus","permissions":{"deny":["Read(.env)","Read(session)"]}}`
		added     = `{"model":"sonnet","permissions":{"deny":["Read(.env)","Read(host)"]}}`
	)
	for name, tc := range map[string]struct {
		addRule func(t *testing.T, paths configpaths.ConfigPaths)
		saved   string
	}{
		"in the per-slug file": {
			addRule: func(t *testing.T, paths configpaths.ConfigPaths) {
				t.Helper()
				writeClaudeSnippet(t, configpaths.ScopePerSlugUser, paths.UserSlugConfigDir(strictSlug), added)
			},
			saved: `{"model":"opus","permissions":{"deny":["Read(.env)","Read(host)"]}}`,
		},
		"in another snippet": {
			addRule: func(t *testing.T, paths configpaths.ConfigPaths) {
				t.Helper()
				writeClaudeSnippet(t, configpaths.ScopeGenericUser, paths.UserConfigDir(), added)
			},
			saved: `{"model":"opus"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := claudeStrictFacts(t, baseline, candidate)
			tc.addRule(t, facts.Paths)

			findings := managedConfigFindings(t, facts)

			require.JSONEq(t, tc.saved, claudeManagedContent(t, findings))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`permissions.deny`")
			require.Contains(t, ui.WarnCalls[0], "Start a new learning session")
			require.NotContains(t, ui.WarnCalls[0], "Read(")
		})
	}
}

// TestStrictWriteBackKeepsASettingAddedSinceTheSessionStarted pins that a
// session's value never replaces one added to the snippets meanwhile.
func TestStrictWriteBackKeepsASettingAddedSinceTheSessionStarted(t *testing.T) {
	t.Run("claude-code permission mode", func(t *testing.T) {
		facts, ui := claudeStrictFacts(t,
			`{"model":"sonnet"}`, `{"model":"opus","permissions":{"defaultMode":"default"}}`)
		writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
			`{"model":"sonnet","permissions":{"defaultMode":"plan"}}`)

		findings := managedConfigFindings(t, facts)

		require.JSONEq(t, `{"model":"opus","permissions":{"defaultMode":"plan"}}`,
			claudeManagedContent(t, findings))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "`permissions.defaultMode`")
	})
	for name, tc := range map[string]struct{ candidate, added, path string }{
		"opencode2 websearch provider": {
			candidate: `{"websearch":{"provider":"exa"}}`,
			added:     `{"websearch":{"provider":false}}`,
			path:      "`websearch.provider`",
		},
		"a plain value above the setting": {
			candidate: `{"compaction":{"buffer":"2%"}}`,
			added:     `{"compaction":false}`,
			path:      "`compaction.buffer`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, tc.candidate)
			genericSnippet(t, facts, "opencode.jsonc", tc.added)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], tc.path)
		})
	}
}

func TestStrictWriteBackDoesNotRestoreASettingRemovedSinceTheSessionStarted(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%"}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`compaction.buffer`")
}

// Writing one spelling of a pair removes the other, so that one must be as the
// session started too.
func TestStrictWriteBackKeepsASpellingChangedSinceTheSessionStarted(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":2000}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`compaction.buffer`")
}

func TestStrictWriteBackSavesNothingWhenTheSnippetsCannotBeMerged(t *testing.T) {
	facts, ui := claudeStrictFacts(t, `{}`, `{"permissions":{"deny":["Read(session)"]}}`)
	writeClaudeSnippet(t, configpaths.ScopeGenericUser, facts.Paths.UserConfigDir(), `{"theme":"dark"}`)
	substituteProvisionedMerge(t, configmerge.MergedConfig{}, errors.New("merge failed"))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackSavesAListTheSnippetsStillHoldAsTheSessionStarted(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"permissions":{"deny":["Read(.env)"]}}`,
		`{"permissions":{"deny":["Read(.env)","Read(session)"]}}`)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
		`{"permissions":{"deny":["Read(.env)"]}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"permissions":{"deny":["Read(.env)","Read(session)"]}}`,
		claudeManagedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

func TestHeuristicWriteBackNeverCopiesClaudeCodeSettings(t *testing.T) {
	facts, ui := claudeStrictFacts(t, `{}`, `{"model":"opus","env":{"X_TOKEN":"abcdefghijklmnopqrstuvwxyz0123"}}`)
	facts.StrictTransfer = false

	require.Empty(t, managedConfigFindings(t, facts))
	require.Empty(t, ui.WarnCalls, "the file is not a candidate, so there is nothing to report")
}
