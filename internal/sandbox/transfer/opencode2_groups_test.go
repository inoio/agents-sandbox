package transfer

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// askConsentOf asks the write-back consent of keyPath with baseline as the
// recorded start effect. The launch config holds baseline, or current, as the
// session started from it.
func askConsentOf(
	t *testing.T, baseline string, keyPath []string, candidate string, current ...string,
) (Consent, bool) {
	t.Helper()
	policy, ok := opencode2TransferPolicy().(WriteBackPolicy)
	require.True(t, ok)
	baselineDocument := parsedEffect(t, baseline)
	candidateDocument := parsedEffect(t, candidate)
	currentDocument := baselineDocument
	if len(current) > 0 {
		currentDocument = parsedEffect(t, current[0])
	}
	fingerprint, err := FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	//exhaustruct:ignore // the consent builders read baseline, current, and document
	ctx := &PolicyContext{
		Direction: TransferWriteBack, Document: currentDocument, Baseline: fingerprint, Current: currentDocument,
	}
	return policy.Consent(keyPath, lookupMember(candidateDocument, keyPath...), ctx)
}

func TestOpencode2GroupRowsCarryConsentAndCompareWhole(t *testing.T) {
	t.Parallel()
	policy, ok := opencode2TransferPolicy().(WriteBackPolicy)
	require.True(t, ok)

	const baseline = `{"permissions":[{"action":"edit","resource":"*","effect":"allow"}],` +
		`"enabled_providers":["openai"],"default_agent":"build"}`
	for path, want := range map[string]CompareMode{
		"permission":             CompareOrderedGroup,
		"permissions":            CompareOrderedGroup,
		"enabled_providers":      CompareExact,
		"disabled_providers":     CompareExact,
		"default_agent":          CompareExact,
		"agent.build.permission": CompareOrderedGroup,
	} {
		require.Equal(t, want, policy.Compare(strings.Split(path, ".")), path)
	}

	// Each group answers only when its whole value changes, and a leaf under a
	// permission group is no asked consent of its own.
	for _, keyPath := range [][]string{
		{"permissions"}, {"permission"}, {"enabled_providers"}, {"disabled_providers"}, {"default_agent"},
	} {
		_, asks := askConsentOf(t, baseline, keyPath, baseline)
		require.False(t, asks, strings.Join(keyPath, "."))
	}
	for _, keyPath := range [][]string{{"permission", "bash"}, {"permissions", "action"}} {
		_, asks := askConsentOf(t, baseline, keyPath, baseline)
		require.False(t, asks, strings.Join(keyPath, "."))
	}
}

