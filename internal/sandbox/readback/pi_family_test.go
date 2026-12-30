package readback

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// harmlessHeaderToken is a token no shape rule recognises, so only its place
// in the document can mark it as a credential.
const harmlessHeaderToken = "q7Rk2mVx9TzLp4Ws"

// classified is the part of a credential the pi-family tests compare.
type classified struct {
	EnvVar, Field, Value string
	Hosts                []string
}

func classify(source, document string) []classified {
	var result []classified
	for _, credential := range InlineCredentialsIn(source, []byte(document)) {
		result = append(result, classified{
			EnvVar: credential.EnvVar, Field: credential.Field, Value: credential.Value, Hosts: credential.Hosts,
		})
	}
	return result
}

func TestPiModelsHeadersAreScopedToTheirEndpoint(t *testing.T) {
	document := `{
  // pi reads models.json with comments
  "providers": {
    "acme": {
      "baseUrl": "https://api.acme.example/v1",
      "headers": {"X-Trace": "` + harmlessHeaderToken + `", "User-Agent": "my-long-agent-name"},
      "models": [
        {"id": "a", "headers": {"X-Model": "model-token-123456"}},
        {"id": "b", "baseUrl": "https://eu.acme.example", "headers": {"Authorization": "Bearer eu-token-123456"}}
      ],
      "modelOverrides": {"a": {"headers": {"X-Override": "override-token-1"}}},
      "imageModelOverrides": {"a": {"headers": {"X-Image": "image-token-12345"}}},
      "classifierModelOverrides": {"a": {"headers": {"X-Class": "class-token-12345"}}}
    },
    "builtin": {"headers": {"X-Other": "other-token-12345"}}
  }
}`
	acme, eu := []string{"api.acme.example"}, []string{"eu.acme.example"}

	require.ElementsMatch(t, []classified{
		{"ACME_X_TRACE", "x-trace", harmlessHeaderToken, acme},
		{"ACME_X_MODEL", "x-model", "model-token-123456", acme},
		{"ACME_AUTHORIZATION", "authorization", "eu-token-123456", eu},
		{"ACME_X_OVERRIDE", "x-override", "override-token-1", acme},
		{"ACME_X_IMAGE", "x-image", "image-token-12345", acme},
		{"ACME_X_CLASS", "x-class", "class-token-12345", acme},
		{"BUILTIN_X_OTHER", "x-other", "other-token-12345", nil},
	}, classify(".pi/agent/models.json", document))
}

func TestPiProviderMarksAHostlessEndpoint(t *testing.T) {
	credentials := InlineCredentialsIn(".pi/agent/models.json", []byte(`{
		"providers": {
			"acme": {
				"baseUrl": "https://api.acme.example/v1",
				"apiKey": "sk-valid-provider-1234",
				"models": [
					{"id": "a", "baseUrl": "not a url", "apiKey": "sk-model-1234"}
				]
			}
		}
	}`))

	byValue := map[string]Credential{}
	for _, credential := range credentials {
		byValue[credential.Value] = credential
	}
	require.Len(t, byValue, 2)
	require.False(t, byValue["sk-valid-provider-1234"].EndpointWithoutHost)
	require.Equal(t, []string{"api.acme.example"}, byValue["sk-valid-provider-1234"].Hosts)
	require.True(t, byValue["sk-model-1234"].EndpointWithoutHost, "the model credential carries the hostless flag")
	require.Empty(t, byValue["sk-model-1234"].Hosts)
}

