package transfer

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

const tokenShapedKey = "sk-live-abcdefghijklmnopqrstuvwxyz0123456789"

// seedDeclared transfers document through the opencode2 policy with declared
// secrets that carry the launcher's ${NAME} placeholder.
func seedDeclared(t *testing.T, document string, declared map[string][]string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path:                opencode2ConfigPath,
		Content:             []byte(document),
		Policy:              opencode2TransferPolicy(),
		Direction:           TransferSeed,
		UserPatterns:        nil,
		DeclaredEnvVars:     declared,
		LiteralPlaceholders: literalPlaceholders(declared),
	})
}

func TestTransferReplacesAStaticKeyAtItsLocation(t *testing.T) {
	t.Parallel()
	const document = `{"provider":{"x":{"name":"X","options":{"baseURL":"https://api.x.example/v1","apiKey":"` +
		tokenShapedKey + `"},"npm":"@ai-sdk/openai-compatible"}}}`

	result := seedDeclared(t, document, nil)

	require.Empty(t, result.Refusals)
	require.Equal(t, []readback.Credential{{
		Kind: readback.CredentialStatic, Source: opencode2ConfigPath, Provider: "x", EnvVar: "X_API_KEY",
		Hosts: []string{"api.x.example"}, Value: tokenShapedKey, Path: []string{"provider", "x", "options", "apiKey"},
	}}, result.Credentials)
	content := string(result.Content)
	require.NotContains(t, content, tokenShapedKey)
	require.Contains(t, content, `"apiKey": "${X_API_KEY}"`)
	require.Less(t, strings.Index(content, `"name"`), strings.Index(content, `"options"`))
	require.Less(t, strings.Index(content, `"options"`), strings.Index(content, `"npm"`))
	require.Equal(t, []string{"X_API_KEY"}, result.Dependencies)
	original := lookupMember(result.Original, "provider", "x", "options", "apiKey")
	require.NotNil(t, original)
	require.Equal(t, tokenShapedKey, original.Scalar, "the original keeps the literal")
}

func TestTransferRefusesAnEqualValueElsewhere(t *testing.T) {
	t.Parallel()
	const literal = "plainkey42"
	document := `{"provider":{"x":{"name":"` + literal + `","options":{"baseURL":"https://api.x.example/v1",` +
		`"apiKey":"` + literal + `"}}}}`

	result := seedDeclared(t, document, nil)

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	require.Empty(t, result.Content)
	require.Empty(t, result.Credentials)
	wantCollisions := []PlainTextCollision{{
		Occurrence: PlainTextOccurrence{
			File: opencode2ConfigPath, Path: []string{"provider", "x", "name"}, Member: false, Value: literal,
		},
		SourceFile: opencode2ConfigPath, SourcePath: []string{"provider", "x", "options", "apiKey"}, Value: literal,
	}}
	if diff := cmp.Diff(wantCollisions, result.PlainTextCollisions); diff != "" {
		t.Errorf("collisions (-want +got):\n%s", diff)
	}
}

func TestTransferReportsCollisionsOnTheResultWhenCollecting(t *testing.T) {
	t.Parallel()
	const literal = "plainkey42"
	document := `{"provider":{"x":{"name":"` + literal + `","options":{"baseURL":"https://api.x.example/v1",` +
		`"apiKey":"` + literal + `"}}}}`

	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath, Policy: opencode2TransferPolicy(), Direction: TransferSeed,
		UserPatterns: nil, DeclaredEnvVars: map[string][]string{}, Content: []byte(document),
		collectPlainTextCollisions: true,
	})

	require.Empty(t, result.Refusals)
	require.NotEmpty(t, result.Content)
	wantCollisions := []PlainTextCollision{{
		Occurrence: PlainTextOccurrence{
			File: opencode2ConfigPath, Path: []string{"provider", "x", "name"}, Member: false, Value: literal,
		},
		SourceFile: opencode2ConfigPath, SourcePath: []string{"provider", "x", "options", "apiKey"}, Value: literal,
	}}
	if diff := cmp.Diff(wantCollisions, result.PlainTextCollisions); diff != "" {
		t.Errorf("collisions (-want +got):\n%s", diff)
	}
}

