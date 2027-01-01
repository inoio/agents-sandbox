package transfer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// piMCPSeed walks one mcp.json document the way the host seed does.
func piMCPSeed(t *testing.T, document string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: piMCPPath, Content: []byte(document), Policy: piTransferPolicy(),
		Direction: TransferSeed,
	})
}

// piMCPDocument wraps one server entry under mcpServers.
func piMCPDocument(server string) string {
	return `{"mcpServers":{"docs":` + server + `}}`
}

// TestPiMCPSeedImportsTheReviewedRemoteServer pins the reviewed server fields:
// a remote https server imports with its plain settings and headers, its
// credential header becomes a header-scoped secret under the server's name,
// and the schema link drops like the other pi files.
func TestPiMCPSeedImportsTheReviewedRemoteServer(t *testing.T) {
	t.Parallel()

	document := `{"$schema":"https://pi.dev/schemas/mcp.schema.json","mcpServers":{"docs":{` +
		`"type":"streamable-http","url":"https://mcp.example.com/mcp","enabled":true,` +
		`"exposure":"deferred","toolExposure":{"search*":"direct"},"description":"Docs server",` +
		`"timeout":30,"protocol":"2026-07-28",` +
		`"headers":{"X-Title":"journeys","Authorization":"Bearer tok-docs-1234"}}}}`

	result := piMCPSeed(t, document)

	require.Empty(t, piRefusalTexts(result))
	require.Empty(t, result.DroppedState)
	require.JSONEq(t, `{"mcpServers":{"docs":{`+
		`"type":"streamable-http","url":"https://mcp.example.com/mcp","enabled":true,`+
		`"exposure":"deferred","toolExposure":{"search*":"direct"},"description":"Docs server",`+
		`"timeout":30,"protocol":"2026-07-28",`+
		`"headers":{"X-Title":"journeys","Authorization":"Bearer ${MCP_DOCS_TOKEN_6912ACF7}"}}}}`,
		string(result.Content))
	require.Len(t, result.Credentials, 1)
	credential := result.Credentials[0]
	require.Equal(t, "MCP_DOCS_TOKEN_6912ACF7", credential.EnvVar)
	require.Equal(t, "tok-docs-1234", credential.Value)
	require.Equal(t, []string{"mcp.example.com"}, credential.Hosts)
	require.Equal(t, []string{"authorization"}, credential.HeaderFields)
	require.Equal(t, "mcp-docs", credential.Provider)
}

// TestPiMCPSeedNamesTheCredentialHeadersThePlanStates pins the secret names of
// the common credential headers and that folding server or header names keep
// their own names rather than colliding.
func TestPiMCPSeedNamesTheCredentialHeadersThePlanStates(t *testing.T) {
	t.Parallel()

	result := piMCPSeed(t, `{"mcpServers":{"docs":{`+
		`"url":"https://mcp.example.com/mcp",`+
		`"headers":{"Authorization":"Bearer tok-a-1234","X-API-Key":"key-docs-5678"}}}}`)

	require.Empty(t, piRefusalTexts(result))
	require.JSONEq(t, `{"mcpServers":{"docs":{`+
		`"url":"https://mcp.example.com/mcp",`+
		`"headers":{"Authorization":"Bearer ${MCP_DOCS_TOKEN_6912ACF7}",`+
		`"X-API-Key":"${MCP_DOCS_API_KEY_7A225985}"}}}}`, string(result.Content))
}