func TestPiMCPCredentialsMarkAHostlessEndpoint(t *testing.T) {
	credentials := InlineCredentialsIn(".pi/agent/mcp.json", []byte(`{"mcpServers": {
		"valid": {"url": "https://mcp.example.com/mcp", "headers": {"X-Valid": "`+harmlessHeaderToken+`"}},
		"invalid": {"url": "not a url", "headers": {"X-Invalid": "`+harmlessHeaderToken+`"}},
		"local": {"command": "server", "env": {"GREETING": "`+harmlessHeaderToken+`"}}
	}}`))

	byEnvVar := map[string]Credential{}
	for _, credential := range credentials {
		byEnvVar[credential.EnvVar] = credential
	}
	require.Len(t, byEnvVar, 3)
	require.False(t, byEnvVar["MCP_VALID_X_VALID"].EndpointWithoutHost)
	require.Equal(t, []string{"mcp.example.com"}, byEnvVar["MCP_VALID_X_VALID"].Hosts)
	require.True(t, byEnvVar["MCP_INVALID_X_INVALID"].EndpointWithoutHost)
	require.Empty(t, byEnvVar["MCP_INVALID_X_INVALID"].Hosts)
	require.False(t, byEnvVar["GREETING"].EndpointWithoutHost)
}

func TestPiMCPCredentialsAreScopedToTheServer(t *testing.T) {
	document := `{"mcpServers": {
  "remote": {
    "url": "https://mcp.example.com/mcp",
    "headers": {"X-Session": "` + harmlessHeaderToken + `"},
    "oauth": {"clientId": "public-client-id", "clientSecret": "client-secret-12345"},
    "auth": {"provider": "anthropic"}
  },
  "local": {
    "command": "server",
    "env": {"GREETING": "` + harmlessHeaderToken + `", "LOG_LEVEL": "debugging", "HOME_URL": "https://example.com/x"}
  }
}}`
	host := []string{"mcp.example.com"}

	require.ElementsMatch(t, []classified{
		{"MCP_REMOTE_X_SESSION", "x-session", harmlessHeaderToken, host},
		{"", "", "client-secret-12345", host},
		{"GREETING", "", harmlessHeaderToken, nil},
	}, classify(".pi/agent/mcp.json", document))
}

func TestPiValueGrammar(t *testing.T) {
	cases := map[string]struct {
		value string
		want  []classified
	}{
		"bare name is a literal": {"ACME_KEY", []classified{{"ACME_API_KEY", "", "ACME_KEY", nil}}},
		"dollar name":            {"$ACME_KEY", nil},
		"braced name":            {"${ACME_KEY}", nil},
		"scheme and reference":   {"Bearer $ACME_KEY", nil},
		"two references":         {"${ACME_USER}${ACME_KEY}", nil},
		"command":                {"!op read op://vault/acme", nil},
		"literal beside reference": {"abcdef123456-$SUFFIX", []classified{
			{"", "", "abcdef123456-$SUFFIX", nil},
			{"", "", "abcdef123456", nil},
		}},
		"reference before a literal": {"${PREFIX}-abcdef123456", []classified{
			{"", "", "${PREFIX}-abcdef123456", nil},
			{"", "", "abcdef123456", nil},
		}},
		"escaped dollar": {"$$abcdef123456", []classified{
			{"", "", "$$abcdef123456", nil},
			{"", "", "abcdef123456", nil},
			{"", "", "$abcdef123456", nil},
		}},
		"escape inside a literal": {"abc$$defghij", []classified{
			{"", "", "abc$$defghij", nil},
			{"", "", "abc$defghij", nil},
		}},
		"bang escape inside a literal": {"abc$!defghij", []classified{
			{"", "", "abc$!defghij", nil},
			{"", "", "abc!defghij", nil},
		}},
		"surrounding whitespace": {
			`  abcdef123456\n`, []classified{{"ACME_API_KEY", "", "abcdef123456", nil}},
		},
		"dummy named like provider": {"acme", nil},
		"short dummy":               {"ollama", nil},
		"one under the length":      {"abcdefg", nil},
		"dollar escapes only":       {"$$$$$$$$", []classified{{"", "", "$$$$$$$$", nil}}},
		"bang escapes only":         {"$!$!$!$!", []classified{{"", "", "$!$!$!$!", nil}}},
		"short assignment":          {"pwd=abc", []classified{{"ACME_API_KEY", "", "pwd=abc", nil}}},
		"short secret shape":        {"sk-12345678", []classified{{"ACME_API_KEY", "", "sk-12345678", nil}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			document := `{"providers": {"acme": {"apiKey": "` + tc.value + `"}}}`

			require.Equal(t, tc.want, classify(".pi/agent/models.json", document))
		})
	}
}

