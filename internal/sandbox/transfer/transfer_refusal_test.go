package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const refusedFile = "~/.config/opencode/opencode.jsonc"

func refusal(reason TransferReason, location ...string) TransferRefusal {
	return TransferRefusal{Reason: reason, Location: location, Offset: 7}
}

func TestRefusalPrecedence(t *testing.T) {
	t.Parallel()
	tiers := [][]TransferReason{
		{ReasonHarnessUnsupported, ReasonUnsupportedFormat},
		{ReasonInvalidSyntax, ReasonLimitExceeded, ReasonAmbiguousDocument},
		{
			ReasonExcludedPath, ReasonCredentialUnclassified, ReasonUnauthorizedReference,
			ReasonCredentialConflict, ReasonDependencyMissing, ReasonMCPHeaderUnsupported,
			ReasonCredentialEndpointPort,
		},
		{ReasonWriteBackChanged, ReasonBaselineMissing},
		{ReasonValueOutsideDomain},
		{ReasonUnsupportedPath},
		{ReasonUnsupportedFile},
	}
	for higher := range tiers {
		for lower := higher + 1; lower < len(tiers); lower++ {
			for _, high := range tiers[higher] {
				for _, low := range tiers[lower] {
					got, ok := Highest([]TransferRefusal{refusal(low), refusal(high)})
					require.True(t, ok)
					require.Equal(t, high, got.Reason, "%s over %s", high, low)
				}
			}
		}
	}
	for _, tier := range tiers {
		for _, earlier := range tier {
			for _, later := range tier {
				got, _ := Highest([]TransferRefusal{refusal(earlier, "first"), refusal(later, "second")})
				require.Equal(t, []string{"first"}, got.Location, "%s and %s share a tier", earlier, later)
			}
		}
	}
	first, _ := Highest([]TransferRefusal{refusal(ReasonExcludedPath, "a"), refusal(ReasonDependencyMissing, "b")})
	require.Equal(t, []string{"a"}, first.Location, "a tier's first refusal in document order")
	_, ok := Highest(nil)
	require.False(t, ok)
}

func TestRenderNeverCarriesInputText(t *testing.T) {
	t.Parallel()
	for reason := range refusalRank {
		for _, direction := range []Direction{TransferSeed, TransferWriteBack} {
			text := Render(refusedFile, "opencode2", direction, []TransferRefusal{refusal(reason, "mcp", "<key 1>")})

			require.NotEmpty(t, text, reason)
			require.NotContains(t, text, "byte", reason)
		}
	}
}

func TestRenderAnUnsupportedPathOffersTheUserScopeAndTier(t *testing.T) {
	t.Parallel()

	text := Render(
		refusedFile,
		"opencode2",
		TransferSeed,
		[]TransferRefusal{refusal(ReasonUnsupportedPath, "mcp", "<key 1>")},
	)

	require.Equal(t, "Did not copy `~/.config/opencode/opencode.jsonc` into this repo's agent config: it holds "+
		"settings outside the reviewed transfer policy (first: `mcp.<key 1>`). Your host file is unchanged. Copy "+
		"the settings you need into your user config's `opencode2/` directory, or allow the paths with "+
		"`learn.safe-key-patterns`.", text)
}

func TestRenderACredentialNeverOffersAPattern(t *testing.T) {
	t.Parallel()
	for _, reason := range []TransferReason{ReasonExcludedPath, ReasonCredentialUnclassified} {
		text := Render(
			refusedFile,
			"opencode2",
			TransferSeed,
			[]TransferRefusal{refusal(reason, "provider", "<key 1>")},
		)

		require.Contains(t, text, "it holds a credential (at `provider.<key 1>`)")
		require.Contains(t, text, "env.secret.yaml")
		require.NotContains(t, text, "learn.safe-key-patterns")
		require.NotContains(t, text, "Copy the settings")
	}
}

