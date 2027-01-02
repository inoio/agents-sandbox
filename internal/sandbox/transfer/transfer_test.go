package transfer

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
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

// tierOnlyPolicy is a test policy for the user-authorized path tier without a
// harness-specific review.
type tierOnlyPolicy struct{}

func (tierOnlyPolicy) Name() string                 { return "" }
func (tierOnlyPolicy) HarnessVersion() string       { return "" }
func (tierOnlyPolicy) FileSupported(string) bool    { return true }
func (tierOnlyPolicy) UnitMember(string) bool       { return false }
func (tierOnlyPolicy) SpellingPairs() [][2]string   { return nil }
func (tierOnlyPolicy) StaticSegment([]string) bool  { return false }
func (tierOnlyPolicy) Compare([]string) CompareMode { return CompareNone }
func (tierOnlyPolicy) Decides([]string, *configdecode.TransferValue, *PolicyContext) Decision {
	return unreviewed()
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
	return Transfer(TransferRequest{
		Policy: fixturePolicy{},
		Path:   ".config/fixture/fixture.json", Content: []byte(content),
		Direction: TransferSeed, UserPatterns: patterns(t, userPatterns...),
		DeclaredEnvVars: map[string][]string{"X_API_KEY": {fixtureProviderHost}},
	})
}

// seedUnsupported transfers content for a harness with no policy.
func seedUnsupported(t *testing.T, content string, userPatterns ...string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: ".config/other/settings.json", Content: []byte(content), Policy: tierOnlyPolicy{},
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
	result := Transfer(TransferRequest{
		Policy: fixturePolicy{},
		Path:   ".config/fixture/other.json", Content: []byte(`{"name":"a"}`),
		Direction: TransferSeed,
	})

	require.Equal(t, []TransferReason{ReasonUnsupportedFile}, reasons(result.Refusals))
}

func TestTransferWalksATOMLDocumentThroughTheUserTier(t *testing.T) {
	t.Parallel()

	result := Transfer(TransferRequest{
		Path: ".config/other/config.toml", Content: []byte(`theme = "dark"`), Policy: tierOnlyPolicy{},
		Direction: TransferSeed, UserPatterns: patterns(t, "theme"),
	})

	require.Empty(t, result.Refusals)
	require.Equal(t, "theme = 'dark'\n", string(result.Content))
}

func TestTransferCollectsEveryRefusal(t *testing.T) {
	result := seedFixture(t, `{"first":1,"name":"a","second":2}`)

	require.Equal(t, []TransferReason{ReasonUnsupportedPath, ReasonUnsupportedPath}, reasons(result.Refusals))
	require.Equal(t, []string{"first", "second"}, locations(result.Refusals))
}

