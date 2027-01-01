package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// piModelSeed walks one provider document the way the host seed does.
func piModelSeed(t *testing.T, document string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: piModelsPath, Content: []byte(document), Policy: piTransferPolicy(),
		Direction: TransferSeed,
	})
}

// piModelSeedDeclared walks one provider document with a declared secret.
func piModelSeedDeclared(t *testing.T, document string, declared map[string][]string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: piModelsPath, Content: []byte(document), Policy: piTransferPolicy(),
		Direction: TransferSeed, DeclaredEnvVars: declared,
	})
}

// piCorpProviderDocument is the provider file the import reviews: one provider
// with its key as a literal and one chat model beside it.
func piCorpProviderDocument() string {
	return piCorpProviderDocumentBase("sk-corp-host-key")
}

// piCorpProviderDocumentBase renders the reviewed provider with the apiKey
// spelling given, so a test can pin what the value carries and what the copy
// holds beside it.
func piCorpProviderDocumentBase(apiKey string) string {
	return `{
	"providers": {
		"corp": {
			"name": "Corp",
			"baseUrl": "https://llm.example.com/v1",
			"api": "openai-completions",
			"apiKey": "` + apiKey + `",
			"authHeader": true,
			"models": [{
				"id": "corp-chat",
				"name": "Corp Chat",
				"type": "chat",
				"api": "openai-completions",
				"input": ["text", "image"],
				"cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
				"contextWindow": 128000,
				"maxTokens": 16384,
				"reasoning": true,
				"thinkingLevelMap": {"high": "enabled_budget"},
				"promptCache": {"short": 300, "long": 3600},
				"inputLimits": {
					"maxRequestBytes": 33554432,
					"images": {
						"maxPerMessage": 8,
						"maxPerRequest": 16,
						"resize": {"maxWidth": 2000, "maxHeight": 2000, "maxBytes": 4718592, "jpegQuality": 80}
					}
				}
			}]
		}
	}
}`
}

// piGatewayDocument is a provider on the explicit host-gateway endpoint, whose
// apiKey spelling is the test's subject.
func piGatewayDocument(apiKey string) string {
	return `{"providers":{"ollama-host":{"baseUrl":"http://host.microsandbox.internal:11434/v1",` +
		`"api":"openai-completions","apiKey":"` + apiKey + `","models":[{"id":"smollm2"}]}}}`
}

// piLoopbackDocument is the canonical Ollama example of pi 1.12.0
// docs/models.md: the endpoint on the VM itself.
const piLoopbackDocument = `{"providers":{"ollama":{"baseUrl":"http://localhost:11434/v1",` +
	`"api":"openai-completions","apiKey":"ollama","models":[{"id":"qwen2.5-coder:7b"}]}}}`

// TestPiModelSeedImportsTheProvidersItReviews walks a provider file past the
// reviewed pi custom provider: the entry and its chat model install, the key
// becomes the placeholder of its secret, and the raw value reaches no config
// file. pi-ai sends the resolved key on its API's own header beside any
// authHeader setting, so the secret keeps an unlimited scope.
func TestPiModelSeedImportsTheProvidersItReviews(t *testing.T) {
	t.Parallel()

	result := piModelSeed(t, piCorpProviderDocument())

	require.Empty(t, result.Refusals, piRefusalTexts(result))
	require.Empty(t, result.DroppedState)
	require.Empty(t, result.Missing)
	require.JSONEq(t,
		piCorpProviderDocumentBase("${CORP_API_KEY}"), string(result.Content))
	require.Len(t, result.Credentials, 1)
	credential := result.Credentials[0]
	require.Equal(t, "CORP_API_KEY", credential.EnvVar)
	require.Equal(t, "sk-corp-host-key", credential.Value)
	require.Equal(t, []string{"llm.example.com"}, credential.Hosts)
	require.Nil(t, credential.HeaderFields, "pi sends its key on any header, so the secret stays unlimited")
}

// TestPiModelSeedDropsTheSchemaLikeTheSettings pins that the schema link pi
// writes in its provider file leaves the copy without being reported: no
// setting pi reads, as for the settings file.
func TestPiModelSeedDropsTheSchemaLikeTheSettings(t *testing.T) {
	t.Parallel()

	result := piModelSeed(t, `{"$schema":"https://pi.dev/schemas/models.schema.json","providers":{}}`)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.DroppedState)
	require.JSONEq(t, `{"providers":{}}`, string(result.Content))
}

