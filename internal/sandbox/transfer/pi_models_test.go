package transfer

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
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
			"baseUrl": "https://llm.example.net/v1",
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
	require.Equal(t, []string{"llm.example.net"}, credential.Hosts)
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
			document: `{"providers":{"corp":{"models":[{"id":"m","baseUrl":"https://other.example.net"}]}}}`,
			refusals: []string{"providers.corp.models.baseUrl: value-outside-domain: routes that one model " +
				"to a URL nobody reviewed; give it a provider of its own"},
		},
		"a per-model baseUrl on an override": {
			document: `{"providers":{"corp":{"modelOverrides":{"m":{"baseUrl":"https://other.example.net"}}}}}`,
			refusals: []string{"providers.corp.modelOverrides.m.baseUrl: value-outside-domain: routes that one " +
				"model to a URL nobody reviewed; give it a provider of its own"},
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
		"a provider entry that is not an object": {
			document: `{"providers":{"corp":"oops"}}`,
			refusals: []string{"providers.corp: value-outside-domain"},
		},
		"a token run behind a hyphen inside a model id": {
			document: `{"providers":{"corp":{"models":[{"id":"llama-0123456789abcdef0123456789abcdef"}]}}}`,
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
		"a camel-case spelling":        "MyCorp",
		"a dot spelling":               "my.corp",
		"a run that reads as a token":  strings.Repeat("a1", 20),
		"a token run behind a hyphen":  "sk-0123456789abcdef0123456789abcdef",
		"a token run behind no hyphen": "corp0123456789abcdef4321abcdef",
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
		result := piModelSeed(
			t,
			`{"providers":{"my-corp_2":{"baseUrl":"https://llm.example.net/v1","api":"openai-completions"}}}`,
		)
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
		"a model type pi does not review": `{"providers":{"corp":{"models":[{` +
			`"id":"m","type":"mystery"}]}}}`,
		"a thinking level pi's map does not carry": `{"providers":{"corp":{"models":[{` +
			`"id":"m","thinkingLevelMap":{"supermax":"on"}}]}}}`,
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
		"so is the VM's IPv6 loopback": {
			document: `{"providers":{"corp":{"baseUrl":"https://[::1]:11434/v1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: the URL points at the sandbox " +
				"VM pi runs in, not at your host; use an explicit " +
				"http://host.microsandbox.internal:<port> URL if you meant the host"},
		},
		"a remote http endpoint sends the conversation unencrypted": {
			document: `{"providers":{"corp":{"baseUrl":"http://llm.example.net/v1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends the conversation " +
				"unencrypted; use an https:// endpoint"},
		},
		"a remote IPv4 endpoint is reviewed": {
			document: `{"providers":{"corp":{"baseUrl":"https://8.8.8.8/v1"}}}`,
			refusals: []string{},
		},
		"an endpoint without a host refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https:///v1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a bare query marker refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1?"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a baseUrl holding a reference refuses": {
			document: `{"providers":{"corp":{"baseUrl":"${ACME_BASE}"}}}`,
			refusals: []string{"providers.corp.baseUrl: unauthorized-reference"},
		},
		"a root path with its trailing slash is reviewed": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net//"}}}`,
			refusals: []string{},
		},
		"a path with an empty segment refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net//v1"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint nobody reviewed"},
		},
		"a path segment outside the grammar refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1/foo%20bar"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint nobody reviewed"},
		},
		"the gateway without a port names nothing": {
			document: `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"the https gateway needs no port": {
			document: `{"providers":{"corp":{"baseUrl":"https://host.microsandbox.internal/v1"}}}`,
			refusals: []string{},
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
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/` +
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
		"a fragment spelling refuses": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1#read"}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a scheme pi does not speak refuses": {
			document: `{"providers":{"corp":{"baseUrl":"ftp://llm.example.net/v1"}}}`,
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
		require.Equal(t, "llm.example.net", credential.Hosts[0])
		require.Nil(t, credential.HeaderFields, "pi sends its key on any header, so the secret stays unlimited")
	})

	t.Run("the gateway dummy spelling on a remote route is no plain text", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piCorpProviderDocumentBase("ollama"))

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "${CORP_API_KEY}")
		require.NotContains(t, string(result.Content), `"apiKey": "ollama"`)
		credential := result.Credentials[0]
		require.Equal(t, "CORP_API_KEY", credential.EnvVar)
		require.Equal(t, "ollama", credential.Value)
		require.Equal(t, []string{"llm.example.net"}, credential.Hosts)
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
			map[string][]string{"CORP_API_KEY": {"llm.example.net"}})

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "$CORP_API_KEY")
		// The host scope pi's declaration covers stays as the walk accepted it.
		require.Len(t, result.References, 1)
		reference := result.References[0]
		require.Equal(t, "CORP_API_KEY", reference.EnvVar)
		require.Equal(t, "llm.example.net", reference.Host)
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
		require.Equal(t, "llm.example.net", missing.Host)
		require.Nil(t, missing.HeaderFields)
	})

	t.Run("a mixed literal and a token piece refuses", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piCorpProviderDocumentBase("a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4${CORP_API_KEY}"))

		require.Equal(t, []string{"providers.corp.apiKey: value-outside-domain: pi composes the value " +
			"from a literal and variables; hold one secret or one reference"}, piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("an ordinary literal API key stores whole", func(t *testing.T) {
		t.Parallel()
		// A plain literal is one secret for its endpoint host, whatever token
		// pieces its spelling carries: the token checks gate a mixed template,
		// not the whole-value literal pi resolves.
		const apiKey = "sk-proj-0123456789abcdef0123456789abcdef"
		result := piModelSeed(t, piCorpProviderDocumentBase(apiKey))

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), "${CORP_API_KEY}")
		require.NotContains(t, string(result.Content), apiKey)
		credential := result.Credentials[0]
		require.Equal(t, "CORP_API_KEY", credential.EnvVar)
		require.Equal(t, apiKey, credential.Value)
		require.Equal(t, []string{"llm.example.net"}, credential.Hosts)
		require.Nil(t, credential.HeaderFields, "pi sends its key on any header, so the secret stays unlimited")
	})

	t.Run("a literal beside a reference keeps the template", func(t *testing.T) {
		t.Parallel()
		result := piModelSeedDeclared(t, piCorpProviderDocumentBase("Bearer ${CORP_API_KEY}"),
			map[string][]string{"CORP_API_KEY": {"llm.example.net"}})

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

	t.Run("a header-scoped declaration refuses an unlimited key", func(t *testing.T) {
		t.Parallel()
		result := Transfer(TransferRequest{
			Path: piModelsPath, Content: []byte(piCorpProviderDocumentBase("$CORP_API_KEY")),
			Policy:    piTransferPolicy(),
			Direction: TransferSeed,
			HeaderScopes: map[string]envsecret.HeaderScope{
				"CORP_API_KEY": {Hosts: []string{"llm.example.net"}, Fields: []string{"authorization"}},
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

	t.Run("a reference beside the dummy literal refuses", func(t *testing.T) {
		t.Parallel()
		// The dummy's exception covers the literal standing alone: the literal
		// piece `ollama` beside a reference is a composed value on a local
		// route, which the import refuses whatever the declaration holds.
		for _, apiKey := range []string{"ollama${OLLAMA_KEY}", "${OLLAMA_KEY}ollama"} {
			result := piModelSeedDeclared(t, piGatewayDocument(apiKey),
				map[string][]string{"OLLAMA_KEY": {"host.microsandbox.internal"}})

			require.Equal(t, []string{"providers.ollama-host.apiKey: value-outside-domain: " +
				"your host services get no key copied into the sandbox; declare it yourself or point " +
				"the provider at an https endpoint"}, piRefusalTexts(result))
			require.Empty(t, result.Content, apiKey)
		}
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

// piOllamaHostGatewayDocument is the canonical Ollama example of pi 1.12.0
// docs/models.md moved to the host-gateway route, the one its dummy key speaks
// to inside the sandbox, with the display name pi allows beside its id: the
// provider's id, its `name`, and its apiKey literal share one spelling.
const piOllamaHostGatewayDocument = `{"providers":{"ollama":{"name":"ollama",
"baseUrl":"http://host.microsandbox.internal:11434/v1","api":"openai-completions",
"apiKey":"ollama","models":[{"id":"qwen2.5-coder:7b"}]}}}`

// TestPiModelSeedShowsTheProviderNameItsCredentialIs pins the summary of the
// Ollama example on the host-gateway route, whose apiKey literal equals the
// provider's id and display name: the dummy is no secret and the copy keeps
// its spelling in plain text, so the entry's paths, the display name value,
// and the settings selector that names the provider show it, instead of
// hiding behind the credential value as entry N.
func TestPiModelSeedShowsTheProviderNameItsCredentialIs(t *testing.T) {
	t.Parallel()

	files := []UnitFile{
		{Path: piSettingsPath, Content: []byte(`{"defaultProvider":"ollama","defaultModel":"qwen2.5-coder:7b"}`)},
		{Path: piModelsPath, Content: []byte(piOllamaHostGatewayDocument)},
	}
	complete := review(t, piTransferPolicy(), files)

	require.Empty(t, complete.Refusals)
	require.Empty(t, complete.PlainTextProviders, "the dummy is no secret, so no provider is named one")
	displayName := settingNamed(t, complete, "providers.ollama.name")
	require.Equal(t, "providers.ollama.name", complete.Settings[displayName].Name)
	require.Equal(t, "ollama", complete.Settings[displayName].Shown)
	key := settingNamed(t, complete, "providers.ollama.apiKey")
	require.Equal(t, "providers.ollama.apiKey", complete.Settings[key].Name)
	require.Equal(t, "ollama", complete.Settings[key].Shown)
	selector := settingNamed(t, complete, "defaultProvider")
	require.Equal(t, "defaultProvider", complete.Settings[selector].Name)
	require.Equal(t, "ollama", complete.Settings[selector].Shown)
}

// piEntryDocument is the document of one reviewed provider entry, whose value
// is the test's subject.
func piEntryDocument(entry string) string {
	return `{"providers":{"acme":` + entry + `}}`
}

// TestPiModelRowsRefuseAnEntryPiComposesNothingFrom pins the composition rule
// that keeps pi's startup warning out of the sandbox: an entry the copy hands
// pi next to nothing it reads — pi composes a provider only beside its baseUrl,
// headers, compat, a non-empty model-override map, its chat models, a non-empty
// apiKey, the OAuth login, or an authHeader — refuses, so the import leaves it
// out instead of writing a file pi warns about.
func TestPiModelRowsRefuseAnEntryPiComposesNothingFrom(t *testing.T) {
	t.Parallel()

	t.Run("an api alone composes nothing", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"api":"openai-completions"}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryNothingToCompose},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a name alone composes nothing", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"name":"Acme"}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryNothingToCompose},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("an empty entry composes nothing", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryNothingToCompose},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a header table composes the entry", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"headers":{"X-Title":"journeys"}}`))

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"X-Title": "journeys"`)
	})

	t.Run("an authHeader field alone composes the entry", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"authHeader":false}`))

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"authHeader": false`)
	})

	t.Run("a header table beside an empty models list composes the entry", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"headers":{"X-Title":"journeys"},"models":[]}`))

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"X-Title": "journeys"`)
	})

	t.Run("an empty override map composes nothing", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"modelOverrides":{}}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryNothingToCompose},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a non-empty override map composes the entry", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"modelOverrides":{"m":{"name":"M"}}}`))

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"modelOverrides"`)
	})
}

// TestPiModelRowsRefuseChatModelsPiCannotCompose pins the composition of an
// entry's chat models: a chat model of a provider pi does not build in, and one
// that pi builds in whose catalog cannot resolve both its api and its endpoint
// (typesafe lists no models, azure's spell no endpoint), resolves both from the
// entry or the provider; pi throws the whole composition and warns about
// models.json, so such a model refuses the entry. Both sizes stay positive.
func TestPiModelRowsRefuseChatModelsPiCannotCompose(t *testing.T) {
	t.Parallel()

	t.Run("a chat model of a custom id needs an endpoint and an api", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"api":"openai-completions","models":[{"id":"acme-chat"}]}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryUncomposeableModels},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a chat model that names no api beside the endpoint", func(t *testing.T) {
		t.Parallel()
		// The endpoint alone composes nothing for a custom id: pi resolves its
		// api from the entry or the model, and neither carries one.
		result := piModelSeed(
			t,
			piEntryDocument(`{"baseUrl":"https://llm.example.net/v1","models":[{"id":"acme-chat"}]}`),
		)

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryUncomposeableModels},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("an api beside an empty models list still composes nothing", func(t *testing.T) {
		t.Parallel()
		// An api is not among the members pi composes the entry beside, and the
		// empty models list adds none.
		result := piModelSeed(t, piEntryDocument(`{"api":"openai-completions","models":[]}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryNothingToCompose},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a chat model with its own api beside the endpoint composes", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(
			`{"baseUrl":"https://llm.example.net/v1","models":[{"id":"acme-chat","api":"openai-completions"}]}`))

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"id": "acme-chat"`)
	})

	t.Run("azure's catalog spells no endpoint", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"azure":{"models":[{"id":"acme-chat","api":"openai-completions"}]}}}`)

		require.Equal(t, []string{"providers.azure: value-outside-domain: " + piEntryUncomposeableModels},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("typesafe's catalog holds no chat models", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(
			t,
			`{"providers":{"typesafe":{"api":"openai-completions","models":[{"id":"acme-chat"}]}}}`,
		)

		require.Equal(t, []string{"providers.typesafe: value-outside-domain: " + piEntryUncomposeableModels},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a built-in id's chat model composes from its catalog", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"anthropic":{"models":[{"id":"acme-chat"}]}}}`)

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"id": "acme-chat"`)
	})

	t.Run("a non-positive contextWindow cannot compose", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(`{"baseUrl":"https://llm.example.net/v1",
"models":[{"id":"acme-chat","contextWindow":0}]}`))

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryUnsizedModel},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a non-positive maxTokens cannot compose", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1",
"api":"openai-completions","models":[{"id":"acme-chat","maxTokens":-1}]}}}`)

		require.Equal(t, []string{"providers.acme: value-outside-domain: " + piEntryUnsizedModel},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a positive size smaller than one composes", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, piEntryDocument(
			`{"baseUrl":"https://llm.example.net/v1","api":"openai-completions",
"models":[{"id":"acme-chat","contextWindow":0.5}]}`))

		require.Empty(t, piRefusalTexts(result), piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"id": "acme-chat"`)
	})
}

// TestPiModelSeedLeavesAProviderEntryPiCannotLoadOut pins the leave-out of a
// whole entry the copy hands pi nothing it composes from: the reviewed loopback
// endpoint and its key leave out with their own refusals, the remainder of the
// entry then leaves out with what pi composes nothing of, and the import
// writes pi none of it beside the providers table pi's schema requires.
func TestPiModelSeedLeavesAProviderEntryPiCannotLoadOut(t *testing.T) {
	t.Parallel()

	files := []UnitFile{{Path: piModelsPath, Content: []byte(`{
"providers":{"ollama-host":{"name":"Ollama local","baseUrl":"http://localhost:11434/v1",
"api":"openai-completions","apiKey":"sk-host-lab-key-9881","models":[{"id":"qwen3:8b"}]}}}`)}}
	complete := review(t, piTransferPolicy(), files)
	baseURL := settingNamed(t, complete, "providers.ollama-host.baseUrl")
	apiKey := settingNamed(t, complete, "providers.ollama-host.apiKey")
	require.NotNil(t, complete.Settings[baseURL].Refusal, "the loopback URL refuses in any case")
	require.NotNil(t, complete.Settings[apiKey].Refusal)

	// what is left of the entry composes nothing: pi would warn about the file,
	// so every remaining part joins the leave-out whatever the user chose.
	leftOut := []int{baseURL, apiKey}
	for grown := true; grown; {
		grown = false
		reviewed := review(t, piTransferPolicy(), files, leftOut...)
		for index, setting := range reviewed.Settings {
			if setting.Invalid != nil && !slices.Contains(leftOut, index) {
				leftOut = append(leftOut, index)
				grown = true
			}
		}
	}
	api := settingNamed(t, complete, "providers.ollama-host.api")
	models := settingNamed(t, complete, "providers.ollama-host.models")
	name := settingNamed(t, complete, "providers.ollama-host.name")
	require.Contains(t, leftOut, api)
	require.Contains(t, leftOut, models)
	require.Contains(t, leftOut, name)

	withOut := review(t, piTransferPolicy(), files, leftOut...)
	require.Empty(t, withOut.Refusals)
	walk := WalkUnit(UnitWalkRequest{
		Policy: piTransferPolicy(), Direction: TransferSeed, Files: files, Shared: seedShared(),
		LeftOut: withOut.LeftOutPaths,
	})
	member := walk.Copied()[0]
	require.Empty(t, member.Result.Refusals, piRefusalTexts(member.Result))
	require.JSONEq(t, `{"providers":{}}`, string(member.Result.Content),
		"pi's schema requires the providers table, which the empty copy keeps")
}

// TestPiModelSeedImportsTheBuiltInOpenrouterDefault pins the pi walkthrough's
// openrouter entry: pi 1.12.0 creates its own openrouter provider on
// https://openrouter.ai/api/v1 with the OPENROUTER_API_KEY environment variable,
// so an entry beside that endpoint (a trailing slash aside) moves nothing — the
// URL stays pi's own and the key is handled like any provider's, declared or
// offered as the secret — while any other URL still refuses as the endpoint
// mover pi's own release does not spell the copy holds.
func TestPiModelSeedImportsTheBuiltInOpenrouterDefault(t *testing.T) {
	t.Parallel()

	entry := func(baseURL string) string {
		return `{"providers":{"openrouter":{"baseUrl":"` + baseURL + `","apiKey":"$OPENROUTER_API_KEY"}}}`
	}

	t.Run("an undeclared reference beside the default URL offers the secret", func(t *testing.T) {
		t.Parallel()
		for _, baseURL := range []string{"https://openrouter.ai/api/v1", "https://openrouter.ai/api/v1/"} {
			result := piModelSeed(t, entry(baseURL))

			require.Equal(t, []string{"providers.openrouter.apiKey: dependency-missing"}, piRefusalTexts(result))
			require.Empty(t, result.Content)
			require.Len(t, result.Missing, 1)
			require.Equal(t, "OPENROUTER_API_KEY", result.Missing[0].EnvVar)
			require.Equal(t, "openrouter.ai", result.Missing[0].Host)
			require.Nil(t, result.Missing[0].HeaderFields)
		}
	})

	t.Run("a declared reference travels as pi saves it", func(t *testing.T) {
		t.Parallel()
		result := piModelSeedDeclared(t, entry("https://openrouter.ai/api/v1"),
			map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}})

		require.Empty(t, piRefusalTexts(result))
		require.Contains(t, string(result.Content), `"apiKey": "$OPENROUTER_API_KEY"`)
		require.Len(t, result.References, 1)
		require.Equal(t, "OPENROUTER_API_KEY", result.References[0].EnvVar)
		require.Equal(t, "openrouter.ai", result.References[0].Host)
		require.Nil(t, result.References[0].HeaderFields)
	})

	t.Run("any other URL refuses the entry beside its key", func(t *testing.T) {
		t.Parallel()
		for name, baseURL := range map[string]string{
			"a path off the default": "https://openrouter.ai/api/v9",
			"another host":           "https://proxy.example.net/api/v1",
			"another port":           "https://openrouter.ai:8443/api/v1",
		} {
			result := piModelSeed(t, entry(baseURL))

			require.Equal(t, []string{
				"providers.openrouter.baseUrl: value-outside-domain: " + piUnpinnedBuiltin,
				"providers.openrouter.apiKey: value-outside-domain: " + piReroutedBuiltin,
			}, piRefusalTexts(result), name)
			require.Empty(t, result.Content, name)
		}
	})
}

// TestPiModelCredentialsOnTheBuiltinDefaultsAreUnlimited pins a built-in id
// with only its key: the entry keeps pi's own default endpoint and stores one
// unlimited msb secret for it.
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

// TestPiHoldsStringValueCountsOnlyNonEmptyStringMembers pins the value truth pi
// composes a provider setting beside: only a member that is a string whose
// decoded value is not empty holds one, never a number, boolean, or null
// spelled in its place.
func TestPiHoldsStringValueCountsOnlyNonEmptyStringMembers(t *testing.T) {
	t.Parallel()
	content := []byte(`{"spelled":"openai-completions","empty":"","count":5,"flag":true,"nothing":null}`)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, content, len(content))
	require.NoError(t, err)

	for name, want := range map[string]bool{
		"spelled": true, "empty": false, "count": false, "flag": false, "nothing": false, "absent": false,
	} {
		require.Equal(t, want, piHoldsStringValue(document.Root, name), "case member %q", name)
	}
}

// TestPiModelsFileDecideKeepsTheProvidersTablePiSchemaRequires pins the file
// decide when the import leaves pi nothing of its provider file: the copy keeps
// the empty providers table pi's schema requires, never locating the member
// whose key it adds.
func TestPiModelsFileDecideKeepsTheProvidersTablePiSchemaRequires(t *testing.T) {
	t.Parallel()
	content := []byte(`{}`)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, content, len(content))
	require.NoError(t, err)

	require.Empty(t, piPolicy{}.fileDecide(piModelsPath, document))
	require.Empty(t, cmp.Diff(
		[]configdecode.TransferMember{{
			Key: piUnitProviderKey, KeyOffset: -1,
			Value: &configdecode.TransferValue{Kind: configdecode.TransferObject},
		}},
		document.Root.Members,
	))
}

// TestPiRowsRefuseWrongKindsAndBounds pins the kinds and bounds pi's provider
// rows refuse: every wrong kind, number, bound, and unknown field, and the
// refusals two rows name beside one another.
func TestPiRowsRefuseWrongKindsAndBounds(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		refusals []string
	}{
		"a wrong kind of models array": {
			document: `{"providers":{"corp":{"models":7}}}`,
			refusals: []string{"providers.corp.models: value-outside-domain"},
		},
		"a models table instead of a list": {
			document: `{"providers":{"corp":{"models":{"id":"m"}}}}`,
			refusals: []string{"providers.corp.models: value-outside-domain"},
		},
		"a wrong kind of model entry": {
			document: `{"providers":{"corp":{"models":[5]}}}`,
			refusals: []string{"providers.corp.models: value-outside-domain"},
		},
		"a wrong kind of model id": {
			document: `{"providers":{"corp":{"models":[{"id":5}]}}}`,
			refusals: []string{"providers.corp.models.id: value-outside-domain"},
		},
		"a wrong kind of input list": {
			document: `{"providers":{"corp":{"models":[{"id":"m","input":7}]}}}`,
			refusals: []string{"providers.corp.models.input: value-outside-domain"},
		},
		"a string input instead of a list": {
			document: `{"providers":{"corp":{"models":[{"id":"m","input":"text"}]}}}`,
			refusals: []string{"providers.corp.models.input: value-outside-domain"},
		},
		"an input modality pi does not take": {
			document: `{"providers":{"corp":{"models":[{"id":"m","input":["audio"]}]}}}`,
			refusals: []string{"providers.corp.models.input: value-outside-domain"},
		},
		"a nested input list": {
			document: `{"providers":{"corp":{"models":[{"id":"m","input":[["text"]]}]}}}`,
			refusals: []string{"providers.corp.models.input: value-outside-domain"},
		},
		"a wrong kind of authHeader": {
			document: `{"providers":{"corp":{"authHeader":7}}}`,
			refusals: []string{"providers.corp.authHeader: value-outside-domain"},
		},
		"a wrong kind of baseUrl": {
			document: `{"providers":{"corp":{"baseUrl":7}}}`,
			refusals: []string{"providers.corp.baseUrl: value-outside-domain"},
		},
		"a token-shaped level value": {
			document: `{"providers":{"corp":{"models":[{"id":"m",` +
				`"thinkingLevelMap":{"high":"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}]}}}`,
			refusals: []string{"providers.corp.models.thinkingLevelMap.high: value-outside-domain"},
		},
		"a wrong kind of level value": {
			document: `{"providers":{"corp":{"models":[{"id":"m","thinkingLevelMap":{"high":5}}]}}}`,
			refusals: []string{"providers.corp.models.thinkingLevelMap.high: value-outside-domain"},
		},
		"a wrong kind of model count": {
			document: `{"providers":{"corp":{"models":[{"id":"m","contextWindow":"x"}]}}}`,
			refusals: []string{"providers.corp.models.contextWindow: value-outside-domain"},
		},
		"a null level value hides the level and travels": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","api":"openai-completions",` +
				`"models":[{"id":"m","thinkingLevelMap":{"high":null}}]}}}`,
			refusals: []string{},
		},
		"a non-positive maxTokens refuses the entry": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","api":"openai-completions",` +
				`"models":[{"id":"m","maxTokens":0,"contextWindow":9007199254740992}]}}}`,
			refusals: []string{"providers.corp: value-outside-domain: " + piEntryUnsizedModel},
		},
		"chat-model metadata numbers carry no reviewed range": {
			document: `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","api":"openai-completions",` +
				`"models":[{"id":"m","contextWindow":9007199254740992,"promptCache":{"short":0},` +
				`"inputLimits":{"maxRequestBytes":0,"images":{"maxPerMessage":0,"maxPerRequest":0,` +
				`"resize":{"maxWidth":0,"maxHeight":0,"maxBytes":0,"jpegQuality":101}}}}]}}}`,
			refusals: []string{},
		}, "a wrong kind of resized limit": {
			document: `{"providers":{"corp":{"models":[{"id":"m",` +
				`"inputLimits":{"maxRequestBytes":"x"}}]}}}`,
			refusals: []string{"providers.corp.models.inputLimits.maxRequestBytes: value-outside-domain"},
		},
		"a wrong kind of cache seconds": {
			document: `{"providers":{"corp":{"models":[{"id":"m","promptCache":{"short":"300"}}]}}}`,
			refusals: []string{"providers.corp.models.promptCache.short: value-outside-domain"},
		},
		"a display name of no value": {
			document: `{"providers":{"corp":{"name":""}}}`,
			refusals: []string{"providers.corp.name: value-outside-domain"},
		},
		"an apiKey beside a URL pi cannot spell remotely": {
			document: `{"providers":{"corp":{"baseUrl":"https://[bad::1888","apiKey":"sk-key-1"}}}`,
			refusals: []string{
				"providers.corp.baseUrl: value-outside-domain: sends requests and any key to an endpoint " +
					"whose host cannot be read",
				"providers.corp.apiKey: value-outside-domain: sends requests and any key to an endpoint " +
					"whose host cannot be read",
			},
		},
		"two ids that derive one secret name": {
			document: `{"providers":{"acme_v1":{"api":"openai-completions"},"acme-v1":{"api":"openai-completions"}}}`,
			refusals: []string{
				"providers.acme_v1: credential-conflict",
				"providers.acme-v1: credential-conflict",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, test.document)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
			if len(test.refusals) == 0 {
				require.NotEmpty(t, result.Content, "a reviewed value installs")
			}
		})
	}
}

// TestPiModelRowsRefuseTheKeyBothRowsName pins what a reroute refuses beside
// it: the baseUrl row names the moved endpoint, and the apiKey row refuses,
// with or without a key standing beside it, whatever else the entry holds.
func TestPiModelRowsRefuseTheKeyBothRowsName(t *testing.T) {
	t.Parallel()

	t.Run("a reroute off a pinned host, with and without its key", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"anthropic":`+
			`{"baseUrl":"https://gateway.example.net/anthropic"},"openai":{"baseUrl":`+
			`"https://gateway.example.net"}}}`)

		require.Len(t, result.Refusals, 2, piRefusalTexts(result))
		for index, id := range []string{"anthropic", "openai"} {
			require.Contains(t, piRefusalTexts(result)[index], "providers."+id+".baseUrl")
		}
		require.Empty(t, result.Content)
	})

	t.Run("a key beside a reroute off a pinned host refuses with it", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"anthropic":`+
			`{"baseUrl":"https://gateway.example.net/anthropic","apiKey":"sk-anthropic-key"}}}`)

		require.Len(t, result.Refusals, 2, piRefusalTexts(result))
		require.Contains(t, piRefusalTexts(result)[0], "providers.anthropic.baseUrl")
		require.Equal(t, "providers.anthropic.apiKey: value-outside-domain: moves the endpoint of a "+
			"provider pi builds in; give your service a provider id of its own", piRefusalTexts(result)[1])
		require.Empty(t, result.Content)
	})

	t.Run("a reroute on a provider pi's login reaches, with a key", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"openrouter":{"baseUrl":`+
			`"https://openrouter.example.net/api","apiKey":"sk-openrouter-host"}}}`)

		require.Len(t, result.Refusals, 2, piRefusalTexts(result))
		require.Equal(t, "providers.openrouter.baseUrl: value-outside-domain: pi reaches this provider "+
			"inside its own login, so agents-sandbox cannot review a baseUrl it spells",
			piRefusalTexts(result)[0])
		require.Equal(t, "providers.openrouter.apiKey: value-outside-domain: moves the endpoint of a "+
			"provider pi builds in; give your service a provider id of its own",
			piRefusalTexts(result)[1])
		require.Empty(t, result.Content)
	})

	t.Run("a key on a provider pi's login reaches, without a baseUrl", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"openrouter":{"apiKey":"sk-openrouter-host"}}}`)

		require.Equal(t, []string{"providers.openrouter.apiKey: value-outside-domain: pi reaches this " +
			"provider inside its own login, so agents-sandbox cannot review a baseUrl it spells"},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})

	t.Run("a key on a provider pi builds in, with a loopback baseUrl", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"anthropic":{"baseUrl":"http://localhost:11434/v1",`+
			`"apiKey":"sk-anthropic-key"}}}`)

		require.Len(t, result.Refusals, 2, piRefusalTexts(result))
		require.Contains(t, piRefusalTexts(result)[0],
			"providers.anthropic.baseUrl: value-outside-domain: the URL points at the sandbox VM")
		require.Contains(t, piRefusalTexts(result)[1],
			"providers.anthropic.apiKey: value-outside-domain: there is no endpoint to send it to")
		require.Empty(t, result.Content)
	})

	t.Run("a same-host reroute keeps the built-in default reviewed with its key", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"anthropic":{"baseUrl":"https://api.anthropic.com",`+
			`"apiKey":"sk-anthropic-key"}}}`)

		require.Empty(t, piRefusalTexts(result))
		require.NotContains(t, string(result.Content), "sk-anthropic-key")
		credential := result.Credentials[0]
		require.Equal(t, "ANTHROPIC_API_KEY", credential.EnvVar)
		require.Equal(t, []string{"api.anthropic.com"}, credential.Hosts)
	})

	t.Run("a key on a custom provider without its endpoint", func(t *testing.T) {
		t.Parallel()
		result := piModelSeed(t, `{"providers":{"acme":{"apiKey":"sk-acme-key-9881"}}}`)

		require.Equal(t, []string{"providers.acme.apiKey: credential-unclassified: pi registers the " +
			"provider only beside its baseUrl, so agents-sandbox stores its key for no endpoint"},
			piRefusalTexts(result))
		require.Empty(t, result.Content)
	})
}