func TestRenderAnUnauthorizedReferenceNeitherCallsItACredentialNorOffersAPattern(t *testing.T) {
	t.Parallel()

	text := Render(
		refusedFile,
		"opencode2",
		TransferSeed,
		[]TransferRefusal{refusal(ReasonUnauthorizedReference, "<key 1>")},
	)

	require.Contains(t, text, "uses a reference")
	require.Contains(t, text, "(at `<key 1>`)")
	require.NotContains(t, text, "credential")
	require.NotContains(t, text, "learn.safe-key-patterns")
}

func TestRenderACredentialForAnotherPortNamesTheWayOut(t *testing.T) {
	t.Parallel()
	refusals := []TransferRefusal{refusal(ReasonCredentialEndpointPort, "provider", "<key 1>", "options", "apiKey")}

	require.Equal(t, "Did not copy `~/.config/opencode/opencode.jsonc`: the credential (at "+
		"`provider.<key 1>.options.apiKey`) is for an endpoint on a port other than 443. The sandbox inserts "+
		"secrets only into HTTPS requests on port 443, so it would never authenticate there. Use an endpoint on "+
		"port 443, or remove the credential. Your host file is unchanged.",
		Render(refusedFile, "opencode2", TransferSeed, refusals))
	require.Empty(t, RenderBaseline("opencode2", ReasonCredentialEndpointPort))
}

func TestRenderAnUnsupportedHarness(t *testing.T) {
	t.Parallel()

	text := Render(refusedFile, "codex", TransferSeed, []TransferRefusal{refusal(ReasonHarnessUnsupported)})

	require.Equal(t, "Did not copy `~/.config/opencode/opencode.jsonc`: automatic config transfer is not "+
		"available for codex. Set the settings you need in your user config's `codex/` directory.", text)
}

func TestRenderAGenericReasonWithItsLocation(t *testing.T) {
	t.Parallel()

	text := Render(
		refusedFile,
		"opencode2",
		TransferSeed,
		[]TransferRefusal{refusal(ReasonValueOutsideDomain, "share")},
	)

	require.Equal(t, "Did not copy `~/.config/opencode/opencode.jsonc`: a value is outside what the transfer "+
		"policy admits (at `share`). Change or remove the value, then import again. Your host file is unchanged.", text)
	require.Empty(t, Render(refusedFile, "opencode2", TransferSeed, nil))
}

func TestRenderReportsDistinctRefusedPathsWithoutUnboundedOutput(t *testing.T) {
	t.Parallel()
	refusals := []TransferRefusal{
		refusal(ReasonValueOutsideDomain, "mcp", "servers", "context7", "oauth"),
		refusal(ReasonExcludedPath, "mcp", "servers", "context7", "headers"),
		refusal(ReasonValueOutsideDomain, "mcp", "servers", "context7", "oauth"),
		refusal(ReasonValueOutsideDomain, "plugins"),
		refusal(ReasonValueOutsideDomain, "share"),
		refusal(ReasonValueOutsideDomain, "model"),
		refusal(ReasonValueOutsideDomain, "small_model"),
	}
	for _, direction := range []Direction{TransferSeed, TransferWriteBack} {
		text := Render(refusedFile, "opencode2", direction, refusals)
		require.Contains(t, text, "it holds a credential (at `mcp.servers.context7.headers`)")
		require.Contains(
			t,
			text,
			"Other refusals: a value is outside what the transfer policy admits (at `mcp.servers.context7.oauth`)",
		)
		require.Contains(t, text, "(at `plugins`)")
		require.Contains(t, text, "(at `model`); further paths omitted.")
		require.NotContains(t, text, "small_model")
	}
}

func TestRenderAWriteBackNamesTheManagedFileAndNoPattern(t *testing.T) {
	t.Parallel()

	text := Render("opencode2/opencode.jsonc", "opencode2", TransferWriteBack,
		[]TransferRefusal{refusal(ReasonUnsupportedPath, "<key 1>")})

	require.Equal(t, "Did not update the managed `opencode2/opencode.jsonc`: it holds settings outside the "+
		"reviewed transfer policy (at `<key 1>`). It stays as it was. To unblock it, remove it, or set it in "+
		"your user config's `opencode2/` directory.", text)
	require.NotContains(t, text, "learn.safe-key-patterns")
}

