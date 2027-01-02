package transfer

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// piWriteBack posts candidate as the session's settings.json against baseline
// and returns the write-back result for the assertions below.
func piWriteBack(t *testing.T, baseline, candidate string) WriteBackResult {
	t.Helper()
	policy, fingerprint := piWriteBackFingerprint(t, map[string]string{piSettingsPath: baseline})
	return WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files: []UnitFile{{Path: piSettingsPath, Content: []byte(candidate)}},
	})
}

// piWriteBackFingerprint is the write-back policy beside the baseline
// fingerprint of the unit members in baseline, in its load order.
func piWriteBackFingerprint(t *testing.T, baseline map[string]string) (WriteBackPolicy, EffectFingerprint) {
	t.Helper()
	policy, ok := WriteBackPolicyFor(piPolicyName)
	require.True(t, ok)
	files := piUnitFiles(t, baseline)
	effect, refusal := UnitEffect(policy, files)
	require.Nil(t, refusal)
	fingerprint, err := FingerprintEffect(policy, effect)
	require.NoError(t, err)
	return policy, fingerprint
}

// piUnitFiles returns one unit file per populated member of content, in the
// write-back policy's load order.
func piUnitFiles(t *testing.T, content map[string]string) []UnitFile {
	t.Helper()
	policy, ok := WriteBackPolicyFor(piPolicyName)
	require.True(t, ok)
	files := make([]UnitFile, 0, len(content))
	for _, member := range policy.UnitFiles() {
		if body, held := content[member]; held {
			files = append(files, UnitFile{Path: member, Content: []byte(body)})
		}
	}
	require.Len(t, files, len(content), "every document belongs to the unit")
	return files
}

// piWriteBackUnit posts candidates for every unit member it holds against the
// baseline, so a multi-member compare runs the way the analyser does.
func piWriteBackUnit(
	t *testing.T, baseline map[string]string, candidates map[string]string,
) WriteBackResult {
	t.Helper()
	policy, fingerprint := piWriteBackFingerprint(t, baseline)
	return WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint, Files: piUnitFiles(t, candidates),
	})
}