func TestPiMCPSeedNamesFoldingServersAndHeadersApart(t *testing.T) {
	t.Parallel()

	result := piMCPSeed(t, `{"mcpServers":{`+
		`"a-b":{"url":"https://a.example.com/mcp","headers":{"X-Token":"tok-hyphen-1234"}},`+
		`"a_b":{"url":"https://b.example.com/mcp","headers":{"X-Token":"tok-underscore-1234"}},`+
		`"docs":{"url":"https://c.example.com/mcp","headers":{"X-Token":"tok-upper-1234","X_Token":"tok-lower-5678"}}}}`)

	require.Empty(t, piRefusalTexts(result))
	values := map[string]string{}
	for _, credential := range result.Credentials {
		values[credential.EnvVar] = credential.Value
	}
	want := map[string]string{
		"MCP_A_B_X_TOKEN_054C25AF":  "tok-hyphen-1234",
		"MCP_A_B_X_TOKEN_D57EBCC1":  "tok-underscore-1234",
		"MCP_DOCS_X_TOKEN_686D3D32": "tok-upper-1234",
		"MCP_DOCS_X_TOKEN_155B3BC4": "tok-lower-5678",
	}
	if diff := cmp.Diff(want, values); diff != "" {
		t.Errorf("stored secrets (-want +got):\n%s", diff)
	}
	require.NotContains(t, string(result.Content), "tok-")
}

// TestPiMCPSeedImportsAServerWithOnlyItsURL pins that a plain remote server
// needs nothing beside its url: the user signs in inside the sandbox.
func TestPiMCPSeedImportsAServerWithOnlyItsURL(t *testing.T) {
	t.Parallel()

	const document = `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp"}}}`
	result := piMCPSeed(t, document)

	require.Empty(t, piRefusalTexts(result))
	require.JSONEq(t, document, string(result.Content))
}

func TestPiMCPSeedImportsAServerWithAnEmptyHeaderTable(t *testing.T) {
	t.Parallel()

	const document = `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp","headers":{}}}}`
	result := piMCPSeed(t, document)

	require.Empty(t, piRefusalTexts(result))
	require.JSONEq(t, document, string(result.Content))
}