func TestTransferNumbersHiddenKeysPerDocument(t *testing.T) {
	result := seedFixture(t, `{
		"provider": {"al pha": {"name": "A", "fir st": 1}, "be ta": {"sec ond": 2}},
		"oth er": 3
	}`)

	require.Equal(t,
		[]string{"provider.<key 1>.<key 2>", "provider.<key 3>.<key 4>", "<key 5>"},
		locations(result.Refusals))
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

	partial := seedUnsupported(t, document, "mcp", "mcp.srv")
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

	result := seedUnsupported(t, `{"settings":{"apiKey":{}}}`, "settings.**")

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
	walk := walkTransfer(fixturePolicy{}, TransferRequest{
		Path: ".config/fixture/fixture.json", Direction: TransferSeed,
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
	_, writeBack := policy.(WriteBackPolicy)
	require.False(t, writeBack, "a tier-only walk supports no write-back consent")
}

func TestPolicyForReturnsOnlyAReviewedHarness(t *testing.T) {
	t.Parallel()

	policy, ok := PolicyFor("opencode2")
	require.True(t, ok)
	require.Equal(t, "opencode2", policy.Name())
	for _, agentName := range []string{"opencode", "oh-my-pi", ""} {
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
			Path: path, Content: []byte(content), Policy: tierOnlyPolicy{}, Direction: TransferSeed,
			UserPatterns: nil, DeclaredEnvVars: nil,
		}
	}

	unknown := Transfer(request(".config/other/settings.ini", `a = 1`))
	require.Equal(t, []TransferRefusal{{Reason: ReasonUnsupportedFile, Location: nil, Offset: -1}}, unknown.Refusals)
	broken := Transfer(request(".config/other/settings.json", `{"a":`))
	require.Len(t, broken.Refusals, 1)
	require.Equal(t, ReasonInvalidSyntax, broken.Refusals[0].Reason)
	_, parseErr := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"a":`), readback.MaxHashedBytes)
	transferErr, ok := errors.AsType[*configdecode.TransferError](parseErr)
	require.True(t, ok)
	require.NotEqual(t, -1, transferErr.Offset)
	require.Equal(t, transferErr.Offset, broken.Refusals[0].Offset, "a parse refusal reports where the parse failed")
	array := Transfer(request(".config/other/settings.json", ` [1]`))
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(` [1]`), readback.MaxHashedBytes)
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

	list := seedUnsupported(t, `{"list":["a","b"],"other":"c"}`, "list.**", "other")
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
		[]byte(`{"b":["${B}",{"c":"{env:C}"}],"a":"${A} ${A} ${} {env:open","n":1}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.Equal(t, []string{"A", "B", "C"}, ReferenceNamesExcept(nil, nil, parsed.Root))
	require.Equal(t, []string{"A", "B"}, namesIn("${A}x${B}${unclosed"))
	require.Empty(t, namesIn("plain"))
}

func TestTransferToAnyDecodesEachKind(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"o":{"k":"v"},"a":["x",2],"s":"t","n":1.5,"y":true,"f":false,"z":null}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.Equal(t, map[string]any{
		"o": map[string]any{"k": "v"}, "a": []any{"x", 2.0}, "s": "t", "n": 1.5, "y": true, "f": false, "z": nil,
	}, transferToAny(parsed.Root))
	malformed := &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "1x"}
	require.Equal(t, "1x", transferToAny(malformed), "an unparsable number keeps its text")
}

func TestTransferRefusesADocumentPastTheParseLimits(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`{"a":`, 100) + `1` + strings.Repeat(`}`, 100)

	result := seedFixture(t, deep)

	require.Equal(t, []TransferReason{ReasonLimitExceeded}, reasons(result.Refusals))
}

func TestTransferApprovalsScaleWithTheDocument(t *testing.T) {
	// Not parallel: process CPU time would include sibling tests' work.

	// approvedWalk transfers a settings document with numeric leaves under
	// the user tier and reports its CPU time.
	approvedWalk := func(t *testing.T, leaves int) (TransferResult, time.Duration) {
		t.Helper()
		var encoded strings.Builder
		for index := range leaves {
			if index > 0 {
				encoded.WriteString(",")
			}
			encoded.WriteString(`"` + strconv.Itoa(index) + `":1`)
		}

		return measureCPU(t, func() TransferResult {
			return seedUnsupported(t, `{"settings":{`+encoded.String()+`}}`, "settings.**")
		})
	}

	smallLeaves, largeLeaves := 500, 16000
	const maxRatio = 70.0
	timing := retryTiming(func() approvalsTiming {
		// The fastest of several interleaved samples per size, so a scheduler
		// stall in one sample decides neither side of the ratio.
		var result TransferResult
		small, large := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
		for range 3 {
			_, elapsed := approvedWalk(t, smallLeaves)
			small = min(small, elapsed)
			result, elapsed = approvedWalk(t, largeLeaves)
			large = min(large, elapsed)
		}
		return approvalsTiming{result: result, small: small, large: large}
	}, func(timing approvalsTiming) bool {
		return timing.large.Seconds()/timing.small.Seconds() < maxRatio
	})

	require.Empty(t, timing.result.Refusals)
	require.Len(t, timing.result.Approved, largeLeaves+1)
	// Linear recording scales as the 32x leaves ratio. A lookup that rescans
	// all approvals per approval adds a quadratic term: at 16,000 leaves it
	// reads several times its linear cost, pushing the ratio past 100 without
	// the race detector and higher with it.
	require.Less(t, timing.large.Seconds()/timing.small.Seconds(), maxRatio,
		"%d leaves took %v, %d took %v", smallLeaves, timing.small, largeLeaves, timing.large)
}

