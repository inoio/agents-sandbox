package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

func TestOpencode2LocalMCPServerShape(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"native command":   `{"mcp":{"servers":{"tool":{"type":"local","command":["echo","hi"]}}}}`,
		"legacy command":   `{"mcp":{"tool":{"type":"local","command":["npx","-y","pkg"]}}}`,
		"disabled true":    `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"disabled":true}}}}`,
		"legacy enabled":   `{"mcp":{"tool":{"type":"local","command":["echo"],"enabled":false}}}`,
		"disabled false":   `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"disabled":false}}}}`,
		"plain argv words": `{"mcp":{"servers":{"tool":{"type":"local","command":["echo","./x","/workspace/y","/tmp/z"]}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := opencode2Seed(t, document)

			require.Empty(t, result.Refusals)
			require.NotNil(t, result.Content)
		})
	}
}

func TestOpencode2LocalMCPServerRefusesAMissingOrMalformedCommand(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"missing command": {`{"mcp":{"servers":{"tool":{"type":"local"}}}}`, ReasonValueOutsideDomain},
		"empty argv":      {`{"mcp":{"servers":{"tool":{"type":"local","command":[]}}}}`, ReasonValueOutsideDomain},
		"command not list": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":"echo"}}}}`, ReasonValueOutsideDomain,
		},
		"non-string word": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo",1]}}}}`, ReasonValueOutsideDomain,
		},
		"reference word": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo","${X}"]}}}}`,
			ReasonUnauthorizedReference,
		},
		"legacy missing command": {`{"mcp":{"tool":{"type":"local"}}}`, ReasonValueOutsideDomain},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := opencode2Seed(t, test.document)

			require.NotEmpty(t, result.Refusals)
			require.Contains(t, reasons(result.Refusals), test.reason)
		})
	}
}

func TestOpencode2LocalMCPServerRefusesOtherMembers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"codemode": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"codemode":true}}}}`,
			ReasonUnsupportedPath,
		},
		"timeout": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"timeout":1000}}}}`,
			ReasonUnsupportedPath,
		},
		"protocol": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"protocol":"x"}}}}`,
			ReasonUnsupportedPath,
		},
		"pool": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"pool":"x"}}}}`,
			ReasonUnsupportedPath,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := opencode2Seed(t, test.document)

			require.NotEmpty(t, result.Refusals)
			require.Contains(t, reasons(result.Refusals), test.reason)
		})
	}
}

func TestOpencode2LocalMCPServerDispatchesUnderAReviewedServerName(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"context7":{"type":"local","command":["npx","-y","@upstash/context7-mcp"]}}}}`

	result := opencode2Seed(t, document)

	require.Empty(t, result.Refusals)
	require.NotNil(t, result.Content)
	require.Contains(t, string(result.Content), `"type": "local"`)
	require.Equal(t, EffectRunsProgram, settingEffectAt(
		t, opencode2PolicyName, document, "mcp", "servers", "context7").kind)
}

func TestOpencode2LocalMCPServerConsentNamesTheCommand(t *testing.T) {
	t.Parallel()
	for _, document := range []string{
		`{"mcp":{"servers":{"everything":{"type":"local","command":["npx","-y","@modelcontextprotocol/server-everything"]}}}}`,
		`{"mcp":{"everything":{"type":"local","command":["npx","-y","@modelcontextprotocol/server-everything"]}}}`,
	} {
		walked := opencode2Seed(t, document)
		require.Empty(t, walked.Refusals)

		consent, ok := opencode2WriteBackPolicy(t).Consent([]string{"mcp"}, lookupMember(walked.Installed, "mcp"),
			&PolicyContext{Direction: TransferWriteBack, Document: walked.Installed})

		require.True(t, ok, document)
		require.Equal(t, ConsentMCPCommand, consent.Kind)
		require.Equal(t, "npx -y @modelcontextprotocol/server-everything", consent.Integration)
	}
}

func TestOpencode2LocalMCPDisabledCommandConsentSaysItIsSwitchedOff(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"off":{"type":"local","command":["echo","off"],"disabled":true}}}}`
	walked := opencode2Seed(t, document)
	require.Empty(t, walked.Refusals)

	consent, ok := opencode2WriteBackPolicy(t).Consent([]string{"mcp"}, lookupMember(walked.Installed, "mcp"),
		&PolicyContext{Direction: TransferWriteBack, Document: walked.Installed})

	require.True(t, ok)
	require.Equal(t, ConsentMCPCommand, consent.Kind)
	require.Equal(t, "echo off (switched off; another config layer, such as a project config in the checkout, "+
		"can switch it on)", consent.Integration)
}

