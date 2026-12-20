package analyser

import (
	"errors"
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
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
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
	writePerSlugConfig(t, facts.Paths, `{"lsp":false,"compaction":{"auto":true}}`)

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
		Form: transfer.ReferenceEnv,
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
	writePerSlugConfig(t, facts.Paths, `{}`)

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
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"},"model":"openai/gpt-4o"}`)
	projectDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(`{"compaction":true}`), 0o600))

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
		&configdecode.TransferDocument{Format: configdecode.FormatTOML, Root: newTransferObject()},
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

func TestStrictWriteBackReplacesAPerSlugObjectWithTheSessionsValue(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, `{"model":{"a":1}}`)

	require.JSONEq(t, `{"model":"anthropic/claude-fable-5"}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackBuildsTheObjectsAboveANewEmptyObject(t *testing.T) {
	facts, _ := strictFacts(t, `{"provider":{"openrouter":{"name":"OR"}}}`,
		`{"provider":{"openrouter":{"name":"OR","models":{}}}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.JSONEq(t, `{"provider":{"openrouter":{"models":{}}}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackPatchesAnEmptiedObjectTheFileHoldsEmpty(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"auto":true}}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{}}`)

	require.JSONEq(t, `{"compaction":{}}`, managedContent(t, managedConfigFindings(t, facts)))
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
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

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
	require.Equal(t,
		"the provider custom, an API key for anthropic (secret ANTHROPIC_API_KEY) reaching api.anthropic.com",
		describeConsents([]transfer.Consent{
			{Kind: transfer.ConsentProvider, Provider: "custom"},
			{
				Kind:     transfer.ConsentAPIKey,
				Provider: "anthropic",
				Host:     "api.anthropic.com",
				EnvVar:   "ANTHROPIC_API_KEY",
			},
		}))
}

func TestStrictWriteBackAsksForASingleConsent(t *testing.T) {
	facts, _ := strictFacts(t, `{"model":"openai/gpt-4o"}`, `{"model":"anthropic/claude-fable-5"}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	require.Equal(t, "the session authored .config/opencode/opencode.jsonc; it adds the provider anthropic reaching "+
		"api.anthropic.com", findings[0].Evidence.Summary)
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
	writePerSlugConfig(t, facts.Paths, `{}`)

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
	writePerSlugConfig(t, facts.Paths, `{"username":"`+strings.Repeat("x", readback.MaxHashedBytes-20)+`"}`)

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
		Effect: &configdecode.TransferDocument{Format: configdecode.FormatTOML, Root: newTransferObject()},
	}

	require.Nil(t, facts.wholeEffectWrite(result, nil, nil))
	require.Len(t, ui.WarnCalls, 1)
}