type approvalsTiming struct {
	result       TransferResult
	small, large time.Duration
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

	result := seedUnsupported(t, `{"cookie":["plainvalue"]}`, "cookie.**")

	require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals),
		"a leaf element keeps its member's key, so a cookie list holds credentials")
}

// transferMatrixPatterns authorize, through the user tier, every top-level
// key a matrix document uses and everything below it. The matrix varies the
// content's shape, format, and line breaks, not the authorization, so a refusal
// can only come from the parser or the shape rules, which the tier never
// overrides.
var transferMatrixPatterns = func() []keypattern.Pattern {
	var compiled []keypattern.Pattern
	for _, key := range []string{"apiKey", "maxSize", "model", "server", "env", "pair", "vars", "args", "command", "pad"} {
		for _, raw := range []string{key, key + ".**"} {
			pattern, err := keypattern.Compile(raw)
			if err != nil {
				panic(err)
			}
			compiled = append(compiled, pattern)
		}
	}
	return compiled
}()

// transferMatrixFormat is one supported file format and the path that selects it.
type transferMatrixFormat struct {
	name string
	path string
	json bool
}

var transferMatrixFormats = []transferMatrixFormat{
	{name: "json", path: "matrix.json", json: true},
	{name: "jsonc", path: "matrix.jsonc", json: true},
	{name: "yaml", path: "matrix.yaml", json: false},
	{name: "toml", path: "matrix.toml", json: false},
}

// transferMatrixLineBreak is one line terminator the matrix joins its lines with.
type transferMatrixLineBreak struct {
	name string
	text string
	// jsonValid reports whether the JSON family accepts the break as
	// inter-token whitespace. NEL, LS, and PS are YAML breaks only.
	jsonValid bool
	// tomlValid reports whether TOML accepts the break.
	tomlValid bool
}

var transferMatrixLineBreaks = []transferMatrixLineBreak{
	{name: "lf", text: "\n", jsonValid: true, tomlValid: true},
	{name: "cr", text: "\r", jsonValid: true, tomlValid: false},
	{name: "crlf", text: "\r\n", jsonValid: true, tomlValid: true},
	{name: "nel", text: "\u0085", jsonValid: false, tomlValid: false},
	{name: "ls", text: "\u2028", jsonValid: false, tomlValid: false},
	{name: "ps", text: "\u2029", jsonValid: false, tomlValid: false},
}

// transferMatrixValueClass is one value shape. json/yaml/toml are its literal at a value
// position; text is its form inside a command string.
type transferMatrixValueClass struct {
	name string
	json string
	yaml string
	toml string
	text string
	// stringValue marks the literal the parsers decode as a string in a JSON
	// document, which is where the env-table name rule applies.
	stringValue bool
	// nativeTimestamp marks the YAML literal that resolves to a !!timestamp,
	// which the strict transfer tree cannot represent.
	nativeTimestamp bool
}

var transferMatrixValueClasses = []transferMatrixValueClass{
	{name: "native-number", json: "31999", yaml: "31999", toml: "31999", text: "31999"},
	{
		name: "timestamp", json: `"2021-01-01"`, yaml: "2021-01-01", toml: "2021-01-01",
		text: "2021-01-01", stringValue: true, nativeTimestamp: true,
	},
	{name: "bool", json: "true", yaml: "true", toml: "true", text: "true"},
	{name: "null", json: "null", yaml: "null", toml: "null", text: "null"},
	{
		name: "list", json: `["opaque-value"]`, yaml: `["opaque-value"]`,
		toml: `["opaque-value"]`, text: "opaque-value",
	},
	{
		name: "map", json: `{"setting":"opaque-value"}`, yaml: `{"setting": "opaque-value"}`,
		toml: `{setting = "opaque-value"}`, text: "opaque-value",
	},
	{
		name: "reference", json: `"${OPENAI_API_KEY}"`, yaml: `"${OPENAI_API_KEY}"`,
		toml: `"${OPENAI_API_KEY}"`, text: "${OPENAI_API_KEY}", stringValue: true,
	},
	{
		name: "filesystem-path", json: `"/home/dev/.ssh/id_ed25519"`,
		yaml: `"/home/dev/.ssh/id_ed25519"`, toml: `"/home/dev/.ssh/id_ed25519"`,
		text: "/home/dev/.ssh/id_ed25519", stringValue: true,
	},
	{
		name: "vendor-token", json: `"sk-live-abc123def456"`,
		yaml: `"sk-live-abc123def456"`, toml: `"sk-live-abc123def456"`,
		text: "sk-live-abc123def456", stringValue: true,
	},
	{
		name: "bare-upper-case", json: `"OPAQUEVALUE"`, yaml: `"OPAQUEVALUE"`,
		toml: `"OPAQUEVALUE"`, text: "OPAQUEVALUE", stringValue: true,
	},
}