// TestPiEndpointsOnRemotePortsRefuseTheirCredential pins the port rules a
// credential takes on a remote endpoint: a literal always, an undeclared
// reference beside it, never one a declaration covers.
func TestPiEndpointsOnRemotePortsRefuseTheirCredential(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		declared map[string][]string
		refusals []string
	}{
		"a literal on a port above 443 refuses": {
			document: piCorpProviderDocumentBase("sk-corp-host-key"),
			refusals: []string{"providers.corp.apiKey: credential-endpoint-port"},
		},
		"an undeclared reference on a port above 443 refuses": {
			document: piCorpProviderDocumentBase("$CORP_API_KEY"),
			refusals: []string{"providers.corp.apiKey: credential-endpoint-port"},
		},
		"a declared reference on a port above 443 travels": {
			document: piCorpProviderDocumentBase("$CORP_API_KEY"),
			declared: map[string][]string{"CORP_API_KEY": {"llm.example.net"}},
			refusals: []string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := strings.Replace(
				test.document,
				"https://llm.example.net/v1",
				"https://llm.example.net:8443/v1",
				1,
			)
			result := piModelSeedDeclared(t, document, test.declared)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
			if len(test.refusals) == 0 {
				require.NotEmpty(t, result.Content, "a covered reference travels")
			}
		})
	}
}