// A saved pattern never imports a plugin or a hook, so the text does not
// suggest one.
func TestRenderSuggestsNoPatternForASettingEachImportAsksAbout(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"plugin", "plugins", "hooks"} {
		text := Render(refusedFile, "x", TransferSeed, []TransferRefusal{refusal(ReasonUnsupportedPath, key)})

		require.Contains(t, text, "or import in a terminal and answer the questions about them", key)
		require.NotContains(t, text, "learn.safe-key-patterns", key)
	}
	for _, order := range [][]string{{"plugins", "command"}, {"command", "plugins"}} {
		text := Render(refusedFile, "x", TransferSeed, []TransferRefusal{
			refusal(ReasonUnsupportedPath, order[0]), refusal(ReasonUnsupportedPath, order[1]),
		})

		require.Contains(t, text, "or allow the paths with `learn.safe-key-patterns`, except `hooks`, `plugin` and "+
			"`plugins`: import in a terminal and answer the questions about those; a saved pattern does not import them. "+
			"They are asked once nothing else refuses the import.")
	}
	mixed := Render(refusedFile, "x", TransferSeed, []TransferRefusal{
		refusal(ReasonUnsupportedPath, "command"), refusal(ReasonUnsupportedFile, "plugins"),
	})
	require.NotContains(t, mixed, "import in a terminal", "only an unsupported path is asked about")
	require.False(t, ConsentedPerImport(nil))
	require.False(t, ConsentedPerImport([]string{"tools", "plugins"}))
}

func TestRenderBaselineOncePerAgent(t *testing.T) {
	t.Parallel()

	missing := RenderBaseline("opencode2", ReasonBaselineMissing)

	require.Contains(t, missing, "launch baseline was not recorded")
	require.Contains(t, missing, "Resolve the problem shown in the launch or provisioning warning")
	require.Contains(t, missing, "before starting opencode2 again with learn mode")
	require.NotContains(t, missing, "(at ")
	require.Empty(t, RenderBaseline("opencode2", ReasonUnsupportedPath))
}

func TestRenderUnitRefusalWithoutAnOverlapKeepsItsFileAndReason(t *testing.T) {
	t.Parallel()
	refusal := UnitRefusal{File: unitJSON, Refusal: FileRefusal(ReasonAmbiguousDocument)}

	require.Equal(t, unitJSON+": ambiguous-document", RenderUnitRefusal(refusal))
}

func TestRenderUnitRefusalForAnOverlapNamesTheReviewedPathPartAndBaselineRecovery(t *testing.T) {
	t.Parallel()
	refusal := UnitRefusal{
		File:            unitJSONC,
		ConflictingFile: unitJSON,
		Refusal: TransferRefusal{
			Reason:   ReasonAmbiguousDocument,
			Location: []string{"provider"},
		},
	}

	text := RenderUnitRefusal(refusal)
	require.Equal(t, "the setting under `provider` is set in more than one config file: `"+unitJSON+
		"` and `"+unitJSONC+"`. Keep it (under either spelling) in only one of the config files, then start a new "+
		"learning session to record a baseline.", text)
	require.NotContains(t, text, "warning")
}

func TestRenderUnitRefusalFallsBackWhenOverlapMetadataIsIncomplete(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal UnitRefusal
		want    string
	}{
		"missing conflicting file": {
			refusal: UnitRefusal{File: unitJSON, Refusal: FileRefusal(ReasonAmbiguousDocument)},
			want:    unitJSON + ": ambiguous-document",
		},
		"missing setting": {
			refusal: UnitRefusal{File: unitJSONC, ConflictingFile: unitJSON, Refusal: FileRefusal(ReasonAmbiguousDocument)},
			want: "the setting is set in more than one config file: `" + unitJSON + "` and `" + unitJSONC +
				"`. Keep it (under either spelling) in only one of the config files, then start a new learning session to " +
				"record a baseline.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, RenderUnitRefusal(tc.refusal))
		})
	}
}

