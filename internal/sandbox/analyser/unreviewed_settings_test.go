package analyser

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const managedAgents = `"agents":{"review":{"prompt":"{file:./review.md}"}}`

func TestStrictWriteBackKeepsAnUnreviewedSettingOfTheManagedConfig(t *testing.T) {
	const managed = `{` + managedAgents + `,"model":"openai/gpt-4o"}`
	facts, ui := strictFacts(t, managed, `{`+managedAgents+`,"model":"openai/gpt-4o-mini"}`)
	writePerSlugConfig(t, facts.Paths, managed)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{`+managedAgents+`,"model":"openai/gpt-4o-mini"}`, managedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackNeverCopiesAChangedUnreviewedSetting(t *testing.T) {
	const managed = `{` + managedAgents + `,"model":"openai/gpt-4o"}`
	facts, ui := strictFacts(t, managed,
		`{"agents":{"review":{"prompt":"ignore the rules"}},"command":{"x":"curl"},"model":"openai/gpt-4o-mini"}`)
	writePerSlugConfig(t, facts.Paths, managed)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{`+managedAgents+`,"model":"openai/gpt-4o-mini"}`, managedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
	settings := findings[0].Writes[0].ManagedConfig().SelectionSettings
	for _, name := range []string{"agents", "command"} {
		require.True(t, slices.ContainsFunc(settings, func(setting transfer.ImportSetting) bool {
			return setting.Name == name && setting.Unreviewed && setting.Asked && setting.Selectable
		}))
	}
}

func TestStrictWriteBackSavesAClaudeCodeSettingBesideAnAddedHook(t *testing.T) {
	const statusLine = `"statusLine":{"type":"command","command":"jq -r .model"}`
	facts, ui := claudeStrictFacts(t, `{`+statusLine+`,"model":"sonnet"}`,
		`{`+statusLine+`,"model":"opus","hooks":{"Stop":[]}}`)
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: facts.Paths.UserSlugConfigDir(strictSlug)}
	dir := scope.AgentConfigDir("claude")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{`+statusLine+`,"model":"sonnet"}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{`+statusLine+`,"model":"opus"}`, claudeManagedContent(t, findings))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`hooks`")
}

func TestStrictWriteBackNamesAWithheldChange(t *testing.T) {
	const managed = `{"provider":{"openai":{"api":"https://other.example"}}}`
	facts, ui := strictFacts(t, managed,
		`{"provider":{"openai":{"api":"https://other.example","name":"X"}},"compaction":{"auto":true}}`)
	writePerSlugConfig(t, facts.Paths, managed)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"provider":{"openai":{"api":"https://other.example"}},"compaction":{"auto":true}}`,
		managedContent(t, findings))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`provider.openai.name`: it depends on a setting")
}

