package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

const (
	unitJSONC  = ".config/opencode/opencode.jsonc"
	unitJSON   = ".config/opencode/opencode.json"
	unitConfig = ".config/opencode/config.json"
)

func encodedEffect(t *testing.T, document *configdecode.TransferDocument) string {
	t.Helper()
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	return string(encoded)
}

func TestUnitEffectMergesDisjointMembers(t *testing.T) {
	t.Parallel()
	effect, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
		{Path: unitJSON, Content: []byte(`{"provider":{"a":{"name":"A"}},"share":"manual"}`)},
		{Path: unitJSONC, Content: []byte(`{"provider":{"b":{"name":"B"}},"model":"a/m"}`)},
	})

	require.Nil(t, refusal)
	require.JSONEq(t,
		`{"provider":{"a":{"name":"A"},"b":{"name":"B"}},"share":"manual","model":"a/m"}`,
		encodedEffect(t, effect))
}

func TestUnitEffectOfNoMemberIsEmpty(t *testing.T) {
	t.Parallel()
	effect, refusal := UnitEffect(opencode2TransferPolicy(), nil)

	require.Nil(t, refusal)
	require.JSONEq(t, `{}`, encodedEffect(t, effect))
}

func TestCodexUnitEffectDropsCodexOwnedStateButKeepsReviewedSettings(t *testing.T) {
	t.Parallel()
	effect, refusal := UnitEffect(codexTransferPolicy(), []UnitFile{{
		Path: codexConfigPath,
		Content: []byte(`model = "gpt-5"
[projects."/workspace"]
trust_level = "trusted"
[notice]
hide_full_access_warning = true
[tui]
theme = "dracula"
[tui.model_availability_nux]
gpt_5 = 1
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:abc"
`),
	}})

	require.Nil(t, refusal)
	require.JSONEq(t, `{"model":"gpt-5","tui":{"theme":"dracula"}}`, encodedEffect(t, effect))
}

func TestUnitEffectRefusesASettingTwoMembersHold(t *testing.T) {
	t.Parallel()
	for name, second := range map[string]string{
		"one leaf":                   `{"share":"auto"}`,
		"a leaf over an object":      `{"provider":"x"}`,
		"one ordered group split":    `{"permission":{"edit":"deny"}}`,
		"both spellings of one pair": `{"permissions":{"edit":"deny"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
				{Path: unitJSON, Content: []byte(`{"share":"manual","provider":{},"permission":{"bash":"ask"}}`)},
				{Path: unitJSONC, Content: []byte(second)},
			})

			require.NotNil(t, refusal)
			require.Equal(t, ReasonAmbiguousDocument, refusal.Refusal.Reason)
			require.Equal(t, []string{unitJSONC}, []string{refusal.File})
		})
	}
}

func TestMergeUnitNamesTheEarlierMemberThatSetsTheOverlappingPath(t *testing.T) {
	t.Parallel()
	members := []UnitDocument{
		parsedUnitMember(t, "first.json", `{"theme":"dark"}`),
		parsedUnitMember(t, "second.json", `{"share":"manual"}`),
		parsedUnitMember(t, "third.json", `{"share":"auto"}`),
	}

	_, refusal := MergeUnit(opencode2TransferPolicy(), members)

	require.Equal(t, &UnitRefusal{
		File:            "third.json",
		Refusal:         TransferRefusal{Reason: ReasonAmbiguousDocument, Location: []string{"share"}, Offset: -1},
		ConflictingFile: "second.json",
	}, refusal)
}

func TestMergeUnitOverlapAdviceCoversMoreThanTheKnownPair(t *testing.T) {
	t.Parallel()
	members := []UnitDocument{
		parsedUnitMember(t, "first.json", `{"share":"manual"}`),
		parsedUnitMember(t, "second.json", `{"share":"auto"}`),
		parsedUnitMember(t, "third.json", `{"share":"always"}`),
	}

	_, refusal := MergeUnit(opencode2TransferPolicy(), members)

	text := RenderUnitRefusal(*refusal)
	require.Equal(t, "the setting under `share` is set in more than one config file: `first.json` and `second.json`. "+
		"Keep it (under either spelling) in only one of the config files, then start a new learning session to record a "+
		"baseline.", text)
	require.NotContains(t, text, "third.json", "the refusal only knows the first conflicting pair")
}

func TestUnitEffectRefusalDoesNotShowUserChosenMapKeys(t *testing.T) {
	t.Parallel()
	const secretValue = "quiet-river-amber"
	for name, tc := range map[string]struct {
		first     string
		second    string
		knownPath string
	}{
		"provider id": {
			first:     `{"provider":{"` + secretValue + `":{"name":"first"}}}`,
			second:    `{"provider":{"` + secretValue + `":{"name":"second"}}}`,
			knownPath: "provider",
		},
		"MCP server id": {
			first:     `{"mcp":{"servers":{"` + secretValue + `":{"url":"https://first.example"}}}}`,
			second:    `{"mcp":{"servers":{"` + secretValue + `":{"url":"https://second.example"}}}}`,
			knownPath: "mcp",
		},
		"agent id": {
			first:     `{"agent":{"` + secretValue + `":{"model":"first"}}}`,
			second:    `{"agent":{"` + secretValue + `":{"model":"second"}}}`,
			knownPath: "agent",
		},
		"unreviewed map key": {
			first:  `{"` + secretValue + `":{"setting":"first"}}`,
			second: `{"` + secretValue + `":{"setting":"second"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
				{Path: unitJSON, Content: []byte(tc.first)},
				{Path: unitJSONC, Content: []byte(tc.second)},
			})

			require.NotNil(t, refusal)
			text := RenderUnitRefusal(*refusal)
			if tc.knownPath != "" {
				require.Contains(t, text, tc.knownPath)
			}
			require.Contains(t, text, unitJSON)
			require.Contains(t, text, unitJSONC)
			require.NotContains(t, text, secretValue)
		})
	}
}