// TestPiModelSeedRefusesTheValuesItDoesNotReview pins what the provider file
// holds that the import leaves out with its reason: wrong kinds, unknown
// members, and the fields pi composes or routes around.
func TestPiModelSeedRefusesTheValuesItDoesNotReview(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		refusals []string
	}{
		"headers": {
			document: `{"providers":{"corp":{"headers":{"X-Title":"journeys"}}}}`,
			refusals: []string{"providers.corp.headers: value-outside-domain: moves host request headers; " +
				"configure them in the sandbox"},
		},
		"compat": {
			document: `{"providers":{"corp":{"compat":{"imageInput":"images"}}}}`,
			refusals: []string{"providers.corp.compat: value-outside-domain: compatibility overrides " +
				"nobody reviewed; add them in the sandbox"},
		},
		"oauth": {
			document: `{"providers":{"corp":{"oauth":"radius"}}}`,
			refusals: []string{"providers.corp.oauth: value-outside-domain: logs in through pi's Radius; " +
				"sign in inside the sandbox"},
		},
		"modelOverrides": {
			document: `{"providers":{"corp":{"modelOverrides":{"m":{"name":"M"}}}}}`,
			refusals: []string{"providers.corp.modelOverrides: value-outside-domain: changes the metadata of " +
				"models the entry does not declare; declare the models you use in the sandbox"},
		},
		"an image model entered": {
			document: `{"providers":{"corp":{"models":[{"id":"irq","type":"image"}]}}}`,
			refusals: []string{"providers.corp.models: value-outside-domain: image and decision models " +
				"are not reviewed; declare them in the sandbox"},
		},
		"a classifier model entered": {
			document: `{"providers":{"corp":{"models":[{"id":"irq","type":"classifier","contextWindow":8000}]}}}`,
			refusals: []string{"providers.corp.models: value-outside-domain: image and decision models " +
				"are not reviewed; declare them in the sandbox"},
		},
		"a per-model baseUrl": {
			document: `{"providers":{"corp":{"models":[{"id":"m","baseUrl":"https://other.example.com"}]}}}`,
			refusals: []string{"providers.corp.models.baseUrl: value-outside-domain: routes that one model " +
				"to a URL nobody reviewed; give it a provider of its own"},
		},
		"a per-model headers table": {
			document: `{"providers":{"corp":{"models":[{"id":"m","headers":{"Authorization":"Bearer x"}}]}}}`,
			refusals: []string{"providers.corp.models.headers: value-outside-domain: sends request headers " +
				"for that model; configure them in the sandbox"},
		},
		"a per-model compat": {
			document: `{"providers":{"corp":{"models":[{"id":"m","compat":{"supportsStrictMode":true}}]}}}`,
			refusals: []string{"providers.corp.models.compat: value-outside-domain: compatibility overrides " +
				"nobody reviewed; add them in the sandbox"},
		},
		"samplingParams": {
			document: `{"providers":{"corp":{"models":[{"id":"m","samplingParams":{"temperature":0.5}}]}}}`,
			refusals: []string{"providers.corp.models.samplingParams: value-outside-domain: sets sampling " +
				"values nobody reviewed; configure the model in the sandbox"},
		},
		"price tiers": {
			document: `{"providers":{"corp":{"models":[{"id":"m","cost":{"input":0,"output":0,"cacheRead":` +
				`0,"cacheWrite":0,"tiers":[{"inputTokensAbove":1}]}}]}}}`,
			refusals: []string{"providers.corp.models.cost.tiers: value-outside-domain: prices each request " +
				"size; agents-sandbox copies one price"},
		},
		"a wrong display name kind": {
			document: `{"providers":{"corp":{"name":7}}}`,
			refusals: []string{"providers.corp.name: value-outside-domain"},
		},
		"a wrong apiKey kind": {
			document: `{"providers":{"corp":{"apiKey":7}}}`,
			refusals: []string{"providers.corp.apiKey: value-outside-domain"},
		},
		"an apiKey of no value": {
			document: `{"providers":{"corp":{"apiKey":""}}}`,
			refusals: []string{"providers.corp.apiKey: value-outside-domain"},
		},
		"an apiKey that runs a command": {
			document: `{"providers":{"corp":{"apiKey":"!pass show corp"}}}`,
			refusals: []string{"providers.corp.apiKey: value-outside-domain: pi runs the value as a shell " +
				"command where it loads it"},
		},
		"an api of the wrong kind": {
			document: `{"providers":{"corp":{"api":7}}}`,
			refusals: []string{"providers.corp.api: value-outside-domain"},
		},
		"a chat model that spells no id": {
			document: `{"providers":{"corp":{"models":[{"name":"M"}]}}}`,
			refusals: []string{"providers.corp.models: value-outside-domain: a chat model carries no id; " +
				"name one in the sandbox"},
		},
		"a token-shaped model id": {
			document: `{"providers":{"corp":{"models":[{"id":"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}]}}}`,
			refusals: []string{"providers.corp.models.id: value-outside-domain"},
		},
		"a reference in a model id": {
			document: `{"providers":{"corp":{"models":[{"id":"${CORP}"}]}}}`,
			refusals: []string{"providers.corp.models.id: value-outside-domain"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, test.document)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
			require.Empty(t, result.Content, "nothing of a refused file installs")
		})
	}
}