func TestTransferStillRefusesPastAnApprovedOccurrence(t *testing.T) {
	t.Parallel()
	const literal = "plainvalue42"
	document := `{"provider":{"x":{"name":"` + literal + `","options":{"baseURL":"https://api.x.example/v1",` +
		`"apiKey":"` + literal + `"}},"y":{"name":"` + literal + `"}}}`
	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath, Policy: opencode2TransferPolicy(), Direction: TransferSeed,
		UserPatterns: nil, DeclaredEnvVars: map[string][]string{}, Content: []byte(document),
		PlainTextApprovals: []PlainTextOccurrence{{
			File: opencode2ConfigPath, Path: []string{"provider", "x", "name"}, Member: false, Value: literal,
		}},
	})

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	wantCollisions := []PlainTextCollision{{
		Occurrence: PlainTextOccurrence{
			File: opencode2ConfigPath, Path: []string{"provider", "y", "name"}, Member: false, Value: literal,
		},
		SourceFile: opencode2ConfigPath, SourcePath: []string{"provider", "x", "options", "apiKey"}, Value: literal,
	}}
	if diff := cmp.Diff(wantCollisions, result.PlainTextCollisions); diff != "" {
		t.Errorf("collisions (-want +got):\n%s", diff)
	}
}

func TestTransferRefusesAnUnresolvableProviderHost(t *testing.T) {
	t.Parallel()
	for _, document := range []string{
		`{"provider":{"local-only":{"options":{"apiKey":"k"}}}}`,
		`{"provider":{"azure":{"options":{"apiKey":"k"}}}}`,
	} {
		result := seedDeclared(t, document, nil)

		require.Equal(t, []TransferReason{ReasonCredentialUnclassified}, reasons(result.Refusals), document)
	}
}

func TestTransferAcceptsADeclaredReferenceOnlyAtAPIKey(t *testing.T) {
	t.Parallel()
	declared := map[string][]string{"X_API_KEY": {"other.example", "api.x.example"}}
	for reference, form := range map[string]ReferenceForm{"${X_API_KEY}": ReferenceDollar, "{env:X_API_KEY}": ReferenceEnv} {
		result := seedDeclared(t, `{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1",`+
			`"apiKey":"`+reference+`"}}}}`, declared)

		require.Empty(t, result.Refusals, reference)
		require.Equal(t, []CredentialReference{{
			Path: []string{"provider", "x", "options", "apiKey"}, Provider: "x", EnvVar: "X_API_KEY",
			Hosts: []string{"api.x.example"}, Host: "api.x.example", Form: form,
		}}, result.References, reference)
		require.Empty(t, result.Credentials)

		display := seedDeclared(t, `{"provider":{"x":{"name":"`+reference+`"}}}`, declared)
		require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(display.Refusals), reference)
	}
}

func TestTransferRefusesAFileReferenceAtAPIKey(t *testing.T) {
	t.Parallel()

	result := seedDeclared(t, `{"provider":{"openrouter":{"options":{"apiKey":"{file:/etc/key}"}}}}`, nil)

	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(result.Refusals))
}

func TestTransferRefusesAReferenceWithAWiderOrNarrowerScope(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"api.other.example", "x.example", "v1.api.x.example"} {
		result := seedDeclared(t, `{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1",`+
			`"apiKey":"${X_API_KEY}"}}}}`, map[string][]string{"X_API_KEY": {scope}})

		require.Equal(t, []TransferReason{ReasonCredentialConflict}, reasons(result.Refusals), scope)
	}
	wildcard := seedDeclared(t, `{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1",`+
		`"apiKey":"${X_API_KEY}"}}}}`, map[string][]string{"X_API_KEY": {"*.x.example"}})
	require.Empty(t, wildcard.Refusals)
}

func TestTransferSharesOneSecretAcrossProvidersOnOneHost(t *testing.T) {
	t.Parallel()
	const document = `{"provider":{` +
		`"a":{"options":{"baseURL":"https://gateway.example/v1","apiKey":"${GATEWAY_KEY}"}},` +
		`"b":{"options":{"baseURL":"https://gateway.example/v1","apiKey":"${GATEWAY_KEY}"}}}}`

	result := seedDeclared(t, document, map[string][]string{"GATEWAY_KEY": {"gateway.example"}})

	require.Empty(t, result.Refusals)
	require.Len(t, result.References, 2)
	require.Equal(t, []string{"GATEWAY_KEY"}, result.Dependencies)
}