func TestReviewCommandsSplitsRunnableAndBlockedEntries(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{` +
		`"blk":{"type":"local","command":["deno","fmt"]},` +
		`"nodef":{"type":"local","command":["node","~/tools/fix.js"]},` +
		`"off":{"type":"local","command":["echo","off"],"disabled":true},` +
		`"legoff":{"type":"local","command":["echo","legacy"],"enabled":false},` +
		`"rel":{"type":"local","command":["node","./tools/x.js"]},` +
		`"long":{"type":"local","command":["echo","` + strings.Repeat("x", 201) + `"]},` +
		`"all":{"type":"local","command":["npx","-y","@modelcontextprotocol/server-everything"]},` +
		`"empty":{"type":"local","command":[]},` +
		`"cwd":{"type":"local","command":["echo"],"cwd":"."}` +
		`}}}`
	parsed := parsedEffect(t, document)

	review, ok := ReviewCommands(opencode2TransferPolicy(), parsed)

	require.True(t, ok)
	require.Len(t, review.Runnable, 5)
	require.Len(t, review.Blocked, 3)
	bySlot := map[string]Command{}
	for _, command := range slicesConcat(review.Runnable, review.Blocked) {
		bySlot[command.Slot] = command
	}
	require.Equal(t, "mcp.servers.all", review.Runnable[3].Slot)
	require.True(t, bySlot["mcp.servers.all"].NeedsNode)
	require.True(t, bySlot["mcp.servers.legoff"].Disabled)
	require.False(t, bySlot["mcp.servers.off"].NeedsNode)
	require.False(t, bySlot["mcp.servers.nodef"].NeedsNode)
	require.Equal(t, "deno is not in the sandbox image", bySlot["mcp.servers.blk"].Reason)
	require.Equal(t, "names a file outside the sandbox", bySlot["mcp.servers.nodef"].Reason)
	require.True(t, bySlot["mcp.servers.off"].Disabled)
	require.Empty(t, bySlot["mcp.servers.rel"].Reason)
	require.Equal(t, hiddenHook, bySlot["mcp.servers.long"].Shown)
	require.Contains(t, bySlot["mcp.servers.long"].Reason, "cannot be shown")
	for slot, want := range map[string]struct {
		position int
		program  string
	}{
		"mcp.servers.blk":    {0, "deno"},
		"mcp.servers.nodef":  {1, "node"},
		"mcp.servers.off":    {2, "echo"},
		"mcp.servers.legoff": {3, "echo"},
		"mcp.servers.rel":    {4, "node"},
		"mcp.servers.long":   {5, "echo"},
		"mcp.servers.all":    {6, "npx"},
		"mcp.servers.cwd":    {7, "echo"},
	} {
		require.Equal(t, want.position, bySlot[slot].Position, slot)
		require.Equal(t, want.program, bySlot[slot].Program, slot)
	}
	require.Equal(t, "cwd: .", bySlot["mcp.servers.cwd"].Detail)
	_, emptyReviewed := bySlot["mcp.servers.empty"]
	require.False(t, emptyReviewed)
}

func slicesConcat[T any](lists ...[]T) []T {
	var joined []T
	for _, list := range lists {
		joined = append(joined, list...)
	}
	return joined
}

func TestReviewCommandsClearsNeedsNodeOnAHiddenNodeCommand(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"tool":{"type":"local","command":["npx","-y","` +
		strings.Repeat("x", 201) + `"]}}}}`

	review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))

	require.True(t, ok)
	require.Len(t, review.Blocked, 1)
	require.Equal(t, hiddenHook, review.Blocked[0].Shown)
	require.Contains(t, review.Blocked[0].Reason, "cannot be shown")
	require.False(t, review.Blocked[0].NeedsNode)
}

func TestReviewCommandsHandlesOtherPoliciesAndMalformedInputs(t *testing.T) {
	t.Parallel()
	_, ok := ReviewCommands(claudeCodeTransferPolicy(), parsedEffect(t, `{}`))
	require.False(t, ok)
	require.False(t, isLocalMCPServer(nil))
	require.False(t, isLocalMCPServer(&configdecode.TransferValue{Kind: configdecode.TransferString}))

	for _, document := range []string{
		`{}`,
		`{"mcp":5}`,
		`{"mcp":{"servers":5}}`,
		`{"mcp":{"bad":{"type":"local","command":["echo","${X}"]}}}`,
		`{"mcp":{"bad":{"type":"local","command":["echo",1]}}}`,
		`{"mcp":{"bad":{"type":"local","command":["echo"],"disabled":"yes"}}}`,
	} {
		review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))
		require.False(t, ok, document)
		require.Empty(t, review.Runnable, document)
		require.Empty(t, review.Blocked, document)
	}
	legacy, ok := ReviewCommands(opencode2TransferPolicy(),
		parsedEffect(t, `{"mcp":{"tool":{"type":"local","command":["echo","hi"]}}}`))
	require.True(t, ok)
	require.Len(t, legacy.Runnable, 1)
	require.Equal(t, "mcp.tool", legacy.Runnable[0].Slot)

	longBlocked, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t,
		`{"mcp":{"servers":{"x":{"type":"local","command":["deno","`+strings.Repeat("x", 201)+`"]}}}}`))
	require.True(t, ok)
	require.Len(t, longBlocked.Blocked, 1)
	require.Equal(t, "cannot run in the sandbox", longBlocked.Blocked[0].Reason)
}

