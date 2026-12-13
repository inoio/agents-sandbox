package readback

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// transferFixturePolicy is the test policy driving the walker's disposition
// cases. It answers from exact decoded paths so a test can build one document
// per behavior without a harness policy table.
type transferFixturePolicy struct {
	revision    string
	allowed     map[string]bool
	refused     map[string]TransferRefusalReason
	static      map[string]bool
	references  map[string]bool
	compared    map[string]CompareMode
	supportFile map[string]bool
}

func newTransferFixturePolicy() *transferFixturePolicy {
	return &transferFixturePolicy{
		revision:   "fixture/2026-12-12",
		allowed:    map[string]bool{},
		refused:    map[string]TransferRefusalReason{},
		static:     map[string]bool{},
		references: map[string]bool{},
		compared:   map[string]CompareMode{},
	}
}

func (p *transferFixturePolicy) allow(paths ...string) *transferFixturePolicy {
	for _, path := range paths {
		p.allowed[path] = true
	}
	return p
}

func (p *transferFixturePolicy) Name() string     { return "fixture" }
func (p *transferFixturePolicy) Revision() string { return p.revision }

func (p *transferFixturePolicy) FileSupported(path string) bool {
	if p.supportFile != nil {
		return p.supportFile[path]
	}
	return strings.HasSuffix(path, ".json") || strings.HasSuffix(path, ".jsonc")
}

func (p *transferFixturePolicy) DecidesContainer(
	path []string, _ *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	return p.decide(path)
}

func (p *transferFixturePolicy) Decides(
	path []string, _ *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	return p.decide(path)
}

func (p *transferFixturePolicy) decide(path []string) Decision {
	key := transferTestPathKey(path)
	if reason, ok := p.refused[key]; ok {
		return Decision{Disposition: Refuse, Reason: reason}
	}
	if p.static[key] {
		return Decision{Disposition: StaticCredential}
	}
	if p.references[key] {
		return Decision{Disposition: AuthorizedReference}
	}
	if p.allowed[key] {
		return Decision{Disposition: Allow}
	}
	return Decision{Disposition: Unreviewed}
}

func (p *transferFixturePolicy) Compare(path []string) CompareMode {
	return p.compared[transferTestPathKey(path)]
}

func (p *transferFixturePolicy) Consent([]string, *configdecode.TransferValue) (Consent, bool) {
	return Consent{}, false
}

func (p *transferFixturePolicy) SpellingPairs() [][2]string { return nil }

// StaticSegment treats an exact path the fixture names as a literal segment, so
// the rendering tests exercise the same seam a reviewed policy implements.
func (p *transferFixturePolicy) StaticSegment(path []string) bool {
	key := transferTestPathKey(path)
	return p.allowed[key] || p.static[key] || p.references[key] || p.compared[key] != CompareNone
}

func transferTestPathKey(path []string) string { return strings.Join(path, ".") }

// transferWithPolicy runs Transfer against a fixture policy by replacing the
// policy lookup seam for the duration of the call.
func transferWithPolicy(policy TransferPolicy, request TransferRequest) TransferResult {
	restore := swapPolicyLookup(func(string) (TransferPolicy, bool) { return policy, true })
	defer restore()
	return Transfer(request)
}

func transferTestPattern(t *testing.T, raw string) keypattern.Pattern {
	t.Helper()
	pattern, err := keypattern.Compile(raw)
	require.NoError(t, err)
	return pattern
}

func transferTestRefusalLocations(refusals []TransferRefusal) [][]string {
	locations := make([][]string, 0, len(refusals))
	for _, refusal := range refusals {
		locations = append(locations, refusal.Location)
	}
	return locations
}

func transferTestReasons(refusals []TransferRefusal) []TransferRefusalReason {
	reasons := make([]TransferRefusalReason, 0, len(refusals))
	for _, refusal := range refusals {
		reasons = append(reasons, refusal.Reason)
	}
	return reasons
}