func TestTransferListsIntroducedAndPreExistingReferencesAsDependencies(t *testing.T) {
	t.Parallel()
	const document = `{"provider":{` +
		`"openrouter":{"options":{"apiKey":"${OPENROUTER_API_KEY}"}},` +
		`"x":{"options":{"baseURL":"https://api.x.example/v1","apiKey":"literal-key"}}}}`

	result := seedDeclared(t, document, map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}})

	require.Empty(t, result.Refusals)
	require.Equal(t, []string{"OPENROUTER_API_KEY", "X_API_KEY"}, result.Dependencies)
}

func TestReferenceNameLexesTheThreeFormsAndAnUnterminatedOpening(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]struct {
		form ReferenceForm
		name string
		ok   bool
	}{
		"${X}":       {ReferenceDollar, "X", true},
		"{env:X}":    {ReferenceEnv, "X", true},
		"{file:/k}":  {ReferenceFile, "/k", true},
		"${X":        {ReferenceUnterminated, "", true},
		"{env:X} y}": {ReferenceUnterminated, "", true},
		"{file:":     {ReferenceUnterminated, "", true},
		"plain":      {0, "", false},
		"a ${X}":     {0, "", false},
	} {
		form, name, ok := referenceName(value)

		require.Equal(t, want.ok, ok, value)
		require.Equal(t, want.form, form, value)
		require.Equal(t, want.name, name, value)
	}
}

func TestReplaceTransferNodeNeedsAStringAtThePath(t *testing.T) {
	t.Parallel()
	result := seedDeclared(t, `{"a":{"b":"c"},"n":1}`, nil)
	require.NotNil(t, result.Original)
	document := result.Original

	require.False(t, replaceTransferNode(document, []string{"missing"}, "x"))
	require.False(t, replaceTransferNode(document, []string{"a", "b", "c"}, "x"))
	require.False(t, replaceTransferNode(document, []string{"n"}, "x"))
	require.False(t, replaceTransferNode(document, []string{"a"}, "x"))
	require.True(t, replaceTransferNode(document, []string{"a", "b"}, "x"))
	require.Equal(t, "x", lookupMember(result.Original, "a", "b").Scalar)
}

func TestTransferRefusesALiteralKeyThatRecursAsANumber(t *testing.T) {
	t.Parallel()

	result := seedDeclared(t, `{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1",`+
		`"apiKey":"12345678"},"models":{"m":{"limit":{"context":12345678}}}}}}`, nil)

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	require.Nil(t, result.Content)
}

func TestTransferRefusesALiteralKeyThatRecursAsABoolean(t *testing.T) {
	t.Parallel()

	result := seedDeclared(t, `{"snapshot":true,"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1",`+
		`"apiKey":"true"}}}}`, nil)

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	require.Nil(t, result.Content)
}

func TestDocumentContainsReadsBooleanAndNullScalars(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"a":[false,null]}`),
		readback.MaxHashedBytes,
	)
	require.NoError(t, err)

	require.True(t, DocumentContains(parsed, "false"))
	require.True(t, DocumentContains(parsed, "null"))
	require.False(t, DocumentContains(parsed, "true"))
	require.False(t, DocumentContains(nil, "false"), "a member that installs no document contains nothing")
}

func TestTransferRefusesALiteralThePolicyBindsToNoSecret(t *testing.T) {
	t.Parallel()

	result := seedFixture(t, `{"provider":{"x":{"options":{"apiKey":"sk-x-AAAAAAAA"}}}}`)

	require.Equal(t, []TransferRefusal{{Reason: ReasonCredentialUnclassified, Location: nil, Offset: -1}},
		result.Refusals)
	require.Empty(t, result.Credentials)
}

func TestDocumentContainsSearchesKeysAndElements(t *testing.T) {
	t.Parallel()
	parse := func(document string) *configdecode.TransferDocument {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
		require.NoError(t, err)
		return parsed
	}

	require.True(t, DocumentContains(parse(`{"a-secret-b":1}`), "secret"))
	require.True(t, DocumentContains(parse(`{"a":[1,["x-secret"]]}`), "secret"))
	require.True(t, DocumentContains(parse(`{"a":{"b":"secret"}}`), "secret"))
	require.False(t, DocumentContains(parse(`{"a":[1,true,null,"x"]}`), "secret"))
}

func TestCloneTransferDocumentCopiesEveryLevel(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"a":[{"b":"c"},"d"],"e":"f"}`), readback.MaxHashedBytes)
	require.NoError(t, err)
	before, err := configdecode.Encode(parsed)
	require.NoError(t, err)

	clone := cloneTransferDocument(parsed)
	encoded, err := configdecode.Encode(clone)
	require.NoError(t, err)
	require.Equal(t, before, encoded)
	clone.Root.Members[0].Value.Elements[0].Members[0].Value.Scalar = "changed"
	clone.Root.Members[0].Value.Elements[1].Scalar = "changed"

	after, err := configdecode.Encode(parsed)
	require.NoError(t, err)
	require.Equal(t, before, after, "the original is untouched")
}

