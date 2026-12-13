package readback

import (
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// writeBackDocument parses a JSON fixture document; an empty string is the nil
// document a verified-empty baseline carries.
func writeBackDocument(t *testing.T, content string) *configdecode.TransferDocument {
	t.Helper()
	if content == "" {
		return nil
	}
	return mustParseTransfer(t, []byte(content))
}

func writeBackRefusalPaths(refusals []TransferRefusal) [][]string {
	paths := make([][]string, 0, len(refusals))
	for _, refusal := range refusals {
		paths = append(paths, refusal.Path)
	}
	return paths
}

// writeBackPolicy is a fixture policy marking a permission group and a few
// exact values, so the comparison exercises G4 without a full harness table.
func writeBackPolicy(compared map[string]CompareMode, allowedPaths ...string) *transferFixturePolicy {
	policy := newTransferFixturePolicy()
	maps.Copy(policy.compared, compared)
	policy.allow(allowedPaths...)
	return policy
}

func TestWriteBackRefusesAChangedPermissionGroup(t *testing.T) {
	policy := writeBackPolicy(map[string]CompareMode{"permissions": CompareOrderedGroup}, "permissions")
	baseline := writeBackDocument(t, `{"permissions":[{"action":"read","resource":"*","effect":"allow"}]}`)

	cases := map[string]string{
		"added rule": `{"permissions":[{"action":"read","resource":"*","effect":"allow"},` +
			`{"action":"write","resource":"*","effect":"allow"}]}`,
		"removed rule": `{"permissions":[]}`,
		"reordered rules": `{"permissions":[{"action":"write","resource":"*","effect":"allow"},` +
			`{"action":"read","resource":"*","effect":"allow"}]}`,
	}
	for name, proposedContent := range cases {
		t.Run(name, func(t *testing.T) {
			proposed := writeBackDocument(t, proposedContent)

			refusals, consents := CompareManagedEffect(
				baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

			require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
			require.Equal(t, [][]string{{"permissions"}}, transferTestRefusalLocations(refusals))
			require.Empty(t, consents)
		})
	}
}

func TestWriteBackAcceptsAnIdenticalGroup(t *testing.T) {
	policy := writeBackPolicy(map[string]CompareMode{"permissions": CompareOrderedGroup}, "permissions")
	document := `{"permissions":[{"action":"read","resource":"*","effect":"allow"}]}`

	refusals, consents := CompareManagedEffect(
		writeBackDocument(t, document), writeBackDocument(t, document), writeBackDocument(t, document),
		state.LearnBaselinePresent, nil, nil, policy, nil)

	require.Empty(t, refusals)
	require.Empty(t, consents)
}

func TestWriteBackAcceptsAnUnchangedEffectiveGroupFromAHigherLayer(t *testing.T) {
	policy := writeBackPolicy(map[string]CompareMode{"permissions": CompareOrderedGroup}, "permissions")
	baseline := writeBackDocument(t, `{"permissions":[{"action":"read","resource":"*","effect":"allow"}]}`)
	candidate := writeBackDocument(t, `{"permissions":[{"action":"read","resource":"src","effect":"deny"}]}`)
	proposed := writeBackDocument(t, `{"permissions":[{"action":"read","resource":"*","effect":"allow"}]}`)

	refusals, consents := CompareManagedEffect(
		baseline, candidate, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

	require.Empty(t, refusals)
	require.Empty(t, consents)
}

func TestWriteBackDetectsAMergeOrderChange(t *testing.T) {
	policy := writeBackPolicy(map[string]CompareMode{"permissions": CompareOrderedGroup}, "permissions")
	baseline := writeBackDocument(t, `{"permissions":[`+
		`{"action":"read","resource":"*","effect":"allow"},`+
		`{"action":"write","resource":"*","effect":"allow"}]}`)
	candidate := writeBackDocument(t, `{"permissions":[`+
		`{"action":"read","resource":"*","effect":"allow"},`+
		`{"action":"write","resource":"*","effect":"allow"}]}`)
	proposed := writeBackDocument(t, `{"permissions":[`+
		`{"action":"write","resource":"*","effect":"allow"},`+
		`{"action":"read","resource":"*","effect":"allow"}]}`)

	refusals, consents := CompareManagedEffect(
		baseline, candidate, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

	require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
	require.Equal(t, [][]string{{"permissions"}}, transferTestRefusalLocations(refusals))
	require.Empty(t, consents)
}

func TestWriteBackRefusesAChangedBaseURLOrMCPEntry(t *testing.T) {
	t.Run("baseURL", func(t *testing.T) {
		policy := writeBackPolicy(
			map[string]CompareMode{"provider.acme.options.baseURL": CompareExact},
			"provider", "provider.acme", "provider.acme.options", "provider.acme.options.baseURL")
		baseline := writeBackDocument(t, `{"provider":{"acme":{"options":{"baseURL":"https://a.example/v1"}}}}`)
		proposed := writeBackDocument(t, `{"provider":{"acme":{"options":{"baseURL":"https://b.example/v1"}}}}`)

		refusals, consents := CompareManagedEffect(
			baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
		require.Equal(t, [][]string{{"provider", "acme", "options", "baseURL"}},
			transferTestRefusalLocations(refusals))
		require.Empty(t, consents)
	})

	t.Run("MCP entry", func(t *testing.T) {
		policy := writeBackPolicy(map[string]CompareMode{"mcp.server": CompareExact}, "mcp", "mcp.server")
		baseline := writeBackDocument(t, `{"mcp":{"server":{"command":"old","enabled":true}}}`)
		proposed := writeBackDocument(t, `{"mcp":{"server":{"command":"new","enabled":true}}}`)

		refusals, consents := CompareManagedEffect(
			baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
		require.Equal(t, [][]string{{"mcp", "server"}}, transferTestRefusalLocations(refusals))
		require.Empty(t, consents)
	})
}

// TestWriteBackLocationRendersCandidateSegmentsAsKeys pins the write-back
// renderer's rule: only a policy-named static segment, or a generated array
// index, renders literally, and a literal segment is sanitized.
func TestWriteBackLocationRendersCandidateSegmentsAsKeys(t *testing.T) {
	t.Run("dynamic provider id", func(t *testing.T) {
		document := writeBackDocument(t,
			`{"provider":{"sk-ant-api03-SECRET":{"options":{"apiKey":"x"}}}}`)
		renderer := writeBackRenderer{
			policy:    opencode2TransferPolicy(),
			documents: []*configdecode.TransferDocument{document},
		}

		location := renderer.location([]string{"provider", "sk-ant-api03-SECRET", "options", "apiKey"})
		require.Equal(t, []string{"provider", "<key 1>", "options", "apiKey"}, location)
		require.NotContains(t, strings.Join(location, "."), "sk-ant-api03-SECRET")
	})

	t.Run("control byte in a static segment", func(t *testing.T) {
		key := "bad\x1b]0;owned\x07"
		document := writeBackDocument(t, `{"bad\u001b]0;owned\u0007":{}}`)
		renderer := writeBackRenderer{
			policy:    newTransferFixturePolicy().allow(key),
			documents: []*configdecode.TransferDocument{document},
		}

		location := renderer.location([]string{key})
		require.Equal(t, []string{"bad\uFFFD]0;owned\uFFFD"}, location)
		require.NotContains(t, location[0], "\x1b")
		require.NotContains(t, location[0], "\x07")
	})
}

func TestWriteBackHoldsAUserApprovedPathAtItsManagedValue(t *testing.T) {
	policy := newTransferFixturePolicy()
	pattern := transferTestPattern(t, "agent.build.prompt")
	baseline := writeBackDocument(t, `{"agent":{"build":{"prompt":"managed"}}}`)
	proposed := writeBackDocument(t, `{"agent":{"build":{"prompt":"widened"}}}`)

	refusals, consents := CompareManagedEffect(
		baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy,
		[]keypattern.Pattern{pattern})

	require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
	require.Equal(t, [][]string{{"agent", "build", "prompt"}}, writeBackRefusalPaths(refusals))
	require.Equal(t, [][]string{{"<key 1>", "<key 2>", "<key 3>"}},
		transferTestRefusalLocations(refusals))
	require.Empty(t, consents)
}

func TestWriteBackRefusesARemovedUserApprovedPath(t *testing.T) {
	policy := newTransferFixturePolicy()
	pattern := transferTestPattern(t, "agent.build.prompt")
	baseline := writeBackDocument(t, `{"agent":{"build":{"prompt":"managed"}}}`)

	refusals, consents := CompareManagedEffect(
		baseline, writeBackDocument(t, `{}`), writeBackDocument(t, `{}`),
		state.LearnBaselinePresent, nil, nil, policy, []keypattern.Pattern{pattern})

	require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
	require.Equal(t, [][]string{{"agent", "build", "prompt"}}, writeBackRefusalPaths(refusals))
	require.Empty(t, consents)
}

func TestWriteBackRefusesALiteralWhereTheBaselineHoldsAReference(t *testing.T) {
	policy := newTransferFixturePolicy()
	policy.static["provider.acme.options.apiKey"] = true
	baseline := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${X_API_KEY}"}}}}`)
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"sk-live-literal"}}}}`)
	proposed := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${ACME_API_KEY}"}}}}`)
	credentials := []Credential{{
		Kind:     CredentialStatic,
		Provider: "acme",
		EnvVar:   "ACME_API_KEY",
		Hosts:    []string{"api.acme.example"},
		Value:    "sk-live-literal",
		Path:     []string{"provider", "acme", "options", "apiKey"},
	}}

	refusals, consents := CompareManagedEffect(
		baseline, candidate, proposed, state.LearnBaselinePresent, credentials, nil, policy, nil)

	require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
	require.Empty(t, consents)
}

func TestWriteBackReportsANewProviderAsAConsent(t *testing.T) {
	providerPath := []string{"provider", "acme", "options", "apiKey"}

	t.Run("candidate baseURL", func(t *testing.T) {
		policy := newTransferFixturePolicy()
		policy.static["provider.acme.options.apiKey"] = true
		candidate := writeBackDocument(t,
			`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"sk-live-literal"}}}}`)
		credentials := []Credential{{
			Kind:     CredentialStatic,
			Provider: "acme",
			EnvVar:   "ACME_API_KEY",
			Hosts:    []string{"api.acme.example"},
			Value:    "sk-live-literal",
			Path:     providerPath,
		}}

		refusals, consents := CompareManagedEffect(
			writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
			credentials, nil, policy, nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "acme", Host: "api.acme.example", EnvVar: ""},
			{Kind: ConsentAPIKey, Provider: "acme", Host: "api.acme.example", EnvVar: "ACME_API_KEY"},
		}, consents)
	})

	t.Run("snapshot api host", func(t *testing.T) {
		policy := newTransferFixturePolicy()
		policy.static["provider.abacus.options.apiKey"] = true
		candidate := writeBackDocument(t,
			`{"provider":{"abacus":{"options":{"apiKey":"sk-live-literal"}}}}`)
		credentials := []Credential{{
			Kind:     CredentialStatic,
			Provider: "abacus",
			EnvVar:   "ABACUS_API_KEY",
			Hosts:    []string{"routellm.abacus.ai"},
			Value:    "sk-live-literal",
			Path:     []string{"provider", "abacus", "options", "apiKey"},
		}}

		refusals, consents := CompareManagedEffect(
			writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
			credentials, nil, policy, nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "abacus", Host: "routellm.abacus.ai", EnvVar: ""},
			{Kind: ConsentAPIKey, Provider: "abacus", Host: "routellm.abacus.ai", EnvVar: "ABACUS_API_KEY"},
		}, consents)
	})

	t.Run("candidate baseURL overrides the snapshot api host", func(t *testing.T) {
		policy := newTransferFixturePolicy()
		policy.static["provider.abacus.options.apiKey"] = true
		candidate := writeBackDocument(t,
			`{"provider":{"abacus":{"options":{"baseURL":"https://proxy.example/v1","apiKey":"sk-live-literal"}}}}`)
		credentials := []Credential{{
			Kind:     CredentialStatic,
			Provider: "abacus",
			EnvVar:   "ABACUS_API_KEY",
			Hosts:    []string{"proxy.example"},
			Value:    "sk-live-literal",
			Path:     []string{"provider", "abacus", "options", "apiKey"},
		}}

		refusals, consents := CompareManagedEffect(
			writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
			credentials, nil, policy, nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "abacus", Host: "proxy.example", EnvVar: ""},
			{Kind: ConsentAPIKey, Provider: "abacus", Host: "proxy.example", EnvVar: "ABACUS_API_KEY"},
		}, consents)
	})
}