// piUnitRefusalTexts renders a write-back refusal for the messages below: its
// file, the location it names, and the reason and meaning, never a value.
func piUnitRefusalTexts(t *testing.T, result WriteBackResult) string {
	t.Helper()
	texts := make([]string, 0, len(result.Refusals))
	for _, refusal := range result.Refusals {
		text := refusal.File + ": " + strings.Join(refusal.Refusal.Location, ".") +
			": " + string(refusal.Refusal.Reason)
		if refusal.Refusal.Meaning != "" {
			text += ": " + refusal.Refusal.Meaning
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "; ")
}

// changedPiPaths names a result's changes as dotted paths, for the Contains
// tests below.
func changedPiPaths(result WriteBackResult) []string {
	names := make([]string, 0, len(result.Changes))
	for _, path := range result.Changes {
		names = append(names, strings.Join(path, "."))
	}
	return names
}

// renderedLocations joins each refusal's location, for the location pins above.
func renderedLocations(result WriteBackResult) []string {
	locations := make([]string, 0, len(result.Refusals))
	for _, refusal := range result.Refusals {
		locations = append(locations, strings.Join(refusal.Refusal.Location, "."))
	}
	return locations
}

// selectableUnreviewedLines are the offered lines of the settings the session
// changed that agents-sandbox has not reviewed.
func selectableUnreviewedLines(result WriteBackResult) []ImportSetting {
	var offered []ImportSetting
	for _, setting := range result.Settings {
		if setting.Unreviewed && setting.Selectable {
			offered = append(offered, setting)
		}
	}
	return offered
}

func TestPiWriteBackSavesAReviewedSettingsChange(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
		changes             [][]string
	}{
		"added preference": {
			baseline: `{"quietStartup":true}`, candidate: `{"quietStartup":true,"theme":"light"}`,
			changes: [][]string{{"theme"}},
		},
		"changed preference": {
			baseline: `{"theme":"dark"}`, candidate: `{"theme":"light"}`,
			changes: [][]string{{"theme"}},
		},
		"changed preference inside one table": {
			baseline: `{"compaction":{"enabled":false}}`, candidate: `{"compaction":{"enabled":true}}`,
			changes: [][]string{{"compaction", "enabled"}},
		},
		"added restriction": {
			baseline:  `{"theme":"light"}`,
			candidate: `{"theme":"light","images":{"blockImages":true},"defaultTools":["-powershell"]}`,
			changes:   [][]string{{"images", "blockImages"}, {"defaultTools"}},
		},
		"unchanged settings change nothing": {
			baseline: `{"quietStartup":true,"theme":"dark"}`, candidate: `{"quietStartup":true,"theme":"dark"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piWriteBack(t, test.baseline, test.candidate)
			require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
			if diff := cmp.Diff(test.changes, result.Changes); diff != "" {
				t.Errorf("changes (-want +got):\n%s", diff)
			}
			require.Empty(t, result.ConsentsFor(result.Changes))
		})
	}
}

// TestPiWriteBackSavesASelectorChangeBesideItsProvider pins that a selector
// changed to a provider whose entry the baseline holds saves itself, while one
// the baseline lacks needs its own consent.
func TestPiWriteBackSavesASelectorChangeBesideItsProvider(t *testing.T) {
	t.Parallel()
	const settings = `{"defaultProvider":"stub","defaultModel":"stub/stub"}`
	const models = `{"providers":{"stub":{"name":"The stub","baseUrl":"https://stub.example.net/v1",` +
		`"apiKey":"ollama"},"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme-key"}}}`
	baseline := map[string]string{piSettingsPath: settings, piModelsPath: models}
	candidate := map[string]string{
		piSettingsPath: `{"defaultProvider":"acme","defaultModel":"acme/model"}`,
		piModelsPath:   models,
	}

	result := piWriteBackUnit(t, baseline, candidate)

	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Equal(t, [][]string{{"defaultProvider"}, {"defaultModel"}}, result.Changes)
	require.Empty(t, result.ConsentsFor(result.Changes), "no provider the baseline holds asks again")
}

// TestPiWriteBackAsksAboutASelectorToAProviderTheBaselineLacks pins decision 9's
// ask list: a selector whose provider entry the baseline holds none of enters
// the save behind its own consent, beside the provider entry the session's
// models.json introduces; a selector to a provider pi's own entry the baseline
// holds saves itself.
func TestPiWriteBackAsksAboutASelectorToAProviderTheBaselineLacks(t *testing.T) {
	t.Parallel()
	const settings = `{"defaultProvider":"stub","defaultModel":"stub/stub"}`
	const models = `{"providers":{"stub":{"name":"The stub","baseUrl":"https://stub.example.net/v1",` +
		`"apiKey":"ollama"}}}`
	const introduced = `{"providers":{"stub":{"name":"The stub","baseUrl":"https://stub.example.net/v1",` +
		`"apiKey":"ollama"},"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
		`"apiKey":"sk-acme-key"}}}`

	t.Run("defaultProvider beside its new entry", func(t *testing.T) {
		t.Parallel()
		policy, fingerprint := piWriteBackFingerprint(
			t,
			map[string]string{piSettingsPath: settings, piModelsPath: models},
		)
		result := WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint,
			Files: []UnitFile{
				{Path: piSettingsPath, Content: []byte(`{"defaultProvider":"acme"}`)},
				{Path: piModelsPath, Content: []byte(introduced)},
			},
		})
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Equal(t, []Consent{{Kind: ConsentProvider, Provider: "acme"}},
			result.ConsentsFor([][]string{{"defaultProvider"}}))
	})
	t.Run("defaultModel of the introduced provider, unqualified and beside its new entry", func(t *testing.T) {
		t.Parallel()
		policy, fingerprint := piWriteBackFingerprint(
			t,
			map[string]string{piSettingsPath: settings, piModelsPath: models},
		)
		result := WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint,
			Files: []UnitFile{
				{Path: piSettingsPath, Content: []byte(`{"defaultModel":"acme/model"}`)},
				{Path: piModelsPath, Content: []byte(introduced)},
			},
		})
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		// Without a sibling defaultProvider pi pairs the value with its own
		// leading segment, which the entry the session introduces.
		require.Equal(t, []Consent{{Kind: ConsentProvider, Provider: "acme"}},
			result.ConsentsFor([][]string{{"defaultModel"}}),
			"the qualified id introduces a provider the baseline lacks")
		require.Contains(t, changedPiPaths(result), "defaultModel")
	})
	t.Run("defaultModel without a sibling alongside its new entry", func(t *testing.T) {
		t.Parallel()
		policy, fingerprint := piWriteBackFingerprint(
			t,
			map[string]string{piSettingsPath: settings, piModelsPath: models},
		)
		result := WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint,
			Files: []UnitFile{
				{Path: piSettingsPath, Content: []byte(`{"defaultProvider":"acme","defaultModel":"acme/model"}`)},
				{Path: piModelsPath, Content: []byte(introduced)},
			},
		})
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Equal(t, []Consent{{Kind: ConsentProvider, Provider: "acme"}},
			result.ConsentsFor([][]string{{"defaultProvider"}}),
			"one consent covers the introduced provider and its target together",
		)
	})
	t.Run("an enabled model of the introduced provider beside its new entry", func(t *testing.T) {
		t.Parallel()
		policy, fingerprint := piWriteBackFingerprint(
			t,
			map[string]string{piSettingsPath: settings, piModelsPath: models},
		)
		result := WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint,
			Files: []UnitFile{
				{Path: piSettingsPath, Content: []byte(`{"enabledModels":["stub/stub","acme/model"]}`)},
				{Path: piModelsPath, Content: []byte(introduced)},
			},
		})
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Equal(t, []Consent{{Kind: ConsentProvider, Provider: "acme"}},
			result.ConsentsFor([][]string{{"enabledModels"}}))
	})
	t.Run("a thinking-level key of the introduced provider beside its new entry", func(t *testing.T) {
		t.Parallel()
		policy, fingerprint := piWriteBackFingerprint(
			t,
			map[string]string{piSettingsPath: settings, piModelsPath: models},
		)
		result := WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint,
			Files: []UnitFile{
				{Path: piSettingsPath, Content: []byte(`{"modelThinkingLevels":{"acme/model":"low"}}`)},
				{Path: piModelsPath, Content: []byte(introduced)},
			},
		})
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Equal(t, []Consent{{Kind: ConsentProvider, Provider: "acme"}},
			result.ConsentsFor([][]string{{"modelThinkingLevels", "acme/model"}}))
	})
}