func TestUnitEffectRefusesAnUncopiedMemberHoldingAFixedSetting(t *testing.T) {
	t.Parallel()
	_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
		{Path: unitConfig, Content: []byte(`{"permission":{"bash":"allow"}}`)},
	})

	require.NotNil(t, refusal)
	require.Equal(t, ReasonUnsupportedFile, refusal.Refusal.Reason)
	require.Equal(t, unitConfig, refusal.File)
}

func TestUnitEffectLeavesOutAnUncopiedMemberWithoutAFixedSetting(t *testing.T) {
	t.Parallel()
	effect, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
		{Path: unitConfig, Content: []byte(`{"theme":"dark"}`)},
		{Path: unitJSONC, Content: []byte(`{"model":"a/m"}`)},
	})

	require.Nil(t, refusal)
	require.JSONEq(t, `{"model":"a/m"}`, encodedEffect(t, effect))
}

func TestUnitEffectSplitSpellingNamesTheMemberFilesAndBaselineRecovery(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		first  string
		second string
		want   string
	}{
		"permission aliases": {
			first:  `{"permission":{"edit":"deny"}}`,
			second: `{"permissions":{"edit":"deny"}}`,
			want: "the setting under `permissions` is set in more than one config file: `" + unitJSON + "` and `" +
				unitJSONC + "`. Keep it (under either spelling) in only one of the config files, then start a new learning " +
				"session to record a baseline.",
		},
		"MCP aliases omit the server id": {
			first:  `{"mcp":{"context7":{"url":"https://mcp.context7.com/mcp"}}}`,
			second: `{"mcp":{"servers":{"context7":{"url":"https://mcp.context7.com/mcp"}}}}`,
			want: "the setting under `mcp` is set in more than one config file: `" + unitJSON + "` and `" +
				unitJSONC + "`. Keep it (under either spelling) in only one of the config files, then start a new learning " +
				"session to record a baseline.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
				{Path: unitJSON, Content: []byte(tc.first)},
				{Path: unitJSONC, Content: []byte(tc.second)},
			})

			require.NotNil(t, refusal)
			text := RenderUnitRefusal(*refusal)
			require.Equal(t, tc.want, text)
			require.NotContains(t, text, "context7")
		})
	}
}

