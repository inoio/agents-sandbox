package analyser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// managedConfigTestPath is the opencode2 config path a default-form candidate
// carries.
const managedConfigTestPath = ".config/opencode/opencode.jsonc"

// writeManagedConfig writes content to rel under home, creating parent
// directories.
func writeManagedConfig(t *testing.T, home, rel, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o750))
	testutil.WriteFile(t, home, rel, content)
}

// strictFacts builds the managed-config facts for the strict write-back: one
// changed candidate, a recorded baseline, and the resolved layer set.
func strictFacts(
	t *testing.T,
	home, baseline string,
	baselineState state.LearnBaselineState,
	dirs []string,
	changed []string,
	static []readback.Credential,
	patterns []keypattern.Pattern,
	logger termio.Logger,
) ManagedConfigFacts {
	t.Helper()
	if changed == nil {
		changed = []string{managedConfigTestPath}
	}
	return ManagedConfigFacts{
		Agent:    "opencode2",
		Home:     home,
		ReadBack: readback.ReadBack{ConfigPaths: changed, Changed: changed, Static: static},
		Patterns: patterns,
		Effect:   newManagedConfigEffect([]byte(baseline), baselineState, managedLayers(dirs, 1)),
		Logger:   logger,
	}
}

// mustPattern compiles a user-authorized path pattern.
func mustPattern(t *testing.T, raw string) keypattern.Pattern {
	t.Helper()
	pattern, err := keypattern.Compile(raw)
	require.NoError(t, err)
	return pattern
}

// TestManagedConfigNamesTheRefusedFileOnce pins that a rejected candidate is
// reported without repeating its path: the warning names the file only through
// readback.Render's own "Did not write back" opening.
func TestManagedConfigNamesTheRefusedFileOnce(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"mystery":true}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	))

	require.Empty(t, findings)
	warnings := strings.Join(logger.WarnCalls, "\n")
	require.Contains(t, warnings, "Did not write back `"+managedConfigTestPath+"`")
	require.Equal(t, 1, strings.Count(warnings, managedConfigTestPath))
}

// TestManagedConfigUsesTheStrictTransfer pins that a policy harness's
// write-back runs the reviewed transfer, not the legacy sanitizer: an
// unreviewed path refuses the candidate even though every value is
// substitutable.
func TestManagedConfigUsesTheStrictTransfer(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"mystery":true}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	))

	require.Empty(t, findings)
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "outside the reviewed transfer policy")
}

// TestManagedConfigConsentFindingIsNeverAcceptedBySaveAll pins that Save all
// cannot grant a provider consent: it is prompted, and a declined consent
// blocks the dependent managed config.
func TestManagedConfigConsentFindingIsNeverAcceptedBySaveAll(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{
  "provider": {"acme": {"options": {"baseURL": "https://api.acme.example/v1"}}}
}`)
	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, nil,
	))
	require.Len(t, findings, 2)
	require.True(t, findings[0].RequiresIndividualConsent)
	require.NotNil(t, findings[1].Writes[0].ManagedConfig)

	ui := decliningUI()
	results := Apply(findings, ApplyOptions{
		Paths: configpaths.Get(), Slug: testSlug, Agent: testManagedConfigAgent,
		UI: ui, Mode: options.ModeRun, AcceptAll: true,
	})
	require.Equal(t, OutcomeDeclined, results[0].Outcome)
	require.Equal(t, OutcomeSkipped, results[1].Outcome)
	assertNoFile(t, filepath.Join(
		configpaths.Get().UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc",
	))
}

// TestManagedConfigNewAuthorizedReferenceNeedsConsent drives a new apiKey
// reference through the analyser: the consent names the declaration's env var
// and the merged endpoint host, and is ordered before the main finding.
func TestManagedConfigNewAuthorizedReferenceNeedsConsent(t *testing.T) {
	home := t.TempDir()
	provider := `{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}}}`
	writeManagedConfig(t, home, managedConfigTestPath,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${ACME_DECLARED_KEY}"}}}}`)
	declaration := readback.Credential{EnvVar: "ACME_DECLARED_KEY", Hosts: []string{"api.acme.example"}}

	findings := ManagedConfigFindings(strictFacts(
		t, home, provider, state.LearnBaselinePresent,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, []readback.Credential{declaration}, nil, nil,
	))

	require.Len(t, findings, 2)
	consent, main := findings[0], findings[1]
	require.True(t, consent.RequiresIndividualConsent)
	require.Contains(t, consent.Evidence.Summary, "ACME_DECLARED_KEY")
	require.Contains(t, consent.Writes[0].Text, "api.acme.example")
	require.NotNil(t, main.Writes[0].ManagedConfig)
	require.Equal(t, []string{"ACME_DECLARED_KEY"}, main.Writes[0].ManagedConfig.RequiresEnvVars)
}