// piSelectorDocuments renders pi's settings beside a models file with a
// provider id declared for the cross-file selector checks.
func piSelectorDocuments(
	t *testing.T, settings, models string,
) (*configdecode.TransferDocument, []*configdecode.TransferDocument) {
	t.Helper()
	settingsDocument := piDocument(t, settings)
	modelsDocument := piDocument(t, models)
	return settingsDocument, []*configdecode.TransferDocument{modelsDocument}
}

// TestPiSelectorsFollowTheProvidersTheUnitTakesOver pins the cross-file checks
// of pi's selectors: a provider pi does not build in is a selector's own to
// take over exactly when the provider file imports it, and otherwise the
// import asks, naming the provider.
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
			settings: `{"modelThinkingLevels":{"corp/model":"high"}}`,
			path:     []string{"modelThinkingLevels", "corp/model"},
			with:     allow(), without: unreviewed(),
		},
		"enabledModels entry": {
			settings: `{"enabledModels":["corp/model"]}`, element: "corp/model",
			path: []string{"enabledModels"},
			with: allow(), without: unreviewed(),
		},
		"defaultModel of a colon id": {
			settings: `{"defaultProvider":"corp","defaultModel":"qwen3:8b"}`, path: []string{"defaultModel"},
			with: allow(), without: unreviewed(),
		},
		"modelThinkingLevels of a colon id": {
			settings: `{"modelThinkingLevels":{"corp/qwen3:8b":"high"}}`,
			path:     []string{"modelThinkingLevels", "corp/qwen3:8b"},
			with:     allow(), without: unreviewed(),
		},
		"enabledModels entry of a colon id": {
			settings: `{"enabledModels":["corp/qwen3:8b"]}`, element: "corp/qwen3:8b",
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

// TestPiModelThinkingKeyEffectStatesItsDoc pins the effects of a per-model
// thinking key, judged against the merged document the effect sees: the
// provider the import takes over stays harmless, a value nobody reviewed asks
// with its name withheld, a provider the import never adds is named, and a
// wrong kind stays undecided.
func TestPiModelThinkingKeyEffectStatesItsDoc(t *testing.T) {
	t.Parallel()
	modelsDocument := piDocument(t, piCorpProviderDocument())
	settingsDocument := piDocument(t, `{"modelThinkingLevels":{"corp/model":"high",`+
		`"model":"high","corp/called":"mega","corp/studio":5,"anthropic/claude-max":"low"}}`)
	withoutImported := piDocument(t, `{"modelThinkingLevels":{"corp/model":"high"}}`)
	for name, test := range map[string]struct {
		keyPath    []string
		effect     EffectKind
		askAlways  bool
		withholds  bool
		reasonPart string
	}{
		"the provider the import takes over": {
			keyPath: []string{"modelThinkingLevels", "corp/model"}, effect: EffectHarmless,
		},
		"an unqualified key with a reviewed level": {
			keyPath: []string{"modelThinkingLevels", "model"}, effect: EffectHarmless,
		},
		"a value nobody reviewed": {
			keyPath: []string{"modelThinkingLevels", "corp/called"},
			effect:  EffectUndecided, askAlways: true, withholds: true,
			reasonPart: "uses a value agents-sandbox has not reviewed",
		},
		"a provider the import never adds": {
			keyPath: []string{"modelThinkingLevels", "corp/model"},
			effect:  EffectUndecided, askAlways: true,
			reasonPart: "names a provider pi does not build in and the models import never adds",
		},
		"a wrong kind of thinking value": {
			keyPath: []string{"modelThinkingLevels", "corp/studio"},
		},
	} {
		document := modelsDocument
		if test.keyPath[1] == "corp/model" &&
			test.reasonPart == "names a provider pi does not build in and the models import never adds" {
			document = withoutImported
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := lookupMember(settingsDocument, test.keyPath...)
			require.NotNil(t, node, test.keyPath)
			effect := piTable.effectOf(test.keyPath, node, document)
			require.Equal(t, test.effect, effect.kind)
			require.Equal(t, test.askAlways, effect.askAlways, effect.reason)
			require.Equal(t, test.withholds, effect.withholdsValue)
			if test.reasonPart != "" {
				require.Contains(t, effect.reason, test.reasonPart)
			}
		})
	}
}

