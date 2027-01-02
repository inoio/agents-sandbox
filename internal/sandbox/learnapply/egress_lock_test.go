package learnapply

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// excludableLockFinding is the egress lock the dialog numbers: it used
// used.example and telemetry.example and keeps login.example for the agent, so
// a user can leave the telemetry host out by its number.
func excludableLockFinding() analyser.Finding {
	finding := analysedLockFinding()
	finding.Evidence.Destinations = []string{"used.example", "telemetry.example"}
	finding.Evidence.Denied = []string{"evil.example"}
	allow := finding.Writes[1].ConfigKey()
	allow.Value = []string{"already.example", "login.example", "old.example", "telemetry.example", "used.example"}
	allow.LoginHosts = []string{"login.example"}
	allow.AddEntries = []string{"login.example", "telemetry.example", "used.example"}
	return finding
}

// errNoScriptedAnswer is the input error the mock returns once its answer
// queue is used up; tests assert it as the failure's cause.
var errNoScriptedAnswer = errors.New("no scripted answer")

// modifyUI returns an interactive UI whose Select answers modify and whose
// Input answers come from the returned queue. prompts captures every prompt it was asked.
func modifyUI() (*termiotest.Mock, *[]string, *[]string) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	prompts := []string{}
	var queue []string
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, question)
		return modifyFindingKey, nil
	}
	ui.InputFn = func(prompt, _ string) (string, error) {
		prompts = append(prompts, prompt)
		if len(queue) == 0 {
			return "", errNoScriptedAnswer
		}
		answer := queue[0]
		queue = queue[1:]
		return answer, nil
	}
	return ui, &prompts, &queue
}

// lockAllowOf returns the additive allow-list write of a lock finding, as
// askApply hands it to the dialog.
func lockAllowOf(finding analyser.Finding) *analyser.ConfigKeyWrite {
	allow, ok := egressAllowWriteOf(finding)
	if !ok {
		return nil
	}
	return allow
}

// wroteSharedEgressAllow reads the shared network.egress-allow list the
// per-slug config holds after a lock is written.
func wroteSharedEgressAllow(t *testing.T, cp configpaths.ConfigPaths) []string {
	t.Helper()
	resolver, err := viperconfig.NewResolver(nil, cp, testSlug)
	require.NoError(t, err)
	cfg := resolver.Config()
	return cfg.Network.EgressAllow
}

// TestWithEgressExceptionsCarvesTheNumberedHosts pins that an accepted Modify
// takes the hosts the user left out of the additive write. A fully emptied entry list stays additive, so the planner
// re-resolves the list instead of writing the analysed one.
func TestWithEgressExceptionsCarvesTheNumberedHosts(t *testing.T) {
	finding := excludableLockFinding()
	sourceAllow := finding.Writes[1].ConfigKey()

	carvedFinding := withEgressExceptions(finding, []string{"telemetry.example"})
	carved := carvedFinding.Writes[1].ConfigKey()
	require.Equal(t, []string{"login.example", "used.example"}, carved.AddEntries)
	require.Equal(t, []string{"login.example"}, carved.LoginHosts, "the carve leaves the login list to the planner")

	emptiedFinding := withEgressExceptions(finding, []string{"used.example", "telemetry.example", "login.example"})
	emptied := emptiedFinding.Writes[1].ConfigKey()
	require.NotNil(t, emptied.AddEntries)
	require.Empty(t, emptied.AddEntries)

	require.Same(t, sourceAllow, finding.Writes[1].ConfigKey(),
		"the carve works on clipped-on writes and the finding it was derived from keeps its own")
	require.Equal(t, []string{"login.example", "telemetry.example", "used.example"}, sourceAllow.AddEntries,
		"and its entries are unchanged")
}

// TestCarveEgressPlansCutsTheExcludedHosts pins that an accepted Modify takes
// the excluded hosts off the resolved plans the user reviewed: the list the
// write adds, the list to write, and the login hosts lose only the excluded
// hosts, while a write that adds nothing stays as it was and a plan's note is
// untouched.
func TestCarveEgressPlansCutsTheExcludedHosts(t *testing.T) {
	allow := plannedWrite{
		write: analyser.Write{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.ConfigKeyWrite{
				Key: analyser.EgressAllowKey,
				Value: []string{
					"already.example",
					"login.example",
					"old.example",
					"telemetry.example",
					"used.example",
				},
				LoginHosts: []string{"login.example"},
				AddEntries: []string{"login.example", "telemetry.example", "used.example"},
			},
		},
		dir: "dir", secretValue: "", note: "a kept note",
	}
	profile := plannedWrite{
		write: analyser.Write{
			Scope:  analyser.ScopePerSlugUser,
			Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"},
		},
		dir:         "dir",
		secretValue: "",
		note:        "",
	}
	plans := []plannedWrite{profile, allow}

	carveEgressPlans(plans, []string{"telemetry.example", "login.example"})

	sawProfile := plans[0].write.ConfigKey()
	require.Equal(t, "none", sawProfile.Value, "a write that adds nothing is not carved")
	require.Nil(t, sawProfile.AddEntries)
	sawAllow := plans[1].write.ConfigKey()
	require.Equal(t, []string{"used.example"}, sawAllow.AddEntries)
	require.Equal(t, []string{"already.example", "old.example", "used.example"}, sawAllow.Value)
	require.Nil(t, sawAllow.LoginHosts, "the planner writes no login list when nothing is kept")
	require.Equal(t, "a kept note", plans[1].note, "the carve changes the lists, not the plan's note")
}

