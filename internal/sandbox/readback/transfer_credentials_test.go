package readback

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// transferCredentialToken is a vendor-prefixed literal the shape rules would
// refuse anywhere else, so only the StaticCredential exemption lets it reach the
// replacement.
const transferCredentialToken = "sk-1234567890abcdef"

// transferCredentialPolicy is the fixture policy for one provider-scoped
// credential: every structural parent and the baseURL are allowed, the apiKey is
// a static credential or an authorized reference.
func transferCredentialPolicy(reference bool) *transferFixturePolicy {
	const provider = "x"
	policy := newTransferFixturePolicy().allow(
		"provider",
		"provider."+provider,
		"provider."+provider+".options",
		"provider."+provider+".options.baseURL",
		"provider."+provider+".options.cache",
	)
	path := "provider." + provider + ".options.apiKey"
	if reference {
		policy.references[path] = true
	} else {
		policy.static[path] = true
	}
	return policy
}

// transferCredentialProviderID names a pinned-catalogue provider whose derived
// env-var name is a valid identifier (derivedEnvVarName rejects a digit-led id
// such as "302ai"), so a credential scoped by the catalogue rather than by a
// document baseURL still reaches its replacement.
const transferCredentialProviderID = "zai"

// transferCredentialProviderDocument is transferCredentialDocument for
// transferCredentialProviderID: the catalogue publishes its endpoint, so the
// entry declares no baseURL.
func transferCredentialProviderDocument(apiKey string) string {
	return `{"provider":{"` + transferCredentialProviderID + `":{"options":{
		"cache":true,
		"apiKey":"` + apiKey + `"
	}}}}`
}

// transferCredentialProviderPolicy is transferCredentialPolicy for
// transferCredentialProviderID.
func transferCredentialProviderPolicy() *transferFixturePolicy {
	policy := newTransferFixturePolicy().allow(
		"provider",
		"provider."+transferCredentialProviderID,
		"provider."+transferCredentialProviderID+".options",
		"provider."+transferCredentialProviderID+".options.cache",
	)
	policy.static["provider."+transferCredentialProviderID+".options.apiKey"] = true
	return policy
}

// transferCredentialDocument is the ordered provider entry the credential tests
// walk: a baseURL, a boolean beside the credential, then the apiKey.
func transferCredentialDocument(apiKey string) string {
	return `{"provider":{"x":{"options":{
		"baseURL":"https://api.x.test/v1",
		"cache":true,
		"apiKey":"` + apiKey + `"
	}}}}`
}

func TestTransferReplacesAStaticKeyAtItsLocation(t *testing.T) {
	policy := transferCredentialPolicy(false)
	result := transferWithPolicy(policy, TransferRequest{
		Path:    "config.json",
		Content: []byte(transferCredentialDocument(transferCredentialToken)),
	})

	require.Empty(t, result.Refusals)
	require.Equal(t, []Credential{{
		Kind:     CredentialStatic,
		Source:   "config.json",
		Provider: "x",
		EnvVar:   "X_API_KEY",
		Field:    "",
		Hosts:    []string{"api.x.test"},
		Value:    transferCredentialToken,
		Path:     []string{"provider", "x", "options", "apiKey"},
	}}, result.Credentials)

	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, result.Content, MaxHashedBytes)
	require.NoError(t, err)
	provider := opencode2ObjectMember(document.Root, "provider")
	options := opencode2ObjectMember(opencode2ObjectMember(provider, "x"), "options")

	memberKeys := make([]string, 0, len(options.Members))
	for _, member := range options.Members {
		memberKeys = append(memberKeys, member.Key)
	}
	require.Equal(t, []string{"baseURL", "cache", "apiKey"}, memberKeys)
	require.Equal(t, "${X_API_KEY}", opencode2ObjectMember(options, "apiKey").Scalar)
	require.NotContains(t, string(result.Content), transferCredentialToken)
}