// transferMatrixKeyClass is one key spelling and its context-specific forms. secretShaped
// is what the shape rules make of the spelling: a TOKENS-style suffix reads as a
// credential, while a count key named for a size does not. safeEnvName marks an
// env spelling the shape rules know to carry configuration; a non-secret name
// they do not know is still not configuration in an env table.
type transferMatrixKeyClass struct {
	name         string
	secretShaped bool
	safeEnvName  bool
	settingKey   string
	envKey       string
	flag         string
}

var transferMatrixKeyClasses = []transferMatrixKeyClass{
	{
		name: "secret-named", secretShaped: true,
		settingKey: "apiKey", envKey: "OPENAI_API_KEY", flag: "--api-key",
	},
	{
		name: "count-named", settingKey: "maxSize", envKey: "MAX_SIZE",
		flag: "--max-size",
	},
	{
		name: "non-secret", safeEnvName: true,
		settingKey: "model", envKey: "SERVICE_URL", flag: "--model",
	},
}

// transferMatrixContext is one way a config file carries a key and value.
type transferMatrixContext struct {
	name string
}

var transferMatrixContexts = []transferMatrixContext{
	{name: "top-level-scalar"},
	{name: "nested-table"},
	{name: "env-table"},
	{name: "name-value-pair"},
	{name: "name-value-pair-list"},
	{name: "args-list"},
	{name: "command-string"},
}

// transferMatrixCell is one generated document and the outcome it must produce.
type transferMatrixCell struct {
	format        transferMatrixFormat
	lineBreak     transferMatrixLineBreak
	context       transferMatrixContext
	keyClass      transferMatrixKeyClass
	valueClass    transferMatrixValueClass
	content       string
	control       string
	wantReason    TransferReason // "" accepts
	controlReason TransferReason // "" accepts the benign control
}

var errTransferMatrixUnknownFormat = fmt.Errorf("unknown matrix format")

// transferMatrixContent renders one cell's document with LF line breaks, then joins its
// lines with the cell's break. A pad member gives every document a second line,
// so the break dimension reaches the parser in every context.
func transferMatrixContent(
	format transferMatrixFormat,
	context transferMatrixContext,
	keyClass transferMatrixKeyClass,
	value transferMatrixValueClass,
) (string, error) {
	if format.name == "toml" {
		return transferMatrixTOMLContent(context, keyClass, value), nil
	}
	var lines []string
	if format.json {
		switch context.name {
		case "top-level-scalar":
			lines = []string{
				fmt.Sprintf(`{"%s":%s,`, keyClass.settingKey, value.json),
				`"pad":true}`,
			}
		case "nested-table":
			lines = []string{
				fmt.Sprintf(`{"server":{"%s":%s},`, keyClass.settingKey, value.json),
				`"pad":true}`,
			}
		case "env-table":
			lines = []string{
				fmt.Sprintf(`{"env":{"%s":%s},`, keyClass.envKey, value.json),
				`"pad":true}`,
			}
		case "name-value-pair":
			lines = []string{
				fmt.Sprintf(`{"pair":{"name":"%s","value":%s},`, keyClass.envKey, value.json),
				`"pad":true}`,
			}
		case "name-value-pair-list":
			// The list form carries the same pair objects inside an array,
			// where no pair rule may be skipped because the container is not
			// itself a table.
			lines = []string{
				fmt.Sprintf(`{"vars":[{"name":"%s","value":%s}],`, keyClass.envKey, value.json),
				`"pad":true}`,
			}
		case "args-list":
			lines = []string{
				fmt.Sprintf(`{"args":["%s",%s],`, keyClass.flag, value.json),
				`"pad":true}`,
			}
		case "command-string":
			command := fmt.Sprintf("run %s %s", keyClass.flag, value.text)
			lines = []string{
				fmt.Sprintf(`{"command":%q,`, command),
				`"pad":true}`,
			}
		default:
			return "", errTransferMatrixUnknownFormat
		}
		body := strings.Join(lines, "\n")
		if format.name == "jsonc" {
			return "// managed by the launcher\n" + body, nil
		}
		return body, nil
	}
	switch context.name {
	case "top-level-scalar":
		lines = []string{fmt.Sprintf("%s: %s", keyClass.settingKey, value.yaml), "pad: true"}
	case "nested-table":
		lines = []string{"server:", fmt.Sprintf("  %s: %s", keyClass.settingKey, value.yaml), "pad: true"}
	case "env-table":
		lines = []string{"env:", fmt.Sprintf("  %s: %s", keyClass.envKey, value.yaml), "pad: true"}
	case "name-value-pair":
		lines = []string{
			"pair:",
			fmt.Sprintf("  name: %s", keyClass.envKey),
			fmt.Sprintf("  value: %s", value.yaml),
			"pad: true",
		}
	case "name-value-pair-list":
		lines = []string{
			"vars:",
			fmt.Sprintf("  - name: %s", keyClass.envKey),
			fmt.Sprintf("    value: %s", value.yaml),
			"pad: true",
		}
	case "args-list":
		lines = []string{
			"args:",
			fmt.Sprintf("  - %q", keyClass.flag),
			fmt.Sprintf("  - %s", value.yaml),
			"pad: true",
		}
	case "command-string":
		command := fmt.Sprintf("run %s %s", keyClass.flag, value.text)
		lines = []string{fmt.Sprintf("command: %q", command), "pad: true"}
	default:
		return "", errTransferMatrixUnknownFormat
	}
	return strings.Join(lines, "\n"), nil
}