// TestPiWriteBackNamesAnUnreviewedThinkingKeyBesideSavedSettings pins that a
// thinking-level key whose provider pi's own unit does not declare is pi's own
// unreviewed value the save leaves out and names, offered as one asked line.
func TestPiWriteBackNamesAnUnreviewedThinkingKeyBesideSavedSettings(t *testing.T) {
	t.Parallel()
	result := piWriteBack(t, `{}`, `{"modelThinkingLevels":{"acme/model":"low"}}`)
	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Empty(t, result.Changes)
	require.Equal(t, []string{"modelThinkingLevels.<key 1>"}, result.LeftOut,
		"a model key nobody reviewed is named, never its key")
	// The key is a candidate-controlled model id whose spelling the save
	// cannot show, so the setting is offered nowhere and named instead.
	require.Empty(t, selectableUnreviewedLines(result), "the key's value is pi's own, not offered")
}

// TestPiWriteBackRefusesAProjectTrustWordPiReadsDifferently pins that a trust
// word nobody reviewed beside the baseline value refuses the save: pi reads an
// unknown word as its default, ask, so the word would move what pi trusts a
// project directory for out of the row's value, while pi's own words and the
// baseline's own value keep their treatment.
func TestPiWriteBackRefusesAProjectTrustWordPiReadsDifferently(t *testing.T) {
	t.Parallel()
	t.Run("a word beside a baseline value the import installed", func(t *testing.T) {
		t.Parallel()
		result := piWriteBack(t, `{"defaultProjectTrust":"never"}`, `{"defaultProjectTrust":"yolo"}`)
		require.NotEmpty(t, result.Refusals, "the unknown word refuses the save")
		require.Equal(t, ReasonValueOutsideDomain, result.Refusals[0].Refusal.Reason, piUnitRefusalTexts(t, result))
		require.Equal(t, "pi reads an unknown project-trust word as ask", result.Refusals[0].Refusal.Meaning)
		require.Contains(t, renderedLocations(result), "defaultProjectTrust", piUnitRefusalTexts(t, result))
		require.Empty(t, result.Changes)
		require.Nil(t, result.Effect)
	})
	t.Run("a word where the baseline holds none", func(t *testing.T) {
		t.Parallel()
		result := piWriteBack(t, `{}`, `{"defaultProjectTrust":"yolo"}`)
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Empty(t, result.Changes)
		require.Equal(t, [][]string{{"defaultProjectTrust"}}, result.Unreviewed)
		settings := selectableUnreviewedLines(result)
		require.Len(t, settings, 1)
		require.True(t, settings[0].Asked, "pi's off-list word starts under Leave out, and Save all never takes it")
	})
	t.Run("pi's own off-list value unchanged beside its baseline", func(t *testing.T) {
		t.Parallel()
		result := piWriteBack(t, `{"defaultProjectTrust":"yolo"}`, `{"defaultProjectTrust":"yolo"}`)
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Empty(t, result.Changes)
		require.Empty(t, result.LeftOut)
	})
}