func TestTransferRefusesAnEqualValueElsewhere(t *testing.T) {
	// hunter2 carries no credential shape, so only the equal-value rule can
	// refuse it; the shape rules never see a reason to.
	const opaque = "hunter2"
	policy := transferCredentialPolicy(false).allow("name")

	t.Run("a display name", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{
				"name":"` + opaque + `",
				"provider":{"x":{"options":{
					"baseURL":"https://api.x.test/v1",
					"apiKey":"` + opaque + `"
				}}}
			}`),
		})

		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
		require.Equal(t, [][]string{{"name"}}, transferTestRefusalLocations(result.Refusals))
		require.Nil(t, result.Content)
		require.NotContains(t, Render("config.json", TransferSeed, result.Refusals, ""), opaque)
	})

	t.Run("an array element", func(t *testing.T) {
		arrayPolicy := transferCredentialPolicy(false).
			allow("list", "list.0")
		result := transferWithPolicy(arrayPolicy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{
				"list":["` + opaque + `"],
				"provider":{"x":{"options":{
					"baseURL":"https://api.x.test/v1",
					"apiKey":"` + opaque + `"
				}}}
			}`),
		})

		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
		require.Equal(t, [][]string{{"list", "0"}}, transferTestRefusalLocations(result.Refusals))
		require.Nil(t, result.Content)
	})
}

func TestTransferKeepsTheOriginalTreeBeforeReplacement(t *testing.T) {
	path := []string{"provider", "x", "options", "apiKey"}
	policy := transferCredentialPolicy(false)

	t.Run("a successful replacement", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:    "config.json",
			Content: []byte(transferCredentialDocument(transferCredentialToken)),
		})

		require.Empty(t, result.Refusals)
		replaced, err := configdecode.ParseTransfer(configdecode.FormatJSON, result.Content, MaxHashedBytes)
		require.NoError(t, err)
		require.Equal(t, "${X_API_KEY}", transferNodeAt(replaced.Root, path).Scalar)
		require.Equal(t, transferCredentialToken, transferNodeAt(result.Original.Root, path).Scalar)
	})

	t.Run("a refused walk", func(t *testing.T) {
		result := transferWithPolicy(policy.allow("name"), TransferRequest{
			Path: "config.json",
			Content: []byte(`{
				"name":"hunter2",
				"provider":{"x":{"options":{
					"baseURL":"https://api.x.test/v1",
					"apiKey":"hunter2"
				}}}
			}`),
		})

		require.NotEmpty(t, result.Refusals)
		require.Equal(t, "hunter2", transferNodeAt(result.Original.Root, path).Scalar)
	})
}

func TestTransferReplacesAStaticCredentialInsideAnArray(t *testing.T) {
	policy := transferCredentialPolicy(false).
		allow("provider", "provider.x", "provider.x.options",
			"provider.x.options.baseURL", "provider.x.options.slots")
	policy.static["provider.x.options.slots.0"] = true
	policy.allow("provider.x.options.slots.1")

	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{"provider":{"x":{"options":{
			"baseURL":"https://api.x.test/v1",
			"slots":["hunter2","second"]
		}}}}`),
	})

	require.Empty(t, result.Refusals)
	require.Len(t, result.Credentials, 1)
	require.Equal(t, []string{"provider", "x", "options", "slots", "0"},
		result.Credentials[0].Path)
	require.Equal(t, "${X_API_KEY}", transferNodeAt(
		mustParseTransfer(t, result.Content).Root,
		[]string{"provider", "x", "options", "slots", "0"},
	).Scalar)
}

func TestTransferRefusesAStaticCredentialOutsideAProvider(t *testing.T) {
	policy := newTransferFixturePolicy().allow("secret")
	policy.static["secret"] = true

	result := transferWithPolicy(policy, TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"secret":"` + transferCredentialToken + `"}`),
	})

	require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
		transferTestReasons(result.Refusals))
	require.Empty(t, result.Credentials)
	require.Nil(t, result.Content)
}

