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
	policy := transferCredentialPolicy(false).allow("name")
	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{
			"name":"` + transferCredentialToken + `",
			"provider":{"x":{"options":{
				"baseURL":"https://api.x.test/v1",
				"apiKey":"` + transferCredentialToken + `"
			}}}
		}`),
	})

	require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	require.Equal(t, [][]string{{"name"}}, transferTestRefusalLocations(result.Refusals))
	require.Nil(t, result.Content)
}

func TestTransferRefusesAnUnresolvableProviderHost(t *testing.T) {
	policy := transferCredentialPolicy(false)
	result := transferWithPolicy(policy, TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"provider":{"x":{"options":{"apiKey":"opaquevalue123"}}}}`),
	})

	require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
		transferTestReasons(result.Refusals))
	require.Equal(t, [][]string{{"provider", "x", "options", "apiKey"}},
		transferTestRefusalLocations(result.Refusals))
	require.Empty(t, result.Credentials)
	require.Nil(t, result.Content)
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