func TestPiHeaderNamesDecideWhatIsACredential(t *testing.T) {
	cases := map[string]struct {
		name, value string
		want        []classified
	}{
		"plain name": {"HTTP-Referer", "https://example.com", nil},
		"plain name with a token": {
			"User-Agent",
			"sk-abcdefgh12345678",
			[]classified{{"ACME_USER_AGENT", "user-agent", "sk-abcdefgh12345678", nil}},
		},
		"short unknown value": {"X-Mode", "fast", nil},
		"short under a secret name": {
			"X-Api-Key",
			"abc123",
			[]classified{{"ACME_X_API_KEY", "x-api-key", "abc123", nil}},
		},
		"scheme with a literal": {
			"Authorization",
			"Basic dXNlcjpwYXNzd29yZA==",
			[]classified{{"ACME_AUTHORIZATION", "authorization", "dXNlcjpwYXNzd29yZA==", nil}},
		},
		"scheme before a tab": {
			"Authorization", `Bearer\ttab-token-123456`,
			[]classified{{"ACME_AUTHORIZATION", "authorization", "tab-token-123456", nil}},
		},
		"unknown scheme": {
			"Authorization", "Bot bot-token-123456",
			[]classified{
				{"ACME_AUTHORIZATION", "authorization", "Bot bot-token-123456", nil},
				{"", "", "bot-token-123456", nil},
			},
		},
		"assignments": {
			"Cookie", "theme=dark; sid=session-id-123456",
			[]classified{
				{"ACME_COOKIE", "cookie", "theme=dark; sid=session-id-123456", nil},
				{"", "", "session-id-123456", nil},
			},
		},
		"unknown scheme with padding": {
			"Authorization", "Bot bot-token-123456==",
			[]classified{
				{"ACME_AUTHORIZATION", "authorization", "Bot bot-token-123456==", nil},
				{"", "", "bot-token-123456==", nil},
			},
		},
		"two words of prose": {
			"X-Team", "Hello everybody",
			[]classified{{"ACME_X_TEAM", "x-team", "Hello everybody", nil}},
		},
		"a repeated assignment": {
			"Cookie", "a=session-id-123456;b=session-id-123456",
			[]classified{
				{"ACME_COOKIE", "cookie", "a=session-id-123456;b=session-id-123456", nil},
				{"", "", "session-id-123456", nil},
			},
		},
		"name that is no header": {"X Bad", harmlessHeaderToken, []classified{{"", "", harmlessHeaderToken, nil}}},
		"command":                {"X-Key", "!print-key", nil},
		"reference":              {"X-Key", "$ACME_KEY", nil},
		"scheme and reference":   {"X-Api-Key", "ApiKey ${ACME_KEY}", nil},
		"a scheme word alone": {
			"X-Api-Key", "token", []classified{{"ACME_X_API_KEY", "x-api-key", "token", nil}},
		},
		"words that are no scheme": {
			"X-Team", "My Cool Application",
			[]classified{{"ACME_X_TEAM", "x-team", "My Cool Application", nil}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			document := `{"providers": {"acme": {"headers": {"` + tc.name + `": "` + tc.value + `"}}}}`

			require.Equal(t, tc.want, classify(".pi/agent/models.json", document))
		})
	}
}

func TestPiHeaderThatIsNoStringIsSkipped(t *testing.T) {
	document := `{"providers": {"acme": {"headers": {"X-Count": 1234567890}}}}`

	require.Empty(t, classify(".pi/agent/models.json", document))
}

func TestPiProviderIDAsKeyIsADummy(t *testing.T) {
	document := `{"providers": {"lm-studio": {"apiKey": "lmstudio"}}}`

	require.Empty(t, classify(".pi/agent/models.json", document))
}