// TestCarveEgressPlansMatchesThePlannersReresolution pins that carving the
// resolved plans yields exactly what re-resolving the carved finding would:
// the write the user accepted is planned once against the state it holds now,
// so the plan comparison that guards the write must see the carve and the
// planner agree for every carve of the lock's entries.
func TestCarveEgressPlansMatchesThePlannersReresolution(t *testing.T) {
	for _, excluded := range [][]string{
		{"login.example"},
		{"used.example"},
		{"telemetry.example"},
		{"used.example", "telemetry.example", "login.example"},
	} {
		configpathstest.WithMockConfigPaths(t)
		withNetworkEnvUnset(t)
		cp := configpaths.Get()
		writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
		opts := ApplyOptions{Paths: cp, Slug: testSlug, Mode: options.ModeRun}

		plans, _, err := planWrites(excludableLockFinding(), opts, newApplyBatch(nil))
		require.NoError(t, err)
		carvedPlans := append([]plannedWrite(nil), plans...)
		carveEgressPlans(carvedPlans, excluded)

		current, _, err := planWrites(withEgressExceptions(excludableLockFinding(), excluded), opts, newApplyBatch(nil))
		require.NoError(t, err)

		diff := cmp.Diff(current, carvedPlans, cmp.AllowUnexported(plannedWrite{}))
		if diff != "" {
			t.Errorf("carving the plans for %v differs from re-resolving the carved finding:\n%s", excluded, diff)
		}
	}
}

// TestNumberedDestinationsNumbersTheHostsItAdds pins that the dialog numbers
// exactly the hosts the write adds, in the order rendered: used destinations
// first, then the login hosts kept for the agent, one number each; the entries
// already allowed and the denied destinations stay unnumbered. Shapes without
// content stay unlisted: no observed destinations, an uncounted observation,
// and no denied destination render no header, no request count, and no block.
func TestNumberedDestinationsNumbersTheHostsItAdds(t *testing.T) {
	for _, tc := range []struct {
		name         string
		finding      func() analyser.Finding
		wantNumbered []string
		wantLines    []string
	}{
		{
			name:         "numbered in the order rendered",
			finding:      excludableLockFinding,
			wantNumbered: []string{"used.example", "telemetry.example", "login.example"},
			wantLines: []string{
				"Allowed (1 requests observed by the proxy):",
				"  1. used.example",
				"  2. telemetry.example",
				"  3. login.example (kept for the agent's login)",
				"  = already.example (already allowed)",
				"  = old.example (already allowed)",
				"Denied, not allowed:",
				"  - evil.example",
			},
		},
		{
			name: "without observed destinations there is no Allowed header",
			finding: func() analyser.Finding {
				finding := excludableLockFinding()
				finding.Evidence.Destinations = nil
				allow := finding.Writes[1].ConfigKey()
				allow.AddEntries = []string{"login.example"}
				return finding
			},
			wantNumbered: []string{"login.example"},
			wantLines: []string{
				"  1. login.example (kept for the agent's login)",
				"  = already.example (already allowed)",
				"  = old.example (already allowed)",
				"  = telemetry.example (already allowed)",
				"  = used.example (already allowed)",
				"Denied, not allowed:",
				"  - evil.example",
			},
		},
		{
			name: "an uncounted observation shows no request count and no denied block",
			finding: func() analyser.Finding {
				finding := excludableLockFinding()
				finding.Evidence.Count = 0
				finding.Evidence.Destinations = []string{"telemetry.example"}
				finding.Evidence.Denied = nil
				allow := finding.Writes[1].ConfigKey()
				allow.AddEntries = []string{"telemetry.example"}
				allow.LoginHosts = nil
				allow.Value = []string{"telemetry.example", "b.example"}
				return finding
			},
			wantNumbered: []string{"telemetry.example"},
			wantLines: []string{
				"Allowed (observed by the proxy):",
				"  1. telemetry.example",
				"  = b.example (already allowed)",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finding := tc.finding()
			allow, ok := egressAllowWriteOf(finding)
			require.True(t, ok)
			numbered, lines := numberedDestinations(finding.Evidence, allow)

			require.Equal(t, tc.wantLines, lines)
			require.Equal(t, tc.wantNumbered, numbered)
		})
	}
}