func TestCredentialReferenceBoundBy(t *testing.T) {
	t.Parallel()
	reference := CredentialReference{EnvVar: "X_API_KEY", Host: "api.x.example", Form: ReferenceEnv}
	dollar := reference
	dollar.Form = ReferenceDollar

	for name, test := range map[string]struct {
		reference CredentialReference
		hosts     map[string][]string
		literal   map[string]bool
		want      bool
	}{
		"a declaration covering the host":      {reference, map[string][]string{"X_API_KEY": {"api.x.example"}}, nil, true},
		"a wildcard covering the host":         {reference, map[string][]string{"X_API_KEY": {"*.x.example"}}, nil, true},
		"no declaration":                       {reference, map[string][]string{}, nil, false},
		"a declaration scoped to another host": {reference, map[string][]string{"X_API_KEY": {"other.example"}}, nil, false},
		"a dollar form with the literal":       {dollar, map[string][]string{"X_API_KEY": {"api.x.example"}}, map[string]bool{"X_API_KEY": true}, true},
		"a dollar form without the literal":    {dollar, map[string][]string{"X_API_KEY": {"api.x.example"}}, nil, false},
	} {
		require.Equal(t, test.want, test.reference.BoundBy(test.hosts, nil, test.literal), name)
	}
}

func TestCredentialReferenceBoundByAHeaderLimitedSecret(t *testing.T) {
	t.Parallel()
	headers := map[string]envsecret.HeaderScope{
		"K": {Hosts: []string{"mcp.example.com"}, Fields: []string{"Authorization", ""}},
	}
	inHeader := CredentialReference{
		EnvVar:       "K",
		Host:         "mcp.example.com",
		Form:         ReferenceEnv,
		HeaderFields: []string{"authorization"},
	}
	elsewhere := inHeader
	elsewhere.HeaderFields = []string{"x-api-key"}
	outsideHeader := inHeader
	outsideHeader.HeaderFields = nil

	require.True(t, inHeader.BoundBy(nil, headers, nil), "the header matches in any case")
	require.False(t, elsewhere.BoundBy(nil, headers, nil))
	require.False(t, outsideHeader.BoundBy(nil, headers, nil), "an unlimited reference reaches every header")

	oneOfSeveral := inHeader
	oneOfSeveral.HeaderFields = []string{"api-key", "authorization"}
	require.False(t, oneOfSeveral.BoundBy(nil, headers, nil), "every header must be covered")
}

func TestHostScopeCoversOnlyASubdomainOfAWildcard(t *testing.T) {
	t.Parallel()

	require.True(t, hostScopeCovers("*.example.com", "api.example.com"))
	require.False(t, hostScopeCovers("*.example.com", "api.other.org"))
	require.False(t, hostScopeCovers("*.example.com", "example.com"))
}

