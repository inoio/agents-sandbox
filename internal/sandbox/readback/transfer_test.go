package readback

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// fixtureAgent is the harness name the fixture policy reports.
const fixtureAgent = "fixture-agent"

// fixtureProviderHost is the host a fixture provider's credential is scoped to.
const fixtureProviderHost = "api.x.example"

// fixturePolicy is a small reviewed policy over a fixed vocabulary:
//
//   - name: a display name (Allow).
//   - level: allow/ask/deny (Allow), anything else value-outside-domain.
//   - secret: excluded-path.
//   - provider.<id>: a dynamic provider entry (Allow), with name (Allow) and
//     options.apiKey: a literal is a StaticCredential, a reference is an
//     AuthorizedReference only when declared for fixtureProviderHost.
//   - every other path is Unreviewed.
type fixturePolicy struct{}

func (fixturePolicy) Name() string                { return fixtureAgent }
func (fixturePolicy) HarnessVersion() string      { return "v1.0.0" }
func (fixturePolicy) FileSupported(p string) bool { return strings.HasSuffix(p, "fixture.json") }
func (fixturePolicy) UnitMember(p string) bool    { return strings.HasSuffix(p, "fixture.json") }
func (fixturePolicy) SpellingPairs() [][2]string  { return nil }
func (fixturePolicy) Compare([]string) CompareMode {
	return CompareNone
}

func (fixturePolicy) Consent([]string, *configdecode.TransferValue, *PolicyContext) (Consent, bool) {
	return Consent{}, false
}

func (fixturePolicy) StaticSegment(path []string) bool {
	switch len(path) {
	case 1:
		return slices.Contains([]string{"name", "level", "secret", "provider"}, path[0])
	case 2:
		return false // a provider id
	case 3:
		return path[0] == "provider" && slices.Contains([]string{"name", "options"}, path[2])
	case 4:
		return path[0] == "provider" && path[2] == "options" && path[3] == "apiKey"
	}
	return false
}

func (p fixturePolicy) DecidesContainer(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return p.Decides(path, node, ctx)
}

func (fixturePolicy) Decides(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	allow := Decision{Disposition: Allow}
	unreviewed := Decision{Disposition: Unreviewed, Reason: ReasonUnsupportedPath}
	switch {
	case slices.Equal(path, []string{"name"}):
		return allow
	case slices.Equal(path, []string{"level"}):
		if slices.Contains([]string{"allow", "ask", "deny"}, node.Scalar) {
			return allow
		}
		return Decision{Disposition: Refuse, Reason: ReasonValueOutsideDomain}
	case slices.Equal(path, []string{"secret"}):
		return Decision{Disposition: Refuse, Reason: ReasonExcludedPath}
	case len(path) == 1 && path[0] == "provider", len(path) == 2 && path[0] == "provider":
		return allow
	case len(path) == 3 && path[0] == "provider" && (path[2] == "name" || path[2] == "options"):
		return allow
	case len(path) == 4 && path[0] == "provider" && path[2] == "options" && path[3] == "apiKey":
		return fixtureAPIKeyDecision(node, ctx)
	}
	return unreviewed
}

// fixtureAPIKeyDecision classifies an apiKey value: a literal string is a
// static credential; a ${NAME} reference is authorized only when NAME is
// declared for the provider host.
func fixtureAPIKeyDecision(node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString {
		return Decision{Disposition: Refuse, Reason: ReasonExcludedPath}
	}
	if !holdsReference(node.Scalar) {
		return Decision{Disposition: StaticCredential}
	}
	name, ok := strings.CutPrefix(node.Scalar, "${")
	name, closed := strings.CutSuffix(name, "}")
	if ok && closed && slices.Contains(ctx.DeclaredEnvVars[name], fixtureProviderHost) {
		return Decision{Disposition: AuthorizedReference}
	}
	return Decision{Disposition: Refuse, Reason: ReasonUnauthorizedReference}
}

