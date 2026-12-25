package transfer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

func pluginDocument(t *testing.T, content string) *configdecode.TransferDocument {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	return document
}

func TestReviewPluginsClassifiesEachEntryOfAnUnadmittedList(t *testing.T) {
	t.Parallel()
	document := pluginDocument(t, `{"plugin":["a","@scope/b@1.2.3","./p.ts","/x/p.ts","~/p.ts","file:///p.ts"],`+
		`"plugins":[{"package":"c","options":{}},["d",{}],"e@latest","git+https://t0ken@host/x",5,`+
		`"@mohak34/opencode-notifier@1.4.0","@mohak34/opencode-notifier"]}`)

	review, ok := ReviewPlugins(opencode2TransferPolicy(), document)

	require.True(t, ok)
	require.Equal(t, []Plugin{
		{List: "plugin", Index: 0, Shown: "a", Kind: PluginImportable},
		{List: "plugin", Index: 1, Shown: "@scope/b@1.2.3", Kind: PluginImportable},
		{List: "plugin", Index: 2, Shown: "./p.ts", Kind: PluginLocalPath},
		{List: "plugin", Index: 3, Shown: "/x/p.ts", Kind: PluginLocalPath},
		{List: "plugin", Index: 4, Shown: "~/p.ts", Kind: PluginLocalPath},
		{List: "plugin", Index: 5, Shown: "entry 6 of plugin", Kind: PluginLocalPath},
		{List: "plugins", Index: 0, Shown: "c", Kind: PluginWithOptions},
		{List: "plugins", Index: 1, Shown: "d", Kind: PluginWithOptions},
		{List: "plugins", Index: 2, Shown: "e@latest", Kind: PluginOtherSource},
		{List: "plugins", Index: 3, Shown: "entry 4 of plugins", Kind: PluginOtherSource},
		{List: "plugins", Index: 4, Shown: "entry 5 of plugins", Kind: PluginOtherSource},
		{
			List: "plugins", Index: 5, Shown: "@mohak34/opencode-notifier@1.4.0",
			Kind: PluginImportable, Notifier: true,
		},
		{List: "plugins", Index: 6, Shown: "@mohak34/opencode-notifier", Kind: PluginImportable, Notifier: true},
	}, review.Plugins)
	require.NotEmpty(t, review.Fingerprint)
}

// A "-name" item switches a plugin off and a reference may expand to one, so
// such a config is never split; the reviewed list needs no choice.
func TestReviewPluginsOffersNoChoiceForOtherConfigs(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		`{"plugins":["a","-b"]}`,
		`{"plugin":["a"],"plugins":["-*"]}`,
		`{"plugins":["{env:PLUGIN}"]}`,
		`{"plugins":[{"package":"-b"}]}`,
		`{"plugins":[["-b",{}]]}`,
		`{"plugins":[["-b"]]}`,
		`{"plugins":"a"}`,
		`{"plugins":[]}`,
		`{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`,
		`{"share":"manual"}`,
	} {
		_, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, content))
		require.False(t, ok, content)
	}
	_, ok := ReviewPlugins(claudeCodePolicy{}, pluginDocument(t, `{"plugins":["a"]}`))
	require.False(t, ok, "only a policy with plugin lists reviews them")
}

func TestTransferPrunesThePluginsTheUserLeftOut(t *testing.T) {
	t.Parallel()
	content := `{"share":"manual","plugin":["gone"],"plugins":["kept","./gone.ts"]}`
	review, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, content))
	require.True(t, ok)
	request := func(selection PluginSelection) TransferRequest {
		return TransferRequest{
			Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
			Direction: TransferSeed, UserPatterns: patterns(t, "plugins.**"), PrunePlugins: selection,
		}
	}

	result := Transfer(request(PluginSelection{
		Fingerprint: review.Fingerprint, Left: []Plugin{review.Plugins[0], review.Plugins[2]},
	}))

	require.Empty(t, result.Refusals)
	require.Contains(t, string(result.Content), `"kept"`)
	require.NotContains(t, string(result.Content), "gone")
	require.NotContains(t, string(result.Content), `"plugin"`, "an emptied list is removed")

	changed := Transfer(request(PluginSelection{Fingerprint: "other", Left: review.Plugins[:1]}))
	require.Equal(t, []TransferReason{ReasonOmittedEntryChanged}, reasons(changed.Refusals))
}

// A list the selection does not touch, or that the config lacks, stays as it is.
func TestTransferPrunesOnlyTheListsTheSelectionNames(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`{"plugins":["kept"]}`, `{"plugin":["kept"]}`} {
		review, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, content))
		require.True(t, ok)

		result := Transfer(TransferRequest{
			Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
			Direction: TransferSeed, UserPatterns: patterns(t, "plugin.**", "plugins.**"),
			PrunePlugins: PluginSelection{Fingerprint: review.Fingerprint, Left: nil},
		})

		require.Empty(t, result.Refusals, content)
		require.Contains(t, string(result.Content), `"kept"`, content)
	}
}