// TestPiModelSeedRefusesAProviderWhoseIdBonksTheGrammar pins the provider id
// row: pi's own spellings fit, camel case and token runs refuse, and a
// hyphenated id reviews.
func TestPiModelSeedRefusesAProviderWhoseIdBonksTheGrammar(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{
		"a camel-case spelling":       "MyCorp",
		"a dot spelling":              "my.corp",
		"a run that reads as a token": strings.Repeat("a1", 20),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, `{"providers":{"`+id+`":{"api":"openai-completions"}}}`)
			require.Len(t, result.Refusals, 1, piRefusalTexts(result))
			require.Equal(t, ReasonValueOutsideDomain, result.Refusals[0].Reason)
		})
	}
	t.Run("a hyphenated id reviews", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"my-corp_2":{"api":"openai-completions"}}}`)
		require.Empty(t, result.Refusals, piRefusalTexts(result))
	})
}

// TestPiModelSeedAsksAboutTheValuesNobodyReviewed walks the values agents-sandbox
// has not reviewed, which the import asks about and the user decides one by
// one: without a pattern or a terminal, each refuses the walk.
func TestPiModelSeedAsksAboutTheValuesNobodyReviewed(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"an off-list api":      `{"providers":{"corp":{"api":"azure-openai-responses"}}}`,
		"an off-list chat api": `{"providers":{"corp":{"models":[{"id":"m","api":"bedrock-converse-stream"}]}}}`,
		"an unknown member":    `{"providers":{"corp":{"refreshModels":true}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, document)
			for _, refusal := range result.Refusals {
				require.Equal(t, ReasonUnsupportedPath, refusal.Reason, piRefusalTexts(result))
			}
			require.Empty(t, result.Content, document)
			require.NotEmpty(t, result.Declarable, document)
		})
	}
}