func TestRenderUnitRefusalForSameFileSpellingsNamesTheFileAndBaselineRecovery(t *testing.T) {
	t.Parallel()
	refusal := UnitRefusal{
		File:            unitJSONC,
		ConflictingFile: unitJSONC,
		Refusal: TransferRefusal{
			Reason:   ReasonAmbiguousDocument,
			Location: []string{"permissions"},
			Offset:   -1,
		},
	}

	require.Equal(t, "the setting under `permissions` has conflicting spellings in `"+unitJSONC+
		"`. Keep it (under either spelling) in only one of the config files, then start a new learning session to "+
		"record a baseline.", RenderUnitRefusal(refusal))
}

func TestRenderNeverSuggestsAPatternForANonObjectRoot(t *testing.T) {
	t.Parallel()
	result := Transfer(TransferRequest{
		Path: ".config/other/settings.json", Content: []byte(`[1]`), Policy: tierOnlyPolicy{},
		Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: nil,
	})

	text := Render("settings.json", "opencode2", TransferSeed, result.Refusals)
	require.NotContains(t, text, "learn.safe-key-patterns")
}

func TestRenderNamesAHostScopeMismatchAsSuch(t *testing.T) {
	t.Parallel()

	text := Render("f.json", "opencode2", TransferSeed,
		[]TransferRefusal{{Reason: ReasonCredentialConflict, Location: nil, Offset: 0}})
	require.Contains(t, text, "host scope")
}

func TestRenderStatesALocationOnlyWhenThereIsOne(t *testing.T) {
	t.Parallel()
	render := func(reason TransferReason, location ...string) string {
		return Render("f.json", "opencode2", TransferSeed,
			[]TransferRefusal{{Reason: reason, Location: location, Offset: 0}})
	}

	require.NotContains(t, render(ReasonUnsupportedPath), "(first:")
	require.Contains(t, render(ReasonUnsupportedPath, "a"), "(first: `a`)")
	require.NotContains(t, render(ReasonValueOutsideDomain), " (at")
	require.Contains(t, render(ReasonUnauthorizedReference, "a"),
		"it uses a reference (`{env:…}`, `{file:…}`, or `${…}`) (at `a`) that the transfer policy does not authorize")
}

func TestFileRefusalNamesNoLocationAndNoOffset(t *testing.T) {
	t.Parallel()

	require.Equal(t, TransferRefusal{Reason: ReasonExcludedPath, Location: nil, Offset: -1},
		FileRefusal(ReasonExcludedPath))
}

func TestRenderSkipsRefusalsWithoutALocationAndOmitsFurtherPathsOnce(t *testing.T) {
	t.Parallel()
	refusals := []TransferRefusal{
		refusal(ReasonExcludedPath, "headers"),
		refusal(ReasonValueOutsideDomain),
	}
	for _, key := range []string{"one", "two", "three", "four", "five", "six"} {
		refusals = append(refusals, refusal(ReasonValueOutsideDomain, key))
	}

	text := Render(refusedFile, "opencode2", TransferSeed, refusals)

	require.Contains(t, text, "(at `one`)")
	require.Equal(t, 1, strings.Count(text, "further paths omitted"))
	require.NotContains(t, text, "(at `six`)", "nothing is listed after the omission")
	require.NotContains(t, text, "policy admits;")
}

func TestRenderAnUnsupportedMCPHeaderNamesTheServerTheReasonAndTheNextStep(t *testing.T) {
	t.Parallel()

	text := Render(refusedFile, "opencode2", TransferSeed,
		[]TransferRefusal{refusal(ReasonMCPHeaderUnsupported, "mcp", "servers", "jira", "headers", "Cookie")})

	require.Contains(t, text, "`mcp.servers.jira.headers.Cookie`")
	require.Contains(t, text, "an MCP header")
	require.NotContains(t, text, "holds a credential")
	require.Contains(t, text, "`env.secret.yaml`")
	require.Contains(t, text, "`header_fields`")
	require.Contains(t, text, "`{env:NAME}`")
}