// A same-document occurrence of a credential's literal refuses the file and
// names both the colliding setting and where the credential comes from, without
// printing the value.
func TestStaticCredentialCollisionNamesBothSettingsAndTheKindOfMatch(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		result     TransferResult
		file       string
		kind       string
		targetPath string
		sourcePath string
		value      string
	}{
		"opencode2 provider key equals another setting": {
			result: opencode2Seed(t,
				`{"provider":{"lm-studio":{"name":"plainvalue42",`+
					`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`),
			file: opencode2ConfigPath, kind: "value", targetPath: "provider.lm-studio.name",
			sourcePath: "provider.lm-studio.options.apiKey", value: "plainvalue42",
		},
		"codex provider token equals another setting": {
			result: codexSeed(t,
				"[model_providers.corp]\nname = \"plainvalue42\"\nbase_url = \"https://llm.corp.example/v1\"\n"+
					"experimental_bearer_token = \"plainvalue42\"\n"),
			file: codexConfigPath, kind: "value", targetPath: "model_providers.corp.name",
			sourcePath: "model_providers.corp.experimental_bearer_token", value: "plainvalue42",
		},
		"claude-code second env entry equals its key": {
			result: Transfer(TransferRequest{
				Path: claudeSettingsPath, Policy: claudeCodeTransferPolicy(), Direction: TransferSeed,
				UserPatterns:    patterns(t, "env.OTHER"),
				DeclaredEnvVars: map[string][]string{},
				Content:         []byte(`{"env":{"ANTHROPIC_API_KEY":"plainvalue42","OTHER":"plainvalue42"}}`),
			}),
			file: claudeSettingsPath, kind: "value", targetPath: "env.OTHER",
			sourcePath: "env.ANTHROPIC_API_KEY", value: "plainvalue42",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(test.result.Refusals))

			text := Render(test.file, "test-agent", TransferSeed, test.result.Refusals)

			require.Contains(t, text, "the "+test.kind+" at `"+test.targetPath+"`")
			require.Contains(t, text, "the credential at `"+test.sourcePath+"` in `"+test.file+"`")
			require.NotContains(t, text, test.value)
		})
	}
}

