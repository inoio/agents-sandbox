package learnapply

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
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

// modifyUI returns an interactive UI whose Select answers modify and whose
// Input answers come from queue. prompts captures every prompt it was asked.
func modifyUI(answers ...string) (*termiotest.Mock, *[]string, *[]string) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	prompts := []string{}
	queue := answers
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, question)
		return modifyFindingKey, nil
	}
	ui.InputFn = func(prompt, _ string) (string, error) {
		prompts = append(prompts, prompt)
		if len(queue) == 0 {
			return "", errors.New("no scripted answer")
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
// takes the hosts the user left out of the additive write, matched without
// regard to case. A fully emptied entry list stays additive, so the planner
// re-resolves the list instead of writing the analysed one.
func TestWithEgressExceptionsCarvesTheNumberedHosts(t *testing.T) {
	allow := excludableLockFinding().Writes[1].ConfigKey()

	finding := withEgressExceptions(excludableLockFinding(), []string{"telemetry.example"})
	carved := finding.Writes[1].ConfigKey()
	require.Equal(t, []string{"login.example", "used.example"}, carved.AddEntries)
	require.Equal(t, []string{"login.example"}, carved.LoginHosts, "the carve leaves the login list to the planner")

	emptied := withEgressExceptions(
		excludableLockFinding(),
		[]string{"used.example", "TELEMETRY.EXAMPLE", "login.example"},
	).Writes[1].ConfigKey()
	require.NotNil(t, emptied.AddEntries)
	require.Empty(t, emptied.AddEntries)
	require.Equal(t, []string{"login.example", "telemetry.example", "used.example"}, allow.AddEntries,
		"the carve never mutates the finding it was derived from")
}

// TestNumberedDestinationsNumbersTheHostsItAdds pins that the dialog numbers
// exactly the hosts the write adds, in the order rendered: used destinations
// first, then the login hosts kept for the agent, one number each; the entries
// already allowed and the denied destinations stay unnumbered.
func TestNumberedDestinationsNumbersTheHostsItAdds(t *testing.T) {
	finding := excludableLockFinding()
	allow, ok := egressAllowWriteOf(finding)
	require.True(t, ok)
	numbered, lines := numberedDestinations(finding.Evidence, allow)

	require.Equal(t, []string{"used.example", "telemetry.example", "login.example"}, numbered)
	joined := strings.Join(lines, "\n")
	require.Contains(t, joined, "Allowed (1 requests observed by the proxy):")
	for _, want := range []string{
		"  1. used.example",
		"  2. telemetry.example",
		"  3. login.example (kept for the agent's login)",
		"  = already.example (already allowed)",
		"  = old.example (already allowed)",
		"Denied, not allowed:",
		"  - evil.example",
	} {
		require.Contains(t, joined, want)
	}
}

// TestNumberedDestinationsNumbersAUsedLoginHostOnce pins that a host the
// session used and the agent logs in at takes one number and renders both of
// its lines.
func TestNumberedDestinationsNumbersAUsedLoginHostOnce(t *testing.T) {
	finding := excludableLockFinding()
	finding.Evidence.Destinations = []string{"login.example", "unused.example"}
	allow, ok := egressAllowWriteOf(finding)
	require.True(t, ok)
	numbered, lines := numberedDestinations(finding.Evidence, allow)

	require.Equal(t, []string{"login.example", "unused.example"}, numbered)
	joined := strings.Join(lines, "\n")
	require.Contains(t, joined, "  1. login.example")
	require.Contains(t, joined, "  + login.example (kept for the agent's login)")
	require.NotContains(t, joined, "  2. login.example")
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

// captureSelectUI wraps a mock so askEgressLock sees its choices and default
// through it (the mock implements the exceptionsUI capability too).
func captureSelectUI(ui *termiotest.Mock, choices *[]termio.Choice, defaultKey *string) *termiotest.Mock {
	ui.SelectFn = func(question string, offer []termio.Choice, key string) (string, error) {
		*choices = offer
		*defaultKey = key
		return applyFindingKey, nil
	}
	return ui
}

// TestAskEgressLockOffersApplyModifyAndSkip pins the choice list of the lock
// dialog: Apply accepts all and is the default; Modify reads the exceptions;
// Skip declines. A UI that cannot read the exceptions offers only Apply and
// Skip, and a lock with nothing the write adds offers no Modify either.
func TestAskEgressLockOffersApplyModifyAndSkip(t *testing.T) {
	nothingToAdd := excludableLockFinding()
	nothingToAdd.Evidence.Destinations = nil
	nothingToAdd.Writes[1].ConfigKey().LoginHosts = nil
	nothingToAdd.Writes[1].ConfigKey().AddEntries = nil

	for _, tc := range []struct {
		name           string
		finding        analyser.Finding
		uiWithoutInput bool
		wantKeys       []string
	}{
		{
			name:     "the interactive UI offers the three choices",
			finding:  excludableLockFinding(),
			wantKeys: []string{applyFindingKey, modifyFindingKey, skipFindingKey},
		},
		{
			name:           "a UI without the exceptions input offers Apply and Skip",
			finding:        excludableLockFinding(),
			wantKeys:       []string{applyFindingKey, skipFindingKey},
			uiWithoutInput: true,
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
			var asked selectUI
			mock := &termiotest.Mock{IsInteractiveResult: true}
			if tc.uiWithoutInput {
				asked = selectOnlyUI{choice: func(question string, offer []termio.Choice, key string) (string, error) {
					choices = offer
					defaultKey = key
					return applyFindingKey, nil
				}}
			} else {
				asked = captureSelectUI(mock, &choices, &defaultKey)
			}

			accepted, excluded, err := askEgressLock(asked, tc.finding, lockAllowOf(tc.finding), nil)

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
					require.Equal(t, "leave the numbered hosts out", choice.Description)
				}
			}
		})
	}
}