func TestWriteBackConsentsAModelTargetingANewProvider(t *testing.T) {
	cases := map[string]struct {
		content string
		host    string
	}{
		"model":       {content: `{"model":"abacus/gpt-x"}`, host: "routellm.abacus.ai"},
		"small model": {content: `{"small_model":"abacus/gpt-x"}`, host: "routellm.abacus.ai"},
		"baseURL override": {
			content: `{"model":"abacus/gpt-x","provider":{"abacus":{"options":{"baseURL":"https://proxy.example/v1"}}}}`,
			host:    "proxy.example",
		},
		"keyless provider entry alongside the model": {
			content: `{"model":"abacus/gpt-x","provider":{"abacus":{}}}`,
			host:    "routellm.abacus.ai",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			document := writeBackDocument(t, testCase.content)

			refusals, consents := CompareManagedEffect(
				nil, document, document, state.LearnBaselineEmpty, nil, nil,
				newTransferFixturePolicy(), nil)

			require.Empty(t, refusals)
			require.Equal(t, []Consent{
				{Kind: ConsentProvider, Provider: "abacus", Host: testCase.host, EnvVar: ""},
			}, consents)
		})
	}
}

func TestWriteBackDoesNotConsentAModelWithinTheBaseline(t *testing.T) {
	baseline := writeBackDocument(t,
		`{"provider":{"abacus":{"options":{"baseURL":"https://routellm.abacus.ai/v1"}}},"model":"abacus/gpt-x"}`)

	t.Run("model of a baseline provider", func(t *testing.T) {
		candidate := writeBackDocument(t,
			`{"provider":{"abacus":{"options":{"baseURL":"https://routellm.abacus.ai/v1"}}},"model":"abacus/gpt-x"}`)

		refusals, consents := CompareManagedEffect(
			baseline, candidate, candidate, state.LearnBaselinePresent, nil, nil,
			newTransferFixturePolicy(), nil)

		require.Empty(t, refusals)
		require.Empty(t, consents)
	})

	for name, content := range map[string]string{
		"websearch disabled": `{"websearch":{"provider":false}}`,
		"websearch random":   `{"websearch":{"provider":"random"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			candidate := writeBackDocument(t, content)

			refusals, consents := CompareManagedEffect(
				writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
				nil, nil, newTransferFixturePolicy(), nil)

			require.Empty(t, refusals)
			require.Empty(t, consents)
		})
	}
}

func TestWriteBackReportsANewAuthorizedReferenceAsAConsent(t *testing.T) {
	policy := newTransferFixturePolicy()
	policy.references["provider.acme.options.apiKey"] = true
	baseline := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}}}`)
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${X_API_KEY}"}}}}`)
	references := []CredentialReference{{
		Path:     []string{"provider", "acme", "options", "apiKey"},
		Provider: "acme",
		EnvVar:   "X_API_KEY",
		Hosts:    []string{"api.acme.example"},
	}}

	refusals, consents := CompareManagedEffect(
		baseline, candidate, candidate, state.LearnBaselinePresent, nil, references, policy, nil)

	require.Empty(t, refusals)
	require.Equal(t, []Consent{
		{Kind: ConsentAPIKey, Provider: "acme", Host: "api.acme.example", EnvVar: "X_API_KEY"},
	}, consents)
}