// TestPiWriteBackRefusesAProviderOrServerTableTheSessionPutInSettings pins
// that providers and mcpServers inside settings.json, tables pi reads from its
// provider and MCP files alone, refuse the save when they differ from the
// baseline, instead of being walked out of the merged document: a table the
// save walks over would also keep the changed key and header checks of
// models.json and mcp.json from deciding their own rows.
func TestPiWriteBackRefusesAProviderOrServerTableTheSessionPutInSettings(t *testing.T) {
	t.Parallel()
	const provider = `"providers":{` +
		`"stub":{"name":"The stub","baseUrl":"https://stub.example.net/v1","apiKey":"sk-virtually-a-key"}}`
	const server = `"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.net/mcp",` +
		`"headers":{"Authorization":"Bearer vm-hands-me-a-token"}}}`

	t.Run("both tables refuse the save beside a reviewed change", func(t *testing.T) {
		t.Parallel()
		result := piWriteBack(t, `{"theme":"dark"}`, `{"theme":"light",`+provider+`,`+server+`}`)
		require.Len(t, result.Refusals, 2, piUnitRefusalTexts(t, result))
		for _, refusal := range result.Refusals {
			require.Equal(t, ReasonWriteBackChanged, refusal.Refusal.Reason, piUnitRefusalTexts(t, result))
			require.Equal(t, piSettingsPath, refusal.File)
		}
		require.ElementsMatch(t, []string{"mcpServers", "providers"}, renderedLocations(result),
			piUnitRefusalTexts(t, result))
		require.Empty(t, result.Changes)
		require.Nil(t, result.Effect)
	})
	t.Run("even an empty table refuses when it differs from the baseline", func(t *testing.T) {
		t.Parallel()
		result := piWriteBack(t, `{"theme":"dark"}`, `{"theme":"light","providers":{}}`)
		require.NotEmpty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Equal(t, ReasonWriteBackChanged, result.Refusals[0].Refusal.Reason, piUnitRefusalTexts(t, result))
		require.Contains(t, renderedLocations(result), "providers", piUnitRefusalTexts(t, result))
		require.Empty(t, result.Changes)
		require.Nil(t, result.Effect)
	})
	t.Run("an empty table beside the provider file still leaves the key check to refuse", func(t *testing.T) {
		t.Parallel()
		// The baseline holds the provider entry in its provider file, and the
		// session writes the empty table into settings.json: the table differs
		// from the baseline's merge, so the save refuses and the changed key
		// never travels silently.
		policy, fingerprint := piWriteBackFingerprint(t, map[string]string{
			piSettingsPath: `{"theme":"dark"}`,
			piModelsPath:   `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme"}}}`,
		})
		result := WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint,
			Files: piUnitFiles(t, map[string]string{
				piSettingsPath: `{"theme":"light","providers":{}}`,
				piModelsPath:   `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme-2"}}}`,
			}),
		})
		require.NotEmpty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Contains(t, renderedLocations(result), "providers", piUnitRefusalTexts(t, result))
		require.Empty(t, result.Changes)
		require.Nil(t, result.Effect)
	})
}

// TestPiWriteBackKeepsATableTheBaselineHoldsBesideSettings pins that a providers
// table settings.json already carries as the baseline does keeps its walk's
// decisions, so a session's other settings beside it save unchanged.
func TestPiWriteBackKeepsATableTheBaselineHoldsBesideSettings(t *testing.T) {
	t.Parallel()
	result := piWriteBack(t,
		`{"theme":"dark","providers":{"stub":{"name":"The stub","baseUrl":"https://stub.example.net/v1"}}}`,
		`{"theme":"light","providers":{"stub":{"name":"The stub","baseUrl":"https://stub.example.net/v1"}}}`)
	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Equal(t, [][]string{{"theme"}}, result.Changes)
	require.Empty(t, result.LeftOut, "the table the baseline holds equals the session's")
}

// TestPiWriteBackOffersAListPiMatchesWiderThanOneProvider pins that an
// unqualified enabledModels entry pi matches against every provider it has
// leaves the list as one asked unreviewed change, saved by choice and never by
// Save all.
func TestPiWriteBackOffersAListPiMatchesWiderThanOneProvider(t *testing.T) {
	t.Parallel()
	result := piWriteBack(t, `{"enabledModels":["stub/stub"]}`, `{"enabledModels":["stub/stub","stub"]}`)
	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Empty(t, result.Changes)
	require.Equal(t, [][]string{{"enabledModels"}}, result.Unreviewed)
	settings := selectableUnreviewedLines(result)
	require.Len(t, settings, 1)
	require.True(t, settings[0].Unreviewed)
	require.True(t, settings[0].Asked, "the list starts under Leave out, and Save all never takes it")
}

// TestPiWriteBackRefusesRemovingARestrictionOrWideningTrust pins decision 9's
// refuse list: a restriction the session drops and a trust or analytics widening
// refuse the save, so a change that loosens what the import narrowed never
// saves a reviewed setting beside it.
func TestPiWriteBackRefusesRemovingARestrictionOrWideningTrust(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
		location            string
	}{
		"removed image blocking": {
			baseline:  `{"images":{"blockImages":true}}`,
			candidate: `{"theme":"light"}`,
		},
		"widened trust": {
			baseline:  `{"defaultProjectTrust":"ask"}`,
			candidate: `{"defaultProjectTrust":"always"}`,
			location:  "defaultProjectTrust",
		},
		"widened analytics": {
			baseline:  `{"enableAnalytics":false}`,
			candidate: `{"enableAnalytics":true}`,
			location:  "enableAnalytics",
		},
		"widened trust beside an added restriction": {
			baseline:  `{}`,
			candidate: `{"defaultProjectTrust":"always","defaultTools":["-bash"]}`,
			location:  "defaultProjectTrust",
		},
		"a dropped tools entry": {
			baseline:  `{"defaultTools":["read","-powershell"]}`,
			candidate: `{"defaultTools":["read"]}`,
			location:  "defaultTools",
		},
		"a dropped narrowing of the starting set": {
			baseline:  `{"defaultTools":["read","bash"]}`,
			candidate: `{"defaultTools":["read"]}`,
			location:  "defaultTools",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piWriteBack(t, test.baseline, test.candidate)
			require.NotEmpty(t, result.Refusals, "the change refuses the save")
			require.Equal(t, ReasonWriteBackChanged, result.Refusals[0].Refusal.Reason, piUnitRefusalTexts(t, result))
			if test.location != "" {
				require.Contains(t, renderedLocations(result), test.location, piUnitRefusalTexts(t, result))
			}
			require.Empty(t, result.Changes)
			require.Nil(t, result.Effect)
		})
	}
}