func TestPiEnvSettingIsSkippedWithoutEndingTheTable(t *testing.T) {
	document := `{"mcpServers": {"local": {"env": {"AAA": "hi", "BBB": "` + harmlessHeaderToken + `"}}}}`

	require.Equal(t, []classified{{"BBB", "", harmlessHeaderToken, nil}}, classify(".pi/agent/mcp.json", document))
}

func TestPiEnvKeyThatIsNoIdentifierIsNotProposed(t *testing.T) {
	document := `{"mcpServers": {"local": {"env": {"A B": "` + harmlessHeaderToken + `"}}}}`

	require.Equal(t, []classified{{"", "", harmlessHeaderToken, nil}}, classify(".pi/agent/mcp.json", document))
}

func TestOhMyPiModelsHeadersKeepItsBareNameReference(t *testing.T) {
	document := `providers:
  acme:
    baseUrl: https://api.acme.example/v1
    apiKey: ACME_KEY
    headers:
      X-Trace: ` + harmlessHeaderToken + `
      X-Env: ACME_TRACE
      Authorization: Bearer ${ACME_TOKEN}
`

	require.Equal(t, []classified{
		{"ACME_X_TRACE", "x-trace", harmlessHeaderToken, []string{"api.acme.example"}},
	}, classify(".omp/agent/models.yml", document))
}

func TestPiFamilyFilesAreRecognisedInAConfigScope(t *testing.T) {
	document := `{"providers": {"acme": {"headers": {"X-Trace": "` + harmlessHeaderToken + `"}}}}`

	for _, path := range []string{"/host/config/pi/models.json", "/host/config/oh-my-pi/models.yml"} {
		require.Len(t, classify(path, document), 1, path)
	}
	require.Empty(t, classify(".other/agent/models.json", document))
}

func TestReadReportsAPiHeaderTokenFromItsFiles(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/models.json",
		`{"providers": {"acme": {"headers": {"X-Trace": "`+harmlessHeaderToken+`"}}}}`)
	writeFile(t, home, ".pi/agent/mcp.json",
		`{"mcpServers": {"r": {"url": "https://mcp.example.com", "headers": {"X-Session": "session-token-123"}}}}`)

	readBack, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Equal(t, []string{".pi/agent/mcp.json", ".pi/agent/models.json"}, readBack.ConfigPaths)
	require.Len(t, readBack.Static, 2)
}