// TestEgressLockPromptTitlesTheDialogAndClosesWithABlank pins the dialog shape:
// the scanner's title starts with a capital, the host list separates with an
// empty line before the question, the plan note is shown, and the write texts
// the list replaces are not in it.
func TestEgressLockPromptTitlesTheDialogAndClosesWithABlank(t *testing.T) {
	finding := excludableLockFinding()
	finding.Evidence.Summary = "lock codex's egress to the destinations this session used"
	allow, ok := egressAllowWriteOf(finding)
	require.True(t, ok)
	_, lines := numberedDestinations(finding.Evidence, allow)

	prompt := egressLockPrompt(finding.Evidence, lines, []string{notAdmittedNote([]string{"login.example"})})

	require.True(t, strings.HasPrefix(prompt, "Lock codex's egress to the destinations this session used"), prompt)
	require.Contains(t, prompt, notAdmittedNote([]string{"login.example"}))
	require.Contains(t, prompt, "\n\nApply this change?")
	require.NotContains(t, prompt, "\n\nlock codex's egress")
	require.NotContains(t, prompt, "creation-only")
	require.NotContains(t, prompt, "every clone of the remote")
	require.NotContains(t, prompt, "per-slug user config")
	require.NotContains(t, prompt, "TLS interception")
	require.NotContains(t, prompt, "takes effect the next time the VM is created")
}

// TestAskEgressLockOffersApplyModifyAndSkip pins the choice list of the lock
// dialog: Apply accepts all and is the default; Modify reads the exceptions;
// Skip declines. A lock with nothing the write adds offers no Modify.
func TestAskEgressLockOffersApplyModifyAndSkip(t *testing.T) {
	nothingToAdd := excludableLockFinding()
	nothingToAdd.Evidence.Destinations = nil
	nothingToAdd.Writes[1].ConfigKey().LoginHosts = nil
	nothingToAdd.Writes[1].ConfigKey().AddEntries = nil

	for _, tc := range []struct {
		name     string
		finding  analyser.Finding
		wantKeys []string
	}{
		{
			name:     "a lock that adds hosts offers the three choices",
			finding:  excludableLockFinding(),
			wantKeys: []string{applyFindingKey, modifyFindingKey, skipFindingKey},
		},
		{
			name:     "nothing the write adds offers no Modify",
			finding:  nothingToAdd,
			wantKeys: []string{applyFindingKey, skipFindingKey},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var choices []termio.Choice
			var defaultKey string
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(_ string, offer []termio.Choice, key string) (string, error) {
				choices, defaultKey = offer, key
				return applyFindingKey, nil
			}

			accepted, excluded, err := askEgressLock(ui, tc.finding, lockAllowOf(tc.finding), nil)

			require.NoError(t, err)
			require.True(t, accepted, "a) Apply is the default answer")
			require.Nil(t, excluded)
			keys := make([]string, 0, len(choices))
			for _, choice := range choices {
				require.NotEmpty(t, choice.Description)
				keys = append(keys, choice.Key)
			}
			require.Equal(t, tc.wantKeys, keys)
			require.Equal(t, applyFindingKey, defaultKey)
			for _, choice := range choices {
				switch choice.Key {
				case applyFindingKey:
					require.Equal(t, "Apply (accept all, default)", choice.Label)
					require.Equal(t, "write the proposed change", choice.Description)
				case modifyFindingKey:
					require.Equal(t, "Modify (accept with exceptions, by number)", choice.Label)
					require.Equal(t, "leave hosts out", choice.Description)
				}
			}
		})
	}
}

// TestAskEgressLockSkipsAndAccepts pins that the two plain answers keep their
// meaning over the ordinary apply dialog's.
func TestAskEgressLockSkipsAndAccepts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answer     string
		wantAccept bool
	}{
		{name: "a applies", answer: "a", wantAccept: true},
		{name: "s skips", answer: "s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
				return tc.answer, nil
			}
			accepted, _, err := askEgressLock(ui, excludableLockFinding(), lockAllowOf(excludableLockFinding()), nil)
			require.NoError(t, err)
			require.Equal(t, tc.wantAccept, accepted)
		})
	}
}