// TestPiBaseURLRowJudgesTheEndpoints pins the endpoint rules of a provider's
// baseUrl: what the parsed URL names decides, and a local route or an
// unreviewed spelling refuses with its reason.
func TestPiBaseURLRowJudgesTheEndpoints(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		refusals []string
	}{
		"the VM loopback is left out whole": {
			document: `{"providers":{"corp":{"baseUrl":"http://localhost:11434/v1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: the URL points at the sandbox " +
				"VM pi runs in, not at your host; use an explicit " +
				"http://host.microsandbox.internal:<port> URL if you meant the host"},
		},
		"so is a loopback address": {
			document: `{"providers":{"corp":{"baseUrl":"http://127.0.0.1:8080"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: the URL points at the sandbox " +
				"VM pi runs in, not at your host; use an explicit " +
				"http://host.microsandbox.internal:<port> URL if you meant the host"},
		},
		"a remote http endpoint sends the conversation unencrypted": {
			document: `{"providers":{"corp":{"baseUrl":"http://llm.example.com/v1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends the conversation " +
				"unencrypted; use an https:// endpoint"},
		},
		"the gateway without a port names nothing": {
			document: `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"the gateway with a token-shaped path refuses": {
			document: `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal:8080/` +
				`a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint nobody reviewed"},
		},
		"the gateway with a plain path and a port is reviewed": {
			document: `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal:11434/v1"}}}`,
			refusals: []string{},
		},
		"a token-shaped path on a remote endpoint refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.com/` +
				`0a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint nobody reviewed"},
		},
		"a wildcard host refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://*.example.net"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a trailing dot refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net.:443/"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a userinfo spelling refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://user:pw@llm.example.net"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a query spelling refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1?x=1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a built-in id on its own host keeps the built-in default reviewed": {
			document: `{"providers":{"anthropic":{"baseUrl":"https://api.anthropic.com"}}}`,
			refusals: []string{},
		},
		"a built-in id on another host is a reroute": {
			document: `{"providers":{"anthropic":{"baseUrl":"https://gateway.example.net/anthropic"}}}`,
			refusals: []string{"providers.anthropic.baseUrl: value-outside-domain: moves the endpoint of a " +
				"provider pi builds in; give your service a provider id of its own"},
		},
		"a built-in id without a pinned default host refuses its baseUrl": {
			document: `{"providers":{"openrouter":{"baseUrl":"https://openrouter.example.net/api"}}}`,
			refusals: []string{"providers.openrouter.baseUrl: value-outside-domain: pi reaches this provider " +
				"inside its own login, so agents-sandbox cannot review a baseUrl it spells"},
		},
		"a custom provider endpoint is reviewed": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1/"}}}`,
			refusals: []string{},
		},
		"a remote key on a port above 443 refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net:8443/v1","apiKey":"sk-corp-1"}}}`,
			refusals: []string{"providers.corp.apiKey: credential-endpoint-port"},
		},
		"an undeclared reference on a port above 443 refuses too": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net:8443/v1",` +
				`"apiKey":"$CORP_API_KEY"}}}`,
			refusals: []string{"providers.corp.apiKey: credential-endpoint-port"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, test.document)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
			if len(test.refusals) == 0 {
				require.NotEmpty(t, result.Content, "a reviewed endpoint installs")
			}
		})
	}
}