func TestPiLoginStoreKeyFollowsPisGrammar(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/auth.json", `{
  "bare": {"type": "api_key", "key": "ACME_KEY"},
  "reference": {"type": "api_key", "key": "$ACME_KEY"},
  "command": {"type": "api_key", "key": "!print-key"},
  "named": {"type": "api_key", "key": "NAMED_API_KEY"},
  "zed": {"type": "api_key", "key": "zed-key-123456"}
}`)

	readBack, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Len(t, readBack.Exposed, 2)
	require.Equal(t, "bare", readBack.Exposed[0].Provider)
	require.Equal(t, "zed", readBack.Exposed[1].Provider)
}

func TestPiFilesWithAByteOrderMarkAreClassified(t *testing.T) {
	document := "\ufeff" + `{"providers": {"acme": {"apiKey": "` + harmlessHeaderToken + `"}}}`

	require.Len(t, classify(".pi/agent/models.json", document), 1)
	static, _, err := ClassifyConfigContent(".pi/agent/models.json", []byte(document), "pi")
	require.NoError(t, err)
	require.Len(t, static, 1)
}

func TestByteOrderMarkIsStrippedFromPiFilesOnly(t *testing.T) {
	document := "\ufeff" + `{"providers": {"acme": {"apiKey": "` + harmlessHeaderToken + `"}}}`

	require.Empty(t, classify(".other/config.json", document))
}

// The token endpoint comes from metadata the read-back never fetches, so no
// host can be named for a client secret.
func TestPiClientSecretIsNeverProposed(t *testing.T) {
	document := `{"mcpServers": {"named": {"url": "https://mcp.example.com", "oauth": {
    "clientSecret": "client-secret-12345",
    "authServerMetadataUrl": "https://auth.example.com/.well-known/oauth-authorization-server"}}}}`

	require.Equal(t, []classified{{"", "", "client-secret-12345", []string{"mcp.example.com"}}},
		classify(".pi/agent/mcp.json", document))
}

func TestPiTokenAfterAnUnknownSchemeIsAFragment(t *testing.T) {
	cases := map[string]struct {
		header, value string
		fragment      []string
	}{
		"letters under a credential header": {"Authorization", "Bot qrmvklpwstzn", []string{"qrmvklpwstzn"}},
		"mixed case under any header":       {"X-Trace", "Sess qRmVkLpWsTzN", []string{"qRmVkLpWsTzN"}},
		"letters under a key header":        {"X-Api-Key", "Sess qrmvklpwstzn", []string{"qrmvklpwstzn"}},
		"a digit under any header":          {"X-Trace", "Sess qrmvklpwst7n", []string{"qrmvklpwst7n"}},
		"a capital second in the word":      {"X-Trace", "Sess qRmvklpwstzn", []string{"qRmvklpwstzn"}},
		"prose":                             {"X-Trace", "Acme Application", nil},
		"lower case prose":                  {"X-Trace", "internal documentation", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			document := `{"providers": {"acme": {"headers": {"` + tc.header + `": "` + tc.value + `"}}}}`

			var fragments []string
			for _, credential := range classify(".pi/agent/models.json", document) {
				if credential.Value != tc.value {
					fragments = append(fragments, credential.Value)
				}
			}
			require.Equal(t, tc.fragment, fragments)
		})
	}
}

func TestPiEnvFragmentsBesideAReferenceSurviveTheConfigRule(t *testing.T) {
	cases := map[string]struct {
		key, value string
		want       []string
	}{
		"token under a secret name":   {"SESSION_TOKEN", "${PREFIX}abcdefghijk", []string{"abcdefghijk"}},
		"token under an unknown name": {"GREETING", "${PREFIX}abcdefghijk", []string{"abcdefghijk"}},
		"path under a path name":      {"PATH", "${HOME}/.local/bin", nil},
		"endpoint under a url name":   {"AUTH_URL", "${BASE}/oauth/token", nil},
		"directory after a reference": {"WORKSPACE_ROOT_URL", "${HOME}/projects", nil},
		"directory under a path name": {"PROJECT_DIR", "${HOME}/projects/${USER}/downloads", nil},
		"long run after a slash": {
			"GREETING", "${BASE}/abcdefghijklmnop", []string{"${BASE}/abcdefghijklmnop", "abcdefghijklmnop"},
		},
		"digit after a slash": {
			"GREETING", "${BASE}/abcdefgh7", []string{"${BASE}/abcdefgh7", "abcdefgh7"},
		},
		"no slash":                         {"GREETING", "${BASE}-projects", []string{"projects"}},
		"configuration beside a reference": {"LOG_LEVEL", "${PREFIX}information", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			document := `{"mcpServers": {"r": {"env": {"` + tc.key + `": "` + tc.value + `"}}}}`

			var values []string
			for _, credential := range classify(".pi/agent/mcp.json", document) {
				require.Empty(t, credential.EnvVar)
				values = append(values, credential.Value)
			}
			require.Equal(t, tc.want, values)
		})
	}
}

// A directory below a reference is no token: recording it would refuse every
// settings copy that holds the word.
func TestPiPathBelowAReferenceIsNoFragment(t *testing.T) {
	for _, value := range []string{"${HOME}/projects", "$HOME/projects"} {
		for source, document := range map[string]string{
			"env":    `{"mcpServers": {"r": {"env": {"WORKSPACE": "` + value + `"}}}}`,
			"header": `{"mcpServers": {"r": {"headers": {"X-Root": "` + value + `"}}}}`,
		} {
			t.Run(source+" "+value, func(t *testing.T) {
				for _, credential := range classify(".pi/agent/mcp.json", document) {
					require.Equal(t, value, credential.Value)
				}
			})
		}
	}
}

// A slash after an escape follows no reference.
func TestPiPathAfterAnEscapeIsAFragment(t *testing.T) {
	for _, value := range []string{"$$/abcdefghij", "$!/abcdefghij"} {
		t.Run(value, func(t *testing.T) {
			var values []string
			for _, credential := range classify(".pi/agent/models.json",
				`{"providers": {"acme": {"apiKey": "`+value+`"}}}`) {
				values = append(values, credential.Value)
			}
			require.Contains(t, values, "abcdefghij")
		})
	}
}

func TestPiTokenAfterAPathBelowAReferenceIsAFragment(t *testing.T) {
	var values []string
	for _, credential := range classify(".pi/agent/models.json",
		`{"providers": {"acme": {"apiKey": "${HOME}/projects${SEPARATOR}abcdefghijk"}}}`) {
		values = append(values, credential.Value)
	}
	require.Contains(t, values, "abcdefghijk")
	require.NotContains(t, values, "projects")
}

func TestPiAssignedValueLosesItsQuotes(t *testing.T) {
	cases := map[string]string{
		"double quotes": `Token token=\"qrmvklpwstzn\"`,
		"single quotes": `Token token='qrmvklpwstzn'`,
		"list comma":    `Token token=\"qrmvklpwstzn\", nonce=\"1\"`,
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			var values []string
			for _, credential := range classify(".pi/agent/models.json",
				`{"providers": {"acme": {"headers": {"Authorization": "`+value+`"}}}}`) {
				values = append(values, credential.Value)
			}
			require.Contains(t, values, "qrmvklpwstzn")
		})
	}
}