// TestManagedConfigPrunesAHigherLayerKey pins O2: a key the project layer owns
// is not written into the per-slug delta, and the text names the higher layer.
func TestManagedConfigPrunesAHigherLayerKey(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"default_agent":"plan","snapshot":true}`)
	dirs := managedLayerDirs(t,
		map[string]string{},
		map[string]string{},
		map[string]string{"opencode.jsonc": `{"default_agent":"build"}`},
	)

	logger := &termiotest.Mock{}
	findings := ManagedConfigFindings(strictFacts(
		t, home, `{"default_agent":"build"}`, state.LearnBaselinePresent,
		dirs, nil, nil, nil, logger,
	))

	require.Len(t, findings, 1)
	content := string(findings[0].Writes[0].ManagedConfig.Content)
	require.Contains(t, content, "snapshot")
	require.NotContains(t, content, "default_agent")
	require.Contains(t, findings[0].Writes[0].Text, "higher layer")
}

// TestManagedConfigPruneLeavesNoFinding pins that a candidate whose only
// changes belong to a higher layer installs nothing and says why.
func TestManagedConfigPruneLeavesNoFinding(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"default_agent":"plan"}`)
	dirs := managedLayerDirs(t,
		map[string]string{},
		map[string]string{},
		map[string]string{"opencode.jsonc": `{"default_agent":"build"}`},
	)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{"default_agent":"build"}`, state.LearnBaselinePresent,
		dirs, nil, nil, nil, logger,
	))

	require.Empty(t, findings)
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "higher layer")
}

// TestCandidateConsentsKeepOnlyCandidateOwnedPaths pins the consent prune: a
// provider the candidate only targets through a path a higher layer owns, and
// an apiKey binding outside the candidate's delta, must not prompt or gate.
func TestCandidateConsentsKeepOnlyCandidateOwnedPaths(t *testing.T) {
	original, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"model":"acme/fast","provider":{"acme":{"options":{"apiKey":"${ACME_KEY}"}}}}`),
		readback.MaxHashedBytes,
	)
	require.NoError(t, err)
	consents := []readback.Consent{
		{Kind: readback.ConsentProvider, Provider: "acme", Host: "api.acme.example", EnvVar: ""},
		{Kind: readback.ConsentAPIKey, Provider: "acme", Host: "api.acme.example", EnvVar: "ACME_KEY"},
	}
	result := readback.TransferResult{
		Original: original,
		References: []readback.CredentialReference{{
			Path:     []string{"provider", "acme", "options", "apiKey"},
			Provider: "acme",
			EnvVar:   "ACME_KEY",
			Hosts:    []string{"api.acme.example"},
		}},
	}

	require.Empty(t, candidateConsents(consents, [][]string{{"snapshot"}}, result))
}

// TestPruneToCandidateDropsAnOwnedContainerWithoutAnOwnedLeaf pins that a
// candidate which introduces a container but owns no leaf inside it writes
// nothing, rather than an empty object.
func TestPruneToCandidateDropsAnOwnedContainerWithoutAnOwnedLeaf(t *testing.T) {
	document, err := configdecode.ParseTransfer(
		configdecode.FormatJSON, []byte(`{"mcp":{}}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	pruned, kept := pruneToCandidate(document, [][]string{{"mcp"}})

	require.False(t, kept)
	require.Nil(t, pruned)
}

// TestOmitsCandidateLeavesComparesActualLeaves pins the higher-layer note: an
// owned container must not mask a candidate leaf the delta dropped.
func TestOmitsCandidateLeavesComparesActualLeaves(t *testing.T) {
	candidate, err := configdecode.ParseTransfer(
		configdecode.FormatJSON, []byte(`{"a":1,"b":{"c":2}}`), readback.MaxHashedBytes)
	require.NoError(t, err)
	pruned, kept := pruneToCandidate(candidate, [][]string{{"b"}, {"b", "c"}})
	require.True(t, kept)

	require.True(t, omitsCandidateLeaves(candidate, pruned, configdecode.FormatJSON, nil))
}

// TestDependencyNamesFailsClosedOnUnparsableContent pins that a delta which
// cannot be re-parsed yields an error rather than an empty dependency set, so a
// placeholder cannot install without its declaration.
func TestDependencyNamesFailsClosedOnUnparsableContent(t *testing.T) {
	_, err := dependencyNames([]byte(`{"a":`), configdecode.FormatJSON)
	require.Error(t, err)
}

// TestManagedConfigConsentFindingsPrecedeTheMainFinding pins the slice order:
// every consent is returned before the dependent config so Apply records the
// grant first.
func TestManagedConfigConsentFindingsPrecedeTheMainFinding(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{
  "provider": {"acme": {"options": {
    "baseURL": "https://api.acme.example/v1",
    "apiKey": "sk-acme-literal"
  }}}
}`)

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, nil,
	))

	require.Len(t, findings, 3)
	require.True(t, findings[0].RequiresIndividualConsent)
	require.True(t, findings[1].RequiresIndividualConsent)
	require.NotNil(t, findings[2].Writes[0].ManagedConfig)
	require.NotContains(t, string(findings[2].Writes[0].ManagedConfig.Content), "sk-acme-literal")
}