// selectOnlyUI is a selectUI without the exceptions capability, so a test can
// pin that the Modify choice is not offered for it.
type selectOnlyUI struct {
	choice func(prompt string, choices []termio.Choice, defaultKey string) (string, error)
}

func (u selectOnlyUI) Select(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
	return u.choice(prompt, choices, defaultKey)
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
func TestAskEgressLockReadsTheExceptionsByNumber(t *testing.T) {
	for _, tc := range []struct {
		name         string
		answers      []string
		wantExcluded []string
		wantErr      string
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
			name:    "too many invalid answers fail",
			answers: []string{"no", "no", "no", "no", "no", "no"},
			wantErr: "too many invalid inputs naming the hosts to leave out",
		},
		{
			name:    "end of input fails the lock",
			answers: nil,
			wantErr: "ask which hosts to leave out",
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
// select question fails the lock (never an acceptance), and a scripted answer
// neither the dialog offered nor the plain ones declines it, as Select's
// invalid retry would.
func TestAskEgressLockReportsThePromptErrorAndAnUnknownAnswer(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		return "", errors.New("select boom")
	}
	_, _, err := askEgressLock(ui, excludableLockFinding(), lockAllowOf(excludableLockFinding()), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ask to apply the lock")
	require.Contains(t, err.Error(), "select boom")

	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		return "q", nil
	}
	accepted, excluded, err := askEgressLock(ui, excludableLockFinding(), lockAllowOf(excludableLockFinding()), nil)
	require.NoError(t, err)
	require.False(t, accepted)
	require.Nil(t, excluded)

	_, _, err = askEgressLock(ui, excludableLockFinding(), nil, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "proposes no egress lock")
}

// TestCapitalizeKeepsAnEmptySummary pins the title helper on a finding without
// one: the dialog stays without a title line rather than holding a stray
// character.
func TestCapitalizeKeepsAnEmptySummary(t *testing.T) {
	require.Empty(t, capitalize(""))
}