func TestWriteBackRefusesAReferenceWhoseScopeMissesTheMergedEndpoint(t *testing.T) {
	baseline := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}}}`)
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://a.example/v1","apiKey":"${X_API_KEY}"}}}}`)
	proposed := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://b.example/v1","apiKey":"${X_API_KEY}"}}}}`)

	t.Run("reference", func(t *testing.T) {
		policy := newTransferFixturePolicy()
		policy.references["provider.acme.options.apiKey"] = true
		references := []CredentialReference{{
			Path:     []string{"provider", "acme", "options", "apiKey"},
			Provider: "acme",
			EnvVar:   "X_API_KEY",
			Hosts:    []string{"a.example"},
		}}

		refusals, consents := CompareManagedEffect(
			baseline, candidate, proposed, state.LearnBaselinePresent, nil, references, policy, nil)

		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
		require.Empty(t, consents)
	})

	t.Run("literal", func(t *testing.T) {
		policy := newTransferFixturePolicy()
		policy.static["provider.acme.options.apiKey"] = true
		literalCandidate := writeBackDocument(t,
			`{"provider":{"acme":{"options":{"baseURL":"https://a.example/v1","apiKey":"sk-live-literal"}}}}`)
		credentials := []Credential{{
			Kind:     CredentialStatic,
			Provider: "acme",
			EnvVar:   "ACME_API_KEY",
			Hosts:    []string{"a.example"},
			Value:    "sk-live-literal",
			Path:     []string{"provider", "acme", "options", "apiKey"},
		}}

		refusals, consents := CompareManagedEffect(
			baseline, literalCandidate, proposed, state.LearnBaselinePresent, credentials, nil, policy, nil)

		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
		require.Empty(t, consents)
	})
}