// TestPiModelRowsStateTheirEffects pins what the import says about the
// provider rows it reviews: an unreviewed remote endpoint asks at every import
// and names the host, a host-gateway endpoint carries the network note, and a
// value nobody reviewed hides its own spelling.
func TestPiModelRowsStateTheirEffects(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document   string
		keyPath    []string
		effect     EffectKind
		askAlways  bool
		reasonPart string
	}{
		"a custom remote endpoint": {
			document: piCorpProviderDocument(), keyPath: []string{"providers", "corp", "baseUrl"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "a host nobody reviewed for this provider",
		},
		"a host-gateway endpoint": {
			document:  `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal:11434/v1"}}}`,
			keyPath:   []string{"providers", "corp", "baseUrl"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "network.profile: [public, host]",
		},
		"an api the reviewed list does not carry": {
			document:  `{"providers":{"corp":{"api":"azure-openai-responses"}}}`,
			keyPath:   []string{"providers", "corp", "api"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "uses a value agents-sandbox has not reviewed",
		},
		"a provider name": {
			document: piCorpProviderDocument(), keyPath: []string{"providers", "corp", "name"},
			effect: EffectHarmless,
		},
		"a stored credential": {
			document: piCorpProviderDocument(), keyPath: []string{"providers", "corp", "apiKey"},
			effect: EffectHarmless,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			effect := settingEffectAt(t, piPolicyName, test.document, test.keyPath...)
			require.Equal(t, test.effect, effect.kind)
			require.Equal(t, test.askAlways, effect.askAlways, effect.reason)
			if test.reasonPart != "" {
				require.Contains(t, effect.reason, test.reasonPart)
			}
			if test.effect == EffectHarmless {
				require.Empty(t, effect.reason)
			}
		})
	}
}

// TestPiEndpointEffectsStateWhatTheImportAsks pins the effects the import
// summary states for a reviewed endpoint row: an unreviewed remote host asks
// at every import with its host, a host-gateway endpoint carries the network
// note, a value nobody reviewed hides its spelling, and the undecided
// branches behind refusals and same-host reroutes stay theirs.
func TestPiEndpointEffectsStateWhatTheImportAsks(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document   string
		keyPath    []string
		effect     EffectKind
		askAlways  bool
		reasonPart string
	}{
		"a custom remote endpoint": {
			document: piCorpProviderDocument(), keyPath: []string{"providers", "corp", "baseUrl"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "a host nobody reviewed for this provider",
		},
		"a same-host built-in endpoint": {
			document: `{"providers":{"anthropic":{"baseUrl":"https://api.anthropic.com"}}}`,
			keyPath:  []string{"providers", "anthropic", "baseUrl"},
			effect:   EffectHarmless,
		},
		"pi 1.12.0's own openrouter default": {
			document: `{"providers":{"openrouter":{"baseUrl":"https://openrouter.ai/api/v1"}}}`,
			keyPath:  []string{"providers", "openrouter", "baseUrl"},
			effect:   EffectHarmless,
		},
		"an unreviewed path on a reviewed host": {
			document: `{"providers":{"anthropic":{"baseUrl":"https://api.anthropic.com/` +
				`a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}}`,
			keyPath:    []string{"providers", "anthropic", "baseUrl"},
			askAlways:  true,
			effect:     EffectUndecided,
			reasonPart: "at an unreviewed URL path",
		},
		"a wrong kind of endpoint": {
			document: `{"providers":{"corp":{"baseUrl":7}}}`, keyPath: []string{"providers", "corp", "baseUrl"},
		},
		"a URL pi cannot spell remotely": {
			document: `{"providers":{"corp":{"baseUrl":"https://[bad::1888"}}}`,
			keyPath:  []string{"providers", "corp", "baseUrl"},
		},
		"the VM loopback": {
			document: `{"providers":{"corp":{"baseUrl":"http://localhost:11434/v1"}}}`,
			keyPath:  []string{"providers", "corp", "baseUrl"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			effect := settingEffectAt(t, piPolicyName, test.document, test.keyPath...)
			require.Equal(t, test.effect, effect.kind)
			require.Equal(t, test.askAlways, effect.askAlways, effect.reason)
			if test.reasonPart != "" {
				require.Contains(t, effect.reason, test.reasonPart)
			}
			if test.effect == EffectHarmless {
				require.Empty(t, effect.reason)
			}
		})
	}

	t.Run("the host-gateway effect quotes the endpoint host", func(t *testing.T) {
		t.Parallel()
		effect := settingEffectAt(t, piPolicyName,
			`{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal:11434/v1"}}}`,
			"providers", "corp", "baseUrl")
		require.Equal(t, "host.microsandbox.internal:11434", effect.quoted)
	})
}

// TestPiBuiltinAPIHostsPinTheirFirstAndUnknownIds pins the pinned host lookup
// at both edges: the first entry resolves by its id and an unknown id names no
// host.
func TestPiBuiltinAPIHostsPinTheirFirstAndUnknownIds(t *testing.T) {
	t.Parallel()
	host, pinned := piBuiltinAPIHostOf("ant-ling")
	require.True(t, pinned)
	require.Equal(t, "api.ant-ling.com", host)
	host, pinned = piBuiltinAPIHostOf("no-such-provider")
	require.False(t, pinned)
	require.Empty(t, host)
}

// TestPiBuiltinAPIURLsPinTheirOnlyEntryAndRefuseTheRest pins the pinned URL
// lookup at both edges: the one entry pi 1.12.0 pins resolves by its id, and
// an id pi pins no default URL for names none.
func TestPiBuiltinAPIURLsPinTheirOnlyEntryAndRefuseTheRest(t *testing.T) {
	t.Parallel()
	url, pinned := piBuiltinAPIURLOf("openrouter")
	require.True(t, pinned)
	require.Equal(t, "https://openrouter.ai/api/v1", url)
	url, pinned = piBuiltinAPIURLOf("typesafe")
	require.False(t, pinned)
	require.Empty(t, url)
}

// TestPiBuiltinDefaultURLMatchesOnlyAPinnedIdsOwnDefault pins the default URL
// match: pi 1.12.0's own openrouter URL matches, one trailing slash apart, and
// an id pi pins no default URL for matches no raw, not even an empty one.
func TestPiBuiltinDefaultURLMatchesOnlyAPinnedIdsOwnDefault(t *testing.T) {
	t.Parallel()
	require.True(t, piBuiltinDefaultURL("openrouter", "https://openrouter.ai/api/v1"))
	require.True(t, piBuiltinDefaultURL("openrouter", "https://openrouter.ai/api/v1/"))
	require.False(t, piBuiltinDefaultURL("openrouter", "https://openrouter.ai/api"))
	require.False(t, piBuiltinDefaultURL("typesafe", "https://openrouter.ai/api/v1"))
	require.False(t, piBuiltinDefaultURL("typesafe", ""))
}

// TestPiModelInputsDecisionRefusesAWrongKindElement pins the kind check on a
// list element the walk hands beside the input member, and a document whose
// provider declares no models list.
func TestPiModelInputsDecisionRefusesAWrongKindElement(t *testing.T) {
	t.Parallel()
	wrongKind := &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "text"}
	document := piDocument(t, `{"providers":{"corp":{"models":[]}}}`)
	require.Equal(t, refuse(ReasonValueOutsideDomain), piModelInputsDecision(
		[]string{"providers", "corp", "models", "input"}, wrongKind,
		&PolicyContext{Direction: TransferSeed, Document: document}))

	missingModels := piDocument(t, `{"providers":{"corp":{}}}`)
	text := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "text"}
	require.Equal(t, allow(), piModelInputsDecision(
		[]string{"providers", "corp", "models", "input"}, text,
		&PolicyContext{Direction: TransferSeed, Document: missingModels}))
}

