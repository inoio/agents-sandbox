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
		"environment": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"environment":{"LOG_LEVEL":"info"}}}}}`,
			ReasonValueOutsideDomain,
		},
		"legacy environment": {
			`{"mcp":{"tool":{"type":"local","command":["echo"],"environment":{"LOG_LEVEL":"info"}}}}`,
			ReasonValueOutsideDomain,
		},
		"cwd": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"cwd":"."}}}}`,
			ReasonUnsupportedPath,
		},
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
	require.Len(t, review.Runnable, 4)
	require.Len(t, review.Blocked, 3)
	bySlot := map[string]Command{}
	for _, command := range slicesConcat(review.Runnable, review.Blocked) {
		bySlot[command.Slot] = command
	}
	require.Equal(t, "mcp.servers.all", review.Runnable[3].Slot)
	require.True(t, bySlot["mcp.servers.all"].NeedsNode)
	require.True(t, bySlot["mcp.servers.legoff"].Disabled)
	require.Equal(t, "deno is not in the sandbox image", bySlot["mcp.servers.blk"].Reason)
	require.Equal(t, "names a file outside the sandbox", bySlot["mcp.servers.nodef"].Reason)
	require.True(t, bySlot["mcp.servers.off"].Disabled)
	require.Empty(t, bySlot["mcp.servers.rel"].Reason)
	require.Equal(t, hiddenHook, bySlot["mcp.servers.long"].Shown)
	require.Contains(t, bySlot["mcp.servers.long"].Reason, "cannot be shown")
	_, emptyReviewed := bySlot["mcp.servers.empty"]
	require.False(t, emptyReviewed)
	_, cwdReviewed := bySlot["mcp.servers.cwd"]
	require.False(t, cwdReviewed)
}

func slicesConcat[T any](lists ...[]T) []T {
	var joined []T
	for _, list := range lists {
		joined = append(joined, list...)
	}
	return joined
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
		Slot: "mcp.servers.b", Shown: "echo secret", Command: "'echo' 'secret'", Position: 1,
		argv: "echo\x00secret",
	}
	blocked := Command{
		Slot:     "mcp.servers.c",
		Shown:    "deno fmt",
		Reason:   "deno is not in the sandbox image",
		Position: 2,
	}
	review := CommandReview{Runnable: []Command{runnable, holding}, Blocked: []Command{blocked}}

	withheld := review.Withholding(func(text string) bool { return strings.Contains(text, "secret") })

	require.Len(t, withheld.Runnable, 1)
	require.Equal(t, runnable, withheld.Runnable[0])
	require.Len(t, withheld.Blocked, 2)
	require.Equal(t, hiddenHook, withheld.Blocked[0].Shown)
	require.Equal(t, "holds a credential of your config", withheld.Blocked[0].Reason)
	require.False(t, withheld.Blocked[0].NeedsNode)
	require.Equal(t, blocked, withheld.Blocked[1])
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