// A credential whose literal equals its provider's name is not a collision: the
// credential location becomes a placeholder and the value stays in the config
// elsewhere as plain text.
func TestTransferAcceptsAProviderNameKeyAsPlainTextElsewhere(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		result      TransferResult
		provider    string
		placeholder string
		plain       string
	}{
		"opencode2 provider id equals its key": {
			result: opencode2Seed(t,
				`{"provider":{"lm-studio":{"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}}}`),
			provider: "lm-studio", placeholder: `"apiKey": "${LM_STUDIO_API_KEY}"`,
			plain: `"lm-studio"`,
		},
		"codex provider id equals its token": {
			result: codexSeed(t,
				"[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n"+
					"experimental_bearer_token = \"corp\"\n"),
			provider: "corp", placeholder: `env_key = 'CORP_API_KEY'`,
			plain: `[model_providers.corp]`,
		},
		"opencode2 second setting holds the same value": {
			result: opencode2Seed(t,
				`{"provider":{"lm-studio":{"name":"lm-studio",`+
					`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}}}`),
			provider: "lm-studio", placeholder: `"apiKey": "${LM_STUDIO_API_KEY}"`,
			plain: `"name": "lm-studio"`,
		},
		"opencode2 another member name holds the same value": {
			result: opencode2Seed(t,
				`{"provider":{"lm-studio":{"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}},`+
					`"lm-studio":"x"}`,
				"lm-studio"),
			provider: "lm-studio", placeholder: `"apiKey": "${LM_STUDIO_API_KEY}"`,
			plain: `"lm-studio": "x"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, test.result.Refusals)
			require.NotEmpty(t, test.result.Content)
			require.Equal(t, []string{test.provider}, test.result.PlainTextProviders)
			content := string(test.result.Content)
			require.Contains(t, content, test.placeholder)
			require.Contains(t, content, test.plain)
		})
	}
}

func TestTransferComparesAShortCredentialByItsWholeValueOnly(t *testing.T) {
	t.Parallel()
	seed := func(name string) TransferResult {
		return opencode2Seed(t,
			`{"provider":{"lm-studio":{"name":"`+name+`",`+
				`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"abc"}}}}`)
	}

	require.Empty(t, seed("xabcx").Refusals, "a substring match of a short value is no collision")
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(seed("abc").Refusals))
}

func TestTransferCopiesOnlyAnApprovedOccurrenceAsPlainText(t *testing.T) {
	t.Parallel()
	content := `{"provider":{"lm-studio":{"name":"plainvalue42",` +
		`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`
	request := TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: nil,
		PlainTextApprovals: []PlainTextOccurrence{{
			File: opencode2ConfigPath, Path: []string{"provider", "lm-studio", "name"}, Member: false,
			Value: "plainvalue42",
		}},
	}

	result := Transfer(request)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.PlainTextCollisions)
	require.Contains(t, string(result.Content), `"name": "plainvalue42"`)
	require.Contains(t, string(result.Content), `"apiKey": "${LM_STUDIO_API_KEY}"`)

	request.PlainTextApprovals = []PlainTextOccurrence{{
		File: opencode2ConfigPath, Path: []string{"provider", "lm-studio", "name"}, Member: true,
		Value: "plainvalue42",
	}}
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(Transfer(request).Refusals),
		"an approval names the exact kind of occurrence")
}

// An approval names the colliding value too: two values at one path need
// separate approvals, and a changed value is not approved.
func TestTransferApprovesAPlainTextOccurrenceOnlyForItsValue(t *testing.T) {
	t.Parallel()
	const content = `{"provider":{` +
		`"x":{"name":"plainvalue42-othervalue99",` +
		`"options":{"baseURL":"https://api.x.example/v1","apiKey":"plainvalue42"}},` +
		`"y":{"options":{"baseURL":"https://api.y.example/v1","apiKey":"othervalue99"}}}}`
	request := TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: nil,
		PlainTextApprovals: []PlainTextOccurrence{{
			File: opencode2ConfigPath, Path: []string{"provider", "x", "name"}, Member: false, Value: "plainvalue42",
		}},
	}
	refusals := func() []TransferReason {
		return reasons(Transfer(request).Refusals)
	}

	if diff := cmp.Diff([]TransferReason{ReasonExcludedPath}, refusals()); diff != "" {
		t.Errorf("refusals for one approved value (-want +got):\n%s", diff)
	}
	request.PlainTextApprovals[0].Value = "changedvalue99"
	if diff := cmp.Diff([]TransferReason{ReasonExcludedPath}, refusals()); diff != "" {
		t.Errorf("refusals for a changed value (-want +got):\n%s", diff)
	}
	request.PlainTextApprovals[0].Value = "othervalue99"
	if diff := cmp.Diff([]TransferReason{ReasonExcludedPath}, refusals()); diff != "" {
		t.Errorf("refusals for the other value (-want +got):\n%s", diff)
	}
	request.PlainTextApprovals = []PlainTextOccurrence{
		{File: opencode2ConfigPath, Path: []string{"provider", "x", "name"}, Member: false, Value: "plainvalue42"},
		{File: opencode2ConfigPath, Path: []string{"provider", "x", "name"}, Member: false, Value: "othervalue99"},
	}
	if diff := cmp.Diff([]TransferReason{}, refusals()); diff != "" {
		t.Errorf("refusals for both approved values (-want +got):\n%s", diff)
	}
}

func TestTransferStillRefusesADifferentValueElsewhere(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t,
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	require.Empty(t, result.PlainTextProviders)
}

func TestTransferChecksEveryStaticPastAProviderNameValue(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t,
		`{"provider":{`+
			`"lm-studio":{"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}},`+
			`"x":{"name":"plainvalue42","options":{"baseURL":"https://api.x.example/v1","apiKey":"plainvalue42"}}}}`)

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
}

func TestProviderNameHelpersRequireANamedProviderAndReportItOnce(t *testing.T) {
	t.Parallel()
	statics := []staticLocation{
		{value: "", binding: CredentialBinding{Provider: "", EnvVar: "", Hosts: nil, Host: ""}},
		{value: "lm-studio", binding: CredentialBinding{Provider: "lm-studio", EnvVar: "", Hosts: nil, Host: ""}},
		{value: "lm-studio", binding: CredentialBinding{Provider: "lm-studio", EnvVar: "", Hosts: nil, Host: ""}},
		{value: "other-value", binding: CredentialBinding{Provider: "lm-studio", EnvVar: "", Hosts: nil, Host: ""}},
		{value: "orphan-value", binding: CredentialBinding{Provider: "", EnvVar: "", Hosts: nil, Host: ""}},
	}

	values := providerNameValues(statics)
	if diff := cmp.Diff(map[string]bool{"lm-studio": true}, values); diff != "" {
		t.Errorf("provider name values (-want +got):\n%s", diff)
	}
	providers := plainTextProviders(statics)
	if diff := cmp.Diff([]string{"lm-studio"}, providers); diff != "" {
		t.Errorf("plain text providers (-want +got):\n%s", diff)
	}
}

// A member-level collision refusal hides a name holding another member's
// credential, not only this file's credentials.
func TestStaticCredentialCollisionHidesAnotherMembersCredentialName(t *testing.T) {
	t.Parallel()
	const otherSecret = "another-wordy-value"
	other, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"provider":{"y":{"options":{"baseURL":"https://api.y.example/v1","apiKey":"`+otherSecret+`"}}}}`),
		readback.MaxHashedBytes)
	require.NoError(t, err)

	result := Transfer(TransferRequest{
		Path:            opencode2ConfigPath,
		Policy:          opencode2TransferPolicy(),
		Direction:       TransferSeed,
		UserPatterns:    patterns(t, otherSecret),
		DeclaredEnvVars: map[string][]string{},
		UnitDocuments:   []*configdecode.TransferDocument{other},
		Content: []byte(
			`{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1","apiKey":"plainvalue42"}}},` +
				`"` + otherSecret + `":"plainvalue42"}`,
		),
	})

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	require.Equal(t, []string{"<key 1>"}, result.Refusals[0].Location)
	text := Render(opencode2ConfigPath, "test-agent", TransferSeed, result.Refusals)
	require.NotContains(t, text, otherSecret)
}

// Residue names the colliding setting's file and path and the credential's
// source file and path, without printing the value.
func TestWalkUnitResidueNamesBothSettingsAndTheKindOfMatch(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files      []UnitFile
		leftOut    map[string][][]string
		targetFile string
		kind       string
		targetPath string
		sourceFile string
		sourcePath string
		value      string
	}{
		"a value in another member": {
			files: []UnitFile{
				{Path: unitJSON, Content: []byte(
					`{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1","apiKey":"plainvalue42"}}}}`)},
				{Path: unitJSONC, Content: []byte(`{"provider":{"y":{"name":"plainvalue42"}}}`)},
			},
			targetFile: unitJSONC, kind: "value", targetPath: "provider.y.name",
			sourceFile: unitJSON, sourcePath: "provider.x.options.apiKey", value: "plainvalue42",
		},
		"a member name in another member": {
			files: []UnitFile{
				{Path: unitJSON, Content: []byte(
					`{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1","apiKey":"plainvalue42"}}}}`)},
				{Path: unitJSONC, Content: []byte(`{"provider":{"plainvalue42":{"name":"y"}}}`)},
			},
			targetFile: unitJSONC, kind: "member name", targetPath: "provider.<key 1>",
			sourceFile: unitJSON, sourcePath: "provider.x.options.apiKey", value: "plainvalue42",
		},
		"a left-out setting's credential": {
			files: []UnitFile{{Path: unitJSON, Content: []byte(
				`{"provider":{"acme":{"options":{"baseURL":"https://llm.example.com/v1","apiKey":"plainvalue42"}}},` +
					`"note":"plainvalue42"}`)}},
			leftOut:    map[string][][]string{unitJSON: {{"provider", "acme"}}},
			targetFile: unitJSON, kind: "value", targetPath: "note",
			sourceFile: unitJSON, sourcePath: "provider.acme.options.apiKey", value: "plainvalue42",
		},
		"a checked-only member's credential": {
			files: []UnitFile{
				{Path: unitConfig, Content: []byte(`{"apiKey":"rosebudpass"}`)},
				{Path: unitJSON, Content: []byte(`{"note":"rosebudpass"}`)},
			},
			targetFile: unitJSON, kind: "value", targetPath: "note",
			sourceFile: unitConfig, sourcePath: "apiKey", value: "rosebudpass",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared := seedShared()
			shared.UserPatterns = patterns(t, "note")
			walk := WalkUnit(UnitWalkRequest{
				Policy: opencode2TransferPolicy(), Direction: TransferSeed, Files: test.files,
				Shared: shared, Adjust: nil, LeftOut: test.leftOut,
			})
			for _, member := range walk.Copied() {
				require.Empty(t, member.Result.Refusals)
			}

			refusal := walk.Residue()
			require.NotNil(t, refusal)
			require.Equal(t, test.targetFile, refusal.File)
			require.Equal(t, ReasonExcludedPath, refusal.Refusal.Reason)

			text := Render(refusal.File, "test-agent", TransferSeed, []TransferRefusal{refusal.Refusal})

			require.Contains(t, text, "the "+test.kind+" at `"+test.targetPath+"`")
			require.Contains(t, text, "the credential at `"+test.sourcePath+"` in `"+test.sourceFile+"`")
			require.NotContains(t, text, test.value)
		})
	}
}