// TestManagedConfigPreexistingReferenceRequiresDeclaration pins that a
// candidate reference to an undeclared secret refuses: the reference form
// authorizes nothing on its own.
func TestManagedConfigPreexistingReferenceRequiresDeclaration(t *testing.T) {
	home := t.TempDir()
	provider := `{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}}}`
	writeManagedConfig(t, home, managedConfigTestPath,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${UNDECLARED_KEY}"}}}}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, provider, state.LearnBaselinePresent,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	))

	require.Empty(t, findings)
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "does not authorize")
}

// TestManagedConfigOmitsInspectNoticeWithoutASeedableSibling pins that a benign
// inspect-only member is not reported as "not written" when there is no sibling
// snippet that would have been written anyway.
func TestManagedConfigOmitsInspectNoticeWithoutASeedableSibling(t *testing.T) {
	home := t.TempDir()
	const configJSON = ".config/opencode/config.json"
	writeManagedConfig(t, home, configJSON, `{"$schema":"https://opencode.ai/config.json"}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		[]string{configJSON}, nil, nil, logger,
	))

	require.Empty(t, findings)
	require.NotContains(t, strings.Join(logger.WarnCalls, "\n"), "inspected only")
}

// TestManagedConfigOmitsInspectNoticeWhenASiblingCandidateIsNotWritten pins that
// the notice reports a real omission: a sibling candidate that refuses leaves no
// sibling write, so the benign inspect-only member is not reported as skipped.
func TestManagedConfigOmitsInspectNoticeWhenASiblingCandidateIsNotWritten(t *testing.T) {
	home := t.TempDir()
	const configJSON = ".config/opencode/config.json"
	writeManagedConfig(t, home, configJSON, `{"$schema":"https://opencode.ai/config.json"}`)
	writeManagedConfig(t, home, managedConfigTestPath, `{"mystery":true}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		[]string{configJSON, managedConfigTestPath}, nil, nil, logger,
	))

	require.Empty(t, findings)
	warnings := strings.Join(logger.WarnCalls, "\n")
	require.Contains(t, warnings, "outside the reviewed transfer policy")
	require.NotContains(t, warnings, "inspected only")
}