func TestTransferRunsTierOnlyForAHarnessWithoutAPolicy(t *testing.T) {
	result := Transfer(TransferRequest{
		Path:         "config.json",
		Content:      []byte(`{"alpha":"ok","beta":"no"}`),
		Agent:        "no-policy",
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "alpha")},
	})

	require.False(t, result.Automatic)
	require.Equal(t, []TransferRefusal{{
		Reason:   ReasonUnsupportedPath,
		Location: []string{"<key 2>"},
		Path:     []string{"beta"},
	}}, result.Refusals)
	require.Equal(t, [][]string{{"<key 1>"}}, result.Approved)
	require.Nil(t, result.Content)
}

func TestTransferWithoutAPolicyAndNoPatternsRefusesEverything(t *testing.T) {
	result := Transfer(TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"alpha":"ok"}`),
		Agent:   "no-policy",
	})

	require.False(t, result.Automatic)
	require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath}, transferTestReasons(result.Refusals))
	require.Nil(t, result.Content)
	require.Empty(t, result.Approved)
}

func TestTransferRefusesAnAmbiguousDocumentBeforeWalking(t *testing.T) {
	t.Run("duplicate key", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"alpha":1,"alpha":2}`),
			Agent:   "no-policy",
		})
		require.Equal(t, []TransferRefusalReason{ReasonAmbiguousDocument}, transferTestReasons(result.Refusals))
		require.Nil(t, result.Original)
	})

	t.Run("trailing data", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"alpha":1} {"beta":2}`),
			Agent:   "no-policy",
		})
		require.Equal(t, []TransferRefusalReason{ReasonInvalidSyntax}, transferTestReasons(result.Refusals))
		require.Nil(t, result.Original)
	})
}

func TestTransferCollectsEveryRefusal(t *testing.T) {
	result := Transfer(TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"alpha":1,"beta":2}`),
		Agent:   "fixture",
	})

	require.Equal(t, [][]string{{"<key 1>"}, {"<key 2>"}}, transferTestRefusalLocations(result.Refusals))
	require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath, ReasonUnsupportedPath},
		transferTestReasons(result.Refusals))
}

func TestTransferRendersDynamicKeysPerDocument(t *testing.T) {
	policy := newTransferFixturePolicy().allow("b")
	result := transferWithPolicy(policy, TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"a":1,"b":{"c":2}}`),
	})

	require.Equal(t, [][]string{{"<key 1>"}, {"b", "<key 2>"}}, transferTestRefusalLocations(result.Refusals))
}

// TestTransferRendersACandidateControlledProviderIDAsAKey pins that a dynamic
// provider id never reaches the diagnostic, even when it is secret-shaped.
func TestTransferRendersACandidateControlledProviderIDAsAKey(t *testing.T) {
	result := transferWithPolicy(opencode2TransferPolicy(), TransferRequest{
		Path:    "opencode.json",
		Content: []byte(`{"provider":{"sk-ant-api03-SECRET":{}}}`),
	})

	require.Equal(t, [][]string{{"provider", "<key 1>"}}, transferTestRefusalLocations(result.Refusals))
	rendered := Render("opencode.json", TransferSeed, result.Refusals, "opencode2/2026-12-03")
	require.NotContains(t, rendered, "sk-ant-api03-SECRET")
}

// TestTransferSanitizesAControlByteInAStaticSegment pins the backstop: a policy
// that calls a control-laden segment static still cannot inject it into the
// output.
func TestTransferSanitizesAControlByteInAStaticSegment(t *testing.T) {
	key := "bad\x1b]0;owned\x07"
	result := transferWithPolicy(newTransferFixturePolicy().allow(key), TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"bad\u001b]0;owned\u0007":"sk-1234567890abcdef"}`),
	})

	require.Equal(t, [][]string{{"bad\uFFFD]0;owned\uFFFD"}}, transferTestRefusalLocations(result.Refusals))
	rendered := Render("config.json", TransferSeed, result.Refusals, "")
	require.NotContains(t, rendered, "\x1b")
	require.NotContains(t, rendered, "\x07")
}