// TestPiMCPSeedJudgesTheServerURLs pins the reused pi endpoint rules on an MCP
// server's url: https on a reviewed host imports, while loopback, plaintext,
// unreadable hosts, userinfo, query, fragment, and unreviewed paths refuse,
// and the host gateway is taken only explicitly with its note.
func TestPiMCPSeedJudgesTheServerURLs(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		refusals []string
	}{
		"a remote https URL": {
			document: `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp"}}}`,
			refusals: []string{},
		},
		"the host gateway with a port": {
			document: `{"mcpServers":{"docs":{"url":"http://host.microsandbox.internal:8080/mcp"}}}`,
			refusals: []string{},
		},
		"the https host gateway": {
			document: `{"mcpServers":{"docs":{"url":"https://host.microsandbox.internal/mcp"}}}`,
			refusals: []string{},
		},
		"the VM loopback leaves the server URL out": {
			document: `{"mcpServers":{"docs":{"url":"http://localhost:11434/v1"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: the URL points at the sandbox " +
				"VM pi runs in, not at your host; use an explicit " +
				"http://host.microsandbox.internal:<port> URL if you meant the host"},
		},
		"a remote http endpoint sends the conversation unencrypted": {
			document: `{"mcpServers":{"docs":{"url":"http://mcp.example.com/mcp"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends the conversation " +
				"unencrypted; use an https:// endpoint"},
		},
		"an unreadable host refuses": {
			document: `{"mcpServers":{"docs":{"url":"https://*.example.com/mcp"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"userinfo refuses": {
			document: `{"mcpServers":{"docs":{"url":"https://user:pw@mcp.example.com/mcp"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a query refuses": {
			document: `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp?x=1"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a fragment refuses": {
			document: `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp#read"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a token-shaped path refuses": {
			document: `{"mcpServers":{"docs":{"url":"https://mcp.example.com/` +
				`0a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends requests and any key " +
				"to an endpoint nobody reviewed"},
		},
		"the gateway without a port names nothing": {
			document: `{"mcpServers":{"docs":{"url":"http://host.microsandbox.internal"}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain: sends requests and any key " +
				"to an endpoint whose host cannot be read"},
		},
		"a URL holding a reference refuses": {
			document: `{"mcpServers":{"docs":{"url":"https://${MCP_HOST}/mcp"}}}`,
			refusals: []string{"mcpServers.docs.url: unauthorized-reference"},
		},
		"a wrong kind refuses": {
			document: `{"mcpServers":{"docs":{"url":7}}}`,
			refusals: []string{"mcpServers.docs.url: value-outside-domain"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piMCPSeed(t, test.document)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
			if len(test.refusals) == 0 {
				require.NotEmpty(t, result.Content, "a reviewed endpoint installs")
			}
		})
	}
}

// TestPiMCPSeedRefusesTheHeaderShapesItCannotHold pins the reused pi header
// rules on a server's headers: cookies and header steering are never copied,
// unsupported value shapes refuse, and the endpoint rules scope the credential.
func TestPiMCPSeedRefusesTheHeaderShapesItCannotHold(t *testing.T) {
	t.Parallel()
	const outside = "value-outside-domain"
	server := func(url string, headers string) string {
		return `{"mcpServers":{"docs":{"url":"` + url + `","headers":` + headers + `}}}`
	}
	for name, test := range map[string]struct {
		document string
		refusal  string
	}{
		"a cookie": {
			server("https://mcp.example.com/mcp", `{"Cookie":"a=b"}`),
			"mcpServers.docs.headers.Cookie: " + outside + ": " + piNeverCopiedHeader,
		},
		"a set-cookie": {
			server("https://mcp.example.com/mcp", `{"Set-Cookie":"a=b"}`),
			"mcpServers.docs.headers.Set-Cookie: " + outside + ": " + piNeverCopiedHeader,
		},
		"a proxy credential": {
			server("https://mcp.example.com/mcp", `{"Proxy-Authorization":"Basic x"}`),
			"mcpServers.docs.headers.Proxy-Authorization: " + outside + ": " + piNeverCopiedHeader,
		},
		"a host override": {
			server("https://mcp.example.com/mcp", `{"Host":"x.example"}`),
			"mcpServers.docs.headers.Host: " + outside + ": " + piNeverCopiedHeader,
		},
		"a name that is no token": {
			server("https://mcp.example.com/mcp", `{"X Token":"a"}`),
			"mcpServers.docs.headers.<key 1>: " + outside + ": " + piNeverCopiedHeader,
		},
		"a command": {
			server("https://mcp.example.com/mcp", `{"X-Token":"!pass show x"}`),
			"mcpServers.docs.headers.X-Token: " + outside + ": " + piRunsCommandMeaning,
		},
		"two words": {
			server("https://mcp.example.com/mcp", `{"X-Token":"a b"}`),
			"mcpServers.docs.headers.X-Token: " + outside + ": " + piHeaderShape,
		},
		"a token in a plain header": {
			server("https://mcp.example.com/mcp", `{"X-Title":"`+piPlainHeaderToken+`"}`),
			"mcpServers.docs.headers.X-Title: " + outside + ": " + piHeaderPlaintextToken,
		},
		"a header on a loopback server": {
			server("http://localhost:11434/v1", `{"X-Token":"a"}`),
			"mcpServers.docs.headers.X-Token: " + outside + ": " + piLoopbackKey,
		},
		"a header on the host gateway": {
			server("http://host.microsandbox.internal:11434/mcp", `{"X-Token":"a"}`),
			"mcpServers.docs.headers.X-Token: " + outside + ": " + piLocalKey,
		},
		"a header on plain http": {
			server("http://mcp.example.com/mcp", `{"X-Token":"a"}`),
			"mcpServers.docs.headers.X-Token: " + outside + ": " + piPlaintext,
		},
		"a header on an unreadable URL": {
			server("https://*.example.com/mcp", `{"X-Token":"a"}`),
			"mcpServers.docs.headers.X-Token: " + outside + ": " + piUnreadableEndpoint,
		},
		"a header on another port": {
			server("https://mcp.example.com:8443/mcp", `{"X-Token":"a"}`),
			"mcpServers.docs.headers.X-Token: credential-endpoint-port",
		},
		"no url": {
			`{"mcpServers":{"docs":{"headers":{"X-Token":"a"}}}}`,
			"mcpServers.docs.headers.X-Token: credential-unclassified: " + piMCPHostlessKey,
		},
		"a url that is no string": {
			`{"mcpServers":{"docs":{"url":7,"headers":{"X-Token":"a"}}}}`,
			"mcpServers.docs.headers.X-Token: credential-unclassified: " + piMCPHostlessKey,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piMCPSeed(t, test.document)
			require.Contains(t, piRefusalTexts(result), test.refusal,
				"refusals: %v", piRefusalTexts(result))
			require.Empty(t, result.Content)
		})
	}
}

// TestPiMCPSeedStoresAndOffersHeaderReferences pins the reference handling of a
// server's credential header: a declaration covering host and header keeps the
// reference as written, and an undeclared one offers a secret limited to that
// header.
func TestPiMCPSeedStoresAndOffersHeaderReferences(t *testing.T) {
	t.Parallel()
	const document = `{"mcpServers":{"docs":{"url":"https://mcp.example.com/mcp",` +
		`"headers":{"Authorization":"Bearer ${MCP_DOCS_TOKEN}"}}}}`

	declared := Transfer(TransferRequest{
		Path: piMCPPath, Content: []byte(document), Policy: piTransferPolicy(), Direction: TransferSeed,
		HeaderScopes: map[string]envsecret.HeaderScope{
			"MCP_DOCS_TOKEN": {Hosts: []string{"mcp.example.com"}, Fields: []string{"authorization"}},
		},
		LiteralPlaceholders: map[string]bool{"MCP_DOCS_TOKEN": true},
	})
	require.Empty(t, piRefusalTexts(declared))
	require.JSONEq(t, document, string(declared.Content))

	undeclared := piMCPSeed(t, document)
	require.Equal(t, []string{"mcpServers.docs.headers.Authorization: dependency-missing"},
		piRefusalTexts(undeclared))
	require.Len(t, undeclared.Missing, 1)
	require.Equal(t, "MCP_DOCS_TOKEN", undeclared.Missing[0].EnvVar)
	require.Equal(t, "mcp.example.com", undeclared.Missing[0].Host)
	require.Equal(t, []string{"authorization"}, undeclared.Missing[0].HeaderFields)
}

// TestPiMCPSeedLeavesTheStdioServerFieldsOut pins the server entry that runs a
// program: command, args, cwd and env are fixed left out with the runs a
// program reason.
func TestPiMCPSeedLeavesTheStdioServerFieldsOut(t *testing.T) {
	t.Parallel()

	result := piMCPSeed(t, fmt.Sprintf(piMCPDocument(`{`+
		`"command":"npx","args":["-y","server"],"cwd":"/workspace/tool","env":{%q:%q}}`),
		"API_KEY", "sk-not-copied-1234"))

	require.Equal(t, []string{
		"mcpServers.docs.command: value-outside-domain: runs a program",
		"mcpServers.docs.args: value-outside-domain: runs a program",
		"mcpServers.docs.cwd: value-outside-domain: runs a program",
		"mcpServers.docs.env: value-outside-domain: runs a program",
	}, piRefusalTexts(result))
	require.Empty(t, result.Content)
	require.Empty(t, result.Credentials)
}

// TestPiMCPSeedLeavesTheOAuthAndAuthProviderFieldsOut pins the fields that send
// a secret or credential to an endpoint the server's metadata or pi's provider
// entry selects: they are fixed left out.
func TestPiMCPSeedLeavesTheOAuthAndAuthProviderFieldsOut(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]string{
		"oauth clientSecret": piMCPDocument(`{"url":"https://mcp.example.com/mcp",` +
			`"oauth":{"clientId":"public","clientSecret":"client-secret-1234"}}`),
		"oauth authServerMetadataUrl": piMCPDocument(`{"url":"https://mcp.example.com/mcp",` +
			`"oauth":{"authServerMetadataUrl":"https://auth.example.com/.well-known/openid-configuration"}}`),
		"auth provider": piMCPDocument(`{"url":"https://mcp.example.com/mcp",` +
			`"auth":{"provider":"anthropic"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piMCPSeed(t, test)
			require.NotEmpty(t, result.Refusals, "the server is left out")
			require.Empty(t, result.Content)
			require.Empty(t, result.Credentials)
			require.NotContains(t, strings.Join(piRefusalTexts(result), "\n"), "client-secret-1234")
		})
	}
}

// TestPiMCPSeedRefusesServerNamesOutsideTheGrammar pins the server id rule.
func TestPiMCPSeedRefusesServerNamesOutsideTheGrammar(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"bad.name", "bad name", "bad/name"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piMCPSeed(t, `{"mcpServers":{"`+name+`":{"url":"https://mcp.example.com/mcp"}}}`)
			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Content)
		})
	}
	result := piMCPSeed(t, `{"mcpServers":{"Docs_2-ok":{"url":"https://mcp.example.com/mcp"}}}`)
	require.Empty(t, piRefusalTexts(result))
}

// TestPiMCPSeedJudgesTheReviewedFieldDomains pins the wrong kinds and off-list
// words of the reviewed server fields.
func TestPiMCPSeedJudgesTheReviewedFieldDomains(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		refusals []string
	}{
		"a standard input type refuses as a program": {
			document: piMCPDocument(`{"type":"stdio","url":"https://mcp.example.com/mcp"}`),
			refusals: []string{"mcpServers.docs.type: value-outside-domain: runs a program"},
		},
		"an off-list type asks": {
			document: piMCPDocument(`{"type":"sse","url":"https://mcp.example.com/mcp"}`),
			refusals: []string{"mcpServers.docs.type: unsupported-path"},
		},
		"a wrong kind of enabled refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","enabled":"yes"}`),
			refusals: []string{"mcpServers.docs.enabled: value-outside-domain"},
		},
		"an off-list exposure asks": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","exposure":"always"}`),
			refusals: []string{"mcpServers.docs.exposure: unsupported-path"},
		},
		"a wrong kind of exposure refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","exposure":7}`),
			refusals: []string{"mcpServers.docs.exposure: value-outside-domain"},
		},
		"an off-list tool exposure asks": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp",` +
				`"toolExposure":{"search":"always"}}`),
			refusals: []string{"mcpServers.docs.toolExposure.search: unsupported-path"},
		},
		"a wrong kind of description refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","description":7}`),
			refusals: []string{"mcpServers.docs.description: value-outside-domain"},
		},
		"a token-shaped description asks": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","description":"` +
				`a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}`),
			refusals: []string{"mcpServers.docs.description: unsupported-path"},
		},
		"a zero timeout refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","timeout":0}`),
			refusals: []string{"mcpServers.docs.timeout: value-outside-domain"},
		},
		"a negative fraction of a second refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","timeout":-0.5}`),
			refusals: []string{"mcpServers.docs.timeout: value-outside-domain"},
		},
		"a fractional timeout imports": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","timeout":0.5}`),
			refusals: []string{},
		},
		"a wrong kind of timeout refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","timeout":"60"}`),
			refusals: []string{"mcpServers.docs.timeout: value-outside-domain"},
		},
		"an off-list protocol asks": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","protocol":"2025-06-18"}`),
			refusals: []string{"mcpServers.docs.protocol: unsupported-path"},
		},
		"a wrong kind of headers refuses": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","headers":[]}`),
			refusals: []string{"mcpServers.docs.headers: value-outside-domain"},
		},
		"a wrong kind of server entry refuses": {
			document: `{"mcpServers":{"docs":"oops"}}`,
			refusals: []string{"mcpServers.docs: value-outside-domain"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piMCPSeed(t, test.document)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
		})
	}
}