func patterns(t *testing.T, raw ...string) []keypattern.Pattern {
	t.Helper()
	compiled := make([]keypattern.Pattern, 0, len(raw))
	for _, entry := range raw {
		pattern, err := keypattern.Compile(entry)
		require.NoError(t, err)
		compiled = append(compiled, pattern)
	}
	return compiled
}

// seedFixture transfers content through the fixture policy.
func seedFixture(t *testing.T, content string, userPatterns ...string) TransferResult {
	t.Helper()
	return transferWith(fixturePolicy{}, true, TransferRequest{
		Path: ".config/fixture/fixture.json", Content: []byte(content), Agent: fixtureAgent,
		Direction: TransferSeed, UserPatterns: patterns(t, userPatterns...),
		DeclaredEnvVars: map[string][]string{"X_API_KEY": {fixtureProviderHost}},
	})
}

// seedUnsupported transfers content for a harness with no policy.
func seedUnsupported(t *testing.T, content string, userPatterns ...string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: ".config/other/settings.json", Content: []byte(content), Agent: "no-policy-agent",
		Direction: TransferSeed, UserPatterns: patterns(t, userPatterns...),
	})
}

func reasons(refusals []TransferRefusal) []TransferReason {
	found := make([]TransferReason, 0, len(refusals))
	for _, refusal := range refusals {
		found = append(found, refusal.Reason)
	}
	return found
}

func locations(refusals []TransferRefusal) []string {
	found := make([]string, 0, len(refusals))
	for _, refusal := range refusals {
		found = append(found, strings.Join(refusal.Location, "."))
	}
	return found
}

func TestTransferRunsTierOnlyForAHarnessWithoutAPolicy(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"theme":"dark","editor":"vim"}`, "theme")

	require.False(t, result.Automatic)
	require.Equal(t, [][]string{{"theme"}}, result.Approved)
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(result.Refusals))
	require.Empty(t, result.Content)
}

func TestTransferWithoutAPolicyAndNoPatternsRefusesEverything(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"theme":"dark","editor":"vim"}`)

	require.Equal(t, []TransferReason{ReasonUnsupportedPath, ReasonUnsupportedPath}, reasons(result.Refusals))
	require.Empty(t, result.Content)
	require.Empty(t, result.Approved)
}