func TestRenderAnUnsupportedMCPHeaderOnWriteBackSaysToRestoreTheReference(t *testing.T) {
	t.Parallel()

	text := Render(refusedFile, "opencode2", TransferWriteBack,
		[]TransferRefusal{refusal(ReasonMCPHeaderUnsupported, "mcp", "servers", "jira", "headers", "Authorization")})

	require.Contains(t, text, "`mcp.servers.jira.headers.Authorization`")
	require.Contains(t, text, "Restore the reference")
	require.NotContains(t, text, "holds an MCP header")
}

func TestRenderEveryReasonNamesTheSettingAndANextStep(t *testing.T) {
	t.Parallel()
	const userDir = "your user config's `claude/` directory"
	steps := map[TransferReason]struct{ seed, writeBack string }{
		ReasonHarnessUnsupported: {
			"Set the settings you need in " + userDir + ".",
			"set the settings you need in " + userDir,
		},
		ReasonUnsupportedFormat: {
			"Set the settings you need in " + userDir + ".",
			"set the settings you need in " + userDir,
		},
		ReasonUnsupportedFile: {
			"Set the settings you need in " + userDir + ".",
			"set the settings you need in " + userDir,
		},
		ReasonUnsupportedPath: {"Copy the settings you need into " + userDir, "remove it, or set it in " + userDir},
		ReasonInvalidSyntax:   {"Fix its syntax, then import again.", "fix its syntax"},
		ReasonAmbiguousDocument: {
			"Remove the duplicate or ambiguous construct, then import again.",
			"remove the duplicate or ambiguous construct",
		},
		ReasonLimitExceeded: {
			"Make it smaller or less deeply nested, then import again.", "make it smaller or less deeply nested",
		},
		ReasonSplitMCPServer: {"declare each server in one file", "declare each server in one file"},
		ReasonExcludedPath: {
			"Remove the setting from the config, then import again;",
			"remove the credential and declare it as a secret in `env.secret.yaml`",
		},
		ReasonCredentialUnclassified: {
			"Remove it from the config and declare it there, then import again.",
			"remove the credential and declare it as a secret in `env.secret.yaml`",
		},
		ReasonMCPHeaderUnsupported: {"Remove or correct the header", "Restore the reference"},
		ReasonCredentialEndpointPort: {
			"Use an endpoint on port 443, or remove the credential.",
			"use an endpoint on port 443, or remove the credential",
		},
		ReasonCredentialConflict: {"Keep one credential per provider and per secret name", "keep one credential per"},
		ReasonDependencyMissing: {
			"Declare the secret in `env.secret.yaml`, then import again.", "declare the secret in `env.secret.yaml`",
		},
		ReasonUnauthorizedReference: {
			"Remove it, or move the value into a secret", "remove the reference, or move the value into a secret",
		},
		ReasonValueOutsideDomain: {"Change or remove the value, then import again.", "change or remove the value"},
		ReasonOmittedEntryChanged: {
			"Leave the config unchanged while the import asks, then import again.",
			"leave the config unchanged while the import asks",
		},
		ReasonWriteBackChanged: {
			"set a new value in the project's `.agents-sandbox/claude/` directory",
			"undo that change, or make it yourself: set a new value in the project's `.agents-sandbox/claude/` " +
				"directory, or delete a removed setting from the agents-sandbox config that sets it",
		},
		ReasonBaselineMissing: {
			"Resolve the problem shown in the launch or provisioning warning before starting the agent again with learn mode, then import again.",
			"resolve the problem shown in the launch or provisioning warning before starting the agent again with learn mode",
		},
	}
	require.Len(t, steps, len(refusalRank))
	for reason := range refusalRank {
		refusals := []TransferRefusal{refusal(reason, "env", "TOKEN")}

		seed := Render("settings.json", "claude-code", TransferSeed, refusals)
		writeBack := Render("settings.json", "claude-code", TransferWriteBack, refusals)

		require.Contains(t, seed, steps[reason].seed, reason)
		require.Contains(t, writeBack, steps[reason].writeBack, reason)
		require.NotContains(t, seed+writeBack, "claude-code/", reason)
		if reason != ReasonHarnessUnsupported && reason != ReasonSplitMCPServer {
			require.Contains(t, seed, "env.TOKEN", reason)
			require.Contains(t, writeBack, "env.TOKEN", reason)
		}
	}
}