// TestPiMCPEffectsStateWhatTheImportAsks pins the effects of the reviewed MCP
// rows: a reviewed remote endpoint is harmless, the host gateway carries its
// network note, and a stdio server runs a program.
func TestPiMCPEffectsStateWhatTheImportAsks(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document   string
		keyPath    []string
		effect     EffectKind
		askAlways  bool
		reasonPart string
	}{
		"a reviewed remote url": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp"}`),
			keyPath:  []string{"mcpServers", "docs", "url"},
			effect:   EffectHarmless,
		},
		"a host-gateway url": {
			document:  piMCPDocument(`{"url":"http://host.microsandbox.internal:8080/mcp"}`),
			keyPath:   []string{"mcpServers", "docs", "url"},
			askAlways: true, effect: EffectUndecided,
			reasonPart: "network.profile: [public, host]",
		},
		"a remote server": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp"}`),
			keyPath:  []string{"mcpServers", "docs"},
			effect:   EffectHarmless,
		},
		"a stdio server": {
			document:   piMCPDocument(`{"command":"npx","args":["server"]}`),
			keyPath:    []string{"mcpServers", "docs"},
			effect:     EffectRunsProgram,
			reasonPart: "runs a program",
		},
		"a typed stdio server": {
			document:   piMCPDocument(`{"type":"stdio"}`),
			keyPath:    []string{"mcpServers", "docs"},
			effect:     EffectRunsProgram,
			reasonPart: "runs a program",
		},
		"a typed http server": {
			document: piMCPDocument(`{"type":"http"}`),
			keyPath:  []string{"mcpServers", "docs"},
			effect:   EffectHarmless,
		},
		"a reviewed description": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","description":"Docs server"}`),
			keyPath:  []string{"mcpServers", "docs", "description"},
			effect:   EffectHarmless,
		},
		"a token-shaped description asks": {
			document: piMCPDocument(`{"url":"https://mcp.example.com/mcp","description":` +
				`"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}`),
			keyPath:    []string{"mcpServers", "docs", "description"},
			effect:     EffectUndecided,
			askAlways:  true,
			reasonPart: "uses a value agents-sandbox has not reviewed",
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
		})
	}
}