func TestTransferEncodesADocumentTheTierFullyAuthorizes(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"theme":"dark", /* c */ "editor":"vim"}`, "theme", "editor")

	require.Empty(t, result.Refusals)
	require.JSONEq(t, `{"theme":"dark","editor":"vim"}`, string(result.Content))
	require.NotNil(t, result.Installed)
	installed, err := configdecode.Encode(result.Installed)
	require.NoError(t, err)
	require.Equal(t, result.Content, installed, "Installed is the document Content encodes")
}

func TestTransferRefusesAnAmbiguousDocumentBeforeWalking(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]TransferReason{
		`{"name":"a","name":"b","unknown":1}`: ReasonAmbiguousDocument,
		`{"name":"a","unknown":1} {}`:         ReasonInvalidSyntax,
	} {
		result := seedFixture(t, content)

		require.Equal(t, []TransferReason{want}, reasons(result.Refusals), content)
	}
}

func TestTransferRefusesAnUnsupportedFile(t *testing.T) {
	result := transferWith(fixturePolicy{}, true, TransferRequest{
		Path: ".config/fixture/other.json", Content: []byte(`{"name":"a"}`), Agent: fixtureAgent,
		Direction: TransferSeed,
	})

	require.Equal(t, []TransferReason{ReasonUnsupportedFile}, reasons(result.Refusals))
}

func TestTransferRefusesTOMLAsAnUnsupportedFormat(t *testing.T) {
	t.Parallel()

	result := Transfer(TransferRequest{
		Path: ".config/other/config.toml", Content: []byte(`theme = "dark"`), Agent: "no-policy-agent",
		Direction: TransferSeed, UserPatterns: patterns(t, "theme"),
	})

	require.Equal(t, []TransferReason{ReasonUnsupportedFormat}, reasons(result.Refusals))
}

func TestTransferCollectsEveryRefusal(t *testing.T) {
	result := seedFixture(t, `{"first":1,"name":"a","second":2}`)

	require.Equal(t, []TransferReason{ReasonUnsupportedPath, ReasonUnsupportedPath}, reasons(result.Refusals))
	require.Equal(t, []string{"<key 1>", "<key 2>"}, locations(result.Refusals))
}

func TestTransferRendersDynamicKeysPerDocument(t *testing.T) {
	result := seedFixture(t, `{
		"provider": {"alpha": {"name": "A", "first": 1}, "beta": {"second": 2}},
		"other": 3
	}`)

	require.Equal(t,
		[]string{"provider.<key 1>.<key 2>", "provider.<key 3>.<key 4>", "<key 5>"},
		locations(result.Refusals))
	for _, location := range locations(result.Refusals) {
		for _, raw := range []string{"alpha", "beta", "first", "second", "other"} {
			require.NotContains(t, location, raw)
		}
	}
}

func TestTransferRefusesAnUnknownEmptyContainer(t *testing.T) {
	for content, refused := range map[string]bool{
		`{"unknown":{}}`:                 true,
		`{"unknown":[]}`:                 true,
		`{"provider":{}}`:                false,
		`{"provider":{"x":{"name":""}}}`: false,
	} {
		result := seedFixture(t, content)

		require.Equal(t, refused, len(result.Refusals) > 0, content)
	}
}

func TestTransferAuthorizesAContainerWithItsChildren(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"srv":{"command":["npx","server"]}}}`

	admitted := seedUnsupported(t, document, "mcp.**")
	require.Empty(t, admitted.Refusals)
	require.Contains(t, admitted.Approved, []string{"mcp", "srv", "command"})

	partial := seedUnsupported(t, document, "mcp", "mcp.*")
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(partial.Refusals))
	require.Empty(t, partial.Content)
}

func TestTransferAdmitsOnlyUnsupportedPathsForTheTier(t *testing.T) {
	result := seedFixture(t, `{"secret":"x","level":"sometimes","editor":"vim"}`, "secret", "level", "editor")

	require.ElementsMatch(t, []TransferReason{ReasonExcludedPath, ReasonValueOutsideDomain}, reasons(result.Refusals))
	require.Equal(t, [][]string{{"editor"}}, result.Approved)
}

func TestTransferRefusesASecretShapedValueUnderAUserPath(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t,
		`{"mcp":{"srv":{"command":["curl","-H","Authorization: Bearer sk-live-abcdefghijklmnopqrstuvwx"]}}}`,
		"mcp.**")

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
	require.Empty(t, result.Content)
}

func TestTransferRefusesASecretShapedKeyUnderAUserContainer(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"settings":{"apiKey":{}}}`, "settings", "settings.apiKey")

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals))
}

func TestTransferKeepsACountKeyUnderAUserContainer(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"settings":{"maxTokens":4096}}`, "settings.**")

	require.Empty(t, result.Refusals)
}

func TestTransferRefusesAnUnterminatedOrUnauthorizedReference(t *testing.T) {
	for _, value := range []string{`${X`, `{file:/etc/key}`, `prefix ${X_API_KEY} suffix`, `{env:X`} {
		result := seedFixture(t, `{"name":"`+value+`"}`)

		require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(result.Refusals), value)
	}
}