// TestManagedConfigRefusesTheUnitForConfigJSONWithAFixedGroup pins the unit
// membership: config.json is inspected, and a fixed group refuses the whole
// unit instead of installing the sibling.
func TestManagedConfigRefusesTheUnitForConfigJSONWithAFixedGroup(t *testing.T) {
	home := t.TempDir()
	const configJSON = ".config/opencode/config.json"
	writeManagedConfig(t, home, configJSON, `{"share":"auto"}`)
	writeManagedConfig(t, home, managedConfigTestPath, `{"snapshot":true}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		[]string{configJSON, managedConfigTestPath}, nil, nil, logger,
	))

	require.Empty(t, findings)
	warnings := strings.Join(logger.WarnCalls, "\n")
	require.Contains(t, warnings, "config.json")
	require.Contains(t, warnings, "part of the merged unit")
}

// TestManagedConfigInspectsABenignConfigJSON pins that a benign inspect-only
// member is reported as not written while the snippet is still analysed.
func TestManagedConfigInspectsABenignConfigJSON(t *testing.T) {
	home := t.TempDir()
	const configJSON = ".config/opencode/config.json"
	writeManagedConfig(t, home, configJSON, `{"$schema":"https://opencode.ai/config.json"}`)
	writeManagedConfig(t, home, managedConfigTestPath, `{"snapshot":true}`)
	logger := &termiotest.Mock{}
	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		[]string{configJSON, managedConfigTestPath}, nil, nil, logger,
	))

	require.Len(t, findings, 1)
	require.Contains(t, string(findings[0].Writes[0].ManagedConfig.Content), "snapshot")
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "inspected only")
}

// unsupportedHarnessFacts builds a no-policy harness write-back over one changed
// config file, its recorded baseline state, and its resolved layer set.
func unsupportedHarnessFacts(
	t *testing.T,
	home, baseline string,
	baselineState state.LearnBaselineState,
	patterns []keypattern.Pattern,
	logger termio.Logger,
) ManagedConfigFacts {
	t.Helper()
	const configPath = ".hermes/config.yaml"
	dir := t.TempDir()
	return ManagedConfigFacts{
		Agent:    "hermes",
		Home:     home,
		ReadBack: readback.ReadBack{ConfigPaths: []string{configPath}, Changed: []string{configPath}},
		Patterns: patterns,
		Effect: newManagedConfigEffect([]byte(baseline), baselineState, reprovision.ManagedConfigLayers{
			ConfigPath:  configPath,
			Pattern:     "config.yaml",
			Layers:      []configmerge.SnippetLayer{{Dir: dir}},
			CandidateAt: 0,
			DropInAt:    -1,
		}),
		Logger: logger,
	}
}

// TestManagedConfigFindingsReportAnUnsupportedHarnessOnce pins the write-back
// report: a harness with no reviewed policy warns once for the agent and installs
// nothing without a declared path; with one, it still warns once and installs the
// authorized path.
func TestManagedConfigFindingsReportAnUnsupportedHarnessOnce(t *testing.T) {
	const configPath = ".hermes/config.yaml"
	const report = "automatic config transfer is not available"

	t.Run("no declared pattern", func(t *testing.T) {
		home := t.TempDir()
		writeManagedConfig(t, home, configPath, "model: demo/model\n")
		logger := &termiotest.Mock{}

		findings := ManagedConfigFindings(unsupportedHarnessFacts(
			t, home, "model: demo/model\n", state.LearnBaselinePresent, nil, logger))

		require.Empty(t, findings)
		require.Equal(t, 1, strings.Count(strings.Join(logger.WarnCalls, "\n"), report),
			"one harness report: %v", logger.WarnCalls)
	})

	t.Run("declared pattern", func(t *testing.T) {
		home := t.TempDir()
		writeManagedConfig(t, home, configPath, "model: demo/model\n")
		logger := &termiotest.Mock{}

		findings := ManagedConfigFindings(unsupportedHarnessFacts(
			t, home, "model: demo/model\n", state.LearnBaselinePresent,
			[]keypattern.Pattern{mustPattern(t, "model")}, logger))

		require.Len(t, findings, 1, "warnings: %v", logger.WarnCalls)
		require.Equal(t, 1, strings.Count(strings.Join(logger.WarnCalls, "\n"), report),
			"one harness report: %v", logger.WarnCalls)
		require.NotNil(t, findings[0].Writes[0].ManagedConfig)
		require.Contains(t, string(findings[0].Writes[0].ManagedConfig.Content), "demo/model")
	})
}

// TestManagedConfigReportsThePathARefusedPatternDidNotAdmit pins the no-policy
// report past the single harness warning: once the user declared a path, a
// refusal for a key that declaration does not cover is reported, so a document
// that also holds authorized keys explains why it still installed nothing.
func TestManagedConfigReportsThePathARefusedPatternDidNotAdmit(t *testing.T) {
	const configPath = ".hermes/config.yaml"
	const content = "model: demo/model\ntheme: dark\n"
	home := t.TempDir()
	writeManagedConfig(t, home, configPath, content)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(unsupportedHarnessFacts(
		t, home, content, state.LearnBaselinePresent,
		[]keypattern.Pattern{mustPattern(t, "model")}, logger))

	require.Empty(t, findings)
	warnings := strings.Join(logger.WarnCalls, "\n")
	require.Contains(t, warnings, "Did not write back `"+configPath+"`")
	require.Contains(t, warnings, "outside the reviewed transfer policy")
	require.NotContains(t, warnings, "dark", "the refusal stays value-free")
}

// TestManagedConfigHarnessReportNeverSuppressesABaselineRefusal pins that the
// no-policy harness report is additive: a missing or unrecordable baseline still
// refuses the write-back and names its own condition.
func TestManagedConfigHarnessReportNeverSuppressesABaselineRefusal(t *testing.T) {
	const configPath = ".hermes/config.yaml"
	cases := []struct {
		name          string
		baselineState state.LearnBaselineState
		wantRefusal   string
	}{
		{
			name:          "missing",
			baselineState: state.LearnBaselineMissing,
			wantRefusal:   "the launch baseline was not recorded",
		},
		{
			name:          "unrecordable",
			baselineState: state.LearnBaselineUnrecordable,
			wantRefusal:   "nothing was recorded because the launch content held a credential",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			writeManagedConfig(t, home, configPath, "model: demo/model\n")
			logger := &termiotest.Mock{}

			findings := ManagedConfigFindings(unsupportedHarnessFacts(
				t, home, "model: demo/model\n", test.baselineState, nil, logger))

			require.Empty(t, findings)
			warnings := strings.Join(logger.WarnCalls, "\n")
			require.Contains(t, warnings, "automatic config transfer is not available")
			require.Contains(t, warnings, test.wantRefusal)
		})
	}
}

// TestManagedConfigFailsClosedWithoutAManagedComparison pins the nil-Effect
// boundary at the finder level: a policy harness with no managed comparison
// warns once and writes nothing, instead of falling back to the retired
// sanitizer path.
func TestManagedConfigFailsClosedWithoutAManagedComparison(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"model":"demo/model"}`)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(ManagedConfigFacts{
		Agent: "opencode2",
		Home:  home,
		ReadBack: readback.ReadBack{
			ConfigPaths: []string{managedConfigTestPath},
			Changed:     []string{managedConfigTestPath},
		},
		Logger: logger,
	})

	require.Empty(t, findings)
	warnings := strings.Join(logger.WarnCalls, "\n")
	require.Contains(t, warnings, "no managed comparison is available")
	require.NotContains(t, warnings, "Did not write back", "no transfer may substitute for the comparison")
}