func TestRefusalLocationsShowSafeKeyNames(t *testing.T) {
	t.Parallel()

	shown := seedFixture(t, `{"theme":"dark","ghp_16C7e42F292c6912E7710c838347Ae178B4a":1,"Has Space":2}`)

	require.Equal(t, []string{"theme", "<key 1>", "<key 2>"}, locations(shown.Refusals))

	credential := seedFixture(t, `{"apiKey":"hunter2hunter2","nested":{"x-hunter2hunter2":1}}`)

	require.NotContains(t, strings.Join(locations(credential.Refusals), " "), "hunter2")
}

// A name the policy spells or shows stays visible though it is no plain name.
func TestRefusalLocationsShowPolicyNamesThatAreNoPlainNames(t *testing.T) {
	t.Parallel()

	static := opencode2Seed(t, `{"$schema":"https://example.com/config.json"}`)
	shown := opencode2Seed(t, mcpHeaderDocument(`{"X.Cookie":"session-AAAAAAAAAAAAAAAA","Cookie":"a"}`), "mcp.**")
	comparison := writeBackComparison{policy: opencode2WriteBackPolicy(t), file: "opencode.jsonc"}
	written := comparison.refusal([]string{"mcp", "servers", "jira", "headers", "X.Trace"})

	require.Equal(t, []string{"$schema"}, locations(static.Refusals))
	require.Contains(t, locations(shown.Refusals), "mcp.servers.jira.headers.X.Cookie")
	require.Equal(t, []string{"mcp", "servers", "jira", "headers", "X.Trace"}, written.Refusal.Location)
}

func TestWriteBackRefusalLocationHidesAKeyHoldingACredential(t *testing.T) {
	t.Parallel()
	comparison := writeBackComparison{policy: opencode2WriteBackPolicy(t), file: "opencode.jsonc"}
	comparison.walked.credentials = []readback.Credential{{Value: "plainvalue42"}}

	refused := comparison.refusal([]string{"mcp", "x-plainvalue42"})

	require.Equal(t, []string{"mcp", "<key 1>"}, refused.Refusal.Location)
}

func TestRenderNamesTheDirectoryOfAnUnregisteredAgentByItsName(t *testing.T) {
	t.Parallel()

	text := Render("f.json", "unregistered", TransferSeed, []TransferRefusal{refusal(ReasonUnsupportedFile)})

	require.Contains(t, text, "`unregistered/` directory")
}

func TestRefusalLocationsHideNamesHoldingAnOpaqueRun(t *testing.T) {
	t.Parallel()
	for name, shown := range map[string]bool{
		"skipDangerousModePermissionPrompt": true,
		"enableAllProjectMcpServers":        true,
		"maxMCPOutputTokens":                true,
		"a_long_but_separated_setting_name": true,
		"deadbeefcafebabe":                  false,
		"xkqzjvwmpfhtrbnd":                  false,
		"XKQZJVWMPFHTRBND":                  false,
		"kJhGfDsAqWeRtYuIoP":                false,
		"tok-9f86d081884c7d659a2f":          false,
		// The mean word length that still reads as wording, and one below it.
		"AbcDefGhiJklMnoPqr": true,
		"AbcDeAbcDeAbcDeAb":  false,
		// Every run counts, not only the first.
		"enableAllProjectMcpServers_deadbeefcafebabe": false,
	} {
		require.Equal(t, shown, PrintableName(name), name)
	}

	require.True(t, holdsOpaqueRun("enableProjectServers2Now"), "a digit, though the wording is camelCase")

	result := seedFixture(t, `{"deadbeefcafebabe":1}`)

	require.Equal(t, []string{"<key 1>"}, locations(result.Refusals))
}