// TestPiKeyRowJudgesTheCredentials pins the apiKey rules of pi's provider rows,
// one case per decision the walk reaches the user with.
func TestPiKeyRowJudgesTheCredentials(t *testing.T) {
	t.Parallel()

	t.Run("a literal stores for its endpoint host", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piCorpProviderDocumentBase("sk-corp-host-key"))

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "${CORP_API_KEY}")
		require.NotContains(t, string(result.Content), "sk-corp-host-key")
		credential := result.Credentials[0]
		require.Equal(t, "CORP_API_KEY", credential.EnvVar)
		require.Equal(t, "llm.example.com", credential.Hosts[0])
		require.Nil(t, credential.HeaderFields, "pi sends its key on any header, so the secret stays unlimited")
	})

	t.Run("an escaped literal stores the value pi sends", func(t *testing.T) {
		t.Parallel()
		// pi composes `$$sk-key` to `$sk-key`, so the secret holds the composed
		// value and the install carries only its placeholder.
		result := piModelSeed(t, piCorpProviderDocumentBase("$$sk-corp-host-key"))

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "${CORP_API_KEY}")
		require.NotContains(t, string(result.Content), "$$sk-corp-host-key")
		credential := result.Credentials[0]
		require.Equal(t, "$sk-corp-host-key", credential.Value)
	})

	t.Run("a declared reference stays in the copy unchanged", func(t *testing.T) {
		t.Parallel()
		result := piModelSeedDeclared(t, piCorpProviderDocumentBase("$CORP_API_KEY"),
			map[string][]string{"CORP_API_KEY": {"llm.example.com"}})

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "$CORP_API_KEY")
		// The host scope pi's declaration covers stays as the walk accepted it.
		require.Len(t, result.References, 1)
		reference := result.References[0]
		require.Equal(t, "CORP_API_KEY", reference.EnvVar)
		require.Equal(t, "llm.example.com", reference.Host)
		require.Nil(t, reference.HeaderFields)
	})

	t.Run("an undeclared reference offers the secret", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piCorpProviderDocumentBase("${CORP_API_KEY}"))

		require.Equal(t, []string{"providers.corp.apiKey: dependency-missing"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
		require.Len(t, result.Missing, 1)
		missing := result.Missing[0]
		require.Equal(t, "CORP_API_KEY", missing.EnvVar)
		require.Equal(t, "llm.example.com", missing.Host)
		require.Nil(t, missing.HeaderFields)
	})

	t.Run("a mixed literal and a token piece refuses", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piCorpProviderDocumentBase("a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4${CORP_API_KEY}"))

		require.Equal(t, []string{"providers.corp.apiKey: value-outside-domain: pi composes the value " +
			"from a literal and variables; hold one secret or one reference"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a literal beside a reference keeps the template", func(t *testing.T) {
		t.Parallel()
		result := piModelSeedDeclared(t, piCorpProviderDocumentBase("Bearer ${CORP_API_KEY}"),
			map[string][]string{"CORP_API_KEY": {"llm.example.com"}})

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "Bearer ${CORP_API_KEY}")
	})

	t.Run("two variables compose what nobody holds", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piCorpProviderDocumentBase("${CORP_KEY}${CORP_OTHER}"))

		require.Equal(t, []string{"providers.corp.apiKey: value-outside-domain: pi composes the value " +
			"from several variables; declare each in the sandbox instead"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a key on a cloud-login built-in id refuses", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"openrouter":{"apiKey":"sk-router-key"}}}`)

		require.Equal(t, []string{"providers.openrouter.apiKey: value-outside-domain: pi reaches this " +
			"provider inside its own login, so agents-sandbox cannot review a baseUrl it spells"},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a rerouted built-in id with a key refuses both", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"anthropic":{"baseUrl":"https://gateway.example.net/anthropic",`+
			`"apiKey":"sk-anthropic-host"}}}`)

		require.Len(t, result.Refusals, 2, piRefusalTexts(result))
		require.Equal(t, "providers.anthropic.baseUrl: value-outside-domain: moves the endpoint of a provider "+
			"pi builds in; give your service a provider id of its own",
			piRefusalTexts(result)[0])
		require.Equal(t, "providers.anthropic.apiKey: value-outside-domain: moves the endpoint of a provider "+
			"pi builds in; give your service a provider id of its own",
			piRefusalTexts(result)[1])
		require.Empty(t, result.Content)
	})

	t.Run("a header-scoped declaration refuses an unlimited key", func(t *testing.T) {
		t.Parallel()
		result := Transfer(TransferRequest{
			Path: piModelsPath, Content: []byte(piCorpProviderDocumentBase("$CORP_API_KEY")),
			Policy:    piTransferPolicy(),
			Direction: TransferSeed,
			HeaderScopes: map[string]envsecret.HeaderScope{
				"CORP_API_KEY": {Hosts: []string{"llm.example.com"}, Fields: []string{"authorization"}},
			},
		})

		require.Equal(t, []string{"providers.corp.apiKey: dependency-missing: it references a secret whose " +
			"`header_fields` must be removed"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})
}

// TestPiKeyRowRefusesCredentialsOnLocalRoutes pins the local-route rules: an
// explicit host-gateway endpoint keeps the exact reviewed dummy literal as
// plain text and refuses every other credential; the VM loopback has no
// reviewed endpoint to scope a key to.
func TestPiKeyRowRefusesCredentialsOnLocalRoutes(t *testing.T) {
	t.Parallel()

	t.Run("the gateway dummy literal is plain text", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piGatewayDocument("ollama"))

		require.Empty(t, piRefusalTexts(result))
		require.Empty(t, result.Credentials, "the dummy is no secret")
		require.Contains(t, string(result.Content), `"apiKey": "ollama"`)
		require.NotContains(t, string(result.Content), "${")
	})

	t.Run("a real key on the gateway route refuses", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piGatewayDocument("sk-real-key"))

		require.Equal(t, []string{"providers.ollama-host.apiKey: value-outside-domain: your host services " +
			"get no key copied into the sandbox; declare it yourself or point the provider at an https " +
			"endpoint"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a reference on the gateway route refuses", func(t *testing.T) {
		t.Parallel()
		result := piModelSeedDeclared(t, piGatewayDocument("$OLLAMA_API_KEY"),
			map[string][]string{"OLLAMA_API_KEY": {"host.microsandbox.internal"}})

		require.Equal(t, []string{"providers.ollama-host.apiKey: value-outside-domain: your host services " +
			"get no key copied into the sandbox; declare it yourself or point the provider at an https " +
			"endpoint"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("an escape there refuses as a composed value", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piGatewayDocument("$$ollama"))

		require.Equal(t, []string{"providers.ollama-host.apiKey: value-outside-domain: your host services " +
			"get no key copied into the sandbox; declare it yourself or point the provider at an https " +
			"endpoint"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("the Ollama example leaves the URL and its key out", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piLoopbackDocument)

		require.Equal(t, []string{
			"providers.<key 1>.baseUrl: value-outside-domain: the URL points at the sandbox VM pi runs in, " +
				"not at your host; use an explicit http://host.microsandbox.internal:<port> URL if you " +
				"meant the host",
			"providers.<key 1>.apiKey: value-outside-domain: there is no endpoint to send it to: pi inside " +
				"the sandbox cannot reach a localhost service",
		}, piRefusalTexts(result))
		// The id hides beside the value the walk refuses: the Ollama example's
		// key and provider share the dummy literal's spelling.
		require.Empty(t, result.Content)
	})
}

// TestPiModelCredentialsOnTheBuiltinDefaultsAreUnlimited pins a builtin
// provider's stored key: with no baseUrl of its own the entry keeps pi's
// default endpoint, and the secret it stores is unlimited for it.
func TestPiModelCredentialsOnTheBuiltinDefaultsAreUnlimited(t *testing.T) {
	t.Parallel()

	result := piModelSeed(t, `{"providers":{"anthropic":{"apiKey":"sk-anthropic-key"}}}`)

	require.Empty(t, piRefusalTexts(result))
	require.Contains(t, string(result.Content), "${ANTHROPIC_API_KEY}")
	credential := result.Credentials[0]
	require.Equal(t, "ANTHROPIC_API_KEY", credential.EnvVar)
	require.Equal(t, []string{"api.anthropic.com"}, credential.Hosts)
	require.Nil(t, credential.HeaderFields)
}

// piSelectorDocuments renders pi's settings beside a models file with a
// provider id declared for the cross-file selector checks.
func piSelectorDocuments(
	t *testing.T,
	settings, models string,
) (*configdecode.TransferDocument, []*configdecode.TransferDocument) {
	t.Helper()
	settingsDocument := piDocument(t, settings)
	modelsDocument := piDocument(t, models)
	return settingsDocument, []*configdecode.TransferDocument{modelsDocument}
}

// TestPiSelectorsFollowTheProvidersTheUnitTakesOver pins the cross-file checks
// of pi's selectors: a provider pi does not build in is a selector's own to
// take over exactly when the provider file imports it, and否则 the import asks,
// naming the provider.
func TestPiSelectorsFollowTheProvidersTheUnitTakesOver(t *testing.T) {
	t.Parallel()
	const modelsDocument = `{"providers":{"corp":{"api":"openai-completions","baseUrl":` +
		`"https://llm.example.net/v1"}}}`
	for name, test := range map[string]struct {
		settings string
		path     []string
		element  string
		with     Decision
		without  Decision
	}{
		"defaultProvider": {
			settings: `{"defaultProvider":"corp"}`, path: []string{"defaultProvider"},
			with: allow(), without: unreviewed(),
		},
		"modelThinkingLevels": {
			settings: `{"modelThinkingLevels":{"corp/chat":"high"}}`,
			path:     []string{"modelThinkingLevels", "corp/chat"},
			with:     allow(), without: unreviewed(),
		},
		"enabledModels entry": {
			settings: `{"enabledModels":["corp/chat"]}`, element: "corp/chat",
			path: []string{"enabledModels"},
			with: allow(), without: unreviewed(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settingsDocument, withModels := piSelectorDocuments(t, test.settings, modelsDocument)
			if test.element != "" {
				// An element shares its list's path, so the row decides what the
				// walk hands it.
				element := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: test.element}
				with := piTable.decide(test.path, element,
					&PolicyContext{Direction: TransferSeed, Document: settingsDocument, UnitDocuments: withModels})
				without := piTable.decide(test.path, element,
					&PolicyContext{Direction: TransferSeed, Document: settingsDocument})
				require.Equal(t, test.with, with, "the provider the file imports counts")
				require.Equal(t, test.without, without, "a provider nobody imports asks")
				return
			}
			node := lookupMember(settingsDocument, test.path...)
			require.NotNil(t, node)

			with := piTable.decide(test.path, node,
				&PolicyContext{Direction: TransferSeed, Document: settingsDocument, UnitDocuments: withModels})
			without := piTable.decide(test.path, node,
				&PolicyContext{Direction: TransferSeed, Document: settingsDocument})

			require.Equal(t, test.with, with, "the provider the file imports counts")
			require.Equal(t, test.without, without, "a provider nobody imports asks")
		})
	}

	t.Run("defaultModel beside a declared provider", func(t *testing.T) {
		t.Parallel()
		settingsDocument, withModels := piSelectorDocuments(t,
			`{"defaultProvider":"corp","defaultModel":"corp-chat"}`, modelsDocument)
		node := lookupMember(settingsDocument, "defaultModel")

		with := piTable.decide([]string{"defaultModel"}, node,
			&PolicyContext{Direction: TransferSeed, Document: settingsDocument, UnitDocuments: withModels})
		without := piTable.decide([]string{"defaultModel"}, node,
			&PolicyContext{Direction: TransferSeed, Document: settingsDocument})

		require.Equal(t, allow(), with)
		require.Equal(t, unreviewed(), without)
	})
}

// TestPiModelVocabularyIsPinned pins the release vocabulary the provider rows
// read: the chat APIs that run from a key, the built-in default hosts, the
// provider id grammar, and the reviewed dummy literal.
func TestPiModelVocabularyIsPinned(t *testing.T) {
	t.Parallel()
	require.True(t, slices.IsSorted(piChatApis), "the api vocabulary stays sorted")
	require.True(t, slices.IsSortedFunc(piBuiltinAPIHosts, func(a, b piBuiltinAPIHost) int {
		return strings.Compare(a.id, b.id)
	}), "the built-in hosts stay sorted by id")
	require.Equal(t, "ollama", piDummyKey,
		"the dummy literal is the apiKey the Ollama example of pi 1.12.0 docs/models.md spells")
	for _, api := range []string{
		"anthropic-messages", "openai-completions", "openai-responses", "mistral-conversations",
		"google-generative-ai",
	} {
		require.Contains(t, piChatApis, api, api)
	}
	for _, api := range []string{
		"azure-openai-responses", "openai-codex-responses", "google-vertex", "google-interactions",
		"bedrock-converse-stream", "pi-messages",
	} {
		require.NotContains(t, piChatApis, api, "a cloud-login API is never a reviewed word")
	}
	for _, id := range piBuiltinProviders {
		require.True(t, piProviderIDPattern.MatchString(id), "the provider id grammar spells %s", id)
		_, known := piBuiltinAPIHostOf(id)
		if !known {
			require.Contains(t, piBuiltinUntypedHosts, id,
				"the built-in ids without a pinned default host stay reviewed as untyped")
		}
	}
	require.Len(t, piBuiltinUntypedHosts, 10)
}

// piBuiltinUntypedHosts are the built-in ids pi-ai 1.12.0 resolves per model,
// account or login, so their baseUrl has no default to move away from: the
// transfer refuses a baseUrl on them with a reason.
var piBuiltinUntypedHosts = []string{
	"amazon-bedrock", "azure", "cloudflare-ai-gateway", "cloudflare-workers-ai",
	"google-vertex", "opencode", "opencode-go", "openrouter", "radius", "typesafe",
}

// TestPiModelRowsStateTheirEffects pins what the import says about the
// provider rows it reviews: an unreviewed remote endpoint asks at every import
// and names the host, a host-gateway endpoint carries the network note, and a
// value nobody reviewed hides its spelling.
func TestPiModelRowsStateTheirEffects(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document   string
		keyPath    []string
		askAlways  bool
		withheld   bool
		reasonPart string
		effect     EffectKind
	}{
		"a custom remote endpoint": {
			document:  `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1"}}}`,
			keyPath:   []string{"providers", "corp", "baseUrl"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "a host nobody reviewed for this provider",
		},
		"a host-gateway endpoint": {
			document:  `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal:11434/v1"}}}`,
			keyPath:   []string{"providers", "corp", "baseUrl"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "network.profile: [public, host]",
		},
		"an api the prefix list does not carry": {
			document:  `{"providers":{"corp":{"api":"azure-openai-responses"}}}`,
			keyPath:   []string{"providers", "corp", "api"},
			askAlways: true, withheld: true, effect: EffectUndecided,
			reasonPart: "uses a value agents-sandbox has not reviewed",
		},
		"a provider name": {
			document: piCorpProviderDocument(), keyPath: []string{"providers", "corp", "name"},
			effect: EffectHarmless,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			effect := settingEffectAt(t, piPolicyName, test.document, test.keyPath...)
			require.Equal(t, test.effect, effect.kind)
			require.Equal(t, test.askAlways, effect.askAlways)
			require.Contains(t, effect.reason, test.reasonPart)
			if test.withheld {
				require.True(t, effect.withholdsValue, "the line hides an off-list value")
			}
		})
	}
}