func mustParseTransfer(t *testing.T, content []byte) *configdecode.TransferDocument {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, content, MaxHashedBytes)
	require.NoError(t, err)
	return document
}

func TestTransferRefusesAnUnresolvableProviderHost(t *testing.T) {
	policy := transferCredentialPolicy(false)
	policy.allowed["name"] = true
	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{
			"name":"opaquevalue123",
			"provider":{"x":{"options":{"apiKey":"opaquevalue123"}}}
		}`),
	})

	require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
		transferTestReasons(result.Refusals))
	require.Equal(t, [][]string{{"provider", "x", "options", "apiKey"}},
		transferTestRefusalLocations(result.Refusals))
	require.Empty(t, result.Credentials)
	require.Nil(t, result.Content)
}

func TestNormalizeHostScope(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		raw    string
		expect string
	}{
		{name: "bare IPv6", raw: "::1", expect: "[::1]"},
		{name: "bracketed IPv6", raw: "[::1]", expect: "[::1]"},
		{name: "bracketed IPv6 with port", raw: "[::1]:1234", expect: "[::1]"},
		{name: "bare IPv6 with port", raw: "::1:1234", expect: "[::1:1234]"},
		{name: "other IPv6", raw: "::2", expect: "[::2]"},
		{name: "host with port", raw: "localhost:1234", expect: "localhost"},
		{name: "upper case host", raw: "API.X.Test", expect: "api.x.test"},
		{name: "wildcard", raw: "*", expect: "*"},
		{name: "empty", raw: "", expect: ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			require.Equal(t, testCase.expect, normalizeHostScope(testCase.raw))
		})
	}

	t.Run("two IPv6 hosts stay distinct", func(t *testing.T) {
		require.NotEqual(t, normalizeHostScope("::1"), normalizeHostScope("::2"))
		require.False(t, hostScopeCovers([]string{"::1"}, []string{"::2"}))
		require.True(t, hostScopeCovers([]string{"[::1]"}, []string{"::1"}))
	})
}

func TestTransferAcceptsADeclaredReferenceOnlyAtAPIKey(t *testing.T) {
	declarations := map[string][]string{"X_API_KEY": {"api.x.test"}}

	for name, reference := range map[string]string{
		"placeholder": "${X_API_KEY}",
		"env form":    "{env:X_API_KEY}",
	} {
		t.Run(name, func(t *testing.T) {
			policy := transferCredentialPolicy(true)
			result := transferWithPolicy(policy, TransferRequest{
				Path:            "config.json",
				Content:         []byte(transferCredentialDocument(reference)),
				DeclaredEnvVars: declarations,
			})

			require.Empty(t, result.Refusals)
			require.Equal(t, []CredentialReference{{
				Path:     []string{"provider", "x", "options", "apiKey"},
				Provider: "x",
				EnvVar:   "X_API_KEY",
				Hosts:    []string{"api.x.test"},
			}}, result.References)
			require.Equal(t, []string{"X_API_KEY"}, result.Dependencies)
			require.Empty(t, result.Credentials)
		})
	}

	t.Run("display name", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("name"), TransferRequest{
			Path:            "config.json",
			Content:         []byte(`{"name":"${X_API_KEY}"}`),
			DeclaredEnvVars: declarations,
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference},
			transferTestReasons(result.Refusals))
		require.Empty(t, result.References)
	})
}

func TestTransferRefusesAFileReferenceAtAPIKey(t *testing.T) {
	policy := transferCredentialPolicy(true)
	result := transferWithPolicy(policy, TransferRequest{
		Path:            "config.json",
		Content:         []byte(transferCredentialDocument("{file:/etc/key}")),
		DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
	})

	require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference},
		transferTestReasons(result.Refusals))
	require.Empty(t, result.References)
	require.Empty(t, result.Dependencies)
	require.Nil(t, result.Content)
}

func TestTransferRefusesAKnownCredentialUsedAsAKey(t *testing.T) {
	t.Run("credential replaced in the same document", func(t *testing.T) {
		policy := transferCredentialPolicy(false).allow("mcp")
		result := transferWithPolicy(policy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{
				"mcp":{"opaquevalue123":{"command":["run"]}},
				"provider":{"x":{"options":{
					"baseURL":"https://api.x.test/v1",
					"apiKey":"opaquevalue123"
				}}}
			}`),
		})

		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
		require.Equal(t, [][]string{{"mcp", "<key 1>"}}, transferTestRefusalLocations(result.Refusals))
		require.Nil(t, result.Content)
		require.NotContains(t, Render("config.json", TransferSeed, result.Refusals, ""), "opaquevalue123")
	})

	t.Run("credential from another source file", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("mcp"), TransferRequest{
			Path:           "config.json",
			Content:        []byte(`{"mcp":{"opaquevalue123":{"command":["run"]}}}`),
			AllCredentials: []Credential{{Value: "opaquevalue123"}},
		})
		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
		require.Nil(t, result.Content)
	})

	t.Run("no matching credential is walked normally", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("mcp"), TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"mcp":{"opaquevalue123":{"command":["run"]}}}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath},
			transferTestReasons(result.Refusals))
	})

	t.Run("a top-level key", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:           "config.json",
			Content:        []byte(`{"opaquevalue123":"value"}`),
			AllCredentials: []Credential{{Value: "opaquevalue123"}},
		})
		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
	})

	t.Run("a top-level key without a matching credential", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"opaquevalue123":"value"}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath},
			transferTestReasons(result.Refusals))
	})

	t.Run("a policy-named key", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("opaquevalue123"), TransferRequest{
			Path:           "config.json",
			Content:        []byte(`{"opaquevalue123":"value"}`),
			AllCredentials: []Credential{{Value: "opaquevalue123"}},
		})
		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
	})
}