func TestWriteBackFirstBaselineAdditionNeedsConsent(t *testing.T) {
	policy := newTransferFixturePolicy()
	policy.static["provider.acme.options.apiKey"] = true
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"sk-live-literal"}}},`+
			`"model":"acme/gpt-x"}`)
	credentials := []Credential{{
		Kind:     CredentialStatic,
		Provider: "acme",
		EnvVar:   "ACME_API_KEY",
		Hosts:    []string{"api.acme.example"},
		Value:    "sk-live-literal",
		Path:     []string{"provider", "acme", "options", "apiKey"},
	}}

	refusals, consents := CompareManagedEffect(
		nil, candidate, candidate, state.LearnBaselineEmpty, credentials, nil, policy, nil)

	require.Empty(t, refusals)
	require.Equal(t, []Consent{
		{Kind: ConsentProvider, Provider: "acme", Host: "api.acme.example", EnvVar: ""},
		{Kind: ConsentAPIKey, Provider: "acme", Host: "api.acme.example", EnvVar: "ACME_API_KEY"},
	}, consents)
}

func TestWriteBackComparesAgainstADropInOnlyBaseline(t *testing.T) {
	policy := writeBackPolicy(map[string]CompareMode{"shell": CompareExact}, "shell")
	dropIn := []byte(`{"shell":"bash"}`)
	baseline := writeBackDocument(t, string(dropIn))

	propose := func(t *testing.T, candidate []byte) *configdecode.TransferDocument {
		t.Helper()
		merged, _, err := configmerge.BuildLayers("opencode.json", "*.json", []configmerge.SnippetLayer{
			{Dir: "", CandidateName: "opencode.json", Candidate: dropIn},
			{Dir: "", CandidateName: "opencode.json", Candidate: candidate},
		})
		require.NoError(t, err)
		require.True(t, merged.HasSnippets)
		return writeBackDocument(t, string(merged.Content))
	}

	t.Run("unchanged candidate", func(t *testing.T) {
		candidate := []byte(`{"shell":"bash"}`)
		refusals, consents := CompareManagedEffect(
			baseline, writeBackDocument(t, string(candidate)), propose(t, candidate),
			state.LearnBaselinePresent, nil, nil, policy, nil)

		require.Empty(t, refusals)
		require.Empty(t, consents)
	})

	t.Run("changed G4 key", func(t *testing.T) {
		candidate := []byte(`{"shell":"zsh"}`)
		refusals, consents := CompareManagedEffect(
			baseline, writeBackDocument(t, string(candidate)), propose(t, candidate),
			state.LearnBaselinePresent, nil, nil, policy, nil)

		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
		require.Empty(t, consents)
	})
}

func TestWriteBackWithoutAPolicyDoesNotBecomeUnrecordable(t *testing.T) {
	document := writeBackDocument(t, `{"alpha":"ok"}`)

	refusals, consents := CompareManagedEffect(
		writeBackDocument(t, `{"alpha":"ok"}`), document, document,
		state.LearnBaselinePresent, nil, nil, nil, nil)

	require.Empty(t, refusals)
	require.Empty(t, consents)

	refusals, consents = CompareManagedEffect(
		nil, document, document, state.LearnBaselineMissing, nil, nil, nil, nil)

	require.Equal(t, []TransferRefusalReason{ReasonBaselineMissing}, transferTestReasons(refusals))
	require.Empty(t, consents)
}

func TestWriteBackRefusesAMissingBaseline(t *testing.T) {
	document := writeBackDocument(t, `{"provider":{"acme":{"options":{"apiKey":"sk-live-literal"}}}}`)

	refusals, consents := CompareManagedEffect(
		nil, document, document, state.LearnBaselineMissing, nil, nil,
		newTransferFixturePolicy(), nil)

	require.Equal(t, []TransferRefusal{{
		Reason:   ReasonBaselineMissing,
		Location: nil,
		Path:     nil,
	}}, refusals)
	require.Empty(t, consents)
}

func TestWriteBackRefusesAnUnrecordableBaseline(t *testing.T) {
	document := writeBackDocument(t, `{"provider":{"acme":{"options":{"apiKey":"sk-live-literal"}}}}`)

	refusals, consents := CompareManagedEffect(
		nil, document, document, state.LearnBaselineUnrecordable, nil, nil,
		newTransferFixturePolicy(), nil)

	require.Equal(t, []TransferRefusal{{
		Reason:   ReasonBaselineUnrecordable,
		Location: nil,
		Path:     nil,
	}}, refusals)
	require.Empty(t, consents)
}

func TestWriteBackConsentsAMissingKeyAgainstAPresentBaseline(t *testing.T) {
	policy := newTransferFixturePolicy()
	policy.references["provider.acme.options.apiKey"] = true
	baseline := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}}}`)
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"${X_API_KEY}"}}}}`)
	references := []CredentialReference{{
		Path:     []string{"provider", "acme", "options", "apiKey"},
		Provider: "acme",
		EnvVar:   "X_API_KEY",
		Hosts:    []string{"api.acme.example"},
	}}

	refusals, consents := CompareManagedEffect(
		baseline, candidate, candidate, state.LearnBaselinePresent, nil, references, policy, nil)

	require.Empty(t, refusals)
	require.Equal(t, []Consent{
		{Kind: ConsentAPIKey, Provider: "acme", Host: "api.acme.example", EnvVar: "X_API_KEY"},
	}, consents)
}

// TestWriteBackTreatsANewProviderAsConsentUnderTheOpencode2Policy drives the
// real reviewed table: its G4 rows (npm, options.baseURL) compare exact, so an
// absent provider entry must reach D8 consent instead of a writeback-changed
// refusal (Task 0 G4: a new provider follows D8, not the G4 rule).
func TestWriteBackTreatsANewProviderAsConsentUnderTheOpencode2Policy(t *testing.T) {
	policy := opencode2TransferPolicy()
	document := writeBackDocument(t,
		`{"provider":{"openai":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.openai.com/v1"}}}}`)

	t.Run("absent from the baseline", func(t *testing.T) {
		refusals, consents := CompareManagedEffect(
			nil, document, document, state.LearnBaselineEmpty, nil, nil, policy, nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "openai", Host: "api.openai.com", EnvVar: ""},
		}, consents)
	})

	t.Run("already held by the baseline", func(t *testing.T) {
		baseline := writeBackDocument(t,
			`{"provider":{"openai":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.openai.com/v1"}}}}`)

		for name, proposedContent := range map[string]string{
			"changed baseURL": `{"provider":{"openai":{"npm":"@ai-sdk/openai",` +
				`"options":{"baseURL":"https://proxy.example/v1"}}}}`,
			"changed npm": `{"provider":{"openai":{"npm":"@ai-sdk/openai-compatible",` +
				`"options":{"baseURL":"https://api.openai.com/v1"}}}}`,
		} {
			t.Run(name, func(t *testing.T) {
				proposed := writeBackDocument(t, proposedContent)

				refusals, consents := CompareManagedEffect(
					baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

				require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged},
					transferTestReasons(refusals))
				require.Empty(t, consents)
			})
		}
	})

	t.Run("held only by a baseline model target", func(t *testing.T) {
		baseline := writeBackDocument(t, `{"model":"openai/gpt-4.1"}`)
		proposed := writeBackDocument(t,
			`{"provider":{"openai":{"options":{"baseURL":"https://proxy.example/v1"}}}}`)

		refusals, consents := CompareManagedEffect(
			baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

		require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged},
			transferTestReasons(refusals))
		require.Empty(t, consents)
	})
}