func TestTransferRefusesAReferenceUnderAUserPath(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"mcp":{"srv":{"url":"${ENDPOINT}"}}}`, "mcp.**")

	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(result.Refusals))
}

func TestTransferExemptsThePolicyNamedKeyOfAnAuthorizedReference(t *testing.T) {
	declared := seedFixture(t, `{"provider":{"x":{"options":{"apiKey":"${X_API_KEY}"}}}}`)
	require.Empty(t, declared.Refusals)

	for _, value := range []string{`${X}`, `{file:/etc/key}`} {
		refused := seedFixture(t, `{"provider":{"x":{"options":{"apiKey":"`+value+`"}}}}`)
		require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(refused.Refusals), value)
	}

	referenceKey := seedUnsupported(t, `{"mcp":{"${KEY}":"x"}}`, "mcp.**")
	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(referenceKey.Refusals))

	secretKey := seedUnsupported(t, `{"mcp":{"password":"x"}}`, "mcp.**")
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(secretKey.Refusals))
}

func TestTransferExemptsAStaticCredentialValueFromTheShapeRules(t *testing.T) {
	const token = "sk-live-abcdefghijklmnopqrstuvwxyz0123456789"
	walk := walkTransfer(fixturePolicy{}, true, TransferRequest{
		Path: ".config/fixture/fixture.json", Agent: fixtureAgent, Direction: TransferSeed,
		Content: []byte(`{"provider":{"x":{"options":{"apiKey":"` + token + `"}}}}`),
	})
	require.Empty(t, walk.refusals)
	require.Equal(t, []staticLocation{{path: []string{"provider", "x", "options", "apiKey"}, value: token}},
		walk.statics)

	display := seedFixture(t, `{"name":"`+token+`"}`)
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(display.Refusals))

	userPath := seedUnsupported(t, `{"label":"`+token+`"}`, "label")
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(userPath.Refusals))
}

func TestTransferCollectsEveryReferenceAsADependency(t *testing.T) {
	result := seedFixture(t, `{"provider":{"x":{"options":{"apiKey":"${X_API_KEY}"}}}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, []string{"X_API_KEY"}, result.Dependencies)
}

func TestTransferAppliesTheTierOnlyToUnreviewedLeaves(t *testing.T) {
	result := seedFixture(t, `{"name":"a","editor":"vim"}`, "editor")

	require.Empty(t, result.Refusals)
	require.True(t, result.Automatic)
	require.Equal(t, [][]string{{"editor"}}, result.Approved)
	require.JSONEq(t, `{"name":"a","editor":"vim"}`, string(result.Content))
}

func TestTransferRefusesANameValueRecordThatCarriesASecret(t *testing.T) {
	t.Parallel()

	leaking := seedUnsupported(t, `{"env":[{"name":"DB_PASSWORD","value":"opaque-x7"}]}`, "env.**")
	require.Contains(t, reasons(leaking.Refusals), ReasonExcludedPath)
	plain := seedUnsupported(t, `{"env":[{"name":"LOG_LEVEL","value":"debug"}]}`, "env.**")
	require.Empty(t, plain.Refusals)
}

func TestTheTierOnlyPolicyReviewsNothing(t *testing.T) {
	t.Parallel()
	var policy TransferPolicy = tierOnlyPolicy{}

	require.Empty(t, policy.Name())
	require.Empty(t, policy.HarnessVersion())
	require.False(t, policy.UnitMember("opencode.json"))
	require.Empty(t, policy.SpellingPairs())
	require.Equal(t, CompareNone, policy.Compare([]string{"a"}))
	_, consents := policy.Consent([]string{"a"}, nil, nil)
	require.False(t, consents)
}

func TestPolicyForReturnsOnlyAReviewedHarness(t *testing.T) {
	t.Parallel()

	policy, ok := PolicyFor("opencode2")
	require.True(t, ok)
	require.Equal(t, "opencode2", policy.Name())
	for _, agentName := range []string{"opencode", "codex", ""} {
		_, ok := PolicyFor(agentName)
		require.False(t, ok, agentName)
	}
}