// TestPiBaseURLEffectIgnoresANonStringEndpoint pins the kind guard of the
// endpoint effect: a non-string value stays undecided whatever its scalar
// spells.
func TestPiBaseURLEffectIgnoresANonStringEndpoint(t *testing.T) {
	t.Parallel()
	effect := piBaseURLEffect(
		[]string{"providers", "corp", piModelsEndpointKey},
		&configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "https://llm.example.net"},
		nil,
	)
	require.Equal(t, undecided, effect)
}

// TestPiBuiltinRerouteKeyJudgesOnlyRemoteEndpoints pins the reroute refusal's
// endpoint guard: an unparsable URL or a local endpoint is no reroute, a
// different host on a pinned built-in id is one, an unpinned built-in id
// refuses every remote URL but pi 1.12.0's own openrouter default (a trailing
// slash apart), which the release reaches itself.
func TestPiBuiltinRerouteKeyJudgesOnlyRemoteEndpoints(t *testing.T) {
	t.Parallel()
	_, refused := piBuiltinRerouteKey("anthropic", true, "https://[bad::1888")
	require.False(t, refused)
	_, refused = piBuiltinRerouteKey("anthropic", true, "https://api.anthropic.com")
	require.False(t, refused)
	decision, refused := piBuiltinRerouteKey("anthropic", true, "https://gateway.example.net")
	require.True(t, refused)
	require.Equal(t, refuseOutsideDomain(piReroutedBuiltin), decision)
	_, refused = piBuiltinRerouteKey("openrouter", true, "https://gateway.example.net")
	require.True(t, refused)
	_, refused = piBuiltinRerouteKey("openrouter", true, "https://openrouter.ai/api/v1")
	require.False(t, refused, "the built-in default moves nothing")
	_, refused = piBuiltinRerouteKey("openrouter", true, "https://openrouter.ai/api/v1/")
	require.False(t, refused, "a trailing slash aside, the built-in default moves nothing")
	_, refused = piBuiltinRerouteKey("openrouter", true, "https://openrouter.ai/api")
	require.True(t, refused, "a path the anthropic-messages models default to is not the provider's own")
	_, refused = piBuiltinRerouteKey("anthropic", false, "https://gateway.example.net")
	require.False(t, refused)
}