func TestUnitEffectRefusesAMemberThatDoesNotParse(t *testing.T) {
	t.Parallel()
	_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
		{Path: unitJSONC, Content: []byte(`{"share":`)},
	})

	require.NotNil(t, refusal)
	require.Equal(t, ReasonInvalidSyntax, refusal.Refusal.Reason)
}

func TestReadUnitReadsTheMembersThatExist(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeHome(t, home, unitJSONC, `{"share":"manual"}`)

	files, refusal := ReadUnit(home, opencode2Policy{})

	require.Nil(t, refusal)
	require.Equal(t, []UnitFile{{Path: unitJSONC, Content: []byte(`{"share":"manual"}`)}}, files)
}

func TestReadUnitRefusesAMemberItCannotRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(t *testing.T, home string)
		want  TransferReason
	}{
		"a symlink": {setup: func(t *testing.T, home string) {
			t.Helper()
			writeHome(t, home, "elsewhere.json", `{}`)
			require.NoError(t, os.Symlink(filepath.Join(home, "elsewhere.json"), filepath.Join(home, unitJSON)))
		}, want: ReasonUnsupportedFile},
		"a directory": {setup: func(t *testing.T, home string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(home, unitJSON), 0o700))
		}, want: ReasonUnsupportedFile},
		"over the cap": {setup: func(t *testing.T, home string) {
			t.Helper()
			writeHome(t, home, unitJSON, `{"a":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}`)
		}, want: ReasonLimitExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(home, ".config/opencode"), 0o700))
			tc.setup(t, home)

			_, refusal := ReadUnit(home, opencode2Policy{})

			require.Equal(t, &UnitRefusal{File: unitJSON, Refusal: FileRefusal(tc.want)}, refusal)
		})
	}
}

func TestReadUnitRefusesAMemberItCannotLookUp(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeHome(t, home, ".config/opencode", "a file where the config dir belongs")

	_, refusal := ReadUnit(home, opencode2Policy{})

	require.NotNil(t, refusal)
	require.Equal(t, FileRefusal(ReasonUnsupportedFile), refusal.Refusal)
}

func TestUnitEffectRefusesAnObjectOverAnotherMembersValue(t *testing.T) {
	t.Parallel()
	_, refusal := UnitEffect(opencode2Policy{}, []UnitFile{
		{Path: unitJSON, Content: []byte(`{"compaction":"auto"}`)},
		{Path: unitJSONC, Content: []byte(`{"compaction":{"auto":true}}`)},
	})

	require.Equal(t, &UnitRefusal{
		File:            unitJSONC,
		Refusal:         TransferRefusal{Reason: ReasonAmbiguousDocument, Location: []string{"compaction"}, Offset: -1},
		ConflictingFile: unitJSON,
	}, refusal)
}

func writeHome(t *testing.T, home, rel, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, rel), []byte(content), 0o600))
}

func TestUnitEffectRefusesAFileItCannotRead(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	for name, tc := range map[string]struct {
		file UnitFile
		want TransferReason
	}{
		"an unknown format": {UnitFile{Path: ".config/opencode/notes.txt", Content: []byte(`{}`)}, ReasonUnsupportedFile},
		"a non-object root": {UnitFile{Path: unitJSONC, Content: []byte(`[]`)}, ReasonValueOutsideDomain},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, refusal := UnitEffect(policy, []UnitFile{tc.file})

			require.NotNil(t, refusal)
			require.Equal(t, tc.want, refusal.Refusal.Reason)
		})
	}
}