func TestTransferNeverDeclaresAKeyThatNamesAStoredSecret(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"password":"x","theme":"dark"}`)

	require.Equal(t, []TransferReason{ReasonExcludedPath, ReasonUnsupportedPath}, reasons(result.Refusals))
	require.Equal(t, []DeclarablePath{{Path: []string{"theme"}, Container: false}}, result.Declarable)
}

func TestTransferRefusesAFileItCannotWalk(t *testing.T) {
	t.Parallel()
	request := func(path, content string) TransferRequest {
		return TransferRequest{
			Path: path, Content: []byte(content), Agent: "no-policy-agent", Direction: TransferSeed,
			UserPatterns: nil, DeclaredEnvVars: nil,
		}
	}

	unknown := Transfer(request(".config/other/settings.ini", `a = 1`))
	require.Equal(t, []TransferRefusal{{Reason: ReasonUnsupportedFile, Location: nil, Offset: -1}}, unknown.Refusals)
	broken := Transfer(request(".config/other/settings.json", `{"a":`))
	require.Len(t, broken.Refusals, 1)
	require.Equal(t, ReasonInvalidSyntax, broken.Refusals[0].Reason)
	_, parseErr := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"a":`), MaxHashedBytes)
	transferErr, ok := errors.AsType[*configdecode.TransferError](parseErr)
	require.True(t, ok)
	require.NotEqual(t, -1, transferErr.Offset)
	require.Equal(t, transferErr.Offset, broken.Refusals[0].Offset, "a parse refusal reports where the parse failed")
	array := Transfer(request(".config/other/settings.json", ` [1]`))
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(` [1]`), MaxHashedBytes)
	require.NoError(t, err)
	require.Equal(t, []TransferRefusal{{Reason: ReasonValueOutsideDomain, Location: nil, Offset: parsed.Root.Offset}},
		array.Refusals, "a non-object root refuses at the root")
}

func TestTransferJudgesALeafByItsKeyOnlyWhereTheKeyIsNamedOrUserAuthorized(t *testing.T) {
	t.Parallel()

	authorized := seedUnsupported(t, `{"max_tokens":"plainvalue"}`, "max_tokens")
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(authorized.Refusals),
		"a user-authorized key lends its wording to the shape rules")
	dynamic := seedFixture(t, `{"provider":{"max_tokens":"plainvalue"}}`)
	require.Empty(t, dynamic.Refusals, "a reviewed dynamic key lends its wording to no value")
}

func TestTransferRecordsAnApprovedPathOnceAndOnlyWhenItsLeafIsAdmitted(t *testing.T) {
	t.Parallel()

	list := seedUnsupported(t, `{"list":["a","b"],"other":"c"}`, "list", "other")
	require.Empty(t, list.Refusals)
	require.Equal(t, [][]string{{"list"}, {"other"}}, list.Approved)
	reference := seedUnsupported(t, `{"a":"${X}"}`, "a")
	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(reference.Refusals))
	require.Empty(t, reference.Approved)
}

func TestTransferRefusesAnArrayThatPassesACredential(t *testing.T) {
	t.Parallel()

	for _, document := range []string{
		`{"args":["--password","hunter2pass"]}`,
		`{"args":["-e","DB_PASSWORD=hunter2pass"]}`,
		`{"args":["DB_PASSWORD=hunter2pass"]}`,
	} {
		result := seedUnsupported(t, document, "args")
		require.Contains(t, reasons(result.Refusals), ReasonExcludedPath, document)
		require.Empty(t, result.Approved, "a refused array approves none of its elements: %s", document)
	}
}