// TestTransferRendersAStaticMCPMemberWithADynamicServerID pins that the
// harness's own member name stays literal while the server id becomes <key N>.
func TestTransferRendersAStaticMCPMemberWithADynamicServerID(t *testing.T) {
	result := transferWithPolicy(opencode2TransferPolicy(), TransferRequest{
		Path:         "opencode.json",
		Content:      []byte(`{"mcp":{"srv":{"command":"Authorization: Bearer abcdefgh12345"}}}`),
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.**")},
	})

	require.Equal(t, [][]string{{"mcp", "<key 1>", "command"}}, transferTestRefusalLocations(result.Refusals))
}

func TestTransferRefusesAnUnknownEmptyContainer(t *testing.T) {
	t.Run("unknown path", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"x":{},"y":[]}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath, ReasonUnsupportedPath},
			transferTestReasons(result.Refusals))
		require.Nil(t, result.Content)
	})

	t.Run("allowed path", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("x", "y"), TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"x":{},"y":[]}`),
		})
		require.Empty(t, result.Refusals)
		require.NotNil(t, result.Content)
	})
}

func TestTransferAuthorizesAContainerWithItsChildren(t *testing.T) {
	content := []byte(`{"mcp":{"srv":{"command":["run"]}}}`)

	t.Run("double star admits every level", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("mcp"), TransferRequest{
			Path:         "config.json",
			Content:      content,
			UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.**")},
		})
		require.Empty(t, result.Refusals)
		require.NotNil(t, result.Content)
	})

	t.Run("one wildcard clears the container but not its child", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("mcp"), TransferRequest{
			Path:         "config.json",
			Content:      content,
			UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.*")},
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath}, transferTestReasons(result.Refusals))
		require.Nil(t, result.Content)
	})
}

func TestTransferAdmitsOnlyUnsupportedPathsForTheTier(t *testing.T) {
	policy := newTransferFixturePolicy().
		allow("mcp", "mcp.srv", "provider", "provider.x", "provider.x.options").
		allow("provider.x.options.baseURL").
		allow("mode")
	policy.refused["mode"] = ReasonValueOutsideDomain
	policy.static["provider.x.options.apiKey"] = true

	result := transferWithPolicy(policy, TransferRequest{
		Path: "config.json",
		Content: []byte(`{
			"mcp":{"srv":{"command":["run"],"token":"Authorization: Bearer abcdefgh12345"}},
			"mode":"weird",
			"provider":{"x":{"options":{"baseURL":"https://api.x.test/v1","apiKey":"sk-1234567890abcdef"}}}
		}`),
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.**")},
	})

	require.ElementsMatch(t,
		[]TransferRefusalReason{ReasonExcludedPath, ReasonValueOutsideDomain},
		transferTestReasons(result.Refusals))
	require.NotEmpty(t, result.Approved)
	for _, location := range result.Approved {
		require.Equal(t, "mcp", location[0])
	}
}

func TestTransferRefusesASecretShapedValueUnderAUserPath(t *testing.T) {
	result := transferWithPolicy(newTransferFixturePolicy().allow("mcp"), TransferRequest{
		Path: "config.json",
		Content: []byte(`{"mcp":{"srv":{"command":["curl","-H",
			"Authorization: Bearer abcdefgh12345"]}}}`),
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.**")},
	})

	require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	require.Nil(t, result.Content)
}

func TestTransferRefusesASecretShapedKeyUnderAUserContainer(t *testing.T) {
	result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
		Path:         "config.json",
		Content:      []byte(`{"settings":{"apiKey":{}}}`),
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "settings.**")},
	})

	require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	require.Equal(t, [][]string{{"<key 1>"}}, result.Approved)
}

func TestTransferRunsShapeRulesBeforeTheTier(t *testing.T) {
	const token = "sk-1234567890abcdef"

	t.Run("unmatched unreviewed path", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"blob":"` + token + `"}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
		require.NotContains(t, Render("config.json", TransferSeed, result.Refusals, ""),
			"learn.safe-key-patterns")
	})

	t.Run("inside a refused container", func(t *testing.T) {
		policy := newTransferFixturePolicy()
		policy.refused["safe"] = ReasonValueOutsideDomain
		result := transferWithPolicy(policy, TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"safe":{"blob":"` + token + `"}}`),
		})
		require.ElementsMatch(t,
			[]TransferRefusalReason{ReasonValueOutsideDomain, ReasonExcludedPath},
			transferTestReasons(result.Refusals))
		require.NotContains(t, Render("config.json", TransferSeed, result.Refusals, ""),
			"learn.safe-key-patterns")
	})
}