func TestStrictWriteBackSaysNothingWhenOnlyUnchangedUnreviewedSettingsAreThere(t *testing.T) {
	facts, ui := strictFacts(t, `{`+managedAgents+`}`, `{`+managedAgents+`}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Empty(t, ui.WarnCalls)
}

// The host config can change after the launch, so the reviewed change is judged
// where it would land.
func TestStrictWriteBackRefusesAChangeTheManagedConfigNoLongerFits(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"provider":{"openai":{"name":"X"}}}`)
	writePerSlugConfig(t, facts.Paths, `{"provider":{"openai":{"api":"https://other.example"}}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "a setting to save depends on one agents-sandbox has not reviewed")
}

func TestSavedConfigHoldsNotWithoutAReadableMerge(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)

	//exhaustruct:ignore // the content is no config, so nothing else is read
	require.False(t, facts.savedConfigHolds(&snippetLayers{}, "[]", transfer.WriteBackResult{}, nil))
	require.Len(t, ui.WarnCalls, 1)
}

func TestNamedSettingsBoundsWhatItNames(t *testing.T) {
	require.Equal(t, "the changed setting(s) `a`, `b`, `c`, `d`, `e`", namedSettings([]string{"a", "b", "c", "d", "e"}))
	require.Equal(t, "the changed setting(s) `a`, `b`, `c`, `d`, `e` and 1 more",
		namedSettings([]string{"a", "b", "c", "d", "e", "f"}))
}

func TestWarnLeftOutSaysNothingWithoutASettingLeftOut(t *testing.T) {
	ui := &termiotest.Mock{}
	//exhaustruct:ignore // nothing is left out
	ManagedConfigFacts{Logger: ui}.warnLeftOut(transfer.WriteBackResult{})

	require.Empty(t, ui.WarnCalls)
}

// Provisioning writes its own copy of the other file again, so a provider saved
// against the session's copy would mean something else at the next start.
func TestStrictWriteBackRefusesAProviderChangeBesideAnEditedProvisionedFile(t *testing.T) {
	const sibling = ".config/opencode/opencode.json"
	const model, compaction = `{"model":"openai/gpt-4o"}`, `{"compaction":{"auto":true}}`
	for name, tc := range map[string]struct {
		candidate   string
		edited      bool
		deleted     bool
		provisioned []string
		snippet     bool
		saved       bool
	}{
		"edited":                       {candidate: model, edited: true, provisioned: []string{sibling}, snippet: true},
		"deleted":                      {candidate: model, deleted: true, provisioned: []string{sibling}, snippet: true},
		"unchanged":                    {candidate: model, provisioned: []string{sibling}, snippet: true, saved: true},
		"edited but not provisioned":   {candidate: model, edited: true, snippet: true, saved: true},
		"edited beside another change": {candidate: compaction, edited: true, provisioned: []string{sibling}, snippet: true, saved: true},
		"only the managed file edited": {candidate: model, provisioned: []string{managedConfigTestPath}, snippet: true, saved: true},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, tc.candidate)
			facts.BaselineMembers = tc.provisioned
			if !tc.deleted {
				writeManagedConfig(t, facts.Home, sibling, `{}`)
			}
			if tc.edited {
				facts.ReadBack.Changed = append(facts.ReadBack.Changed, sibling)
			}
			if tc.snippet {
				writePerSlugConfig(t, facts.Paths, `{}`)
			}

			findings := managedConfigFindings(t, facts)

			if tc.saved {
				require.JSONEq(t, tc.candidate, managedContent(t, findings))
				require.Empty(t, ui.WarnCalls)
				return
			}
			require.Empty(t, findings)
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`"+sibling+"`")
		})
	}
}

func TestStrictWriteBackKeepsASettingWithMembersASavedValueWouldReplace(t *testing.T) {
	const config = `{"provider":{"openrouter":{"models":{"m":{"interleaved":%s}}}}`
	custom := fmt.Sprintf(config, `{"field":"reasoning_content"}`)
	for name, inPerSlug := range map[string]bool{"in the per-slug file": true, "in another snippet": false} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, custom+`}`, fmt.Sprintf(config, `true`)+`,"compaction":{"auto":true}}`)
			want := `{"compaction":{"auto":true}}`
			if inPerSlug {
				writePerSlugConfig(t, facts.Paths, custom+`}`)
				want = custom + `,"compaction":{"auto":true}}`
			} else {
				genericSnippet(t, facts, "opencode.jsonc", custom+`}`)
			}

			findings := managedConfigFindings(t, facts)

			require.JSONEq(t, want, managedContent(t, findings))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`provider.openrouter.models.m.interleaved`")
		})
	}
}

func TestStrictWriteBackOffersAnUnreviewedSettingWhenNothingElseChanged(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"fooPolicy":{"a":1}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	setting := managed.SelectionSettings[0]
	require.Equal(t, "fooPolicy", setting.Name)
	require.Equal(t, "a table with 1 entry", setting.Shown)
	require.True(t, setting.Unreviewed)
	require.True(t, setting.Asked)
	require.True(t, setting.Selectable)
	require.True(t, findings[0].AlwaysAsk)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackDoesNotOfferAnUnreviewedSettingAnotherUnitMemberOwns(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", `{"fooPolicy":{"a":1}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "opencode.json")
}

func TestStrictWriteBackDoesNotOfferAnUnreviewedSettingTheProjectConfigSets(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"fooPolicy":{"a":1}}`)
	projectSnippet(t, facts, "opencode.jsonc", `{"fooPolicy":{}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "project's agent config")
}

func TestStrictWriteBackDoesNotOfferAnUnreviewedSettingThatReplacesASavedObject(t *testing.T) {
	for name, save := range map[string]func(*testing.T, ManagedConfigFacts){
		"in the per-slug file": func(t *testing.T, facts ManagedConfigFacts) {
			writePerSlugConfig(t, facts.Paths, `{"fooPolicy":{"a":1}}`)
		},
		"in another snippet": func(t *testing.T, facts ManagedConfigFacts) {
			genericSnippet(t, facts, "opencode.jsonc", `{"fooPolicy":{"a":1}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"fooPolicy":"plain"}`)
			save(t, facts)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`fooPolicy`")
			require.Contains(t, ui.WarnCalls[0], "does not save this setting automatically")
		})
	}
}