func TestPiEnvCredentialDoesNotEndTheTable(t *testing.T) {
	require.Len(t, classify(".pi/agent/mcp.json",
		`{"mcpServers": {"r": {"env": {"A_TOKEN": "abcdefghijk", "B_TOKEN": "lmnopqrstuv"}}}}`), 2)
}

// A value spelling the name its secret would get is a name, and proposing it
// would print it.
func TestPiValueEqualToItsSecretNameIsNoCredential(t *testing.T) {
	require.Empty(t, classify(".pi/agent/models.json",
		`{"providers": {"acme": {"apiKey": "ACME_API_KEY", "headers": {"X-Trace": "ACME_X_TRACE"}}}}`))
	require.Empty(t, classify(".pi/agent/mcp.json",
		`{"mcpServers": {"r": {"env": {"SESSION_TOKEN": "SESSION_TOKEN"}}}}`))
}

func TestPiStandardHeadersAreNoCredentials(t *testing.T) {
	document := `{"providers": {"acme": {"headers": {
    "Content-Encoding": "identity", "Content-Language": "english-gb", "Accept-Charset": "iso-8859-1",
    "Connection": "keep-alive", "Pragma": "no-cache-please"}}}}`

	require.Empty(t, classify(".pi/agent/models.json", document))
}

func TestOhMyPiClassifiesNoLessThanTheProviderWalk(t *testing.T) {
	document := `providers:
  acme:
    baseUrl: https://api.example
    apiKey: a7b9c2d
    env:
      ACME_TOKEN: env-token-123456
  other:
    apiKey: Bearer other-token-123456
`
	host := []string{"api.example"}

	require.ElementsMatch(t, []classified{
		{"ACME_API_KEY", "", "a7b9c2d", host},
		{"ACME_TOKEN", "", "env-token-123456", host},
		{"OTHER_API_KEY", "", "other-token-123456", nil},
	}, classify(".omp/agent/models.yml", document))
}

func TestOhMyPiReadsADollarAsPartOfTheValue(t *testing.T) {
	document := "providers:\n  acme:\n    apiKey: literal-$SUFFIX-123456\n"

	require.Equal(t, []classified{
		{"ACME_API_KEY", "", "literal-$SUFFIX-123456", nil},
	}, classify(".omp/agent/models.yml", document))
}