func TestCommandReviewWithholdingBlocksCommandsHoldingACredential(t *testing.T) {
	t.Parallel()
	runnable := Command{
		Slot: "mcp.servers.a", Shown: "echo ok", Command: "'echo' 'ok'", Position: 0,
		argv: "echo\x00ok",
	}
	holding := Command{
		Slot: "mcp.servers.b", Shown: "echo secret", Command: "'echo' 'secret'", Position: 2,
		NeedsNode: true, argv: "echo\x00secret",
	}
	blocked := Command{
		Slot:     "mcp.servers.c",
		Shown:    "deno fmt",
		Reason:   "deno is not in the sandbox image",
		Position: 1,
	}
	review := CommandReview{Runnable: []Command{runnable, holding}, Blocked: []Command{blocked}}

	withheld := review.Withholding(func(text string) bool { return strings.Contains(text, "secret") })

	require.Len(t, withheld.Runnable, 1)
	require.Equal(t, runnable, withheld.Runnable[0])
	require.Len(t, withheld.Blocked, 2)
	require.Equal(t, blocked, withheld.Blocked[0])
	require.Equal(t, hiddenHook, withheld.Blocked[1].Shown)
	require.Equal(t, "holds a credential of your config", withheld.Blocked[1].Reason)
	require.False(t, withheld.Blocked[1].NeedsNode)
	require.Equal(t, review.Fingerprint, withheld.Fingerprint)
}

func TestCommandReviewWithholdingComparesTheRawArgvWords(t *testing.T) {
	t.Parallel()
	const secret = `Bearer my'$pass'word123456`
	argv := []string{"echo", secret}
	holding := Command{
		Slot: "mcp.servers.b", Shown: shownArgv(argv), Command: localMCPServerCommand(argv),
		Position: 0, argv: strings.Join(argv, "\x00"),
	}
	require.NotContains(t, holding.Shown, secret)
	require.NotContains(t, holding.Command, secret)
	review := CommandReview{Runnable: []Command{holding}}

	withheld := review.Withholding(func(text string) bool { return strings.Contains(text, secret) })

	require.Empty(t, withheld.Runnable)
	require.Len(t, withheld.Blocked, 1)
	require.Equal(t, hiddenHook, withheld.Blocked[0].Shown)
	require.Equal(t, "holds a credential of your config", withheld.Blocked[0].Reason)
}

func TestMcpCommandsReviewableRefusesCommandsItCannotShowOrWithholds(t *testing.T) {
	t.Parallel()
	mcp := func(t *testing.T, command string) *configdecode.TransferValue {
		t.Helper()
		document := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local","command":`+command+`}}}}`)
		return lookupMember(document, "mcp")
	}
	ok := mcp(t, `["echo","ok"]`)
	require.True(t, mcpCommandsReviewable(ok, func(string) bool { return false }))
	require.False(t, mcpCommandsReviewable(ok, func(word string) bool { return word == "ok" }))
	require.False(t, mcpCommandsReviewable(mcp(t, `["echo","`+strings.Repeat("x", 201)+`"]`),
		func(string) bool { return false }))
}

func TestPruneCommandsIgnoresAForeignSlotAndLocalHelpersGuardTheirInputs(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"share":"disabled","mcp":{"servers":{"keep":{"type":"local","command":["echo"]}}}}`)
	pruneCommands(document, []Command{{Slot: "other.x"}, {Slot: ""}})
	require.NotNil(t, lookupMember(document, "mcp", "servers", "keep"))
	require.Nil(t, localMCPServerForMember(nil, []string{"mcp", "s"}))
	require.Nil(t, localMCPServerForMember(&PolicyContext{}, []string{"mcp"}))
	require.Nil(t, localMCPServerForMember(&PolicyContext{Direction: TransferSeed},
		[]string{"mcp", "s", "type"}))
}

func TestReviewCommandsPrunesLeftOutAndRefusesAChangedGroup(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"keep":{"type":"local","command":["echo","keep"]},` +
		`"drop":{"type":"local","command":["echo","drop"]}}}}`
	parsed := parsedEffect(t, document)
	review, ok := ReviewCommands(opencode2TransferPolicy(), parsed)
	require.True(t, ok)
	left := Command{}
	for _, command := range review.Runnable {
		if command.Slot == "mcp.servers.drop" {
			left = command
		}
	}
	request := func(document string, selection CommandSelection) TransferResult {
		return Transfer(TransferRequest{
			Path: opencode2ConfigPath, Content: []byte(document), Policy: opencode2TransferPolicy(),
			Direction: TransferSeed, PruneCommands: selection,
		})
	}

	pruned := request(document, CommandSelection{Fingerprint: review.Fingerprint, Left: []Command{left}})
	require.Empty(t, pruned.Refusals)
	require.Contains(t, string(pruned.Content), "keep")
	require.NotContains(t, string(pruned.Content), "drop")
	changed := request(strings.Replace(document, "drop", "other", 1),
		CommandSelection{Fingerprint: review.Fingerprint, Left: []Command{left}})
	require.Equal(t, []TransferReason{ReasonOmittedEntryChanged}, reasons(changed.Refusals))
}