func parsedUnitMember(t *testing.T, file, content string) UnitDocument {
	t.Helper()
	format, known := configdecode.FormatFor(filepath.Base(file))
	require.True(t, known)
	document, err := configdecode.ParseTransfer(format, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	return UnitDocument{File: file, Document: document}
}

func TestSplitRefusalNamesTheMemberThatCompletesTheSplit(t *testing.T) {
	t.Parallel()
	const remote = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	for name, test := range map[string]struct {
		members         []string
		files           []string
		file            string
		reason          TransferReason
		conflictingFile string
	}{
		"both spellings of one pair": {
			members:         []string{`{"permission":{"edit":"deny"}}`, `{"permissions":[]}`},
			file:            unitJSONC,
			reason:          ReasonAmbiguousDocument,
			conflictingFile: unitJSON,
		},
		"a spelling split past an uncopied member": {
			members:         []string{`{"compaction":{"reserved":1}}`, `{"compaction":{"buffer":1}}`},
			files:           []string{unitConfig, unitJSONC},
			file:            unitJSONC,
			reason:          ReasonAmbiguousDocument,
			conflictingFile: unitConfig,
		},
		"repeated first spelling keeps its first member": {
			members: []string{
				`{"permission":{"bash":"ask"}}`,
				`{"permission":{"edit":"deny"}}`,
				`{"permissions":[]}`,
			},
			files:           []string{"first.json", "later.json", "second.json"},
			file:            "second.json",
			reason:          ReasonAmbiguousDocument,
			conflictingFile: "first.json",
		},
		"one provider in two members": {
			members: []string{`{"provider":{"openai":{}}}`, `{"provider":{"openai":{}}}`},
			file:    unitJSONC, reason: ReasonAmbiguousDocument,
		},
		"one MCP server in two members": {
			members: []string{`{"mcp":{"context7":` + remote + `}}`, `{"mcp":{"context7":` + remote + `}}`},
			file:    unitJSONC, reason: ReasonSplitMCPServer,
		},
		"two spellings of one MCP server": {
			members: []string{`{"mcp":{"context7":` + remote + `}}`, `{"mcp":{"servers":{"context7":` + remote + `}}}`},
			file:    unitJSONC, reason: ReasonAmbiguousDocument, conflictingFile: unitJSON,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := test.files
			if files == nil {
				files = []string{unitJSON, unitJSONC}
			}
			var members []UnitDocument
			for index, content := range test.members {
				members = append(members, parsedUnitMember(t, files[index], content))
			}

			refusal := SplitRefusal(opencode2TransferPolicy(), members)

			require.NotNil(t, refusal)
			require.Equal(t, test.reason, refusal.Refusal.Reason)
			require.Equal(t, test.file, refusal.File)
			require.Equal(t, test.conflictingFile, refusal.ConflictingFile)
			if test.conflictingFile != "" {
				require.NotEmpty(t, refusal.ConflictingFile)
				require.NotEmpty(t, refusal.Refusal.Location)
			}
		})
	}
}

func TestSplitRefusalLeavesDisjointMembersAlone(t *testing.T) {
	t.Parallel()
	members := []UnitDocument{
		parsedUnitMember(
			t,
			unitJSON,
			`{"provider":{"a":{}},"mcp":{"x":{"type":"remote","url":"https://a.example/mcp"}}}`,
		),
		parsedUnitMember(
			t,
			unitJSONC,
			`{"provider":{"b":{}},"mcp":{"y":{"type":"remote","url":"https://b.example/mcp"}}}`,
		),
	}

	require.Nil(t, SplitRefusal(opencode2TransferPolicy(), members))
}

func TestSplitMCPServerRefusalRendersWhatToDo(t *testing.T) {
	t.Parallel()
	text := Render(unitJSONC, "opencode2", TransferSeed, []TransferRefusal{FileRefusal(ReasonSplitMCPServer)})

	require.Contains(t, text, "declare each server in one file")
	require.Contains(t, text, "Your host file is unchanged")
	require.Contains(
		t,
		Render(unitJSONC, "opencode2", TransferWriteBack, []TransferRefusal{FileRefusal(ReasonSplitMCPServer)}),
		"more than one config file gives an MCP server",
	)
}