func TestTransferRefusesAnEmbeddedReferenceAtEveryValuePosition(t *testing.T) {
	policy := newTransferFixturePolicy().allow("name", "resource", "baseURL", "model")
	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{
			"name":"x-{env:OPENAI_API_KEY}",
			"resource":"git ${REF}",
			"baseURL":"https://{env:HOST}/v1",
			"model":"vendor/{file:/etc/key}",
			"{env:KEY}":"value"
		}`),
	})

	require.Len(t, result.Refusals, 5)
	for _, reason := range transferTestReasons(result.Refusals) {
		require.Equal(t, ReasonUnauthorizedReference, reason)
	}
	require.Nil(t, result.Content)

	t.Run("an inert opener is an ordinary literal", func(t *testing.T) {
		inert := newTransferFixturePolicy().allow("name", "resource", "baseURL", "model", "env:HOME")
		result := transferWithPolicy(inert, TransferRequest{
			Path: "config.json",
			Content: []byte(`{
				"name":"x-env:OPENAI_API_KEY",
				"resource":"git REF",
				"baseURL":"https://env:HOST/v1",
				"model":"vendor/file:/etc/key",
				"env:HOME":"value"
			}`),
		})
		require.Empty(t, result.Refusals)
		require.NotNil(t, result.Content)
	})
}

func TestTransferRefusesAReferenceWithAWiderOrNarrowerScope(t *testing.T) {
	for name, declaredHosts := range map[string][]string{
		"a different host": {"api.other.test"},
		"no host at all":   {},
	} {
		t.Run(name, func(t *testing.T) {
			policy := transferCredentialPolicy(true)
			result := transferWithPolicy(policy, TransferRequest{
				Path:            "config.json",
				Content:         []byte(transferCredentialDocument("${X_API_KEY}")),
				DeclaredEnvVars: map[string][]string{"X_API_KEY": declaredHosts},
			})

			require.Equal(t, []TransferRefusalReason{ReasonCredentialConflict},
				transferTestReasons(result.Refusals))
			require.Empty(t, result.References)
			require.Nil(t, result.Content)
		})
	}
}

func TestTransferSharesOneSecretAcrossProvidersOnOneHost(t *testing.T) {
	policy := newTransferFixturePolicy().
		allow("provider", "provider.x", "provider.y").
		allow("provider.x.options", "provider.y.options").
		allow("provider.x.options.baseURL", "provider.y.options.baseURL")
	policy.references["provider.x.options.apiKey"] = true
	policy.references["provider.y.options.apiKey"] = true

	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{"provider":{
			"x":{"options":{"baseURL":"https://api.x.test/v1","apiKey":"${X_API_KEY}"}},
			"y":{"options":{"baseURL":"https://api.x.test/v1","apiKey":"${X_API_KEY}"}}
		}}`),
		DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
	})

	require.Empty(t, result.Refusals)
	require.Equal(t, []string{"X_API_KEY"}, result.Dependencies)
	require.Len(t, result.References, 2)
	require.Equal(t, "x", result.References[0].Provider)
	require.Equal(t, "y", result.References[1].Provider)
	require.Equal(t, []string{"api.x.test"}, result.References[1].Hosts)
}