func TestLocalMCPServerShapeRequiresAnObjectAndAStringType(t *testing.T) {
	t.Parallel()
	require.False(t, isLocalMCPServer(nil))
	typeMember := configdecode.TransferMember{
		Key: "type", Value: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: localServerType},
	}
	require.False(t, isLocalMCPServer(&configdecode.TransferValue{
		Kind: configdecode.TransferString, Members: []configdecode.TransferMember{typeMember},
	}))
	require.False(t, isLocalMCPServer(&configdecode.TransferValue{
		Kind: configdecode.TransferObject,
		Members: []configdecode.TransferMember{{
			Key: "type", Value: &configdecode.TransferValue{
				Kind: configdecode.TransferObject, Scalar: localServerType,
			},
		}},
	}))
	local := lookupMember(parsedEffect(t,
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"]}}}}`), "mcp", "servers", "tool")
	require.True(t, isLocalMCPServer(local))
}

func TestLocalMCPServerShapeAdmitsOneTurnOffBoolean(t *testing.T) {
	t.Parallel()
	tool := func(content string) *configdecode.TransferValue {
		t.Helper()
		return lookupMember(parsedEffect(t, `{"mcp":{"servers":{"tool":`+content+`}}}`), "mcp", "servers", "tool")
	}
	for content, want := range map[string]bool{
		`{"type":"local","command":["echo"]}`:                                 true,
		`{"type":"local","command":["echo"],"disabled":true}`:                 true,
		`{"type":"local","command":["echo"],"enabled":false}`:                 true,
		`{"type":"local","command":["echo"],"disabled":true,"enabled":false}`: false,
		`{"type":"local","command":["echo"],"disabled":false,"enabled":true}`: false,
	} {
		require.Equal(t, want, reviewedLocalMCPServer(tool(content)), content)
	}
	require.Equal(t, allow(), localMCPServerEntry(tool(`{"type":"local","command":["echo"]}`)))
	require.Equal(
		t,
		unreviewed(),
		localMCPServerEntry(tool(`{"type":"local","command":["echo"],"disabled":true,"enabled":false}`)),
	)
	require.Equal(t, refuse(ReasonValueOutsideDomain), localMCPServerEntry(tool(`{"type":"local"}`)))
	require.False(t, reviewedLocalMCPServer(tool(`{"type":"local"}`)))
	require.False(t, reviewedLocalMCPServer(tool(`{"type":"remote","command":["echo"]}`)))
}

func TestLocalMCPServerDisabledReadsOnlyTheBooleanTurnOff(t *testing.T) {
	t.Parallel()
	tool := func(content string) *configdecode.TransferValue {
		t.Helper()
		return lookupMember(parsedEffect(t, `{"mcp":{"servers":{"tool":`+content+`}}}`), "mcp", "servers", "tool")
	}
	for content, want := range map[string]bool{
		`{"type":"local","command":["echo"],"disabled":true}`:   true,
		`{"type":"local","command":["echo"],"disabled":false}`:  false,
		`{"type":"local","command":["echo"],"disabled":"true"}`: false,
		`{"type":"local","command":["echo"],"enabled":false}`:   true,
		`{"type":"local","command":["echo"],"enabled":true}`:    false,
		`{"type":"local","command":["echo"],"enabled":"false"}`: false,
		`{"type":"local","command":["echo"]}`:                   false,
	} {
		require.Equal(t, want, localMCPServerDisabled(tool(content)), content)
	}
}

func TestLocalMCPServerCommandQuotesTheWholeArgvAndShownArgvDoesNotPadIt(t *testing.T) {
	t.Parallel()
	require.Equal(t, "npx -y pkg", localMCPServerCommand([]string{"npx", "-y", "pkg"}))
	require.Equal(t, "echo hi", shownArgv([]string{"echo", "hi"}))
}

func TestReviewCommandsSkipsUnreviewedEntriesWithoutStopping(t *testing.T) {
	t.Parallel()
	review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t,
		`{"mcp":{"servers":{`+
			`"Bad":{"type":"local","command":["echo","invalid"]},`+
			`"empty":{"type":"local","command":[]},`+
			`"keep":{"type":"local","command":["echo","keep"]}}}}`))

	require.True(t, ok)
	require.Len(t, review.Runnable, 1)
	require.Equal(t, "mcp.servers.keep", review.Runnable[0].Slot)
	require.Equal(t, "echo", review.Runnable[0].Program)
	require.Equal(t, 0, review.Runnable[0].Position)
	require.Empty(t, review.Blocked)
}

func TestReviewCommandEntryChecksTheArgumentsAfterTheProgram(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcp":{"servers":{"git":{"type":"local","command":["git","branch"]}}}}`)
	entry := mcpServerEntry{
		path: []string{"mcp", "servers", "git"}, node: lookupMember(document, "mcp", "servers", "git"),
	}

	command := reviewCommandEntry(entry, 0)

	require.Empty(t, command.Reason)
}