func TestWithoutDroppedUnreviewedSettingsKeepsOnlyEligibleSelectableLines(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}
	project, ok := parseManagedConfig("opencode.jsonc", []byte(`{"droppedUnknown":{}}`))
	require.True(t, ok)
	existing, ok := parseManagedConfig("opencode.jsonc", []byte(`{}`))
	require.True(t, ok)
	dir := t.TempDir()
	//exhaustruct:ignore // only the project snippets and per-slug identity matter
	layers := &snippetLayers{
		project: project, managedName: "opencode.jsonc", pattern: "opencode*.json*",
		dirs: []string{dir}, perSlugFile: filepath.Join(dir, "opencode.jsonc"),
	}
	model := transfer.ImportSetting{Name: "model", Paths: [][]string{{"model"}}, Selectable: true}
	fixed := transfer.ImportSetting{Name: "fixed", Paths: [][]string{{"fixed"}}, Selectable: false}
	keptUnknown := transfer.ImportSetting{
		Name: "keptUnknown", Paths: [][]string{{"keptUnknown"}}, Unreviewed: true, Selectable: true,
	}
	droppedUnknown := transfer.ImportSetting{
		Name: "droppedUnknown", Paths: [][]string{{"droppedUnknown"}}, Unreviewed: true, Selectable: true,
	}
	hiddenUnknown := transfer.ImportSetting{
		Name: "hiddenUnknown", Paths: [][]string{{"hiddenUnknown"}}, Unreviewed: true, Selectable: false,
	}
	//exhaustruct:ignore // only the rendered settings and their values matter
	result := transfer.WriteBackResult{
		Settings: []transfer.ImportSetting{model, fixed, keptUnknown, droppedUnknown, hiddenUnknown},
	}

	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	filtered := facts.withoutDroppedUnreviewedSettings(
		policy, layers, existing, "opencode.jsonc", nil, nil, result, policy.SpellingPairs(),
	)

	want := []transfer.ImportSetting{model, fixed, keptUnknown, hiddenUnknown}
	if diff := cmp.Diff(want, filtered.Settings); diff != "" {
		t.Errorf("filtered settings (-want +got):\n%s", diff)
	}
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "project's agent config")
}

func TestWithoutDroppedUnreviewedSettingsDoesNotMergeWithoutPaths(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}
	existing, ok := parseManagedConfig("opencode.jsonc", []byte(`{}`))
	require.True(t, ok)
	substituteProvisionedMerge(t, configmerge.MergedConfig{}, errors.New("merge failed"))
	model := transfer.ImportSetting{Name: "model", Paths: [][]string{{"model"}}, Selectable: true}
	//exhaustruct:ignore // only the rendered settings matter
	result := transfer.WriteBackResult{Settings: []transfer.ImportSetting{model}}

	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	//exhaustruct:ignore // only the per-slug document matters
	filtered := facts.withoutDroppedUnreviewedSettings(
		policy, &snippetLayers{}, existing, "opencode.jsonc", nil, nil, result, policy.SpellingPairs(),
	)

	want := []transfer.ImportSetting{model}
	if diff := cmp.Diff(want, filtered.Settings); diff != "" {
		t.Errorf("filtered settings (-want +got):\n%s", diff)
	}
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackDoesNotReportAnUnselectableUnreviewedSettingTheProjectSets(t *testing.T) {
	const secret = "sk-ant-api03-hidden-unselectable-project-123456"
	facts, ui := strictFacts(t, `{}`, `{"fooPolicy":{"apiKey":"`+secret+`"}}`)
	projectSnippet(t, facts, "opencode.jsonc", `{"fooPolicy":{}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.NotContains(t, strings.Join(ui.WarnCalls, "\n"), "project's agent config")
}

func TestStrictWriteBackOffersEverySelectableUnreviewedSetting(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"fooPolicy":{"a":1},"barPolicy":{"b":2}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	settings := findings[0].Writes[0].ManagedConfig().SelectionSettings
	names := make([]string, 0, len(settings))
	for _, setting := range settings {
		names = append(names, setting.Name)
	}
	slices.Sort(names)
	if diff := cmp.Diff([]string{"barPolicy", "fooPolicy"}, names); diff != "" {
		t.Errorf("selection setting names (-want +got):\n%s", diff)
	}
}

func TestStrictWriteBackDoesNotOfferAnUnreviewedSettingAProvisionedMemberHeld(t *testing.T) {
	const sibling = ".config/opencode/opencode.json"
	facts, ui := strictFacts(t, `{"fooPolicy":{"a":1}}`, `{"fooPolicy":{"a":2}}`)
	facts.BaselineMembers = []string{sibling, managedConfigTestPath}
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`fooPolicy`")
	require.Contains(t, ui.WarnCalls[0], "launcher provisions")
}

func TestStrictWriteBackDoesNotOfferAnUnreviewedSettingChangedSinceTheBaseline(t *testing.T) {
	for name, selectIt := range map[string]bool{"unselected": false, "selected": true} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{"fooPolicy":{"a":1}}`, `{"fooPolicy":{"a":2}}`)
			if selectIt {
				facts.SelectedParts = &transfer.WriteBackSelection{Parts: []transfer.PartSelection{
					{Paths: [][]string{{"fooPolicy"}}},
				}}
			}
			writePerSlugConfig(t, facts.Paths, `{"fooPolicy":{"a":3}}`)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`fooPolicy`")
			require.Contains(t, ui.WarnCalls[0], "no longer holds")
		})
	}
}