// TestPiMCPDecisionHelpersJudgeWrongKinds pins the helper decisions for the
// wrong kinds the walk may hand them.
func TestPiMCPDecisionHelpersJudgeWrongKinds(t *testing.T) {
	t.Parallel()
	wrongKind := &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "1"}
	require.Equal(t, refuse(ReasonValueOutsideDomain), piMCPTimeoutDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "60"}))
	require.Equal(t, refuse(ReasonValueOutsideDomain), piMCPTimeoutDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "nan"}))
	// a number may spell the range words inf and nan as its scalar text.
	require.Equal(t, refuse(ReasonValueOutsideDomain), piMCPTimeoutDecision(
		&configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "inf"}))
	require.Equal(t, refuse(ReasonValueOutsideDomain), piMCPTypeDecision(nil, wrongKind, nil))

	require.Equal(t, undecided, piMCPServerEffect(nil, wrongKind, nil))
	require.Equal(t, runsProgram(piMCPRunsProgram), piMCPServerEffect(
		nil, lookupMember(piDocument(t, piMCPDocument(`{"type":"stdio"}`)), "mcpServers", "docs"), nil))
	require.Equal(t, harmless, piMCPTypeEffect(nil, wrongKind, nil))
	require.Equal(t, runsProgram(piMCPRunsProgram), piMCPTypeEffect(
		nil, &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "stdio"}, nil))
	require.Equal(t, harmless, piMCPTypeEffect(
		nil, &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "http"}, nil))
	require.Equal(t, unknownWordEffect(), piMCPTypeEffect(
		nil, &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "sse"}, nil))
}