// TestPiKeyEndpointReportsNoEndpointBesideARerouteRefusal pins the pair the
// key row reads: a reroute refusal carries no reviewed endpoint.
func TestPiKeyEndpointReportsNoEndpointBesideARerouteRefusal(t *testing.T) {
	t.Parallel()
	document := piDocument(t, `{"providers":{"anthropic":{"baseUrl":"https://gateway.example.net"}}}`)
	endpoint, refusal, ok := piKeyEndpoint(
		&PolicyContext{Direction: TransferSeed, Document: document}, "anthropic")
	require.NotNil(t, refusal)
	require.False(t, ok)
	require.Equal(t, piCredentialEndpoint{}, endpoint)
}

// TestPiPortRefusalLeavesANonSeedReferenceToTheWriteBack pins the direction
// guard of the reference port refusal: only the seed refuses an undeclared
// reference on an unintercepted port.
func TestPiPortRefusalLeavesANonSeedReferenceToTheWriteBack(t *testing.T) {
	t.Parallel()
	document := piDocument(t, `{"providers":{"corp":{"baseUrl":"https://llm.example.net:8443/v1"}}}`)
	reference := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "$CORP_API_KEY"}
	decision, refused := piPortRefusal(
		&PolicyContext{Direction: TransferWriteBack, Document: document},
		[]string{"providers", "corp", "apiKey"}, reference, nil)
	require.False(t, refused)
	require.Equal(t, Decision{}, decision)
}

// piHeaderDocument is a provider on a remote endpoint that spells the headers
// given, beside the apiKey value the test renders when it needs one.
func piHeaderDocument(headers string) string {
	return `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","headers":` + headers + `}}}`
}

// piHeaderKeyDocument renders that provider with its apiKey member too, so a
// key and its headers stand beside each other.
func piHeaderKeyDocument(headers, apiKey string) string {
	return `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","apiKey":"` + apiKey +
		`","headers":` + headers + `}}}`
}

// TestPiModelSeedKeepsTheHeadersThatCarryNoCredential pins the reviewed plain
// headers: they travel as written, on a provider, its models and its overrides.
func TestPiModelSeedKeepsTheHeadersThatCarryNoCredential(t *testing.T) {
	t.Parallel()
	const headers = `{"X-Title":"journeys","HTTP-Referer":"https://example.net","anthropic-beta":"tools-2024"}`
	document := `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","api":"openai-completions",` +
		`"headers":` + headers + `,"models":[{"id":"m","headers":` + headers + `}],` +
		`"modelOverrides":{"m":{"headers":` + headers + `}}}}}`

	result := piModelSeed(t, document)

	require.Empty(t, piRefusalTexts(result))
	require.JSONEq(t, document, string(result.Content))
	require.Empty(t, result.Credentials)
}

// TestPiModelSeedStoresACredentialHeaderForItsHostAndName pins every other
// literal provider header: a secret limited to the endpoint host and that one
// header under the name its own pair derives, with a leading auth scheme kept
// beside the placeholder.
func TestPiModelSeedStoresACredentialHeaderForItsHostAndName(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		header, value, envVar, secret, installed string
	}{
		// A bang starts a command at the first character of a whole value only, so
		// the token behind the kept scheme is template text pi sends as written.
		"a bang behind the scheme": {
			"Authorization", "Bearer !abc123", "CORP_AUTHORIZATION_1DD0AEA0", "!abc123",
			"Bearer ${CORP_AUTHORIZATION_1DD0AEA0}",
		},
		"a bearer token": {
			"Authorization", "Bearer t0k3n", "CORP_AUTHORIZATION_1DD0AEA0", "t0k3n",
			"Bearer ${CORP_AUTHORIZATION_1DD0AEA0}",
		},
		"a key header":       {"x-api-key", "k3y", "CORP_X_API_KEY_9798778E", "k3y", "${CORP_X_API_KEY_9798778E}"},
		"an escaped literal": {"X-Tenant", "$$acme", "CORP_X_TENANT_6EDCD338", "$acme", "${CORP_X_TENANT_6EDCD338}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, piHeaderDocument(`{"`+test.header+`":"`+test.value+`"}`))

			require.Empty(t, piRefusalTexts(result))
			require.JSONEq(t, piHeaderDocument(`{"`+test.header+`":"`+test.installed+`"}`), string(result.Content))
			require.Len(t, result.Credentials, 1)
			credential := result.Credentials[0]
			require.Equal(t, test.envVar, credential.EnvVar)
			require.Equal(t, test.secret, credential.Value)
			require.Equal(t, []string{"llm.example.net"}, credential.Hosts)
			require.Equal(t, []string{strings.ToLower(test.header)}, credential.HeaderFields)
		})
	}
}

// TestPiModelSeedScopesABuiltinProvidersHeaderToItsDefaultHost pins a header of
// a built-in provider that spells no baseUrl.
func TestPiModelSeedScopesABuiltinProvidersHeaderToItsDefaultHost(t *testing.T) {
	t.Parallel()
	result := piModelSeed(t, `{"providers":{"anthropic":{"headers":{"X-Tenant":"acme"}}}}`)

	require.Empty(t, piRefusalTexts(result))
	require.Equal(t, []string{"api.anthropic.com"}, result.Credentials[0].Hosts)
}