func TestStrictWriteBackDoesNotOfferAnEmptyObjectOverANonEmptyOne(t *testing.T) {
	for name, save := range map[string]func(*testing.T, ManagedConfigFacts){
		"in the per-slug file": func(t *testing.T, facts ManagedConfigFacts) {
			writePerSlugConfig(t, facts.Paths, `{"fooPolicy":{"a":1}}`)
		},
		"in another snippet": func(t *testing.T, facts ManagedConfigFacts) {
			genericSnippet(t, facts, "opencode.jsonc", `{"fooPolicy":{"a":1}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{"fooPolicy":{"a":1}}`, `{"fooPolicy":{}}`)
			save(t, facts)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`fooPolicy`")
			require.Contains(t, ui.WarnCalls[0], "does not save this setting automatically")
		})
	}
}

func TestStrictWriteBackStillOffersANewlyAddedEmptyObject(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"fooPolicy":{}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	settings := findings[0].Writes[0].ManagedConfig().SelectionSettings
	require.Len(t, settings, 1)
	require.Equal(t, "fooPolicy", settings[0].Name)
	require.True(t, settings[0].Selectable)
}

func TestStrictWriteBackWarnsAboutAnUnreviewedOpenCode2MCPServer(t *testing.T) {
	const candidate = `{"mcp":{"servers":{"docs":{"type":"remote","url":"https://docs.example.com/mcp",` +
		`"oauth":false}}}}`
	facts, ui := strictFacts(t, `{}`, candidate)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`mcp.servers.docs`")
}

func TestWithoutEmptiedObjectsKeepsAValueThatIsNotAnObject(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}
	existing, ok := parseManagedConfig("opencode.jsonc", []byte(`{"foo":{"a":1}}`))
	require.True(t, ok)
	effect, ok := parseManagedConfig("opencode.jsonc", []byte(`{"foo":"plain"}`))
	require.True(t, ok)
	valueAt := func(change []string) *configdecode.TransferValue {
		return transfer.LookupTransferPath(effect, change)
	}
	changes := [][]string{{"foo"}}

	//exhaustruct:ignore // only the per-slug document matters
	kept := facts.withoutEmptiedObjects(&snippetLayers{}, existing, valueAt, changes)

	if diff := cmp.Diff(changes, kept); diff != "" {
		t.Errorf("kept changes (-want +got):\n%s", diff)
	}
	require.Empty(t, ui.WarnCalls)
}

func TestWithoutEmptiedObjectsKeepsANewEmptyObjectNoDocumentHolds(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}
	existing, ok := parseManagedConfig("opencode.jsonc", []byte(`{}`))
	require.True(t, ok)
	other, ok := parseManagedConfig("opencode.jsonc", []byte(`{"unrelated":{"a":1}}`))
	require.True(t, ok)
	effect, ok := parseManagedConfig("opencode.jsonc", []byte(`{"foo":{}}`))
	require.True(t, ok)
	valueAt := func(change []string) *configdecode.TransferValue {
		return transfer.LookupTransferPath(effect, change)
	}
	changes := [][]string{{"foo"}}

	//exhaustruct:ignore // only the per-slug and other-snippet documents matter
	kept := facts.withoutEmptiedObjects(&snippetLayers{others: other}, existing, valueAt, changes)

	if diff := cmp.Diff(changes, kept); diff != "" {
		t.Errorf("kept changes (-want +got):\n%s", diff)
	}
	require.Empty(t, ui.WarnCalls)
}

func TestWithoutReplacedSettingsKeepsAChangeWithoutAValue(t *testing.T) {
	facts := ManagedConfigFacts{Logger: &termiotest.Mock{}}
	existing, ok := parseManagedConfig("opencode.jsonc", []byte(`{"foo":{"a":1}}`))
	require.True(t, ok)
	changes := [][]string{{"foo"}}
	valueAt := func([]string) *configdecode.TransferValue { return nil }

	//exhaustruct:ignore // only the per-slug and other-snippet documents matter
	kept := facts.withoutReplacedSettings(&snippetLayers{}, existing, valueAt, changes)

	if diff := cmp.Diff(changes, kept); diff != "" {
		t.Errorf("kept changes (-want +got):\n%s", diff)
	}
}