// TestPiWriteBackAsksAboutAToolActivationAndAnImageLoosening pins that a tools
// change which does not spell the baseline's list asks as one consent: a plain
// or +name list entry the baseline lacks, whether it replaces the narrow set the
// import installed or widens what pi runs, and a reordering pi's fold answers
// differently, as ["+bash","-bash"] re-spelled to ["-bash","+bash"], and removals
// appended beside the baseline's empty list, pi's empty start, which re-ground pi
// to its default. A change that has only removals to give, and the image-blocking
// switch, ask or save per their rows.
func TestPiWriteBackAsksAboutAToolActivationAndAnImageLoosening(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
	}{
		"a tool activation the set the import narrowed gains": {
			baseline: `{"defaultTools":["read"]}`, candidate: `{"defaultTools":["read","+codemode"]}`,
		},
		"activating both tools at once": {
			baseline: `{"defaultTools":["read"]}`, candidate: `{"defaultTools":["read","codemode","tool_search"]}`,
		},
		"a plain list the import narrowed, widened by the entries it replaces": {
			baseline: `{"defaultTools":["read"]}`, candidate: `{"defaultTools":["read","bash","edit","write"]}`,
		},
		"a plain list where the baseline holds none": {
			baseline: `{}`, candidate: `{"defaultTools":["bash","write"]}`,
		},
		"a plain list where the baseline holds the empty list": {
			baseline: `{"defaultTools":[]}`, candidate: `{"defaultTools":["bash","write"]}`,
		},
		"a removal beside the baseline's empty list, which pi resolves as its own default": {
			baseline: `{"defaultTools":[]}`, candidate: `{"defaultTools":["-nothing"]}`,
		},
		"a removal of pi's own tool beside the baseline's empty list": {
			baseline: `{"defaultTools":[]}`, candidate: `{"defaultTools":["-bash"]}`,
		},
		"a reordered +name and -name pair the baseline narrowed with": {
			baseline: `{"defaultTools":["+bash","-bash"]}`, candidate: `{"defaultTools":["-bash","+bash"]}`,
		},
		"a +name in a list the baseline holds none of": {
			baseline: `{}`, candidate: `{"defaultTools":["+grep"]}`,
		},
		"a plain list narrowing the starting set where the baseline holds none": {
			baseline: `{}`, candidate: `{"defaultTools":["read","bash","-powershell"]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piWriteBack(t, test.baseline, test.candidate)
			require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
			require.Equal(t, []Consent{{Kind: ConsentSecurity, Integration: "defaultTools"}},
				result.ConsentsFor(result.Changes), test.candidate)
			require.Contains(t, changedPiPaths(result), "defaultTools")
		})
	}
	t.Run("image blocking switched off", func(t *testing.T) {
		t.Parallel()
		result := piWriteBack(t, `{"images":{"blockImages":true}}`, `{"images":{"blockImages":false}}`)
		require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
		require.Equal(t, []Consent{{Kind: ConsentSecurity, Integration: "images.blockImages"}},
			result.ConsentsFor(result.Changes))
		require.Contains(t, changedPiPaths(result), "images.blockImages")
	})
	t.Run("a change that holds only removals saves itself", func(t *testing.T) {
		t.Parallel()
		for name, test := range map[string]struct {
			baseline, candidate string
		}{
			"a narrowing of the set the import installed": {
				baseline: `{"defaultTools":["read","bash"]}`, candidate: `{"defaultTools":["read","bash","-grep"]}`,
			},
			"a removal where the baseline holds none": {
				baseline: `{}`, candidate: `{"defaultTools":["-grep"]}`,
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				result := piWriteBack(t, test.baseline, test.candidate)
				require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
				require.Empty(t, result.Consents, "a change that removes tools only narrows")
			})
		}
	})
}

// TestPiWriteBackLeavesTheSettingsItCannotSaveOutBesideSavedSettings pins that
// the packages, proxy, legacy-key and shell settings pi refuses on import are
// named and left out on save, never written, and block no reviewed setting.
func TestPiWriteBackLeavesTheSettingsItCannotSaveOutBesideSavedSettings(t *testing.T) {
	t.Parallel()
	result := piWriteBack(t, `{"theme":"dark"}`,
		`{"theme":"light","packages":["npm:@example/tools@1.0.0"],"httpProxy":"http://proxy.example:8080",`+
			`"apiKeys":{"stub":"sk-legacy"},"sessionDir":"/host/sessions","shellPath":"/bin/zsh"}`)
	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Equal(t, [][]string{{"theme"}}, result.Changes)
	require.ElementsMatch(t, []string{
		"httpProxy", "packages", "apiKeys", "sessionDir", "shellPath",
	}, result.LeftOut)
	require.Empty(t, selectableUnreviewedLines(result), "a fixed-out change is named, never offered")
	for _, value := range []string{"proxy.example", "@example", "sk-legacy"} {
		require.NotContains(t, result.LeftOut, value, "a left-out setting is named, never its value")
	}
}

// TestPiWriteBackOffersAnUnknownSettingAsItsOwnLine pins that a session change
// at a setting agents-sandbox has not reviewed stays out of the candidate and
// is offered as one asked line, never part of Changes and never taken by Save
// all.
func TestPiWriteBackOffersAnUnknownSettingAsItsOwnLine(t *testing.T) {
	t.Parallel()
	result := piWriteBack(t, `{"quietStartup":true}`,
		`{"quietStartup":true,"theme":"light","experimentalFlags":["share-prompt"]}`)
	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Equal(t, [][]string{{"theme"}}, result.Changes)
	require.Equal(t, [][]string{{"experimentalFlags"}}, result.Unreviewed)
	settings := selectableUnreviewedLines(result)
	require.Len(t, settings, 1)
	require.True(t, settings[0].Unreviewed, "the line says the agent wrote it")
	require.True(t, settings[0].Asked, "an unreviewed line starts under Leave out, and Save all never takes it")
	require.Equal(t, [][]string{{"experimentalFlags"}}, settings[0].Paths)
}

// TestPiWriteBackDropsPiStateBesideTheCandidate pins that what pi records about
// its own use is neither change nor refusal: the baseline and the candidate
// hold one idea of pi's bookkeeping, so a state-only rewrite of the merged
// file writes nothing.
func TestPiWriteBackDropsPiStateBesideTheCandidate(t *testing.T) {
	t.Parallel()
	baseline := `{"lastChangelogVersion":"1.12.0","theme":"dark","quietStartup":true}`
	candidate := `{"lastChangelogVersion":"1.12.1","theme":"dark","quietStartup":true,` +
		`"radiusIntroShown":true,"deviceId":"d","trackingId":"t",` +
		`"extensionChangelogVersions":{"codemode":"1.12.0"},` +
		`"$schema":"https://pi.dev/schemas/settings.schema.json"}`

	result := piWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Empty(t, result.Changes, "pi's own state is not a change")
	require.Empty(t, result.Settings)
}

// TestPiWriteBackHoldsAnExistingProviderFixed pins that a changed compared value
// of an entry the baseline holds refuses the save, and that an unchanged one
// writes nothing: pi's own fields save no credential a session changed. The
// provider and MCP entries write pi's provider and MCP files, so their changes
// walk beside the managed settings.json there and refuse at the row.
func TestPiWriteBackHoldsAnExistingProviderFixed(t *testing.T) {
	t.Parallel()
	const settings = `{"theme":"dark"}`
	for name, test := range map[string]struct {
		file                string
		baseline, candidate string
		location            string
	}{
		"changed provider endpoint": {
			file:      piModelsPath,
			baseline:  `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1"}}}`,
			candidate: `{"providers":{"acme":{"baseUrl":"https://api.example.net/v1"}}}`,
			location:  "providers.acme.baseUrl",
		},
		"changed provider key": {
			file:      piModelsPath,
			baseline:  `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme-key"}}}`,
			candidate: `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme-new"}}}`,
			location:  "providers.acme.apiKey",
		},
		"changed provider header": {
			file: piModelsPath,
			baseline: `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1",` +
				`"headers":{"Authorization":"Bearer one"}}}}`,
			candidate: `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1",` +
				`"headers":{"Authorization":"Bearer two"}}}}`,
			location: "providers.acme.headers.Authorization",
		},
		"changed server endpoint": {
			file:      piMCPPath,
			baseline:  `{"mcpServers":{"docs":{"url":"https://mcp.example.net/mcp"}}}`,
			candidate: `{"mcpServers":{"docs":{"url":"https://mcp.example.net/other"}}}`,
			location:  "mcpServers.docs.url",
		},
		"changed server header": {
			file: piMCPPath,
			baseline: `{"mcpServers":{"docs":{"url":"https://mcp.example.net/mcp",` +
				`"headers":{"Authorization":"Bearer one"}}}}`,
			candidate: `{"mcpServers":{"docs":{"url":"https://mcp.example.net/mcp",` +
				`"headers":{"Authorization":"Bearer two"}}}}`,
			location: "mcpServers.docs.headers.Authorization",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			policy, fingerprint := piWriteBackFingerprint(t, map[string]string{
				piSettingsPath: settings, test.file: test.baseline,
			})
			result := WriteBack(WriteBackRequest{Policy: policy, Baseline: fingerprint, Files: piUnitFiles(t,
				map[string]string{piSettingsPath: `{"theme":"light"}`, test.file: test.candidate})})
			require.NotEmpty(t, result.Refusals, "the changed compared value refuses the save")
			require.Equal(t, ReasonWriteBackChanged, result.Refusals[0].Refusal.Reason, piUnitRefusalTexts(t, result))
			require.Contains(t, renderedLocations(result), test.location, piUnitRefusalTexts(t, result))
			require.Empty(t, result.Changes)
			require.Nil(t, result.Effect)
		})
	}
}

