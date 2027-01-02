package transfer

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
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
			want: Consent{Integration: "the permission rules", Effect: "adds allow edit src/**"},
		},
		"a rule removed": {
			baseline: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"},` +
				`{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			candidate: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			want:      Consent{Integration: "the permission rules", Effect: "removes allow edit src/**"},
		},
		"a rule given another effect": {
			baseline:  `{"permissions":[{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			candidate: `{"permissions":[{"action":"edit","resource":"src/**","effect":"ask"}]}`,
			want: Consent{
				Integration: "the permission rules", Effect: "removes allow edit src/**, adds ask edit src/**",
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
			want:      Consent{Integration: "the permission rules", Effect: "adds ask shell git status *"},
		},
		"a ruleset the session emptied": {
			baseline:  `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			candidate: `{"permissions":[]}`,
			want:      Consent{Integration: "the permission rules", Effect: "removes deny read *.env"},
		},
		"a combined change": {
			baseline: `{"permissions":[{"action":"read","resource":"*.env","effect":"deny"}]}`,
			candidate: `{"permissions":[{"action":"shell","resource":"git status *","effect":"ask"},` +
				`{"action":"edit","resource":"src/**","effect":"allow"}]}`,
			want: Consent{
				Integration: "the permission rules",
				Effect:      "removes deny read *.env, adds ask shell git status *, allow edit src/**",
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
			want:      "adds edit: deny",
		},
		"a rule removed": {
			baseline:  `{"permission":{"bash":"ask","edit":"deny"}}`,
			candidate: `{"permission":{"edit":"deny"}}`,
			want:      "removes bash: ask",
		},
		"a rule given another effect": {
			baseline:  `{"permission":{"bash":"ask"}}`,
			candidate: `{"permission":{"bash":"deny"}}`,
			want:      "changes bash from ask to deny",
		},
		"a per-resource rule added": {
			baseline:  `{"permission":{}}`,
			candidate: `{"permission":{"bash":{"git *":"allow","rm *":"deny"}}}`,
			want:      "adds bash: {git * = allow, rm * = deny}",
		},
		"a per-resource rule given effects": {
			baseline:  `{"permission":{"bash":{"git *":"allow"}}}`,
			candidate: `{"permission":{"bash":{"git *":"ask"}}}`,
			want:      "changes bash from {git * = allow} to {git * = ask}",
		},
		"reordered rules": {
			baseline:  `{"permission":{"bash":"ask","edit":"deny"}}`,
			candidate: `{"permission":{"edit":"deny","bash":"ask"}}`,
			want:      "reorders the rules",
		},
		"a map the session added whole": {
			baseline:  `{}`,
			candidate: `{"permission":{"read":"deny"}}`,
			want:      "adds read: deny",
		},
		"a map the session emptied": {
			baseline:  `{"permission":{"bash":"ask"}}`,
			candidate: `{"permission":{}}`,
			want:      "removes bash: ask",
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
			want:      Consent{Integration: "the enabled providers", Effect: "adds anthropic"},
		},
		"a provider removed": {
			baseline:  `{"disabled_providers":["anthropic","openai"]}`,
			candidate: `{"disabled_providers":["openai"]}`,
			want:      Consent{Integration: "the disabled providers", Effect: "removes anthropic"},
		},
		"reordered providers": {
			baseline:  `{"enabled_providers":["openai","anthropic"]}`,
			candidate: `{"enabled_providers":["anthropic","openai"]}`,
			want:      Consent{Integration: "the enabled providers", Effect: "reorders the providers"},
		},
		"a list the session added whole": {
			baseline:  `{}`,
			candidate: `{"enabled_providers":["openai","anthropic"]}`,
			want:      Consent{Integration: "the enabled providers", Effect: "adds openai, anthropic"},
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
		Kind: ConsentGroup, Integration: "the default agent", Effect: "changes from plan to build",
	}, got); diff != "" {
		t.Errorf("group consent mismatch (-want +got):\n%s", diff)
	}

	added, ok := askConsentOf(t, `{}`, []string{"default_agent"}, `{"default_agent":"build"}`)
	require.True(t, ok)
	if diff := cmp.Diff(Consent{
		Kind: ConsentGroup, Integration: "the default agent", Effect: "adds build as the default agent",
	}, added); diff != "" {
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