// transferMatrixTOMLContent renders the same contexts in TOML syntax.
func transferMatrixTOMLContent(
	context transferMatrixContext,
	keyClass transferMatrixKeyClass,
	value transferMatrixValueClass,
) string {
	switch context.name {
	case "top-level-scalar":
		return fmt.Sprintf("%s = %s\n", keyClass.settingKey, value.toml)
	case "nested-table":
		return fmt.Sprintf("[server]\n%s = %s\n", keyClass.settingKey, value.toml)
	case "env-table":
		return fmt.Sprintf("[env]\n%s = %s\n", keyClass.envKey, value.toml)
	case "name-value-pair":
		return fmt.Sprintf("[pair]\nname = %q\nvalue = %s\n", keyClass.envKey, value.toml)
	case "name-value-pair-list":
		return fmt.Sprintf("[[vars]]\nname = %q\nvalue = %s\n", keyClass.envKey, value.toml)
	case "args-list":
		return fmt.Sprintf("args = [%q, %s]\n", keyClass.flag, value.toml)
	default:
		return fmt.Sprintf("command = %q\n", fmt.Sprintf("run %s %s", keyClass.flag, value.text))
	}
}

// transferMatrixExpectedReason is the fail-closed outcome the strict boundary documents
// for one cell. "" means the document is authorized and encodes.
func transferMatrixExpectedReason(
	format transferMatrixFormat, lineBreak transferMatrixLineBreak, context transferMatrixContext,
	keyClass transferMatrixKeyClass, value transferMatrixValueClass,
) TransferReason {
	// TOML has no null, and go-toml rejects it and a foreign line break before
	// the tree is built. A command string carries the value as text.
	if format.name == "toml" && (!lineBreak.tomlValid || value.name == "null" && context.name != "command-string") {
		return ReasonInvalidSyntax
	}
	if format.json && !lineBreak.jsonValid {
		return ReasonInvalidSyntax
	}
	// hujson ends a line comment at LF, not CR, so a CR-joined JSONC document
	// is one comment and never parses.
	if format.name == "jsonc" && lineBreak.name == "cr" {
		return ReasonInvalidSyntax
	}
	// A native YAML timestamp or TOML date is not representable in the strict transfer tree.
	// A command string carries the value as text, so it does not apply there.
	if !format.json && value.nativeTimestamp && context.name != "command-string" {
		return ReasonAmbiguousDocument
	}
	switch context.name {
	case "top-level-scalar", "nested-table":
		return transferMatrixSettingReason(keyClass, value)
	case "env-table":
		return transferMatrixEnvTableReason(keyClass, value)
	case "name-value-pair", "name-value-pair-list":
		return transferMatrixNameValueReason(keyClass, value)
	case "args-list":
		return transferMatrixArgumentReason(keyClass, value)
	case "command-string":
		return transferMatrixCommandReason(keyClass, value)
	}
	return ReasonUnsupportedPath
}