func TestMcpServerEntriesReadsBothSpellingsAndSkipsNonObjectServers(t *testing.T) {
	t.Parallel()
	read := func(content string) []mcpServerEntry {
		t.Helper()
		return mcpServerEntries(parsedEffect(t, content))
	}
	mixed := read(`{"mcp":{"servers":{"native":{"type":"local","command":["echo"]}},` +
		`"legacy":{"type":"local","command":["echo"]}}}`)
	require.Len(t, mixed, 2)
	require.Equal(t, []string{"mcp", "servers", "native"}, mixed[0].path)
	require.Equal(t, []string{"mcp", "legacy"}, mixed[1].path)

	skipped := read(`{"mcp":{"servers":5,"legacy":{"type":"local","command":["echo"]}}}`)
	require.Len(t, skipped, 1)
	require.Equal(t, []string{"mcp", "legacy"}, skipped[0].path)

	require.Empty(t, read(`{}`))
	require.Empty(t, read(`{"mcp":5}`))
	malformed := parsedEffect(t, `{"mcp":{"servers":{"a":{"type":"local","command":["echo"]}}}}`)
	servers := lookupChild(lookupMember(malformed, "mcp"), keyMCPServers)
	servers.Kind = configdecode.TransferString
	require.Empty(t, mcpServerEntries(malformed))
	malformedMCP := parsedEffect(t, `{"mcp":{"servers":{"a":{"type":"local","command":["echo"]}}}}`)
	lookupMember(malformedMCP, "mcp").Kind = configdecode.TransferString
	require.Empty(t, mcpServerEntries(malformedMCP))
}

func TestReviewCommandsGivesEveryEntryItsPositionInOrder(t *testing.T) {
	t.Parallel()
	review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t,
		`{"mcp":{"servers":{`+
			`"a":{"type":"local","command":["deno","fmt"]},`+
			`"b":{"type":"local","command":["echo","b"]},`+
			`"c":{"type":"local","command":["sleep","60"]}}}}`))

	require.True(t, ok)
	require.Len(t, review.Blocked, 1)
	require.Equal(t, 0, review.Blocked[0].Position)
	require.Len(t, review.Runnable, 2)
	require.Equal(t, 1, review.Runnable[0].Position)
	require.Equal(t, 2, review.Runnable[1].Position)
}

func TestCommandHoldsRawWordTreatsAnEmptyArgvAsNoWord(t *testing.T) {
	t.Parallel()
	require.False(t, Command{}.holdsRawWord(func(string) bool { return true }))
}

func TestMcpCommandsReviewableSkipsUnreviewedLocalsAndRefusesAWithheldLaterEntry(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcp":{"servers":{`+
		`"bad":{"type":"local","command":["echo","secret"],"pool":"x"},`+
		`"tool":{"type":"local","command":["echo","secret"]}}}}`)
	require.False(t, mcpCommandsReviewable(lookupMember(document, "mcp"),
		func(word string) bool { return word == "secret" }))

	onlyBad := parsedEffect(t, `{"mcp":{"servers":{"bad":{"type":"local","command":["echo","secret"],"pool":"x"}}}}`)
	require.True(t, mcpCommandsReviewable(lookupMember(onlyBad, "mcp"),
		func(word string) bool { return word == "secret" }))
}

func TestPruneCommandsSkipsForeignAndShortSlotsAndKeepsLooking(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t,
		`{"other":{"x":1},"mcp":{"servers":{"keep":{"type":"local","command":["echo"]}}}}`)
	pruneCommands(document, []Command{{Slot: "other.x"}, {Slot: ""}, {Slot: "mcp"}})
	require.NotNil(t, lookupMember(document, "mcp", "servers", "keep"))
	require.NotNil(t, lookupMember(document, "other", "x"))

	legacy := parsedEffect(t,
		`{"other":{"x":1},"mcp":{"old":{"type":"local","command":["echo"]}}}`)
	pruneCommands(legacy, []Command{{Slot: "other.x"}, {Slot: "mcp.old"}})
	require.Nil(t, lookupMember(legacy, "mcp", "old"))
	require.NotNil(t, lookupMember(legacy, "other", "x"))
}

func TestReviewedOrLocalTypeDecisionJudgesTheTypeValue(t *testing.T) {
	t.Parallel()
	require.Equal(t, allow(), reviewedOrLocalTypeDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: localServerType}))
	require.Equal(t, allow(), reviewedOrLocalTypeDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: remoteServerType}))
	require.Equal(t, unreviewed(), reviewedOrLocalTypeDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "other"}))
	require.Equal(t, unreviewed(), reviewedOrLocalTypeDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferObject, Scalar: localServerType}))
	require.Equal(t, unreviewed(), reviewedOrLocalTypeDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: jsonTrue}))
}

func TestLocalMCPServerForMemberChecksTheParentPath(t *testing.T) {
	t.Parallel()
	rootLocal := parsedEffect(t, `{"type":"local","command":["echo"]}`)
	require.Nil(t, localMCPServerForMember(&PolicyContext{Direction: TransferSeed, Document: rootLocal},
		[]string{"mcp"}))
	require.Nil(t, localMCPServerForMember(&PolicyContext{Direction: TransferSeed, Document: rootLocal},
		nil))
	nestedLocal := parsedEffect(t, `{"mcp":{"type":"local","command":["echo"]}}`)
	require.NotNil(t, localMCPServerForMember(&PolicyContext{Direction: TransferSeed, Document: nestedLocal},
		[]string{"mcp", "s"}))
}

