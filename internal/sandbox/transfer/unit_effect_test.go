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

type splitSpellingTestPolicy struct{ TransferPolicy }

func (splitSpellingTestPolicy) SpellingPairs() [][2]string {
	return [][2]string{{"left.correcthorse", "right.correcthorse"}}
}

func (splitSpellingTestPolicy) StaticSegment(keyPath []string) bool {
	return len(keyPath) == 1 && (keyPath[0] == "left" || keyPath[0] == "right")
}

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

func TestUnitEffectRefusalPathHidesCredentialsFromEveryMember(t *testing.T) {
	t.Parallel()
	const credential = "secret-provider-value"
	_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
		{
			Path:    unitJSON,
			Content: []byte(`{"provider":{"` + credential + `":{"name":"first"}}}`),
		},
		{
			Path: unitJSONC,
			Content: []byte(`{"provider":{"` + credential + `":{"name":"first","options":{"apiKey":"` +
				credential + `"}}}}`),
		},
	})

	require.NotNil(t, refusal)
	require.Equal(t, []string{"provider", "<key 1>", "name"}, refusal.Refusal.Location)
	require.NotContains(t, RenderUnitRefusal(*refusal), credential)
}

func TestUnitEffectRefusalPathHidesCredentialsFromUncopiedMembers(t *testing.T) {
	t.Parallel()
	const credential = "correcthorse"
	_, refusal := UnitEffect(opencode2TransferPolicy(), []UnitFile{
		{Path: unitConfig, Content: []byte(`{"password":"` + credential + `"}`)},
		{Path: unitJSON, Content: []byte(`{"provider":{"` + credential + `":{"name":"first"}}}`)},
		{Path: unitJSONC, Content: []byte(`{"provider":{"` + credential + `":{"name":"second"}}}`)},
	})

	require.NotNil(t, refusal)
	require.Equal(t, []string{"provider", "<key 1>", "name"}, refusal.Refusal.Location)
	require.NotContains(t, RenderUnitRefusal(*refusal), credential)
}

func TestRenderUnitLocationKeepsOnlySafeSettingSegments(t *testing.T) {
	t.Parallel()
	const credential = "secret-provider-value"
	members := []UnitDocument{
		parsedUnitMember(t, "config.json", `{"provider":{"`+credential+`":{"options":{"apiKey":"`+credential+`"}}}}`),
	}
	for name, tc := range map[string]struct {
		path []string
		want []string
	}{
		"static path segment": {
			path: []string{"$schema"}, want: []string{"$schema"},
		},
		"printable provider id": {
			path: []string{"provider", "openai", "options", "baseURL"},
			want: []string{"provider", "openai", "options", "baseURL"},
		},
		"reviewed header token": {
			path: []string{"mcp", "servers", "context7", "headers", "X-Trace.ID"},
			want: []string{"mcp", "servers", "context7", "headers", "X-Trace.ID"},
		},
		"opaque reviewed header token": {
			path: []string{"mcp", "servers", "context7", "headers", "abcdefghijklmnop"},
			want: []string{"mcp", "servers", "context7", "headers", "<key 1>"},
		},
		"unreviewed punctuation": {
			path: []string{"provider", "openai", "options", "custom!"},
			want: []string{"provider", "openai", "options", "<key 1>"},
		},
		"credential in multiple path segments": {
			path: []string{"provider", credential, "options", credential},
			want: []string{"provider", "<key 1>", "options", "<key 2>"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, renderUnitLocation(opencode2TransferPolicy(), members, tc.path))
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

func TestUnitEffectSplitSpellingNamesBothMembersAndScreensTheSetting(t *testing.T) {
	t.Parallel()
	const credential = "correcthorse"
	policy := splitSpellingTestPolicy{TransferPolicy: opencode2TransferPolicy()}
	_, refusal := UnitEffect(policy, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"password":"` + credential + `"}`)},
		{Path: unitJSON, Content: []byte(`{"left":{"` + credential + `":true}}`)},
		{Path: unitJSONC, Content: []byte(`{"right":{"` + credential + `":true}}`)},
	})

	require.NotNil(t, refusal)
	require.Equal(t, []string{unitJSON, unitJSONC}, []string{refusal.ConflictingFile, refusal.File})
	require.Equal(t, []string{"right", "<key 1>"}, refusal.Refusal.Location)

	text := RenderUnitRefusal(*refusal)
	require.Contains(t, text, "right.<key 1>")
	require.Contains(t, text, "is split across")
	require.Contains(t, text, unitJSON)
	require.Contains(t, text, unitJSONC)
	require.NotContains(t, text, credential)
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
