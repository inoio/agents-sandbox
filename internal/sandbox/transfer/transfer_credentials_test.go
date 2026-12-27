package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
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
		HeaderFields: modelsdev.KeyHeaders(),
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
			HeaderFields: modelsdev.KeyHeaders(),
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

func TestTransferTreeContainsSearchesKeysAndElements(t *testing.T) {
	t.Parallel()
	parse := func(document string) *configdecode.TransferValue {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
		require.NoError(t, err)
		return parsed.Root
	}

	require.True(t, transferTreeContains(parse(`{"a-secret-b":1}`), "secret"))
	require.True(t, transferTreeContains(parse(`{"a":[1,["x-secret"]]}`), "secret"))
	require.True(t, transferTreeContains(parse(`{"a":{"b":"secret"}}`), "secret"))
	require.False(t, transferTreeContains(parse(`{"a":[1,true,null,"x"]}`), "secret"))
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