func TestTransferMapsParseRefusalReasons(t *testing.T) {
	t.Run("limit exceeded", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.json",
			Content: []byte(strings.Repeat("[", 65)),
			Agent:   "no-policy",
		})
		require.Equal(t, []TransferRefusalReason{ReasonLimitExceeded}, transferTestReasons(result.Refusals))
	})

	t.Run("unsupported format", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.toml",
			Content: []byte("alpha = 1\n"),
			Agent:   "no-policy",
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedFormat}, transferTestReasons(result.Refusals))
	})

	t.Run("yaml document", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "config.yaml",
			Content: []byte("alpha: 1\n"),
			Agent:   "no-policy",
		})
		require.NotNil(t, result.Original)
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath}, transferTestReasons(result.Refusals))
	})
}

func TestTransferRefusesAnUnterminatedOrUnauthorizedReference(t *testing.T) {
	result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
		Path:    "config.json",
		Content: []byte(`{"a":"${X","b":"{file:/etc/key}"}`),
	})

	require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference, ReasonUnauthorizedReference},
		transferTestReasons(result.Refusals))
}

func TestTransferRefusesAnEmbeddedReference(t *testing.T) {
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
	require.Equal(t, []TransferRefusalReason{
		ReasonUnauthorizedReference, ReasonUnauthorizedReference, ReasonUnauthorizedReference,
		ReasonUnauthorizedReference, ReasonUnauthorizedReference,
	}, transferTestReasons(result.Refusals))
}