func TestWriteBackDropsConsentsWhenTheComparisonRefuses(t *testing.T) {
	policy := writeBackPolicy(map[string]CompareMode{"shell": CompareExact}, "shell")
	baseline := writeBackDocument(t, `{"shell":"bash"}`)
	proposed := writeBackDocument(t, `{"shell":"zsh","provider":{"acme":{"options":{}}}}`)

	refusals, consents := CompareManagedEffect(
		baseline, proposed, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

	require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
	require.Empty(t, consents)
}

func TestWriteBackRefusesAnUnrecognizedBaselineState(t *testing.T) {
	document := writeBackDocument(t, `{"provider":{"acme":{"options":{"apiKey":"sk-live-literal"}}}}`)

	refusals, consents := CompareManagedEffect(
		nil, document, document, state.LearnBaselineState("bogus"), nil, nil,
		newTransferFixturePolicy(), nil)

	require.Equal(t, []TransferRefusal{{
		Reason:   ReasonBaselineMissing,
		Location: nil,
		Path:     nil,
	}}, refusals)
	require.Empty(t, consents)
}

func TestWriteBackConsentsAModelRetargetingANewProvider(t *testing.T) {
	baseline := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}},"model":"acme/gpt-x"}`)
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1"}}},"model":"abacus/gpt-x"}`)

	refusals, consents := CompareManagedEffect(
		baseline, candidate, candidate, state.LearnBaselinePresent, nil, nil,
		newTransferFixturePolicy(), nil)

	require.Empty(t, refusals)
	require.Equal(t, []Consent{
		{Kind: ConsentProvider, Provider: "abacus", Host: "routellm.abacus.ai", EnvVar: ""},
	}, consents)
}