// TestPiModelSeedAuthorizesAHeaderReference pins pi's two interpolations in a
// header: a declaration reaching the host and header keeps the value as
// written, and an undeclared name offers a secret limited to that header.
func TestPiModelSeedAuthorizesAHeaderReference(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"bare":                   "$CORP_TOKEN",
		"braced behind a scheme": "Bearer ${CORP_TOKEN}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := piHeaderDocument(`{"Authorization":"` + value + `"}`)

			declared := Transfer(TransferRequest{
				Path: piModelsPath, Content: []byte(document), Policy: piTransferPolicy(), Direction: TransferSeed,
				HeaderScopes: map[string]envsecret.HeaderScope{
					"CORP_TOKEN": {Hosts: []string{"llm.example.net"}, Fields: []string{"authorization"}},
				},
			})
			require.Empty(t, piRefusalTexts(declared))
			require.JSONEq(t, document, string(declared.Content))

			undeclared := piModelSeed(t, document)
			require.Equal(t, []string{"providers.corp.headers.Authorization: dependency-missing"},
				piRefusalTexts(undeclared))
			require.Len(t, undeclared.Missing, 1)
			require.Equal(t, "CORP_TOKEN", undeclared.Missing[0].EnvVar)
			require.Equal(t, []string{"authorization"}, undeclared.Missing[0].HeaderFields)
		})
	}
}

// TestPiModelSeedNamesTheHeaderADeclarationMustCover pins a declaration limited
// to another header.
func TestPiModelSeedNamesTheHeaderADeclarationMustCover(t *testing.T) {
	t.Parallel()
	result := Transfer(TransferRequest{
		Path: piModelsPath, Content: []byte(piHeaderDocument(`{"X-Token":"$CORP_TOKEN"}`)),
		Policy: piTransferPolicy(), Direction: TransferSeed,
		HeaderScopes: map[string]envsecret.HeaderScope{
			"CORP_TOKEN": {Hosts: []string{"llm.example.net"}, Fields: []string{"authorization"}},
		},
	})

	require.Equal(t, []string{"providers.corp.headers.X-Token: dependency-missing: " +
		"it references a secret whose `header_fields` must cover `x-token`, or be removed"},
		piRefusalTexts(result))
}

// piPlainHeaderToken is a token no shape rule recognises, so only its plain
// header can mark whose value it is.
const piPlainHeaderToken = "q7Rk2mVx9TzLp4Ws"

// TestPiModelSeedRefusesTheHeadersItCannotHold pins every header the transfer
// never takes over, by host, port, name and value.
func TestPiModelSeedRefusesTheHeadersItCannotHold(t *testing.T) {
	t.Parallel()
	const (
		key     = "providers.corp.headers.X-Token: "
		outside = "value-outside-domain"
	)
	remote := func(value string) string { return piHeaderDocument(`{"X-Token":` + value + `}`) }
	at := func(baseURL, value string) string {
		return `{"providers":{"corp":{"baseUrl":"` + baseURL + `","headers":{"X-Token":"` + value + `"}}}}`
	}
	for name, test := range map[string]struct {
		document string
		refusal  string
	}{
		"a cookie": {
			piHeaderDocument(`{"Cookie":"a=b"}`),
			"providers.corp.headers.Cookie: " + outside + ": " + piNeverCopiedHeader,
		},
		"a host override": {
			piHeaderDocument(`{"Host":"x.example"}`),
			"providers.corp.headers.Host: " + outside + ": " + piNeverCopiedHeader,
		},
		"a proxy credential": {
			piHeaderDocument(`{"Proxy-Authorization":"Basic x"}`),
			"providers.corp.headers.Proxy-Authorization: " + outside + ": " + piNeverCopiedHeader,
		},
		"a set-cookie": {
			piHeaderDocument(`{"Set-Cookie":"a=b"}`),
			"providers.corp.headers.Set-Cookie: " + outside + ": " + piNeverCopiedHeader,
		},
		"a name that is no token": {
			piHeaderDocument(`{"X Token":"a"}`),
			"providers.corp.headers.<key 1>: " + outside + ": " + piNeverCopiedHeader,
		},
		"a number": {remote(`7`), key + outside},
		"a secret in a plain header": {
			piHeaderDocument(`{"X-Title":"sk-0123456789abcdef0123456789abcdef"}`),
			"providers.corp.headers.X-Title: " + outside + ": " + piHeaderPlaintextToken,
		},
		"a token in a plain header": {
			piHeaderDocument(`{"Referer":"https://app.example/callback?code=0a1b2c3d4e5f6a1b2"}`),
			"providers.corp.headers.Referer: " + outside + ": " + piHeaderPlaintextToken,
		},
		"no value":                     {remote(`""`), key + outside},
		"a command":                    {remote(`"!pass show x"`), key + outside + ": " + piRunsCommandMeaning},
		"two words":                    {remote(`"a b"`), key + outside + ": " + piHeaderShape},
		"a scheme without a token":     {remote(`"Bearer "`), key + outside + ": " + piHeaderShape},
		"a literal beside a reference": {remote(`"x-$CORP"`), key + outside + ": " + piHeaderShape},
		"two variables":                {remote(`"$A$B"`), key + outside + ": " + piSeveralVariables},
		"no endpoint": {
			`{"providers":{"corp":{"headers":{"X-Token":"a"}}}}`,
			key + "credential-unclassified: " + piHostlessKey,
		},
		"an unpinned built-in": {
			`{"providers":{"openrouter":{"headers":{"X-Token":"a"}}}}`,
			"providers.openrouter.headers.X-Token: " + outside + ": " + piUnpinnedBuiltin,
		},
		"the host gateway": {
			at("http://host.microsandbox.internal:11434/v1", "a"),
			key + outside + ": " + piLocalKey,
		},
		"another port": {at("https://llm.example.net:8443/v1", "a"), key + "credential-endpoint-port"},
		"an undeclared reference on another port": {
			at("https://llm.example.net:8443/v1", "$CORP"),
			key + "credential-endpoint-port",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, test.document)

			require.Equal(t, []string{test.refusal}, piRefusalTexts(result))
			require.Empty(t, result.Content)
		})
	}
}

// TestPiModelSeedRefusesEveryHeaderOfARefusedEndpoint pins that a header goes
// nowhere when the endpoint rules refuse the provider's baseUrl.
func TestPiModelSeedRefusesEveryHeaderOfARefusedEndpoint(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ document, meaning string }{
		"loopback": {
			`{"providers":{"corp":{"baseUrl":"http://localhost:1/v1","headers":{"X-Token":"a"}}}}`,
			piLoopbackKey,
		},
		"plaintext": {
			`{"providers":{"corp":{"baseUrl":"http://llm.example.net/v1","headers":{"X-Token":"a"}}}}`,
			piPlaintext,
		},
		"another scheme": {
			`{"providers":{"corp":{"baseUrl":"ftp://llm.example.net","headers":{"X-Token":"a"}}}}`,
			piUnreadableEndpoint,
		},
		"a rerouted built-in": {`{"providers":{"anthropic":{"baseUrl":"https://other.example.net",` +
			`"headers":{"X-Token":"a"}}}}`, piReroutedBuiltin},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, test.document)

			texts := piRefusalTexts(result)
			require.Len(t, texts, 2, texts)
			require.Contains(t, texts[1], ".headers.X-Token: value-outside-domain: "+test.meaning)
		})
	}
}

// TestPiModelSeedStoresTheKeyAndItsHeadersBesideEachOther pins an entry that
// carries both: the key's secret keeps its conventional name and the header's
// takes the name its own pair derives, so an api-key header stores beside an
// ordinary and an escaped key without either claiming the other's name.
func TestPiModelSeedStoresTheKeyAndItsHeadersBesideEachOther(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		apiKey, keyValue string
	}{
		"a literal key":  {apiKey: "sk-corp-host-key", keyValue: "sk-corp-host-key"},
		"an escaped key": {apiKey: "$$OTHER", keyValue: "$OTHER"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, piHeaderKeyDocument(`{"api-key":"host-token"}`, test.apiKey))

			require.Empty(t, piRefusalTexts(result))
			require.JSONEq(t, piHeaderKeyDocument(
				`{"api-key":"${CORP_API_KEY_7A907E5F}"}`, `${CORP_API_KEY}`), string(result.Content))
			require.NotContains(t, string(result.Content), "$$OTHER")

			// Each side stores under its own name: the key's unlimited secret
			// holds what pi composes of its value, the header's holds its token
			// and is limited to api-key.
			values := map[string]string{}
			fields := map[string][]string{}
			for _, credential := range result.Credentials {
				values[credential.EnvVar] = credential.Value
				fields[credential.EnvVar] = credential.HeaderFields
			}
			want := map[string]string{"CORP_API_KEY": test.keyValue, "CORP_API_KEY_7A907E5F": "host-token"}
			if diff := cmp.Diff(want, values); diff != "" {
				t.Errorf("stored secrets (-want +got):\n%s", diff)
			}
			require.Nil(t, fields["CORP_API_KEY"], "pi sends its key on any header")
			require.Equal(t, []string{"api-key"}, fields["CORP_API_KEY_7A907E5F"])
		})
	}
}