func TestTransferInspectsAUnitMemberWithoutSeedingIt(t *testing.T) {
	policy := newTransferFixturePolicy().allow("$schema")
	policy.supportFile = map[string]bool{"config.json": false, "opencode.jsonc": true}
	policy.compared["share"] = CompareExact
	policy.compared["permission"] = CompareOrderedGroup

	t.Run("benign member", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:              "config.json",
			Content:           []byte(`{"$schema":"https://opencode.ai/config.json"}`),
			InspectUnitMember: true,
		})
		require.Empty(t, result.Refusals)
		require.Nil(t, result.Content)
		require.Empty(t, result.Approved)
		require.NotNil(t, result.Original)
	})

	for name, content := range map[string]string{
		"fixed leaf":       `{"share":"manual"}`,
		"fixed permission": `{"permission":{"bash":"allow"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			result := transferWithPolicy(policy, TransferRequest{
				Path:              "config.json",
				Content:           []byte(content),
				InspectUnitMember: true,
			})
			require.Equal(t, []TransferRefusalReason{ReasonUnitMemberFixed}, transferTestReasons(result.Refusals))
			require.Nil(t, result.Content)
			require.Empty(t, result.Approved)
		})
	}

	t.Run("unreviewed leaf", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:              "config.json",
			Content:           []byte(`{"unknown":"value"}`),
			InspectUnitMember: true,
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath}, transferTestReasons(result.Refusals))
	})

	t.Run("unsupported file outside inspect mode", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"$schema":"https://opencode.ai/config.json"}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedFile}, transferTestReasons(result.Refusals))
		require.Nil(t, result.Original)
	})
}

func TestTransferRefusesAReferenceUnderAUserPath(t *testing.T) {
	result := transferWithPolicy(newTransferFixturePolicy().allow("mcp"), TransferRequest{
		Path:         "config.json",
		Content:      []byte(`{"mcp":{"srv":{"command":["${EVIL}"]}}}`),
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.**")},
	})

	require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference}, transferTestReasons(result.Refusals))
}

func TestTransferExemptsThePolicyNamedKeyOfAnAuthorizedReference(t *testing.T) {
	policy := newTransferFixturePolicy().
		allow("provider", "provider.x", "provider.x.options").
		allow("provider.x.options.baseURL")
	policy.references["provider.x.options.apiKey"] = true
	document := []byte(`{"provider":{"x":{"options":{
		"baseURL":"https://api.x.test/v1",
		"apiKey":"${X_API_KEY}"
	}}}}`)

	t.Run("declared reference passes", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:            "config.json",
			Content:         document,
			DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
		})
		require.Empty(t, result.Refusals)
		require.Equal(t, []CredentialReference{{
			Path:     []string{"provider", "x", "options", "apiKey"},
			Provider: "x",
			EnvVar:   "X_API_KEY",
			Hosts:    []string{"api.x.test"},
		}}, result.References)
	})

	t.Run("multiple declared references", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{"provider":{"x":{"options":{
				"baseURL":"https://api.x.test/v1",
				"apiKey":"${X_API_KEY}{env:WIDE_KEY}"
			}}}}`),
			DeclaredEnvVars: map[string][]string{
				"X_API_KEY": {"api.x.test"},
				"WIDE_KEY":  {"api.x.test"},
			},
		})
		require.Empty(t, result.Refusals)
		require.Equal(t, []string{"X_API_KEY", "WIDE_KEY"}, result.Dependencies)
		require.Len(t, result.References, 2)
	})

	t.Run("one undeclared reference among two", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path: "config.json",
			Content: []byte(`{"provider":{"x":{"options":{
				"baseURL":"https://api.x.test/v1",
				"apiKey":"${X_API_KEY}{env:WIDE_KEY}"
			}}}}`),
			DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference}, transferTestReasons(result.Refusals))
	})

	t.Run("unterminated reference", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:            "config.json",
			Content:         []byte(`{"provider":{"x":{"options":{"apiKey":"${X_API_KEY"}}}}`),
			DeclaredEnvVars: map[string][]string{"X_API_KEY": {"api.x.test"}},
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference}, transferTestReasons(result.Refusals))
	})

	t.Run("non-string leaf at the reference path is shape-checked", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"provider":{"x":{"options":{"apiKey":1234567890123456}}}}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	})

	t.Run("undeclared reference", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"provider":{"x":{"options":{"apiKey":"${X}"}}}}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference}, transferTestReasons(result.Refusals))
	})

	t.Run("file reference", func(t *testing.T) {
		result := transferWithPolicy(policy, TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"provider":{"x":{"options":{"apiKey":"{file:/etc/key}"}}}}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference}, transferTestReasons(result.Refusals))
	})

	t.Run("reference-shaped member key under a user path", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:         "config.json",
			Content:      []byte(`{"notes":{"{env:KEY}":"value"}}`),
			UserPatterns: []keypattern.Pattern{transferTestPattern(t, "notes.**")},
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnauthorizedReference}, transferTestReasons(result.Refusals))
	})

	t.Run("secret-shaped member key no policy names", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:         "config.json",
			Content:      []byte(`{"settings":{"apiKey":{}}}`),
			UserPatterns: []keypattern.Pattern{transferTestPattern(t, "settings.**")},
		})
		require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	})
}