func TestRefusalLocationsHideAPolicyShownNameHoldingAnOpaqueRun(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t, `{"mcp":{"servers":{"deadbeefcafebabe":{"type":"remote",`+
		`"url":"https://mcp.example.com/m","headers":{"Cookie":"session-AAAAAAAAAAAAAAAA"}}}}}`, "mcp.**")
	comparison := writeBackComparison{policy: opencode2WriteBackPolicy(t), file: "opencode.jsonc"}
	written := comparison.refusal([]string{"mcp", "servers", "deadbeefcafebabe"})

	require.NotEmpty(t, result.Refusals)
	require.NotContains(t, strings.Join(locations(result.Refusals), " "), "deadbeef")
	require.Equal(t, []string{"mcp", "servers", "<key 1>"}, written.Refusal.Location)
}

// A key that spells a credential of a setting the walk never classifies, or
// drops, or finds in another member, is not printed.
func TestRefusalLocationsHideAKeyEqualToAnyCredentialOfTheUnit(t *testing.T) {
	t.Parallel()
	const password = "correcthorse"
	removed := Transfer(TransferRequest{
		Path: ".config/opencode/opencode.json", Policy: tierOnlyPolicy{}, Direction: TransferSeed, UserPatterns: nil,
		DeclaredEnvVars: nil, LeftOut: [][]string{{"first"}},
		Content: []byte(`{"first":{"password":"` + password + `"},"` + password + `":1}`),
	})
	other, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"password":"`+password+`"}`), readback.MaxHashedBytes)
	require.NoError(t, err)
	elsewhere := Transfer(TransferRequest{
		Path: ".config/opencode/opencode.json", Policy: tierOnlyPolicy{}, Direction: TransferSeed, UserPatterns: nil,
		DeclaredEnvVars: nil, UnitDocuments: []*configdecode.TransferDocument{other},
		Content: []byte(`{"` + password + `":1}`),
	})

	for _, result := range []TransferResult{removed, elsewhere} {
		require.NotEmpty(t, result.Refusals)
		require.NotContains(t, strings.Join(locations(result.Refusals), " "), password)
	}
}

func TestWriteBackHidesAKeyEqualToACredentialOfASetAsideSetting(t *testing.T) {
	t.Parallel()

	result := writeBackOf(t, `{}`, `{"unreviewed":{"password":"correcthorse"},"correcthorse":true}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, []string{"unreviewed", "<key 1>"}, result.LeftOut)
}

// A header the policy shows by name is still hidden when it spells a credential.
func TestRefusalLocationsHideAHeaderNameEqualToItsCredential(t *testing.T) {
	t.Parallel()

	for _, patterns := range [][]string{nil, {"mcp.**"}} {
		result := opencode2Seed(t, mcpHeaderDocument(`{"plainvalue42":"Bearer plainvalue42"}`), patterns...)

		require.NotEmpty(t, result.Refusals)
		require.NotContains(t, strings.Join(locations(result.Refusals), " "), "plainvalue42")
	}
}

func TestRenderAWriteBackCollisionNamesBothSettings(t *testing.T) {
	t.Parallel()
	text := Render(unitJSONC, "opencode2", TransferWriteBack, []TransferRefusal{{
		Reason:   ReasonExcludedPath,
		Location: []string{"provider", "openrouter", "name"},
		Offset:   -1,
		Collision: &Collision{
			Member: false, SourceFile: unitJSON,
			SourcePath: []string{"provider", "anthropic", "options", "apiKey"},
		},
	}})

	require.Contains(t, text, "the value at `provider.openrouter.name` has the same value as the credential at "+
		"`provider.anthropic.options.apiKey` in `"+unitJSON+"`")
	require.Contains(t, text, "It stays as it was. To unblock it, remove the credential and declare it as a secret in "+
		"`env.secret.yaml`.")
}

