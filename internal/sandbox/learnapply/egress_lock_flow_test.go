package learnapply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestApplyWritesTheLockWithoutTheHostsTheUserLeftOut drives an accepted Modify
// end to end: the per-slug list is written with every host the numbers kept and
// none of the ones left out, and the finding is applied, not skipped.
func TestApplyWritesTheLockWithoutTheHostsTheUserLeftOut(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	path := writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
	ui, prompts, queue := modifyUI()
	*queue = []string{"2"}
	var lockPrompt string
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		lockPrompt = question
		return modifyFindingKey, nil
	}

	results := Apply([]analyser.Finding{excludableLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.ElementsMatch(t, []string{"old.example", "login.example", "used.example"}, wroteSharedEgressAllow(t, cp))
	require.NotContains(t, readFile(t, path), "telemetry.example")
	require.Contains(t, lockPrompt, "  2. telemetry.example")
	require.Contains(t, lockPrompt, "Only these destinations will be reachable")
	require.Contains(t, strings.Join(*prompts, "\n"), egressExceptionsPrompt)
}

// TestApplyAppliesTheWholeLockOnAcceptAll pins that Save all skips the lock
// dialog: the applier applies the analysed list whole, as it did before the
// dialog offered exceptions.
func TestApplyAppliesTheWholeLockOnAcceptAll(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")

	results := Apply([]analyser.Finding{excludableLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: decliningUI(), Mode: options.ModeRun, AcceptAll: true,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.ElementsMatch(
		t, []string{"old.example", "login.example", "used.example", "telemetry.example"}, wroteSharedEgressAllow(t, cp),
	)
}

// TestApplyExecutesEveryWriteAfterAnAcceptedModify covers the carve's
// re-planning: the config the list is resolved under cannot change between the
// prompt and the write (the slug lock is held), so the plan comparison holds
// and the whole accepted finding's writes land.
func TestApplyExecutesEveryWriteAfterAnAcceptedModify(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
	ui, _, queue := modifyUI()
	*queue = []string{"3"}

	results := Apply([]analyser.Finding{excludableLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.ElementsMatch(
		t,
		[]string{"old.example", "used.example", "telemetry.example"},
		wroteSharedEgressAllow(t, cp),
	)
}

// TestApplySkipsTheLockWhenAProjectLayerArrivedDuringTheDialog pins that the
// carve's re-plan catches what the dialog hid: a competing edit of the config
// the accepted list is resolved under (here a project config that starts
// owning the profile key) refuses the accepted finding instead of writing
// against it.
func TestApplySkipsTheLockWhenAProjectLayerArrivedDuringTheDialog(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var answered bool
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		return modifyFindingKey, nil
	}
	ui.InputFn = func(prompt, _ string) (string, error) {
		if answered {
			return "2", nil
		}
		answered = true
		// A competing edit lands while the exceptions question is open: the
		// project layer now owns the profile key, so the first plan the user
		// underwrote is not the current one.
		require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(cp.ProjectConfigDir(), "config.yaml"),
			[]byte("network:\n  profile: public\n"), 0o600))
		return "2", nil
	}

	results := Apply([]analyser.Finding{excludableLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, "network.profile is set by the project config")
	require.ElementsMatch(t, []string{"old.example"}, wroteSharedEgressAllow(t, cp))
}

// TestApplySkipsTheCarvedLockWhenThePolicyChangedDuringTheDialog pins that a
// Modify cannot write a lock over a policy that changed while the dialog was
// open: the reviewed finding is re-planned before the carve, so a difference
// from the reviewed plans refuses the accepted finding like an Apply does.
func TestApplySkipsTheCarvedLockWhenThePolicyChangedDuringTheDialog(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		return modifyFindingKey, nil
	}
	var answered bool
	ui.InputFn = func(prompt, _ string) (string, error) {
		if answered {
			return "2", nil
		}
		answered = true
		// A competing edit lands while the exceptions question is open: another
		// session saved a wider policy, whose host the reviewed plan did not
		// show and the carve would write.
		writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example, wider.example]\n")
		return "2", nil
	}

	results := Apply([]analyser.Finding{excludableLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, planChangedNote)
	require.ElementsMatch(t, []string{"old.example", "wider.example"}, wroteSharedEgressAllow(t, cp),
		"the applier must not write the lock beside the file the competing edit saved")
}

// TestApplyNumbersOnlyHostsTheLockAdds pins that a used host the policy already
// allows takes no number, since leaving it out could not remove it, and that
// input typed for the agent cannot answer the dialog, whose default applies.
func TestApplyNumbersOnlyHostsTheLockAdds(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [used.example]\n")
	ui, _, queue := modifyUI()
	*queue = []string{"1"}
	var lockPrompt string
	var discardedBeforeDialog int
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		lockPrompt, discardedBeforeDialog = question, ui.DiscardTypeAheadCalls
		return modifyFindingKey, nil
	}

	results := Apply([]analyser.Finding{excludableLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.Contains(t, lockPrompt, "  = used.example (already allowed)")
	require.Contains(t, lockPrompt, "  1. telemetry.example")
	require.Equal(t, 1, discardedBeforeDialog)
	require.ElementsMatch(t, []string{"used.example", "login.example"}, wroteSharedEgressAllow(t, cp))
	require.False(t, strings.HasSuffix(egressExceptionsPrompt, ":"), "Input appends its own colon")
}