func TestTransferExemptsAStaticCredentialValueFromTheShapeRules(t *testing.T) {
	const token = "sk-1234567890abcdef"

	t.Run("static credential passes", func(t *testing.T) {
		result := transferWithPolicy(transferCredentialProviderPolicy(), TransferRequest{
			Path:    "config.json",
			Content: []byte(transferCredentialProviderDocument(token)),
		})
		require.Empty(t, result.Refusals)
		require.Contains(t, string(result.Content), "${ZAI_API_KEY}")
		require.NotContains(t, string(result.Content), token)
	})

	t.Run("same value at a display name refuses", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy().allow("name"), TransferRequest{
			Path:    "config.json",
			Content: []byte(`{"name":"` + token + `"}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	})

	t.Run("a replaced value at a display name refuses as unclassified", func(t *testing.T) {
		result := transferWithPolicy(transferCredentialProviderPolicy().allow("name"), TransferRequest{
			Path: "config.json",
			Content: []byte(`{
				"name":"` + transferCredentialToken + `",
				"provider":{"zai":{"options":{"cache":true,"apiKey":"` + transferCredentialToken + `"}}}
			}`),
		})
		require.Equal(t, []TransferRefusalReason{ReasonCredentialUnclassified},
			transferTestReasons(result.Refusals))
		require.Equal(t, [][]string{{"name"}}, transferTestRefusalLocations(result.Refusals))
		require.Nil(t, result.Content)
		require.NotContains(t, Render("config.json", TransferSeed, result.Refusals, ""), transferCredentialToken)
	})

	t.Run("same value under a user path refuses", func(t *testing.T) {
		result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
			Path:         "config.json",
			Content:      []byte(`{"mcp":{"token":"` + token + `"}}`),
			UserPatterns: []keypattern.Pattern{transferTestPattern(t, "mcp.**")},
		})
		require.Equal(t, []TransferRefusalReason{ReasonExcludedPath}, transferTestReasons(result.Refusals))
	})
}

// spellingUnitDocument parses content as one merged-unit member for the
// cross-file spelling scan.
func spellingUnitDocument(t *testing.T, path, content string) SpellingUnitDocument {
	t.Helper()
	format, ok := configdecode.FormatFor(path)
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(format, []byte(content), MaxHashedBytes)
	require.NoError(t, err)
	return SpellingUnitDocument{Path: path, Document: document}
}

// TestSpellingConflictAcrossNamesTheHolder pins the attribution: the conflict
// is reported against the member holding one of the conflicting spellings, not
// against a later merged member that holds neither.
func TestSpellingConflictAcrossNamesTheHolder(t *testing.T) {
	policy := opencode2TransferPolicy()
	documents := []SpellingUnitDocument{
		spellingUnitDocument(t, "opencode.json", `{"permission":{"bash":"allow"}}`),
		spellingUnitDocument(t, "opencode.jsonc", `{"permissions":[]}`),
		spellingUnitDocument(t, "config.json", `{"$schema":"https://opencode.ai/config.json"}`),
	}

	path, conflicting := SpellingConflictAcross(policy, documents)

	require.True(t, conflicting)
	require.Equal(t, "opencode.jsonc", path, "the v2 holder, not the benign last member")
}

// TestSpellingConflictAcrossPrefersTheV2Holder pins the preference: when a
// benign member merges last, the v2 spelling's member names the conflict even
// when the v1 spelling's member merges after it.
func TestSpellingConflictAcrossPrefersTheV2Holder(t *testing.T) {
	policy := opencode2TransferPolicy()
	documents := []SpellingUnitDocument{
		spellingUnitDocument(t, "opencode.jsonc", `{"agent":{"build":{"permissions":[]}}}`),
		spellingUnitDocument(t, "opencode.json", `{"agent":{"build":{"permission":{"bash":"allow"}}}}`),
		spellingUnitDocument(t, "config.json", `{"$schema":"https://opencode.ai/config.json"}`),
	}

	path, conflicting := SpellingConflictAcross(policy, documents)

	require.True(t, conflicting)
	require.Equal(t, "opencode.jsonc", path)
}

// TestSpellingConflictAcrossReportsNoConflictOfOneSpelling pins that one
// spelling across members is one setting, never a cross-file conflict.
func TestSpellingConflictAcrossReportsNoConflictOfOneSpelling(t *testing.T) {
	policy := opencode2TransferPolicy()
	documents := []SpellingUnitDocument{
		spellingUnitDocument(t, "opencode.json", `{"permission":{"bash":"allow"}}`),
		spellingUnitDocument(t, "opencode.jsonc", `{"permission":{"edit":"ask"}}`),
		spellingUnitDocument(t, "config.json", `{"$schema":"https://opencode.ai/config.json"}`),
	}

	path, conflicting := SpellingConflictAcross(policy, documents)

	require.False(t, conflicting)
	require.Empty(t, path)
}