// TestManagedConfigRefusesAnEnvTableHeaderCredential pins the rule the retired
// sanitizer test covered: an env table's header value is a credential the walk
// cannot classify or replace, so the strict path refuses the candidate.
func TestManagedConfigRefusesAnEnvTableHeaderCredential(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(
		t,
		home,
		managedConfigTestPath,
		`{"mcp": {"otel": {"environment": {"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer abcdefgh12345678"}}}}`,
	)
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	))

	require.Empty(t, findings)
	require.Contains(
		t,
		strings.Join(logger.WarnCalls, "\n"),
		"it holds a credential outside the reviewed transfer policy",
	)
}

// TestManagedConfigAcceptsASeedDeclarationFromTheHostScope pins D6a: a
// reference the seed declared in the per-slug host env.secret.yaml stays
// authorized on the write-back, so the comparison proceeds instead of refusing
// unauthorized-reference.
func TestManagedConfigAcceptsASeedDeclarationFromTheHostScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.UserSlugConfigDir(testSlug), "env.secret.yaml",
		"ACME_KEY:\n  value: secret-value\n  hosts: [api.acme.example]\n")

	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${ACME_KEY}"}}}}`)
	logger := &termiotest.Mock{}

	facts := strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	)
	facts.Paths = paths
	facts.Slug = testSlug
	findings := ManagedConfigFindings(facts)

	require.NotContains(t, strings.Join(logger.WarnCalls, "\n"), "reference")
	require.Len(t, findings, 3)
	require.NotNil(t, findings[2].Writes[0].ManagedConfig)
	require.Equal(t, []string{"ACME_KEY"}, findings[2].Writes[0].ManagedConfig.RequiresEnvVars)
}

// TestManagedConfigRefusesAnUndeclaredReference pins that loading host
// declarations does not authorize a name no scope declares.
func TestManagedConfigRefusesAnUndeclaredReference(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.UserSlugConfigDir(testSlug), "env.secret.yaml",
		"OTHER_KEY:\n  value: other-value\n  hosts: [api.acme.example]\n")

	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${ACME_KEY}"}}}}`)
	logger := &termiotest.Mock{}

	facts := strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	)
	facts.Paths = paths
	facts.Slug = testSlug
	findings := ManagedConfigFindings(facts)

	require.Empty(t, findings)
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "Did not write back")
}

// TestManagedConfigDoesNotAcceptAProjectScopeDeclaration pins that the project
// layer is not an authority a reference declaration may come from.
func TestManagedConfigDoesNotAcceptAProjectScopeDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.ProjectConfigDir(), "env.secret.yaml",
		"ACME_KEY:\n  value: secret-value\n  hosts: [api.acme.example]\n")

	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${ACME_KEY}"}}}}`)
	logger := &termiotest.Mock{}

	facts := strictFacts(
		t, home, `{}`, state.LearnBaselineEmpty,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, nil, logger,
	)
	facts.Paths = paths
	facts.Slug = testSlug
	findings := ManagedConfigFindings(facts)

	require.Empty(t, findings)
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "Did not write back")
}