func TestWriteBackConsentsAWebsearchProviderMissingFromTheBaseline(t *testing.T) {
	t.Run("websearch target alone", func(t *testing.T) {
		// No provider entry, so the websearch target alone names the provider.
		// The pinned catalogue publishes no API host for openai, so the consent
		// carries none rather than a host no policy row supplied.
		candidate := writeBackDocument(t, `{"websearch":{"provider":"openai"}}`)

		refusals, consents := CompareManagedEffect(
			writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
			nil, nil, opencode2TransferPolicy(), nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "openai", Host: "", EnvVar: ""},
		}, consents)
	})

	t.Run("catalogue api host", func(t *testing.T) {
		candidate := writeBackDocument(t, `{"websearch":{"provider":"abacus"}}`)

		refusals, consents := CompareManagedEffect(
			writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
			nil, nil, opencode2TransferPolicy(), nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "abacus", Host: "routellm.abacus.ai", EnvVar: ""},
		}, consents)
	})

	t.Run("with a provider entry", func(t *testing.T) {
		candidate := writeBackDocument(t,
			`{"websearch":{"provider":"openai"},`+
				`"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1"}}}}`)

		refusals, consents := CompareManagedEffect(
			writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
			nil, nil, newTransferFixturePolicy(), nil)

		require.Empty(t, refusals)
		require.Equal(t, []Consent{
			{Kind: ConsentProvider, Provider: "openai", Host: "api.openai.com", EnvVar: ""},
		}, consents)
	})
}