func TestRefusalDetailNamesACollisionOnlyForAnExcludedPath(t *testing.T) {
	t.Parallel()
	collision := &Collision{
		Member: false, SourceFile: unitJSON, SourcePath: []string{"provider", "anthropic", "options", "apiKey"},
	}
	excluded := TransferRefusal{
		Reason:    ReasonExcludedPath,
		Location:  []string{"provider", "openrouter", "name"},
		Offset:    -1,
		Collision: collision,
	}
	other := TransferRefusal{
		Reason: ReasonUnsupportedPath, Location: []string{"provider", "openrouter", "name"}, Offset: -1,
		Collision: collision,
	}

	require.Equal(t, collisionClause(excluded), refusalDetail(excluded))
	require.NotContains(t, refusalDetail(excluded), ReasonMeaning(ReasonExcludedPath))
	require.Equal(t, ReasonMeaning(ReasonUnsupportedPath)+locationClause(other.Location), refusalDetail(other))
	require.NotContains(t, refusalDetail(other), "same value")
}

func TestRenderAPrimaryCollisionIsOnlyForAnExcludedPath(t *testing.T) {
	t.Parallel()
	text := Render(unitJSONC, "opencode2", TransferSeed, []TransferRefusal{{
		Reason:   ReasonCredentialUnclassified,
		Location: []string{"provider", "x"},
		Offset:   -1,
		Collision: &Collision{
			Member: false, SourceFile: unitJSON, SourcePath: []string{"provider", "y", "options", "apiKey"},
		},
	}})

	require.Contains(t, text, "it holds a credential (at `provider.x`)")
	require.NotContains(t, text, "same value")
}

func TestRenderAWriteBackCollisionEscapesTheFileNameAndStaysExcludedOnly(t *testing.T) {
	t.Parallel()
	collision := &Collision{
		Member: false, SourceFile: unitJSON, SourcePath: []string{"provider", "anthropic", "options", "apiKey"},
	}
	file := "bad\x1bname.json"
	excluded := TransferRefusal{
		Reason:    ReasonExcludedPath,
		Location:  []string{"provider", "openrouter", "name"},
		Offset:    -1,
		Collision: collision,
	}

	text := Render(file, "opencode2", TransferWriteBack, []TransferRefusal{excluded})

	require.Contains(
		t,
		text,
		"Did not update the managed `"+termio.EscapeControl(file)+"`: "+collisionClause(excluded)+".",
	)
	require.NotContains(t, text, "\x1b")

	other := TransferRefusal{
		Reason: ReasonUnsupportedPath, Location: []string{"provider", "openrouter", "name"}, Offset: -1,
		Collision: collision,
	}
	otherText := Render("f.json", "opencode2", TransferWriteBack, []TransferRefusal{other})
	require.Contains(t, otherText, ReasonMeaning(ReasonUnsupportedPath)+locationClause(other.Location))
	require.NotContains(t, otherText, "same value")
}

func TestRenderAnExcludedPathDoesNotSuggestAReference(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t, `{"provider":{"openai":{"options":{"headers":{"X-Tenant":"{env:TENANT}"}}}}}`)
	text := Render("opencode.json", "opencode2", TransferSeed, result.Refusals)

	require.Contains(t, text, "(at `provider.openai.options.headers`)")
	require.Contains(t, text, "Remove the setting from the config, then import again; a secret reference in its "+
		"place is not taken either.")
}

// The session need not have changed anything: the declaration's host decides.
func TestRenderAWriteBackForAnUncoveredSecretNamesItsHost(t *testing.T) {
	t.Parallel()
	const variable = "ANTHROPIC_API_KEY"
	document := parsedEffect(t, `{"env":{"`+variable+`":"${`+variable+`}"}}`)
	decision := claudePlaceholderDecision(lookupMember(document, "env", variable), &PolicyContext{
		Direction: TransferWriteBack, Document: document,
		DeclaredEnvVars:     map[string][]string{variable: {"llm.example.com"}},
		LiteralPlaceholders: map[string]bool{variable: true},
	}, variable, claudeAPIKeyHeader)

	text := Render("settings.json", "claude-code", TransferWriteBack, []TransferRefusal{{
		Reason: decision.Reason, Meaning: decision.Meaning, Location: []string{"env", variable}, Offset: -1,
	}})

	require.Contains(t, text, "does not cover the endpoint (at `env."+variable+"`)")
	require.Contains(t, text, "add it to that secret's `host` in `env.secret.yaml`")
	require.NotContains(t, text, "undo that change")
}