// TestPiWriteBackSavesANewProviderUnderItsConsent pins that a provider entry
// the baseline holds none of enters the save behind the provider consent and
// that its key becomes the secret of the name it derives, scoped to its
// endpoint host; a save that excludes the part stores no key and no change.
func TestPiWriteBackSavesANewProviderUnderItsConsent(t *testing.T) {
	t.Parallel()
	policy, fingerprint := piWriteBackFingerprint(t, map[string]string{piSettingsPath: `{"theme":"dark"}`})
	const models = `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
		`"apiKey":"sk-acme-new-key"}}}`

	result := WriteBack(WriteBackRequest{Policy: policy, Baseline: fingerprint, Files: []UnitFile{
		{Path: piSettingsPath, Content: []byte(`{"theme":"light"}`)},
		{Path: piModelsPath, Content: []byte(models)},
	}})

	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.ElementsMatch(t, []Consent{
		{Kind: ConsentProvider, Provider: "acme"},
		{Kind: ConsentAPIKey, Provider: "acme", Host: "llm.example.net", EnvVar: "ACME_API_KEY"},
	}, result.ConsentsFor([][]string{{"providers", "acme"}}))
	require.Contains(t, changedPiPaths(result), "providers.acme.apiKey")
	require.Len(t, result.Credentials, 1)
	require.Equal(t, readback.Credential{
		Source: piModelsPath, Provider: "acme",
		Path: []string{"providers", "acme", "apiKey"}, EnvVar: "ACME_API_KEY",
		Hosts: []string{"llm.example.net"}, Value: "sk-acme-new-key",
	}, result.Credentials[0])

	none := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files: []UnitFile{
			{Path: piSettingsPath, Content: []byte(`{"theme":"light"}`)},
			{Path: piModelsPath, Content: []byte(models)},
		},
		SelectedParts: &WriteBackSelection{},
	})
	require.Empty(t, none.Refusals, piUnitRefusalTexts(t, none))
	require.Empty(t, none.Changes, "the empty selection writes nothing of the part")
	require.Empty(t, none.WrittenCredentials(none.Changes), "a change left out stores no key")
}

// TestPiWriteBackWalksTheUnitWithAllThreeFiles pins the unit contract: the
// write-back walks settings.json, models.json and mcp.json together, one
// baseline over their merge, so the uncompared changes of the provider and MCP
// files walk beside a settings change and the changed compared values refuse
// at their rows.
func TestPiWriteBackWalksTheUnitWithAllThreeFiles(t *testing.T) {
	t.Parallel()
	const settings = `{"theme":"dark"}`
	const models = `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
		`"apiKey":"sk-acme-journeys"}}}`
	const servers = `{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.net/mcp","enabled":false}}}`
	policy, fingerprint := piWriteBackFingerprint(t, map[string]string{
		piSettingsPath: settings, piModelsPath: models, piMCPPath: servers,
	})

	// A changed key refuses the whole save; the settings change beside it
	// saves nothing.
	refused := WriteBack(WriteBackRequest{Policy: policy, Baseline: fingerprint, Files: []UnitFile{
		{Path: piSettingsPath, Content: []byte(`{"theme":"light"}`)},
		{Path: piModelsPath, Content: []byte(`{"providers":{"acme":{"name":"Acme",` +
			`"baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme-2"}}}`)},
		{Path: piMCPPath, Content: []byte(servers)},
	}})
	require.NotEmpty(t, refused.Refusals, "a changed key refuses the whole save")
	require.Equal(t, ReasonWriteBackChanged, refused.Refusals[0].Refusal.Reason)
	require.Empty(t, refused.Changes)

	// Uncompared field changes beside a settings change walk, so the save
	// names them and leaves them out of the per-slug settings.
	saves := WriteBack(WriteBackRequest{Policy: policy, Baseline: fingerprint, Files: []UnitFile{
		{Path: piSettingsPath, Content: []byte(`{"theme":"light"}`)},
		{Path: piModelsPath, Content: []byte(`{"providers":{"acme":{"name":"Acme2",` +
			`"baseUrl":"https://llm.example.net/v1","apiKey":"sk-acme-journeys"}}}`)},
		{Path: piMCPPath, Content: []byte(`{"mcpServers":{"docs":{"type":"http",` +
			`"url":"https://mcp.example.net/mcp","enabled":true}}}`)},
	}})
	require.Empty(t, saves.Refusals, piUnitRefusalTexts(t, saves))
	require.Contains(t, changedPiPaths(saves), "providers.acme.name")
	require.Contains(t, changedPiPaths(saves), "mcpServers.docs.enabled")
	require.Contains(t, changedPiPaths(saves), "theme")
}