// transferMatrixSettingReason judges a plain setting key. A secret-shaped key refuses
// before its value is read; a non-secret key accepts a value that defeats the
// value-shape rules.
func transferMatrixSettingReason(keyClass transferMatrixKeyClass, value transferMatrixValueClass) TransferReason {
	if keyClass.secretShaped {
		return ReasonExcludedPath
	}
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "vendor-token":
		return ReasonExcludedPath
	}
	return ""
}

// transferMatrixEnvTableReason judges an env-table entry by the table's own rule: a
// secret-shaped name refuses before its value; an unknown non-secret name holds
// no configuration strings; a non-string value is judged on its raw form.
func transferMatrixEnvTableReason(keyClass transferMatrixKeyClass, value transferMatrixValueClass) TransferReason {
	if keyClass.secretShaped {
		return ReasonExcludedPath
	}
	if value.stringValue {
		return transferMatrixEnvEntryReason(keyClass, value)
	}
	switch value.name {
	case "native-number", "list", "map":
		return ReasonExcludedPath
	}
	return ""
}

// transferMatrixEnvEntryReason judges a string env entry by the env-table rule: a
// reference, a path, an empty or placeholder-cleared value, or a value under a
// name the rules know to carry configuration.
func transferMatrixEnvEntryReason(keyClass transferMatrixKeyClass, value transferMatrixValueClass) TransferReason {
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "filesystem-path":
		return ""
	case "vendor-token":
		return ReasonExcludedPath
	}
	if keyClass.safeEnvName {
		return ""
	}
	return ReasonExcludedPath
}

// transferMatrixNameValueReason judges the {name,value} list form by the env-table rule
// on its container. A string value is judged by the env-table's name rule, and
// a non-string value on its raw form.
func transferMatrixNameValueReason(keyClass transferMatrixKeyClass, value transferMatrixValueClass) TransferReason {
	if keyClass.secretShaped {
		switch value.name {
		case "bool", "null", "filesystem-path":
			return ""
		case "reference":
			return ReasonUnauthorizedReference
		}
		return ReasonExcludedPath
	}
	if value.stringValue {
		return transferMatrixEnvEntryReason(keyClass, value)
	}
	switch value.name {
	case "list", "map":
		return ReasonExcludedPath
	case "reference":
		return ReasonUnauthorizedReference
	}
	return ""
}

// transferMatrixArgumentReason judges an args list. A secret-named flag makes its value a
// literal; a path names where a credential lives, so it is not one.
func transferMatrixArgumentReason(keyClass transferMatrixKeyClass, value transferMatrixValueClass) TransferReason {
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "filesystem-path":
		return ""
	}
	if keyClass.secretShaped {
		if value.name == "bool" || value.name == "null" {
			return ""
		}
		return ReasonExcludedPath
	}
	if value.name == "vendor-token" {
		return ReasonExcludedPath
	}
	return ""
}

// transferMatrixCommandReason judges a command string. Every value class is embedded as
// text, so it is a literal unless it is an explicit path or reference.
func transferMatrixCommandReason(keyClass transferMatrixKeyClass, value transferMatrixValueClass) TransferReason {
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "filesystem-path":
		// A path names where a credential lives. The command scanner's flag
		// pattern still matches a secret-named flag before a path, so only that
		// key class keeps refusing.
		if keyClass.secretShaped {
			return ReasonExcludedPath
		}
		return ""
	}
	if keyClass.secretShaped {
		return ReasonExcludedPath
	}
	if value.name == "vendor-token" {
		return ReasonExcludedPath
	}
	return ""
}