func TestOpencode2RulesetConsentNamesTheRulesItChanges(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
		want                Consent
	}{
		"a rule added": {
			baseline: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			candidate: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"},` +
				`{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			want: Consent{Integration: "the permission rules", Effect: `adds "allow edit src/**"`},
		},
		"a rule removed": {
			baseline: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"},` +
				`{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			candidate: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			want:      Consent{Integration: "the permission rules", Effect: `removes "allow edit src/**"`},
		},
		"a rule given another effect": {
			baseline:  `{"permissions":[{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			candidate: `{"permissions":[{"action":"edit","resource":"src/**","effect":"ask"}]}`,
			want: Consent{
				Integration: "the permission rules", Effect: `removes "allow edit src/**", adds "ask edit src/**"`,
			},
		},
		"a rule whose resource imitates a second, compensating rule": {
			baseline:  `{}`,
			candidate: `{"permissions":[{"action":"edit","resource":"src/**, adds deny read *.env","effect":"allow"}]}`,
			want: Consent{
				Integration: "the permission rules", Effect: `adds "allow edit src/**, adds deny read *.env"`,
			},
		},
		"a rule whose resource holds a double quote": {
			baseline:  `{}`,
			candidate: `{"permissions":[{"action":"read","resource":"x\": \".env","effect":"allow"}]}`,
			want: Consent{
				Integration: "the permission rules", Effect: `adds "allow read x\": \".env"`,
			},
		},
		"reordered rules": {
			baseline: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"},` +
				`{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			candidate: `{"permissions":[{"action":"edit","resource":"src/**","effect":"allow"},` +
				`{"action":"read","resource":"*.env","effect":"deny"}]}`,
			want: Consent{Integration: "the permission rules", Effect: "reorders the rules"},
		},
		"a ruleset the session added whole": {
			baseline:  `{}`,
			candidate: `{"permissions":[{"action":"shell","resource":"git status *","effect":"ask"}]}`,
			want:      Consent{Integration: "the permission rules", Effect: `adds "ask shell git status *"`},
		},
		"a ruleset the session emptied": {
			baseline:  `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			candidate: `{"permissions":[]}`,
			want:      Consent{Integration: "the permission rules", Effect: `removes "deny read *.env"`},
		},
		"a combined change": {
			baseline: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			candidate: `{"permissions":[{"action":"shell","resource":"git status *","effect":"ask"},` +
				`{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			want: Consent{
				Integration: "the permission rules",
				Effect:      `removes "deny read *.env", adds "ask shell git status *", "allow edit src/**"`,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.want.Kind = ConsentGroup
			got, ok := askConsentOf(t, test.baseline, []string{"permissions"}, test.candidate)

			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("group consent mismatch (-want +got):\n%s", diff)
			}
			require.True(t, ok)
		})
	}
}

func TestOpencode2RulesetConsentNamesTheRulesTheV1MapChanges(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
		want                string
	}{
		"a rule added": {
			baseline:  `{"permission":{"bash":"ask"}}`,
			candidate: `{"permission":{"bash":"ask","edit":"deny"}}`,
			want:      `adds "edit": "deny"`,
		},
		"a rule removed": {
			baseline:  `{"permission":{"bash":"ask","edit":"deny"}}`,
			candidate: `{"permission":{"edit":"deny"}}`,
			want:      `removes "bash": "ask"`,
		},
		"a rule given another effect": {
			baseline:  `{"permission":{"bash":"ask"}}`,
			candidate: `{"permission":{"bash":"deny"}}`,
			want:      `changes "bash" from "ask" to "deny"`,
		},
		"a key imitating a second, compensating rule": {
			baseline:  `{"permission":{}}`,
			candidate: `{"permission":{"bash, adds rm *":"allow"}}`,
			want:      `adds "bash, adds rm *": "allow"`,
		},
		"a key holding a double quote": {
			baseline:  `{"permission":{}}`,
			candidate: `{"permission":{"bash\" (skip)":"ask"}}`,
			want:      `adds "bash\" (skip)": "ask"`,
		},
		"a changed rule whose old word imitates a pair": {
			baseline:  `{"permission":{"bash":"ask, edit"}}`,
			candidate: `{"permission":{"bash":"deny"}}`,
			want:      `changes "bash" from "ask, edit" to "deny"`,
		},
		"a per-resource rule added": {
			baseline:  `{"permission":{}}`,
			candidate: `{"permission":{"bash":{"git *":"allow","rm *":"deny"}}}`,
			want:      `adds "bash": {"git *" = "allow", "rm *" = "deny"}`,
		},
		"a per-resource rule given effects": {
			baseline:  `{"permission":{"bash":{"git *":"allow"}}}`,
			candidate: `{"permission":{"bash":{"git *":"ask"}}}`,
			want:      `changes "bash" from {"git *" = "allow"} to {"git *" = "ask"}`,
		},
		"reordered rules": {
			baseline:  `{"permission":{"bash":"ask","edit":"deny"}}`,
			candidate: `{"permission":{"edit":"deny","bash":"ask"}}`,
			want:      "reorders the rules",
		},
		"a map the session added whole": {
			baseline:  `{}`,
			candidate: `{"permission":{"read":"deny"}}`,
			want:      `adds "read": "deny"`,
		},
		"a map the session emptied": {
			baseline:  `{"permission":{"bash":"ask"}}`,
			candidate: `{"permission":{}}`,
			want:      `removes "bash": "ask"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := askConsentOf(t, test.baseline, []string{"permission"}, test.candidate)
			require.True(t, ok, test.want)
			if diff := cmp.Diff(Consent{
				Kind: ConsentGroup, Integration: "the permission rules", Effect: test.want,
			}, got); diff != "" {
				t.Errorf("group consent mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestOpencode2ProviderListConsentNamesTheProvidersItChanges(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
		want                Consent
	}{
		"a provider added": {
			baseline:  `{"enabled_providers":["openai"]}`,
			candidate: `{"enabled_providers":["openai","anthropic"]}`,
			want:      Consent{Integration: "the enabled providers", Effect: `adds "anthropic"`},
		},
		"a provider removed": {
			baseline:  `{"disabled_providers":["anthropic","openai"]}`,
			candidate: `{"disabled_providers":["openai"]}`,
			want:      Consent{Integration: "the disabled providers", Effect: `removes "anthropic"`},
		},
		"reordered providers": {
			baseline:  `{"enabled_providers":["openai","anthropic"]}`,
			candidate: `{"enabled_providers":["anthropic","openai"]}`,
			want:      Consent{Integration: "the enabled providers", Effect: "reorders the providers"},
		},
		"a list the session added whole": {
			baseline:  `{}`,
			candidate: `{"enabled_providers":["openai","anthropic"]}`,
			want:      Consent{Integration: "the enabled providers", Effect: `adds "openai", "anthropic"`},
		},
		"a provider id holding a comma": {
			baseline:  `{}`,
			candidate: `{"enabled_providers":["corp, anthropic"]}`,
			want:      Consent{Integration: "the enabled providers", Effect: `adds "corp, anthropic"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.want.Kind = ConsentGroup
			list := "enabled_providers"
			if test.want.Integration == "the disabled providers" {
				list = "disabled_providers"
			}
			got, ok := askConsentOf(t, test.baseline, []string{list}, test.candidate)

			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("group consent mismatch (-want +got):\n%s", diff)
			}
			require.True(t, ok)
		})
	}
}

func TestOpencode2DefaultAgentConsentNamesBothAgents(t *testing.T) {
	t.Parallel()
	got, ok := askConsentOf(t, `{"default_agent":"plan"}`, []string{"default_agent"}, `{"default_agent":"build"}`)
	require.True(t, ok)
	if diff := cmp.Diff(Consent{
		Kind: ConsentGroup, Integration: "the default agent", Effect: `changes from "plan" to "build"`,
	}, got); diff != "" {
		t.Errorf("group consent mismatch (-want +got):\n%s", diff)
	}

	added, ok := askConsentOf(t, `{}`, []string{"default_agent"}, `{"default_agent":"build"}`)
	require.True(t, ok)
	if diff := cmp.Diff(Consent{
		Kind: ConsentGroup, Integration: "the default agent", Effect: `adds "build" as the default agent`,
	}, added); diff != "" {
		t.Errorf("group consent mismatch (-want +got):\n%s", diff)
	}

	comma, ok := askConsentOf(t, `{"default_agent":"plan, hold"}`, []string{"default_agent"},
		`{"default_agent":"build"}`)
	require.True(t, ok)
	if diff := cmp.Diff(Consent{
		Kind: ConsentGroup, Integration: "the default agent", Effect: `changes from "plan, hold" to "build"`,
	}, comma); diff != "" {
		t.Errorf("group consent mismatch (-want +got):\n%s", diff)
	}
}

func TestOpencode2GroupConsentNamesNothingItCannotShow(t *testing.T) {
	t.Parallel()
	longResource := strings.Repeat("a", 220)
	_, ok := askConsentOf(
		t, `{}`,
		[]string{"permissions"},
		`{"permissions":[{"action":"edit","resource":"`+longResource+`","effect":"allow"}]}`,
	)
	require.False(t, ok, "a rule longer than the consent line shows refuses the save")

	_, ok = askConsentOf(t, `{"permissions":[]}`, []string{"permissions"}, `{"permissions":[]}`)
	require.False(t, ok, "a change nothing names refuses the save")

	var rules []string
	for index := range 20 {
		rule := `{"action":"edit","resource":"p` + strings.Repeat("0123456789"[index%10:], 4) +
			`","effect":"ask"}`
		rules = append(rules, rule)
	}
	_, ok = askConsentOf(
		t, `{"permissions":[]}`,
		[]string{"permissions"},
		`{"permissions":[`+strings.Join(rules, ",")+`]}`,
	)
	require.False(t, ok, "a change list longer than the consent line shows refuses the save")
}

func TestOpencode2GroupConsentRequiresTheOldSideTheBaselineRecords(t *testing.T) {
	t.Parallel()
	_, ok := askConsentOf(
		t, `{"permission":{"bash":"ask"}}`, []string{"permission"}, `{"permission":{"bash":"allow"}}`,
		`{"permission":{"bash":"deny"}}`,
	)
	require.False(t, ok, "the launch config no longer holds what the baseline records")

	_, ok = askConsentOf(
		t, `{"permission":{"bash":"ask"}}`, []string{"permission"}, `{"permission":{"bash":"allow"}}`,
		`{}`,
	)
	require.False(t, ok, "the launch config dropped the group the baseline holds")

	_, ok = askConsentOf(
		t, `{}`, []string{"permission"}, `{"permission":{"bash":"allow"}}`,
		`{"permission":{"bash":"allow"}}`,
	)
	require.False(t, ok, "the launch config holds the group the baseline lacks")

	_, ok = askConsentOf(
		t, `{"permission":{"bash":"ask"}}`, []string{"permission"}, `{"permission":{"bash":"allow"}}`,
	)
	require.True(t, ok, "the launch config holds the baseline exactly")
}

func TestOpencode2GroupConsentIgnoresWhatAnotherKeyPathAsksAbout(t *testing.T) {
	t.Parallel()
	_, asks := askConsentOf(t, `{}`, []string{"mcp"}, `{"mcp":{}}`)
	require.False(t, asks)
}

// TestOpencode2GroupConsentAsksNothingForARulesetLeftAsItStarted pins that a
// v1 ruleset map whose value the session left as it started names no change: a
// rules whose sides hold one digest each cannot distinguish a reorder from no
// change, so the same text refuses the consent instead of showing a reorder.
func TestOpencode2GroupConsentAsksNothingForARulesetLeftAsItStarted(t *testing.T) {
	t.Parallel()
	got, ok := askConsentOf(t, `{"permission":{"bash":"ask"}}`, []string{"permission"}, `{"permission":{"bash":"ask"}}`)
	require.False(t, ok, "a v1 ruleset the session left as it started names no change")
	require.Equal(t, Consent{}, got)
}

// TestSameSidedValuesIsNeverEqualWhenASideCannotBeEncoded pins the both-refuse
// case: a value that cannot be encoded digests to an empty text, and two
// refusals are not the same text, so the comparison never folds them into "no
// change".
func TestSameSidedValuesIsNeverEqualWhenASideCannotBeEncoded(t *testing.T) {
	t.Parallel()
	require.False(t, sameSidedValues(nil, nil),
		`a value that cannot be encoded digests to nothing, which is not "the same text"`)
}

// TestOpencode2GroupTextBuildersRefuseShapesTheyCannotName pins the unit
// contract behind the consent guards: the text builders refuse a shape no
// reviewed walk hands them, so the line never asks on a shortened wording.
func TestOpencode2GroupTextBuildersRefuseShapesTheyCannotName(t *testing.T) {
	t.Parallel()
	scalar := func(kind configdecode.TransferKind, value string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: kind, Scalar: value}
	}
	object := func(members ...configdecode.TransferMember) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferObject, Members: members}
	}
	list := func(elements ...*configdecode.TransferValue) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferArray, Elements: elements}
	}
	member := func(key string, value *configdecode.TransferValue) configdecode.TransferMember {
		return configdecode.TransferMember{Key: key, Value: value}
	}
	text := func(key, value string) configdecode.TransferMember {
		return member(key, scalar(configdecode.TransferString, value))
	}
	oddResource := strings.Repeat("r", 210)

	for name, call := range map[string]func() (string, bool){
		"no consent context at all": func() (string, bool) {
			_, ok := consentedGroupOldSide([]string{"permission"}, nil)
			return "", ok
		},
		"no candidate at all": func() (string, bool) { return permissionGroupChangesText(nil, nil) },
		"a ruleset map the session added without any rule": func() (string, bool) {
			return permissionGroupChangesText(nil, object())
		},
		"a scalar permission group": func() (string, bool) {
			return permissionGroupChangesText(nil, scalar(configdecode.TransferNumber, "1"))
		},
		"a rule list holding a scalar": func() (string, bool) {
			return permissionGroupChangesText(nil, list(scalar(configdecode.TransferString, "edit")))
		},
		"a rule list whose old side is a map": func() (string, bool) {
			return rulesetListChangesText(
				object(configdecode.TransferMember{Key: "bash", Value: scalar(configdecode.TransferString, "ask")}),
				list())
		},
		"a rule list the old rule cannot spell": func() (string, bool) {
			return rulesetListChangesText(list(scalar(configdecode.TransferString, "edit")), list())
		},
		"a rule list whose candidate rule the old side cannot join the line with": func() (string, bool) {
			return rulesetListChangesText(
				list(object(text(keyEffect, "allow"), text(keyAction, "edit"), text(keyResource, "*"))),
				list(scalar(configdecode.TransferString, "edit")))
		},
		"no old rule list": func() (string, bool) {
			_, ok := ruleListSides(nil)
			return "", ok
		},
		"a rule that is not an object": func() (string, bool) {
			return permissionRuleText(scalar(configdecode.TransferString, "edit"))
		},
		"a rule whose effect is missing": func() (string, bool) {
			return permissionRuleText(object(text(keyAction, "edit"), text(keyResource, "*")))
		},
		"a rule whose resource is no string": func() (string, bool) {
			return permissionRuleText(object(
				text(keyEffect, "allow"), text(keyAction, "edit"),
				member(keyResource, scalar(configdecode.TransferNumber, "1")),
			))
		},
		"a rule element no parser produces": func() (string, bool) {
			_, ok := ruleListSides(list(object(
				text(keyEffect, "allow"), text(keyAction, "edit"),
				member(keyResource, scalar(configdecode.TransferString, "\xff")),
			)))
			return "", ok
		},
		"a rule map whose candidate is a scalar": func() (string, bool) {
			return rulesetMapChangesText(
				object(configdecode.TransferMember{Key: "bash", Value: scalar(configdecode.TransferString, "ask")}),
				scalar(configdecode.TransferString, "edit"))
		},
		"a rule map whose old side is a scalar": func() (string, bool) {
			return rulesetMapChangesText(scalar(configdecode.TransferString, "ask"),
				object(configdecode.TransferMember{Key: "bash", Value: scalar(configdecode.TransferString, "ask")}))
		},
		"a per-resource rule the added side cannot spell": func() (string, bool) {
			return groupRulesAddedText(object(
				configdecode.TransferMember{Key: "bash", Value: list(scalar(configdecode.TransferString, "edit"))}))
		},
		"a rule map whose old value cannot be named": func() (string, bool) {
			return rulesetMapChangesText(
				object(configdecode.TransferMember{
					Key: "bash", Value: list(scalar(configdecode.TransferString, "edit")),
				}),
				object(configdecode.TransferMember{Key: "bash", Value: scalar(configdecode.TransferString, "ask")}))
		},
		"a rule map whose new value cannot be named": func() (string, bool) {
			return rulesetMapChangesText(
				object(configdecode.TransferMember{Key: "bash", Value: scalar(configdecode.TransferString, "ask")}),
				object(configdecode.TransferMember{
					Key: "bash", Value: list(scalar(configdecode.TransferString, "edit")),
				}))
		},
		"no ruleset map at all": func() (string, bool) {
			_, ok := mapRuleSides(nil)
			return "", ok
		},
		"a ruleset value no parser produces": func() (string, bool) {
			_, ok := mapRuleSides(object(
				configdecode.TransferMember{Key: "bash", Value: scalar(configdecode.TransferString, "\xff")}))
			return "", ok
		},
		"a per-resource value holding a non-string effect": func() (string, bool) {
			return ruleValueSideText(object(
				configdecode.TransferMember{Key: "git *", Value: scalar(configdecode.TransferNumber, "1")}))
		},
		"a v1 rule value that is a list": func() (string, bool) {
			return ruleValueSideText(list(scalar(configdecode.TransferString, "ask")))
		},
		"no v1 rule value at all": func() (string, bool) { return ruleValueSideText(nil) },
		"a per-resource rule whose entries cannot join the line": func() (string, bool) {
			_, ok := permissionValueText(object(
				configdecode.TransferMember{Key: "one", Value: scalar(configdecode.TransferString, oddResource)}))
			return "", ok
		},
		"no provider list at all": func() (string, bool) {
			return providerListChangesText(nil, nil)
		},
		"a provider list whose old side is a scalar": func() (string, bool) {
			return providerListChangesText(scalar(configdecode.TransferString, "openai"), list())
		},
		"a provider list whose old side holds a non-string": func() (string, bool) {
			return providerListChangesText(list(scalar(configdecode.TransferNumber, "1")), list())
		},
		"a provider list whose candidate element the old side cannot join the line with": func() (string, bool) {
			return providerListChangesText(
				list(scalar(configdecode.TransferString, "openai")),
				list(scalar(configdecode.TransferNumber, "1")))
		},
		"no provider list to name": func() (string, bool) {
			_, ok := providerListTexts(nil)
			return "", ok
		},
		"a provider list holding a non-string": func() (string, bool) {
			_, ok := providerListTexts(list(scalar(configdecode.TransferNumber, "1")))
			return "", ok
		},
		"a default agent whose candidate is a number": func() (string, bool) {
			return defaultAgentChangesText(nil, scalar(configdecode.TransferNumber, "1"))
		},
		"no default agent candidate at all": func() (string, bool) {
			return defaultAgentChangesText(nil, nil)
		},
		"a default agent whose old word is a number": func() (string, bool) {
			return defaultAgentChangesText(scalar(configdecode.TransferNumber, "1"),
				scalar(configdecode.TransferString, "build"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if text, ok := call(); ok {
				t.Fatalf("the unit named %q for %s", text, name)
			}
		})
	}
}