// TestPiModelSeedHoldsModelAndOverrideHeadersToThePlainOnes pins that only a
// provider's own headers hold credentials.
func TestPiModelSeedHoldsModelAndOverrideHeadersToThePlainOnes(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ member, path, header, value, meaning string }{
		"a model credential": {
			`"models":[{"id":"m","headers":%s}]`, "models.headers.X-Token",
			"X-Token", "a", piModelHeaderCredential,
		},
		"an override credential": {
			`"modelOverrides":{"m":{"headers":%s}}`, "modelOverrides.m.headers.X-Token",
			"X-Token", "a", piModelHeaderCredential,
		},
		"a model cookie": {
			`"models":[{"id":"m","headers":%s}]`, "models.headers.Cookie",
			"Cookie", "a=b", piNeverCopiedHeader,
		},
		"a reference in a plain header": {
			`"models":[{"id":"m","headers":%s}]`, "models.headers.X-Title",
			"X-Title", "$CORP", piModelHeaderCredential,
		},
		"a token in a model header": {
			`"models":[{"id":"m","headers":%s}]`, "models.headers.X-Title",
			"X-Title", piPlainHeaderToken, piHeaderPlaintextToken,
		},
		"a token in an override header": {
			`"modelOverrides":{"m":{"headers":%s}}`, "modelOverrides.m.headers.Referer",
			"Referer", "https://app.example/callback?code=0a1b2c3d4e5f6a1b2", piHeaderPlaintextToken,
		},
		"a command in a plain header": {
			`"modelOverrides":{"m":{"headers":%s}}`, "modelOverrides.m.headers.X-Title",
			"X-Title", "!id", piRunsCommandMeaning,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			member := fmt.Sprintf(test.member, `{"`+test.header+`":"`+test.value+`"}`)
			result := piModelSeed(t, `{"providers":{"corp":{`+member+`}}}`)

			require.Equal(t, []string{"providers.corp." + test.path + ": value-outside-domain: " + test.meaning},
				piRefusalTexts(result))
		})
	}
}

// TestPiModelSeedStoresALiteralHeaderBesideAFoldedReference pins a folding
// header pair: one whose value references an existing secret keeps the name it
// declares and claims none of the folding name, so the literal header folding
// beside it stores its secret under the name its own pair derives.
func TestPiModelSeedStoresALiteralHeaderBesideAFoldedReference(t *testing.T) {
	t.Parallel()
	document := piHeaderDocument(`{"X-Token":"$OTHER","X_Token":"left"}`)

	result := piModelSeedDeclared(t, document, map[string][]string{"OTHER": {"llm.example.net"}})

	require.Empty(t, piRefusalTexts(result))
	require.JSONEq(t, piHeaderDocument(`{"X-Token":"$OTHER","X_Token":"${CORP_X_TOKEN_81A2B5D3}"}`),
		string(result.Content))
	require.Len(t, result.References, 1)
	require.Equal(t, "OTHER", result.References[0].EnvVar)
	require.Equal(t, []string{"x-token"}, result.References[0].HeaderFields)
	literal := slices.IndexFunc(result.Credentials, func(c readback.Credential) bool {
		return c.EnvVar == "CORP_X_TOKEN_81A2B5D3"
	})
	require.NotEqual(t, -1, literal)
	require.Equal(t, "left", result.Credentials[literal].Value)
	require.Equal(t, []string{"x_token"}, result.Credentials[literal].HeaderFields)
}

// TestPiModelSeedPortsAReferenceOnTheHeaderItsDeclarationCovers pins the port
// rule of a header reference: a declaration limited to the header it is sent
// in covers it on a port the runtime substitutes on nothing else, and one
// limited to another header or leaving the host names what refuses.
func TestPiModelSeedPortsAReferenceOnTheHeaderItsDeclarationCovers(t *testing.T) {
	t.Parallel()
	document := `{"providers":{"corp":{"baseUrl":"https://llm.example.net:8443/v1",` +
		`"headers":{"Authorization":"$CORP_TOKEN"}}}}`
	walk := func(scopes map[string]envsecret.HeaderScope) TransferResult {
		return Transfer(TransferRequest{
			Path: piModelsPath, Content: []byte(document), Policy: piTransferPolicy(), Direction: TransferSeed,
			HeaderScopes: scopes,
		})
	}

	covered := walk(map[string]envsecret.HeaderScope{
		"CORP_TOKEN": {Hosts: []string{"llm.example.net"}, Fields: []string{"authorization"}},
	})
	require.Empty(t, piRefusalTexts(covered))
	require.JSONEq(t, document, string(covered.Content))

	elsewhere := walk(map[string]envsecret.HeaderScope{
		"CORP_TOKEN": {Hosts: []string{"llm.example.net"}, Fields: []string{"x-token"}},
	})
	require.Empty(t, elsewhere.Content)
	require.Equal(t, []string{"providers.corp.headers.Authorization: credential-endpoint-port"},
		piRefusalTexts(elsewhere))

	anotherHost := walk(map[string]envsecret.HeaderScope{
		"CORP_TOKEN": {Hosts: []string{"other.example.net"}, Fields: []string{"authorization"}},
	})
	require.Equal(t, []string{"providers.corp.headers.Authorization: credential-conflict"},
		piRefusalTexts(anotherHost))
}

// TestPiModelSeedImportsTheReviewedModelOverrides pins the plain metadata of a
// modelOverrides entry, on a built-in provider with its own model ids.
func TestPiModelSeedImportsTheReviewedModelOverrides(t *testing.T) {
	t.Parallel()
	const document = `{"providers":{"openrouter":{"modelOverrides":{"anthropic/claude-sonnet":{
		"name":"Mine","reasoning":true,"input":["text","image"],
		"cost":{"input":1,"output":2,"cacheRead":0,"cacheWrite":0},
		"contextWindow":1000,"maxTokens":100,"thinkingLevelMap":{"high":"max","off":null},
		"promptCache":{"short":300},
		"inputLimits":{"maxRequestBytes":5,"images":{"maxPerRequest":2,"resize":{"maxWidth":10,"jpegQuality":80}}}
	}}}}}`

	result := piModelSeed(t, document)

	require.Empty(t, piRefusalTexts(result))
	require.JSONEq(t, document, string(result.Content))
}

// TestPiModelSeedRefusesTheOverridesItDoesNotReview pins what stays out of a
// modelOverrides entry, and the other two override maps.
func TestPiModelSeedRefusesTheOverridesItDoesNotReview(t *testing.T) {
	t.Parallel()
	override := func(body string) string {
		return `{"providers":{"corp":{"modelOverrides":{"m":` + body + `}}}}`
	}
	const outside = "value-outside-domain"
	for name, test := range map[string]struct{ document, refusal string }{
		"compat": {
			override(`{"compat":{"openRouterRouting":{}}}`),
			"providers.corp.modelOverrides.m.compat: " + outside +
				": compatibility overrides nobody reviewed; add them in the sandbox",
		},
		"samplingParams": {
			override(`{"samplingParams":{"temperature":1}}`),
			"providers.corp.modelOverrides.m.samplingParams: " + outside +
				": sets sampling values nobody reviewed; configure the model in the sandbox",
		},
		"price tiers": {
			override(`{"cost":{"tiers":[]}}`),
			"providers.corp.modelOverrides.m.cost.tiers: " + outside +
				": prices each request size; agents-sandbox copies one price",
		},
		"a wrong input kind": {override(`{"input":"text"}`), "providers.corp.modelOverrides.m.input: " + outside},
		"an input pi does not read": {
			override(`{"input":["audio"]}`),
			"providers.corp.modelOverrides.m.input: " + outside,
		},
		"an entry that is no object": {override(`7`), "providers.corp.modelOverrides.m: " + outside},
		"image overrides": {
			`{"providers":{"corp":{"imageModelOverrides":{"m":{"name":"M"}}}}}`,
			"providers.corp.imageModelOverrides: " + outside + ": " + piOtherModelOverrides,
		},
		"classifier overrides": {
			`{"providers":{"corp":{"classifierModelOverrides":{"m":{"name":"M"}}}}}`,
			"providers.corp.classifierModelOverrides: " + outside + ": " + piOtherModelOverrides,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, test.document)

			require.Equal(t, []string{test.refusal}, piRefusalTexts(result))
		})
	}
}

// TestPiModelSeedAsksAboutAnOverrideNobodyReviewed pins an unknown field and a
// model id outside pi's grammar.
func TestPiModelSeedAsksAboutAnOverrideNobodyReviewed(t *testing.T) {
	t.Parallel()
	for name, overrides := range map[string]string{
		"an unknown field":               `{"m":{"mystery":1}}`,
		"a token-shaped model":           `{"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4":{"name":"M"}}`,
		"a model id outside the grammar": `{"bad model":{"name":"M"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piModelSeed(t, `{"providers":{"corp":{"modelOverrides":`+overrides+`}}}`)

			require.Len(t, result.Refusals, 1, piRefusalTexts(result))
			require.Equal(t, ReasonUnsupportedPath, result.Refusals[0].Reason)
		})
	}
}