// buildTransferMatrixCells generates the full cross product of the five AC1 dimensions.
func buildTransferMatrixCells(t *testing.T) []transferMatrixCell {
	t.Helper()
	var cells []transferMatrixCell
	for _, format := range transferMatrixFormats {
		for _, lineBreak := range transferMatrixLineBreaks {
			for _, context := range transferMatrixContexts {
				for _, keyClass := range transferMatrixKeyClasses {
					for _, valueClass := range transferMatrixValueClasses {
						content, err := transferMatrixContent(format, context, keyClass, valueClass)
						require.NoError(t, err)
						control, err := transferMatrixContent(
							format,
							context,
							transferMatrixKeyClasses[2],
							transferMatrixValueClasses[9],
						)
						require.NoError(t, err)
						reason := transferMatrixExpectedReason(format, lineBreak, context, keyClass, valueClass)
						controlReason := transferMatrixExpectedReason(
							format, lineBreak, context, transferMatrixKeyClasses[2], transferMatrixValueClasses[9])
						cells = append(cells, transferMatrixCell{
							format:        format,
							lineBreak:     lineBreak,
							context:       context,
							keyClass:      keyClass,
							valueClass:    valueClass,
							content:       strings.ReplaceAll(content, "\n", lineBreak.text),
							control:       strings.ReplaceAll(control, "\n", lineBreak.text),
							wantReason:    reason,
							controlReason: controlReason,
						})
					}
				}
			}
		}
	}
	return cells
}

// transferMatrixOutcome runs one document through Transfer and reports the
// reason it refused with, or "" when it transferred. A refused cell installs
// nothing; an accepted one installs content that decodes to its parsed input,
// since the tier-only walk replaces no credential.
func transferMatrixOutcome(t *testing.T, path, content string) (TransferReason, []TransferRefusal) {
	t.Helper()
	result := Transfer(TransferRequest{
		Path: path, Content: []byte(content), Policy: tierOnlyPolicy{},
		Direction: TransferSeed, UserPatterns: transferMatrixPatterns,
	})
	if len(result.Refusals) > 0 {
		require.Nil(t, result.Content, "a refused cell installs nothing")
		require.Nil(t, result.Installed, "a refused cell installs nothing")
		highest, _ := Highest(result.Refusals)
		return highest.Reason, result.Refusals
	}
	require.NotNil(t, result.Content, "an accepted cell installs content")
	format, _ := configdecode.FormatFor(path)
	installed, err := configdecode.ParseTransfer(format, result.Content, readback.MaxHashedBytes)
	require.NoError(t, err, "the installed content parses")
	want, err := configdecode.Encode(result.Original)
	require.NoError(t, err)
	got, err := configdecode.Encode(installed)
	require.NoError(t, err)
	require.Equal(t, string(want), string(got), "the installed content keeps every parsed setting")
	return "", nil
}

// requireValueFree checks every refusal for the document's own content: a
// diagnostic never carries a value, a raw key, or a parser excerpt.
func requireValueFree(t *testing.T, refusals []TransferRefusal, content string) {
	t.Helper()
	rendered := Render("matrix", "matrix", TransferSeed, refusals)
	for _, secret := range []string{
		"opaque-value", "sk-live-abc123def456", "31999",
		"/home/dev/.ssh/id_ed25519", "${OPENAI_API_KEY}",
	} {
		require.NotContains(t, rendered, secret, "a refusal must stay value-free: %s", rendered)
	}
	require.NotContains(t, rendered, content, "a refusal must not echo the document")
}

// TestTransferMatrix is AC1's full cross product. It generates format × context
// × key class × value class × line break programmatically, asserts each cell's
// documented fail-closed outcome, and checks a benign control through the same
// format, context, and line break so an accepted cell is not an accident of the
// harness.
func TestTransferMatrix(t *testing.T) {
	cells := buildTransferMatrixCells(t)
	require.Len(
		t,
		cells,
		len(
			transferMatrixFormats,
		)*len(
			transferMatrixLineBreaks,
		)*len(
			transferMatrixContexts,
		)*len(
			transferMatrixKeyClasses,
		)*len(
			transferMatrixValueClasses,
		),
	)

	accepted, refused := 0, 0
	for _, cell := range cells {
		name := strings.Join([]string{
			cell.format.name, cell.lineBreak.name, cell.context.name,
			cell.keyClass.name, cell.valueClass.name,
		}, "/")
		t.Run(name, func(t *testing.T) {
			got, refusals := transferMatrixOutcome(t, cell.format.path, cell.content)
			require.Equal(t, cell.wantReason, got, "content: %q", cell.content)
			if got != "" {
				requireValueFree(t, refusals, cell.content)
				refused++
			} else {
				accepted++
			}

			controlGot, controlRefusals := transferMatrixOutcome(t, cell.format.path, cell.control)
			require.Equal(t, cell.controlReason, controlGot, "control: %q", cell.control)
			if controlGot != "" {
				requireValueFree(t, controlRefusals, cell.control)
			}
		})
	}

	require.Positive(t, accepted, "the matrix must exercise accepting cells")
	require.Positive(t, refused, "the matrix must exercise refusing cells")
}