// TestAskEgressLockReadsTheExceptionsByNumber pins that Modify's exceptions
// answer accepts space- or comma-separated numbers, deduplicates them, re-reads
// an invalid answer with the problem named, and fails the lock after too many.
// The failure wraps the input error that stopped it, so a retry keeps the
// cause.
func TestAskEgressLockReadsTheExceptionsByNumber(t *testing.T) {
	for _, tc := range []struct {
		name         string
		answers      []string
		wantExcluded []string
		wantErr      string
		wantCause    error
		wantPrompts  []string
	}{
		{
			name:         "space separated",
			answers:      []string{"2 3"},
			wantExcluded: []string{"telemetry.example", "login.example"},
		},
		{
			name:         "comma separated and deduplicated",
			answers:      []string{"2, 2, 1"},
			wantExcluded: []string{"telemetry.example", "used.example"},
		},
		{
			name:         "an empty answer leaves no host out",
			answers:      []string{""},
			wantExcluded: nil,
		},
		{
			name:         "an invalid answer is re-read with the problem named",
			answers:      []string{"none", "2"},
			wantExcluded: []string{"telemetry.example"},
			wantPrompts:  []string{egressExceptionsPrompt, `"none" is not a number from 1 to 3. ` + egressExceptionsPrompt},
		},
		{
			name:         "an out-of-range number is re-read",
			answers:      []string{"4", "1"},
			wantExcluded: []string{"used.example"},
			wantPrompts:  []string{egressExceptionsPrompt, `"4" is not a number from 1 to 3. ` + egressExceptionsPrompt},
		},
		{
			name:         "zero is not a number",
			answers:      []string{"0", "2"},
			wantExcluded: []string{"telemetry.example"},
		},
		{
			name:         "a negative number is not one",
			answers:      []string{"-3", "1"},
			wantExcluded: []string{"used.example"},
		},
		{
			name:         "a fourth invalid answer still re-reads",
			answers:      []string{"no", "no", "no", "no", "2"},
			wantExcluded: []string{"telemetry.example"},
		},
		{
			name:    "too many invalid answers fail",
			answers: []string{"no", "no", "no", "no", "no"},
			wantErr: "too many invalid inputs naming the hosts to leave out",
		},
		{
			name:      "end of input fails the lock",
			answers:   nil,
			wantErr:   "ask which hosts to leave out",
			wantCause: errNoScriptedAnswer,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui, prompts, queue := modifyUI()
			*queue = tc.answers

			accepted, excluded, err := askEgressLock(
				ui,
				excludableLockFinding(),
				lockAllowOf(excludableLockFinding()),
				nil,
			)

			if tc.wantErr != "" {
				require.Error(t, err)
				require.False(t, accepted)
				require.Nil(t, excluded)
				require.Contains(t, err.Error(), tc.wantErr)
				if tc.wantCause != nil {
					require.ErrorIs(t, err, tc.wantCause, "the failure wraps the input error as its cause")
				}
				return
			}
			require.NoError(t, err)
			require.True(t, accepted)
			require.Equal(t, tc.wantExcluded, excluded)
			if len(tc.wantPrompts) > 0 {
				asked := (*prompts)[1:]
				require.Equal(t, tc.wantPrompts, asked)
			}
		})
	}
}

// TestAskEgressLockReportsThePromptErrorAndAnUnknownAnswer pins that a failed
// select question fails the lock (never an acceptance, with the prompt error
// kept as the cause), and a scripted answer neither the dialog offered nor the
// plain ones declines it, as Select's invalid retry would.
func TestAskEgressLockReportsThePromptErrorAndAnUnknownAnswer(t *testing.T) {
	selectErr := errors.New("select boom")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		return "", selectErr
	}
	accepted, _, err := askEgressLock(ui, excludableLockFinding(), lockAllowOf(excludableLockFinding()), nil)
	require.Error(t, err)
	require.False(t, accepted, "a failed dialog is never read as an acceptance")
	require.ErrorIs(t, err, selectErr, "the wrap keeps the prompt error as the cause")
	require.Contains(t, err.Error(), "ask to apply the lock")
	require.Contains(t, err.Error(), "select boom")

	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		return "q", nil
	}
	accepted, excluded, err := askEgressLock(ui, excludableLockFinding(), lockAllowOf(excludableLockFinding()), nil)
	require.NoError(t, err)
	require.False(t, accepted)
	require.Nil(t, excluded)
}

// TestCapitalizeKeepsAnEmptySummary pins the title helper on a finding without
// one: the dialog stays without a title line rather than holding a stray
// character.
func TestCapitalizeKeepsAnEmptySummary(t *testing.T) {
	require.Empty(t, capitalize(""))
}