func TestReferenceNamesCollectsEveryClosedEnvReference(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"b":["${B}",{"c":"{env:C}"}],"a":"${A} ${A} ${} {env:open","n":1}`), MaxHashedBytes)
	require.NoError(t, err)

	require.Equal(t, []string{"A", "B", "C"}, referenceNames(parsed.Root))
	require.Equal(t, []string{"A", "B"}, namesIn("${A}x${B}${unclosed"))
	require.Empty(t, namesIn("plain"))
}

func TestTransferToAnyDecodesEachKind(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"o":{"k":"v"},"a":["x",2],"s":"t","n":1.5,"y":true,"f":false,"z":null}`), MaxHashedBytes)
	require.NoError(t, err)

	require.Equal(t, map[string]any{
		"o": map[string]any{"k": "v"}, "a": []any{"x", 2.0}, "s": "t", "n": 1.5, "y": true, "f": false, "z": nil,
	}, transferToAny(parsed.Root))
	malformed := &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "1x"}
	require.Equal(t, "1x", transferToAny(malformed), "an unparsable number keeps its text")
}

func TestTransferRefusesAFormatTheParserDoesNotSupport(t *testing.T) {
	t.Parallel()

	result := Transfer(TransferRequest{
		Path: ".config/other/config.toml", Content: []byte(`a = 1`), Agent: "no-policy-agent",
		Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: nil,
	})

	require.Equal(t, []TransferReason{ReasonUnsupportedFormat}, reasons(result.Refusals))
}

func TestTransferRefusesADocumentPastTheParseLimits(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`{"a":`, 100) + `1` + strings.Repeat(`}`, 100)

	result := seedFixture(t, deep)

	require.Equal(t, []TransferReason{ReasonLimitExceeded}, reasons(result.Refusals))
}

func TestTransferApprovalsScaleWithTheDocument(t *testing.T) {
	t.Parallel()
	var leaves strings.Builder
	for index := range 16000 {
		if index > 0 {
			leaves.WriteString(",")
		}
		leaves.WriteString(`"` + strconv.Itoa(index) + `":1`)
	}

	start := time.Now()
	result := seedUnsupported(t, `{"settings":{`+leaves.String()+`}}`, "settings.**")

	require.Empty(t, result.Refusals)
	require.Len(t, result.Approved, 16001)
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestTransferRefusesARootNameValueRecordThatNamesASecret(t *testing.T) {
	t.Parallel()

	leaking := seedUnsupported(t, `{"name":"DB_PASSWORD","value":"opaqueliteral"}`, "name", "value")
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(leaking.Refusals))
	require.Empty(t, leaking.Approved, "a refused root is not walked")
	safe := seedUnsupported(t, `{"name":"LOG_LEVEL","value":"debug"}`, "name", "value")
	require.Empty(t, safe.Refusals, "an ordinary root record stays eligible")
}

func TestTransferNeverOffersALeafThatFailsAShapeRule(t *testing.T) {
	t.Parallel()

	token := seedUnsupported(t, `{"label":"ghp_abcdefghijklmnopqrstuvwxyz0123456789"}`)
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(token.Refusals))
	require.Empty(t, token.Declarable, "authorizing the path could not clear the refusal")
	reference := seedUnsupported(t, `{"label":"${X}"}`)
	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(reference.Refusals))
	require.Empty(t, reference.Declarable)
	plain := seedUnsupported(t, `{"label":"plain"}`)
	require.Equal(t, []DeclarablePath{{Path: []string{"label"}, Container: false}}, plain.Declarable)
}

func TestTransferAppliesTheEnvTableRuleToAUserAuthorizedTable(t *testing.T) {
	t.Parallel()

	leaking := seedUnsupported(t, `{"env":{"NEUTRAL_VAR":"opaqueliteral"}}`, "env.**")
	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(leaking.Refusals))
	safe := seedUnsupported(t, `{"env":{"LOG_LEVEL":"debug","NODE_ENV":"production"}}`, "env.**")
	require.Empty(t, safe.Refusals, "the table rule's exemptions still apply")
}

func TestTransferJudgesAnArrayElementLeafByItsMemberKey(t *testing.T) {
	t.Parallel()

	result := seedUnsupported(t, `{"cookie":["plainvalue"]}`, "cookie")

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals),
		"a leaf element keeps its member's key, so a cookie list holds credentials")
}