// TestTransferRefusesAnArrayOfNameValuePairs pins the fixed pair bypass in its
// list form: the env-table rule must judge a pair object inside an array, not
// only a standalone one. A non-secret pair with the same shape still transfers,
// so the refusal comes from the pair rule rather than the array.
func TestTransferRefusesAnArrayOfNameValuePairs(t *testing.T) {
	secret := `{"vars":[{"name":"OPENAI_API_KEY","value":"hunter2pass"}]}`
	benign := `{"vars":[{"name":"SERVICE_URL","value":"OPAQUEVALUE"}]}`

	got, refusals := transferMatrixOutcome(t, "matrix.json", secret)
	require.Equal(t, ReasonExcludedPath, got)
	requireValueFree(t, refusals, secret)
	require.NotContains(t, Render("matrix", "matrix", TransferSeed, refusals), "hunter2pass")

	controlGot, controlRefusals := transferMatrixOutcome(t, "matrix.json", benign)
	require.Empty(t, controlGot, "refusals: %v", controlRefusals)
}

// TestTransferValueClassAndLineBreakMatrix is the value-class × line-break slice
// on one fixed format, context, and key class. YAML accepts every line break the
// contract lists, so the slice is exhaustive without a format confound.
func TestTransferValueClassAndLineBreakMatrix(t *testing.T) {
	format := transferMatrixFormats[2]
	context := transferMatrixContexts[1]
	keyClass := transferMatrixKeyClasses[0]
	for _, valueClass := range transferMatrixValueClasses {
		for _, lineBreak := range transferMatrixLineBreaks {
			t.Run(valueClass.name+"/"+lineBreak.name, func(t *testing.T) {
				content, err := transferMatrixContent(format, context, keyClass, valueClass)
				require.NoError(t, err)
				content = strings.ReplaceAll(content, "\n", lineBreak.text)

				want := transferMatrixExpectedReason(format, lineBreak, context, keyClass, valueClass)
				got, refusals := transferMatrixOutcome(t, format.path, content)
				require.Equal(t, want, got, "content: %q", content)
				if got != "" {
					requireValueFree(t, refusals, content)
				}
			})
		}
	}
}

// TestTransferLineBreakMatrix pins the original line-break cases through the
// strict boundary: LF, CRLF, CR alone, and no trailing break accept a clean
// document and refuse a secret-shaped one.
func TestTransferLineBreakMatrix(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{name: "lf", path: "matrix.json", content: "{\n  \"model\": \"demo/model\"\n}"},
		{name: "crlf", path: "matrix.json", content: "{\r\n  \"model\": \"demo/model\"\r\n}"},
		{name: "cr", path: "matrix.json", content: "{\r  \"model\": \"demo/model\"\r}"},
		{name: "no-trailing-break", path: "matrix.json", content: `{"model": "demo/model"}`},
		{name: "yaml-cr", path: "matrix.yaml", content: "model: demo/model\rpad: true"},
		{name: "yaml-no-trailing-break", path: "matrix.yaml", content: "model: demo/model"},
	}
	for _, test := range cases {
		t.Run("accepts "+test.name, func(t *testing.T) {
			got, refusals := transferMatrixOutcome(t, test.path, test.content)
			require.Empty(t, got, "refusals: %v", refusals)
		})
		t.Run("refuses "+test.name, func(t *testing.T) {
			secret := strings.Replace(test.content, "demo/model", "sk-live-abc123def456", 1)
			got, refusals := transferMatrixOutcome(t, test.path, secret)
			require.Equal(t, ReasonExcludedPath, got)
			requireValueFree(t, refusals, secret)
		})
	}
}