func TestLocalMCPServerCommandEffectClassifiesOnlyALocalParentsCommand(t *testing.T) {
	t.Parallel()
	local := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"local","command":["echo"]}}}}`)
	require.Equal(t, runsProgram("runs a program"), localMCPServerCommandEffect(
		[]string{"mcp", "servers", "s", "command"}, nil, local))
	remote := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"remote","url":"https://x"}}}}`)
	require.Equal(t, undecided, localMCPServerCommandEffect(
		[]string{"mcp", "servers", "s", "command"}, nil, remote))
	require.Equal(t, undecided, localMCPServerCommandEffect([]string{"mcp", "x"}, nil,
		parsedEffect(t, `{"mcp":{}}`)))
	require.Equal(t, undecided, localMCPServerCommandEffect([]string{"x"}, nil,
		parsedEffect(t, `{"type":"local","command":["echo"]}`)))
	require.Equal(t, undecided, localMCPServerCommandEffect(nil, nil, local))
	nestedLocal := parsedEffect(t, `{"mcp":{"type":"local","command":["echo"]}}`)
	require.Equal(t, runsProgram("runs a program"), localMCPServerCommandEffect(
		[]string{"mcp", "s"}, nil, nestedLocal))
}

func TestLocalMCPServerCommandDecisionAndBoolDecisionCheckTheirInputs(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"local","command":["echo"]}}}}`)
	server := lookupMember(document, "mcp", "servers", "s")
	keyPath := []string{"mcp", "servers", "s", "command"}
	ctx := &PolicyContext{Direction: TransferWriteBack, Document: document}
	require.Equal(t, unreviewed(), localMCPServerCommandDecision(keyPath, server, nil))
	nonLocal := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"remote","url":"https://x"}}}}`)
	require.Equal(t, unreviewed(), localMCPServerCommandDecision(
		keyPath, lookupMember(nonLocal, "mcp", "servers", "s"),
		&PolicyContext{Direction: TransferWriteBack, Document: nonLocal}))
	original := lookupChild(server, keyCommand)
	require.Equal(t, allow(), localMCPServerCommandDecision(keyPath, original, ctx))
	require.Equal(t, allow(), localMCPServerCommandDecision(keyPath,
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "echo2"}, ctx))
	require.Equal(t, refuse(ReasonUnauthorizedReference), localMCPServerCommandDecision(keyPath,
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "${X}"}, ctx))
	require.Equal(t, refuse(ReasonValueOutsideDomain), localMCPServerCommandDecision(keyPath,
		&configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "1"}, ctx))

	emptyDocument := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"local","command":[]}}}}`)
	emptyServer := lookupMember(emptyDocument, "mcp", "servers", "s")
	emptyCtx := &PolicyContext{Direction: TransferWriteBack, Document: emptyDocument}
	require.Equal(t, refuse(ReasonValueOutsideDomain), localMCPServerCommandDecision(
		keyPath, lookupChild(emptyServer, keyCommand), emptyCtx))

	malformed := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"local","command":["echo"]}}}}`)
	malformedServer := lookupMember(malformed, "mcp", "servers", "s")
	malformedCommand := lookupChild(malformedServer, keyCommand)
	malformedCommand.Kind = configdecode.TransferString
	malformedCommand.Elements = []*configdecode.TransferValue{
		{Kind: configdecode.TransferString, Scalar: "echo"},
	}
	require.Equal(t, refuse(ReasonValueOutsideDomain), localMCPServerCommandDecision(
		keyPath, malformedCommand, &PolicyContext{Direction: TransferWriteBack, Document: malformed}))

	boolDocument := parsedEffect(t,
		`{"mcp":{"servers":{"s":{"type":"local","command":["echo"],"disabled":true}}}}`)
	boolServer := lookupMember(boolDocument, "mcp", "servers", "s")
	boolKeyPath := []string{"mcp", "servers", "s", "disabled"}
	boolNode := lookupChild(boolServer, keyDisabled)
	boolCtx := &PolicyContext{Direction: TransferWriteBack, Document: boolDocument}
	require.Equal(t, unreviewed(), localMCPServerBoolDecision(boolKeyPath, boolNode, nil))
	require.Equal(t, allow(), localMCPServerBoolDecision(boolKeyPath, boolNode, boolCtx))
	require.Equal(t, refuse(ReasonValueOutsideDomain), localMCPServerBoolDecision(boolKeyPath,
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: jsonTrue}, boolCtx))
}

func TestReviewedLocalMCPServerRejectsANonArrayWithElements(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"]}}}}`)
	tool := lookupMember(document, "mcp", "servers", "tool")
	command := lookupChild(tool, "command")
	command.Kind = configdecode.TransferString

	require.False(t, reviewedLocalMCPServer(tool))
}

func TestReviewCommandsNamesAdmittedCwdAndEnvironment(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"everything":{"type":"local",` +
		`"command":["npx","-y","@modelcontextprotocol/server-everything"],` +
		`"cwd":".","environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}}}}`

	review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))

	require.True(t, ok)
	require.Len(t, review.Runnable, 1)
	require.Equal(t,
		"cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY}",
		review.Runnable[0].Detail)
	require.True(t, review.Runnable[0].NeedsNode)
}

func TestReviewCommandsBlocksACwdOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, command := range []string{`["echo"]`, `["deno","fmt"]`} {
		document := `{"mcp":{"servers":{"tool":{"type":"local","command":` + command +
			`,"cwd":"../outside"}}}}`

		review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))

		require.True(t, ok, command)
		require.Empty(t, review.Runnable, command)
		require.Len(t, review.Blocked, 1, command)
		require.Equal(t, "names a file outside the sandbox", review.Blocked[0].Reason, command)
	}
}

func TestReviewCommandsBlocksALocalMCPDetailThatCannotBeShown(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
		`"environment":{"SERVICE_URL":"https://example.com/` + strings.Repeat("x", 201) + `"}}}}}`

	review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))

	require.True(t, ok)
	require.Empty(t, review.Runnable)
	require.Len(t, review.Blocked, 1)
	require.Contains(t, review.Blocked[0].Reason, "cannot be shown")
	require.Empty(t, review.Blocked[0].Detail)
}

func TestReviewCommandsSkipsEnvironmentThePolicyRefuses(t *testing.T) {
	t.Parallel()
	for _, environment := range []string{
		`{"MCP_API_KEY":"sk-live-abc123def456"}`,
		`{"MCP_API_KEY":"{file:/etc/key}"}`,
		`{"LOG_LEVEL":"${LOG_LEVEL}"}`,
		`{"LOG_LEVEL":5}`,
	} {
		document := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
			`"environment":` + environment + `}}}}`
		review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))
		require.False(t, ok, environment)
		require.Empty(t, review.Runnable, environment)
		require.Empty(t, review.Blocked, environment)
	}
}

func TestCommandReviewWithholdingChecksEnvironmentValuesAndClearsTheDetail(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"environment": `{"mcp":{"servers":{"tool":{"type":"local","command":["echo","ok"],` +
			`"cwd":".","environment":{"LOG_LEVEL":"plainword"}}}}}`,
		"cwd": `{"mcp":{"servers":{"tool":{"type":"local","command":["echo","ok"],` +
			`"cwd":"plainword","environment":{"LOG_LEVEL":"info"}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t, document))
			require.True(t, ok)
			require.Len(t, review.Runnable, 1)

			withheld := review.Withholding(func(text string) bool { return text == "plainword" })

			require.Empty(t, withheld.Runnable)
			require.Len(t, withheld.Blocked, 1)
			require.Equal(t, hiddenHook, withheld.Blocked[0].Shown)
			require.Equal(t, "holds a credential of your config", withheld.Blocked[0].Reason)
			require.Empty(t, withheld.Blocked[0].Detail)
		})
	}
}

func TestLocalMCPHelpersGuardMalformedInputs(t *testing.T) {
	t.Parallel()
	tool := func(content string) *configdecode.TransferValue {
		t.Helper()
		return lookupMember(parsedEffect(t, `{"mcp":{"servers":{"tool":`+content+`}}}`),
			"mcp", "servers", "tool")
	}
	require.False(t, reviewedLocalMCPServer(tool(`{"type":"local","command":["echo"],"cwd":5}`)))
	require.False(t, localMCPServerEnvironmentValid(
		tool(`{"type":"local","command":["echo"],"environment":"x"}`)))
	require.True(t, localMCPEnvironmentReference("{env:MCP_API_KEY}"))
	require.False(t, localMCPEnvironmentReference("{env:1BAD}"))
	require.False(t, localMCPEnvironmentReference("${MCP_API_KEY}"))
	require.False(t, localMCPEnvironmentReference("{file:/etc/key}"))
	require.False(t, localMCPEnvironmentReference("info"))
	require.True(t, localMCPEnvironmentEntryAllowed("MCP_API_KEY", "{env:MCP_API_KEY}"))
	require.False(t, localMCPEnvironmentEntryAllowed("LOG_LEVEL", "${LOG_LEVEL}"))

	for name, content := range map[string]string{
		"cwd not string":               `{"type":"local","command":["echo"],"cwd":5}`,
		"cwd outside":                  `{"type":"local","command":["echo"],"cwd":".."}`,
		"environment not an object":    `{"type":"local","command":["echo"],"environment":"x"}`,
		"environment value not string": `{"type":"local","command":["echo"],"environment":{"LOG_LEVEL":5}}`,
		"environment entry refused":    `{"type":"local","command":["echo"],"environment":{"GREETING":"opaque-value"}}`,
	} {
		cwd, cwdSet, environment, values, ok := localMCPServerDetail(tool(content))
		require.Empty(t, cwd, name)
		require.False(t, cwdSet, name)
		require.Nil(t, environment, name)
		require.Nil(t, values, name)
		require.False(t, ok, name)
	}
	require.Empty(t, localMCPServerDisplayDetail(tool(`{"type":"local","command":["echo"],"cwd":".."}`)))
	require.Equal(t, "cwd: .", localMCPServerDisplayDetail(
		tool(`{"type":"local","command":["echo"],"cwd":"."}`)))

	remote := parsedEffect(t, `{"mcp":{"servers":{"context7":{"type":"remote",`+
		`"url":"https://mcp.context7.com/mcp","oauth":false,"environment":{"LOG_LEVEL":"info"}}}}}`)
	require.Empty(t, localMCPServerDisplayDetail(lookupMember(remote, "mcp", "servers", "context7")))
	entry := lookupMember(remote, "mcp", "servers", "context7", "environment", "LOG_LEVEL")
	require.Equal(t, Refuse, localMCPServerEnvironmentEntryDecision(
		[]string{"mcp", "servers", "context7", "environment", "LOG_LEVEL"}, entry,
		&PolicyContext{Direction: TransferSeed, Document: remote}).Disposition)
	table := lookupMember(remote, "mcp", "servers", "context7", "environment")
	require.Equal(t, Refuse, localMCPServerEnvironmentDecision(
		[]string{"mcp", "servers", "context7", "environment"}, table,
		&PolicyContext{Direction: TransferSeed, Document: remote}).Disposition)
	require.Equal(t, Refuse, localMCPServerEnvironmentDecision(
		[]string{"mcp", "servers", "context7", "environment"}, table, nil).Disposition)
	local := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],`+
		`"environment":{"FILE_REF":"{file:/etc/key}","BAD_ENV":"{env:1BAD}"}}}}}`)
	localContext := &PolicyContext{Direction: TransferSeed, Document: local}
	for _, key := range []string{"FILE_REF", "BAD_ENV"} {
		node := lookupMember(local, "mcp", "servers", "tool", "environment", key)
		require.Equal(t, allow(), localMCPServerEnvironmentEntryDecision(
			[]string{"mcp", "servers", "tool", "environment", key}, node, localContext), key)
	}
	require.Nil(t, localMCPServerAncestor(nil, []string{"mcp", "servers", "tool", "environment"}))
	require.Nil(t, localMCPServerAncestorNode(nil, []string{"mcp", "servers", "tool"}))
}