// TestPiWriteBackAsksAboutAHeaderCredentialOfAnExistingEntry pins the consent
// a session-added credential header needs: the save introduces a secret of the
// name pi's own derivation gives the (owner, header) pair, for the entry's
// endpoint host, so the ask names which host the token reaches.
func TestPiWriteBackAsksAboutAHeaderCredentialOfAnExistingEntry(t *testing.T) {
	t.Parallel()
	const endpoint = `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1"}}}`
	const withHeader = `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1",` +
		`"headers":{"Authorization":"Bearer two"}}}}`

	result := piWriteBackUnit(t,
		map[string]string{piModelsPath: endpoint},
		map[string]string{piModelsPath: withHeader})

	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	consents := result.ConsentsFor([][]string{{"providers", "acme", "headers", "Authorization"}})
	require.Len(t, consents, 1)
	require.Equal(t, ConsentAPIKey, consents[0].Kind)
	require.Equal(t, "acme", consents[0].Provider)
	require.Equal(t, "llm.example.net", consents[0].Host)
	require.True(t, strings.HasPrefix(consents[0].EnvVar, "ACME_"), "the name is pi's own derivation")
	require.Contains(t, changedPiPaths(result), "providers.acme.headers.Authorization")
}

// TestPiWriteBackRefusesADeletedMemberTheBaselineHolds pins that the session
// deleting a member whose compared values the baseline holds refuses the save,
// and that the looked-and-changed member beside it walks like the per-file
// report needs.
func TestPiWriteBackRefusesADeletedMemberTheBaselineHolds(t *testing.T) {
	t.Parallel()
	const settings = `{"theme":"dark"}`
	const models = `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
		`"apiKey":"sk-acme-key"}}}`
	policy, fingerprint := piWriteBackFingerprint(t, map[string]string{
		piSettingsPath: settings, piModelsPath: models,
	})

	result := WriteBack(WriteBackRequest{Policy: policy, Baseline: fingerprint, Files: []UnitFile{
		{Path: piSettingsPath, Content: []byte(`{"theme":"light"}`)},
	}})

	require.NotEmpty(t, result.Refusals, "the deleted member's compared values are missing")
	require.Equal(t, ReasonWriteBackChanged, result.Refusals[0].Refusal.Reason)
	require.Empty(t, result.Changes)
}

// TestPiWriteBackAsksAboutANewMCPServerBesideSavedSettings pins the consent a
// new remote MCP server entry needs: the save introduces the server, so it asks
// about the endpoint it reaches, while the unchanged server's uncompared change
// beside it is a change of its file.
func TestPiWriteBackAsksAboutANewMCPServerBesideSavedSettings(t *testing.T) {
	t.Parallel()
	const servers = `{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.net/mcp",` +
		`"enabled":false}}}`
	const changed = `{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.net/mcp",` +
		`"enabled":true},"new":{"type":"http","url":"https://mcp-new.example.net/mcp"}}}`

	result := piWriteBackUnit(t, map[string]string{piMCPPath: servers}, map[string]string{piMCPPath: changed})

	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Equal(t, []Consent{
		{Kind: ConsentMCP, Integration: "https://mcp-new.example.net/mcp"},
	}, result.ConsentsFor([][]string{{"mcpServers", "new"}}))
	require.Contains(t, changedPiPaths(result), "mcpServers.docs.enabled")
	require.Contains(t, changedPiPaths(result), "mcpServers.new")

	// A declined save that excludes the server saves none of its changes.
	policy, fingerprint := piWriteBackFingerprint(t, map[string]string{piMCPPath: servers})
	none := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files:         piUnitFiles(t, map[string]string{piMCPPath: changed}),
		SelectedParts: &WriteBackSelection{},
	})
	require.Empty(t, none.Refusals, piUnitRefusalTexts(t, none))
	require.Empty(t, none.Changes)
}

// TestPiWriteBackLeavesTheFieldsPiRemovesAndAHostPathOut pins decision 9's
// never-saved rows inside the walk: the fields pi composes or routes around
// and a host skill path are left out of the candidate and named, and the
// settings pi can save beside them.
func TestPiWriteBackLeavesTheFieldsPiRemovesAndAHostPathOut(t *testing.T) {
	t.Parallel()
	result := piWriteBackUnit(t, map[string]string{piSettingsPath: `{"theme":"dark"}`}, map[string]string{
		piSettingsPath: `{"theme":"light","skills":["/host/skills"]}`,
		piModelsPath: `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
			`"apiKey":"sk-acme-key","compat":{"imageInput":"images"}}}}`,
	})
	require.Empty(t, result.Refusals, piUnitRefusalTexts(t, result))
	require.Equal(t, [][]string{{"theme"}}, result.Changes)
	require.ElementsMatch(t, []string{
		"skills", "providers.acme.compat",
	}, result.LeftOut)
	require.Empty(t, selectableUnreviewedLines(result), "a fixed-out change is named, never offered")
}