func TestTransferRefusesAReferenceScopeMissByDirection(t *testing.T) {
	policy := transferCredentialPolicy(true)
	request := TransferRequest{
		Path:            "config.json",
		Content:         []byte(transferCredentialDocument("${X_API_KEY}")),
		DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.other.test"}},
	}

	t.Run("seed", func(t *testing.T) {
		request.Direction = TransferSeed
		result := transferWithPolicy(policy, request)
		require.Equal(t, []TransferRefusalReason{ReasonCredentialConflict},
			transferTestReasons(result.Refusals))
	})

	t.Run("write-back", func(t *testing.T) {
		request.Direction = TransferWriteBack
		result := transferWithPolicy(policy, request)
		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged},
			transferTestReasons(result.Refusals))
		require.Empty(t, result.References)
	})
}

func TestTransferMatchesADeclaredHostWithAPort(t *testing.T) {
	policy := transferCredentialPolicy(true)
	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{"provider":{"x":{"options":{
			"baseURL":"http://localhost:1234/v1",
			"apiKey":"${LOCAL_API_KEY}"
		}}}}`),
		DeclaredEnvVars: map[string][]string{"LOCAL_API_KEY": {"localhost:1234"}},
	})

	require.Empty(t, result.Refusals)
	require.Equal(t, []CredentialReference{{
		Path:     []string{"provider", "x", "options", "apiKey"},
		Provider: "x",
		EnvVar:   "LOCAL_API_KEY",
		Hosts:    []string{"localhost:1234"},
	}}, result.References)
}

func TestTransferDedupesARepeatedBinding(t *testing.T) {
	t.Run("one name at one provider", func(t *testing.T) {
		policy := transferCredentialPolicy(true).
			allow("provider.x.options.apiKeyFallback")
		policy.references["provider.x.options.apiKeyFallback"] = true

		result := transferWithPolicy(policy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{"provider":{"x":{"options":{
				"baseURL":"https://api.x.test/v1",
				"apiKey":"${X_API_KEY}",
				"apiKeyFallback":"${X_API_KEY}"
			}}}}`),
			DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
		})

		require.Empty(t, result.Refusals)
		require.Len(t, result.References, 1)
		require.Equal(t, []string{"X_API_KEY"}, result.Dependencies)
	})

	t.Run("provider spelling variants", func(t *testing.T) {
		policy := transferCredentialPolicy(true).
			allow("provider.X", "provider.X.options", "provider.X.options.baseURL")
		policy.references["provider.X.options.apiKey"] = true

		result := transferWithPolicy(policy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{"provider":{
				"x":{"options":{"baseURL":"https://api.x.test/v1","apiKey":"${X_API_KEY}"}},
				"X":{"options":{"baseURL":"https://api.x.test/v1","apiKey":"${X_API_KEY}"}}
			}}`),
			DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
		})

		require.Empty(t, result.Refusals)
		require.Len(t, result.References, 1)
		require.Equal(t, "x", result.References[0].Provider)
	})
}

func TestTransferKeepsReferencesBesideAnUnrelatedRefusal(t *testing.T) {
	policy := transferCredentialPolicy(true)
	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{
			"unsupported":true,
			"provider":{"x":{"options":{
				"baseURL":"https://api.x.test/v1",
				"apiKey":"${X_API_KEY}"
			}}}
		}`),
		DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
	})

	require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath},
		transferTestReasons(result.Refusals))
	require.Len(t, result.References, 1)
	require.Empty(t, result.Dependencies)
}