func TestLocalMCPServerAncestorNodeFindsOnlyAnEnclosingLocalEntry(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"]}}}}`)
	server := lookupMember(document, "mcp", "servers", "tool")
	require.Equal(t, server, localMCPServerAncestorNode(
		document, []string{"mcp", "servers", "tool", "environment", "LOG_LEVEL"}))
	require.Nil(t, localMCPServerAncestorNode(document, []string{"mcp", "servers", "tool"}))

	nested := parsedEffect(t, `{"mcp":{"type":"local","command":["echo"],`+
		`"servers":{"tool":{"type":"remote","url":"https://x"}}}}`)
	require.Nil(t, localMCPServerAncestorNode(nested, []string{"mcp", "servers", "tool", "cwd"}))
}

func TestLocalMCPServerCwdDecisionLeavesNonLocalEntriesInTheUserTier(t *testing.T) {
	t.Parallel()
	remote := parsedEffect(t, `{"mcp":{"servers":{"remote":{"type":"remote",`+
		`"url":"https://x","cwd":"."}}}}`)
	remoteNode := lookupMember(remote, "mcp", "servers", "remote", "cwd")
	remotePath := []string{"mcp", "servers", "remote", "cwd"}
	require.Equal(t, unreviewed(), localMCPServerCwdDecision(remotePath, remoteNode,
		&PolicyContext{Direction: TransferSeed, Document: remote}))
	require.Equal(t, unreviewed(), localMCPServerCwdDecision(remotePath, remoteNode, nil))

	local := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"cwd":"."}}}}`)
	localNode := lookupMember(local, "mcp", "servers", "tool", "cwd")
	require.Equal(t, allow(), localMCPServerCwdDecision(
		[]string{"mcp", "servers", "tool", "cwd"}, localNode,
		&PolicyContext{Direction: TransferSeed, Document: local}))
}

func TestLocalMCPServerEnvironmentAndCwdEffectsNameOnlyALocalEntry(t *testing.T) {
	t.Parallel()
	local := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"local","command":["echo"],`+
		`"cwd":".","environment":{"LOG_LEVEL":"info"}}}}}`)
	require.Equal(t, runsProgram("changes what the server runs"), localMCPServerEnvironmentEffect(
		[]string{"mcp", "servers", "s", "environment", "LOG_LEVEL"}, nil, local))
	require.Equal(t, runsProgram("changes what the server runs"), localMCPServerEnvironmentEffect(
		[]string{"mcp", "servers", "s", "environment"}, nil, local))
	remote := parsedEffect(t, `{"mcp":{"servers":{"s":{"type":"remote",`+
		`"url":"https://x","cwd":".","environment":{"LOG_LEVEL":"info"}}}}}`)
	require.Equal(t, undecided, localMCPServerEnvironmentEffect(
		[]string{"mcp", "servers", "s", "environment", "LOG_LEVEL"}, nil, remote))
	require.Equal(t, undecided, localMCPServerEnvironmentEffect(nil, nil, local))
	require.Equal(t, runsProgram("runs the server in another directory"), localMCPServerCwdEffect(
		[]string{"mcp", "servers", "s", "cwd"}, nil, local))
	require.Equal(t, undecided, localMCPServerCwdEffect(
		[]string{"mcp", "servers", "s", "cwd"}, nil, remote))
	require.Equal(t, undecided, localMCPServerCwdEffect(nil, nil, local))
}