func TestWriteBackRefusesAProviderTheBaselineHoldsAndNeitherDocumentKeeps(t *testing.T) {
	// The union walk reaches a baseline-only path, so dropping the provider
	// entry refuses instead of reading as nothing to compare.
	baseline := writeBackDocument(t, `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1"}}}}`)

	refusals, consents := CompareManagedEffect(
		baseline, writeBackDocument(t, `{}`), writeBackDocument(t, `{}`),
		state.LearnBaselinePresent, nil, nil, opencode2TransferPolicy(), nil)

	require.Equal(t, []TransferRefusalReason{ReasonWriteBackChanged}, transferTestReasons(refusals))
	require.Equal(t, [][]string{{"provider", "openai", "options", "baseURL"}}, writeBackRefusalPaths(refusals))
	require.Empty(t, consents)
}

func TestWriteBackDerivesAnEnvVarForABindingWithoutOne(t *testing.T) {
	policy := newTransferFixturePolicy()
	policy.static["provider.acme.options.apiKey"] = true
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"baseURL":"https://api.acme.example/v1","apiKey":"sk-live-literal"}}}}`)
	credentials := []Credential{{
		Kind:     CredentialStatic,
		Provider: "acme",
		EnvVar:   "",
		Hosts:    []string{"api.acme.example"},
		Value:    "sk-live-literal",
		Path:     []string{"provider", "acme", "options", "apiKey"},
	}}

	refusals, consents := CompareManagedEffect(
		writeBackDocument(t, `{}`), candidate, candidate, state.LearnBaselineEmpty,
		credentials, nil, policy, nil)

	require.Empty(t, refusals)
	require.Equal(t, []Consent{
		{Kind: ConsentProvider, Provider: "acme", Host: "api.acme.example", EnvVar: ""},
		{Kind: ConsentAPIKey, Provider: "acme", Host: "api.acme.example", EnvVar: "ACME_API_KEY"},
	}, consents)
}

func TestWriteBackIgnoresAHigherLayerCredentialSwap(t *testing.T) {
	// Only the candidate's original document is agent-controlled; the proposed
	// effect also carries the launcher's own higher layer. A reference the
	// candidate did not change is not a write-back change, so a swap the merged
	// effect resolves at a higher layer must not refuse.
	policy := newTransferFixturePolicy()
	policy.static["provider.acme.options.apiKey"] = true
	baseline := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"apiKey":"${X_API_KEY}"}}}}`)
	candidate := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"apiKey":"${X_API_KEY}"}}}}`)
	proposed := writeBackDocument(t,
		`{"provider":{"acme":{"options":{"apiKey":"${Y_API_KEY}"}}}}`)

	refusals, consents := CompareManagedEffect(
		baseline, candidate, proposed, state.LearnBaselinePresent, nil, nil, policy, nil)

	require.Empty(t, refusals)
	require.Empty(t, consents)
}