func TestTransferPrunesTheSecondListWhenTheFirstIsKept(t *testing.T) {
	t.Parallel()
	content := `{"plugin":["kept"],"plugins":["gone"]}`
	review, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, content))
	require.True(t, ok)

	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed, UserPatterns: patterns(t, "plugin.**"),
		PrunePlugins: PluginSelection{Fingerprint: review.Fingerprint, Left: review.Plugins[1:]},
	})

	require.Empty(t, result.Refusals)
	require.Contains(t, string(result.Content), "kept")
	require.NotContains(t, string(result.Content), "gone")
}

// A selection without a left-out entry only pins the lists: nothing disappears.
func TestTransferPrunesNoListWithoutALeftOutEntry(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`{"plugins":[]}`, `{"plugins":"a"}`, `{"plugins":["-b"]}`} {
		review, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, content))
		require.False(t, ok)
		require.NotEmpty(t, review.Fingerprint, "a list without questions is pinned too")

		result := Transfer(TransferRequest{
			Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
			Direction: TransferSeed, UserPatterns: nil,
			PrunePlugins: PluginSelection{Fingerprint: review.Fingerprint, Left: nil},
		})

		require.NotEmpty(t, result.Refusals, content)
	}
}

// Any other spelling could carry a credential or change how the prompt reads. A
// name the question cannot show gets no consent, so it is not importable.
func TestReviewPluginsShowsOnlyPackageSelectorsAndLocalPaths(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("a", 100)
	for name, shown := range map[string]bool{
		"a@latest":                           true,
		"@s/a@^1.2.3":                        true,
		"a@~1.2.3-rc.1+build":                true,
		"./dir/my plugin.ts":                 true,
		"../p.ts":                            true,
		"~/Plugins/p_1@2.ts":                 true,
		"/home/jürgen/p.ts":                  true,
		"https:/u:pass@h/x":                  false,
		"git@h:tok/en":                       false,
		"github:u/r#main":                    false,
		"u/r":                                false,
		"a?token=hunter2":                    false,
		"a@npm:b":                            false,
		"a b":                                false,
		"a`b":                                false,
		"/u:pass@h/x":                        false,
		"//token@host/x":                     false,
		"./p.ts?token=hunter2":               false,
		"~user/p.ts":                         false,
		"file:/p.ts":                         false,
		"./ghp_0123456789abcdefghij01234567": false,
		longest:                              true,
		longest + "a":                        false,
		"":                                   false,
		`a\u0007b`:                           false,
		`a\u202eb`:                           false,
		"https://example.com/plugin":         false,
		"ghp_0123456789abcdefghij0123456789": false,
	} {
		review, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, `{"plugins":["`+name+`"]}`))

		require.True(t, ok, name)
		require.Equal(t, shown, review.Plugins[0].Shown != "entry 1 of plugins", name)
		if !shown {
			require.NotEqual(t, PluginImportable, review.Plugins[0].Kind, name)
		}
	}
}

func TestReviewPluginsHandlesEntriesWithoutASelector(t *testing.T) {
	t.Parallel()
	review, ok := ReviewPlugins(opencode2TransferPolicy(),
		pluginDocument(t, `{"plugins":[[],[5],{"package":5},{}]}`))

	require.True(t, ok)
	require.Len(t, review.Plugins, 4)
	for index, plugin := range review.Plugins {
		require.Equal(t, fmt.Sprintf("entry %d of plugins", index+1), plugin.Shown)
		require.Equal(t, PluginOtherSource, plugin.Kind)
	}
}

func TestReviewPluginsJudgesEachListOnItsOwn(t *testing.T) {
	t.Parallel()
	review, ok := ReviewPlugins(opencode2TransferPolicy(),
		pluginDocument(t, `{"plugin":["@fro.bot/opencode-plugin@0.1.0"],"plugins":["a"]}`))
	require.True(t, ok)
	require.Equal(t, []Plugin{{List: "plugins", Index: 0, Shown: "a", Kind: PluginImportable}}, review.Plugins)

	review, ok = ReviewPlugins(opencode2TransferPolicy(),
		pluginDocument(t, `{"plugins":["@fro.bot/opencode-plugin@0.1.0","a"]}`))
	require.True(t, ok)
	require.Equal(t, []Plugin{{List: "plugins", Index: 1, Shown: "a", Kind: PluginImportable}}, review.Plugins,
		"the reviewed plugin needs no answer beside others either")

	_, ok = ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, `{"plugin":["a"],"plugins":"b"}`))
	require.False(t, ok, "a list of unknown shape is not split")
}

func TestTransferPrunesTheNativeListWithoutALegacyOne(t *testing.T) {
	t.Parallel()
	content := `{"plugins":["gone","kept"]}`
	review, ok := ReviewPlugins(opencode2TransferPolicy(), pluginDocument(t, content))
	require.True(t, ok)

	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed, UserPatterns: patterns(t, "plugins.**"),
		PrunePlugins: PluginSelection{Fingerprint: review.Fingerprint, Left: review.Plugins[:1]},
	})

	require.Empty(t, result.Refusals)
	require.NotContains(t, string(result.Content), "gone")
}