func TestRecordCredentialCoalescesOnePath(t *testing.T) {
	walker := transferWalker{
		credentialsByPath: map[string]Credential{},
		credentialValues:  map[string]struct{}{},
		referenceKeys:     map[string]struct{}{},
	}
	credential := Credential{
		Kind:     CredentialStatic,
		Source:   "config.json",
		Provider: "x",
		EnvVar:   "X_API_KEY",
		Hosts:    []string{"api.x.test"},
		Value:    "hunter2",
		Path:     []string{"provider", "x", "options", "apiKey"},
	}
	renderedPath := []string{"provider", "x", "options", "apiKey"}

	walker.recordCredential(credential, renderedPath)
	walker.recordCredential(credential, renderedPath)
	require.Len(t, walker.credentials, 1)

	conflicting := credential
	conflicting.EnvVar = "Y_API_KEY"
	walker.recordCredential(conflicting, renderedPath)
	require.Equal(t, []TransferRefusalReason{ReasonCredentialConflict},
		transferTestReasons(walker.refusals))
	require.Len(t, walker.credentials, 1)
}

func TestTransferCollectsEveryReferenceAsADependency(t *testing.T) {
	policy := transferCredentialPolicy(false)
	policy.allow("provider", "provider.y", "provider.y.options", "provider.y.options.baseURL")
	policy.references["provider.y.options.apiKey"] = true

	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{"provider":{
			"x":{"options":{"baseURL":"https://api.x.test/v1","apiKey":"` + transferCredentialToken + `"}},
			"y":{"options":{"baseURL":"https://api.y.test/v1","apiKey":"${PRE_EXISTING}"}}
		}}`),
		DeclaredEnvVars: map[string][]string{"PRE_EXISTING": {"api.y.test"}},
	})

	require.Empty(t, result.Refusals)
	require.Equal(t, []string{"X_API_KEY", "PRE_EXISTING"}, result.Dependencies)
	require.Len(t, result.Credentials, 1)
	require.Len(t, result.References, 1)
}

func TestTransferRefusesAScalarRootCredentialOrReference(t *testing.T) {
	t.Run("credential-shaped root", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.json",
			Content: []byte(`"` + transferCredentialToken + `"`),
			Agent:   "no-policy",
		})
		require.Equal(t, []TransferRefusalReason{ReasonExcludedPath},
			transferTestReasons(result.Refusals))
		require.Nil(t, result.Content)
	})

	t.Run("reference root", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.json",
			Content: []byte(`"${X_API_KEY}"`),
			Agent:   "no-policy",
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference},
			transferTestReasons(result.Refusals))
		require.Nil(t, result.Content)
	})

	t.Run("ordinary root is unreviewed", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:         "config.json",
			Content:      []byte(`"ordinary"`),
			Agent:        "no-policy",
			UserPatterns: []keypattern.Pattern{transferTestPattern(t, "ordinary")},
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath},
			transferTestReasons(result.Refusals))
	})
}
