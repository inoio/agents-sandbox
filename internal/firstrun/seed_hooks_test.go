package firstrun

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestUnsureOfHooksNamesOnlyAScriptTheScreenIsUnsureOf(t *testing.T) {
	host := scriptsHome(t, map[string]string{"check.sh": unsureHookScript})
	scripts := newHookScripts(host, t.TempDir(), nil)
	hooks := []transfer.Hook{
		{Event: "Stop", Command: "bash ~/.claude/hooks/check.sh", Script: "check.sh"},
		{Event: "Stop", Command: "echo done"},
		{Event: "Stop", Command: "bash ~/.claude/hooks/missing.sh", Script: "missing.sh"},
	}

	unsure := unsureOfHooks(scripts, hooks)

	require.Len(t, unsure, 1, "only the hook whose script the screen is unsure of names a find")
	require.Equal(t, UnsureSecret{
		Line:     2,
		Text:     `echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md`,
		Variable: "CORP_TOKEN",
	}, unsure[hooks[0]])
}

func TestUnsureOfHooksSkipsNonUnsureScriptsAndKeepsLooking(t *testing.T) {
	host := scriptsHome(t, map[string]string{
		"plain.sh": "echo ok\n",
		"check.sh": unsureHookScript,
	})
	scripts := newHookScripts(host, t.TempDir(), nil)
	plain := transfer.Hook{Event: "Stop", Command: "bash ~/.claude/hooks/plain.sh", Script: "plain.sh"}
	check := transfer.Hook{Event: "Stop", Command: "bash ~/.claude/hooks/check.sh", Script: "check.sh"}

	unsure := unsureOfHooks(scripts, []transfer.Hook{plain, check})

	require.Equal(t, map[transfer.Hook]UnsureSecret{
		check: {
			Line:     2,
			Text:     `echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md`,
			Variable: "CORP_TOKEN",
		},
	}, unsure)
}

func selectableHookScripts(t *testing.T, files map[string]string) *hookScripts {
	t.Helper()
	return newRunHookScripts(hookcheck.ClaudeCode, scriptsHome(t, files), t.TempDir(), nil, SeedOptions{
		SelectHooks: func(HookOffer) ([]transfer.Hook, bool) { return nil, false },
	})
}

func seedUnsureHook(script string) transfer.Hook {
	return transfer.Hook{Event: "Stop", Command: "bash ~/.claude/hooks/" + script, Script: script}
}

func TestSelectHooksHoldsUnansweredUnsureScriptsOut(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{"check.sh": unsureHookScript})
	hook := seedUnsureHook("check.sh")
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{hook},
		Unsure: map[transfer.Hook]UnsureSecret{hook: {Line: 2}}, DeclinedUnsure: map[transfer.Hook]bool{},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	_, accepted := run.selectHooks(offer, SeedOptions{
		SelectHooks: func(HookOffer) ([]transfer.Hook, bool) { return nil, false },
	})

	require.False(t, accepted)
	require.Equal(t, scriptSecretRefusal(2), scripts.check(hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}))
}

func TestSelectHooksDoesNotApproveAScriptOfANonUnsureHook(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{"check.sh": unsureHookScript})
	hook := seedUnsureHook("check.sh")
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{hook},
		Unsure: nil, DeclinedUnsure: map[transfer.Hook]bool{},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	chosen, accepted := run.selectHooks(offer, SeedOptions{
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) { return offer.Runnable, true },
	})

	require.True(t, accepted)
	require.Len(t, chosen.chosen, 1)
	require.Equal(t, scriptSecretRefusal(2), scripts.check(hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}))
}

func TestSelectHooksApprovesNoUnsureScriptWhenNotAccepted(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{"check.sh": unsureHookScript})
	hook := seedUnsureHook("check.sh")
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{hook},
		Unsure:         map[transfer.Hook]UnsureSecret{hook: {Line: 2}},
		DeclinedUnsure: map[transfer.Hook]bool{hook: true},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	_, accepted := run.selectHooks(offer, SeedOptions{
		SelectHooks: func(HookOffer) ([]transfer.Hook, bool) {
			return []transfer.Hook{hook}, false
		},
	})

	require.False(t, accepted)
	require.Equal(t, declinedSecretRefusal(2), scripts.check(hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}))
}

func TestSelectHooksApprovesEveryChosenUnsureScript(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{
		"one.sh": unsureHookScript, "two.sh": unsureHookScript,
	})
	first, second := seedUnsureHook("one.sh"), seedUnsureHook("two.sh")
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{first, second},
		Unsure: map[transfer.Hook]UnsureSecret{
			first: {Line: 2}, second: {Line: 2},
		},
		DeclinedUnsure: map[transfer.Hook]bool{},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	chosen, accepted := run.selectHooks(offer, SeedOptions{
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) { return offer.Runnable, true },
	})

	require.True(t, accepted)
	require.Len(t, chosen.chosen, 2)
	require.Empty(t, scripts.check(hookcheck.ScriptCall{Path: "one.sh", Interpreter: "sh"}))
	require.Empty(t, scripts.check(hookcheck.ScriptCall{Path: "two.sh", Interpreter: "sh"}))
}

func TestUnchosenHooksNamesTheRunnableHooksTheUserDidNotChoose(t *testing.T) {
	t.Parallel()
	first := transfer.Hook{Event: "Stop", Command: "echo one"}
	second := transfer.Hook{Event: "Stop", Command: "echo two"}
	declined := transfer.Hook{Event: "Stop", Command: "echo three"}
	offer := HookOffer{
		Runnable:       []transfer.Hook{first, second, declined},
		DeclinedUnsure: map[transfer.Hook]bool{declined: true},
	}

	unchosen := unchosenHooks(offer, []transfer.Hook{first}, true)

	// The chosen hook and the declined one stay out on their own answers; only
	// the unchosen hook is named here.
	if diff := cmp.Diff(
		[]transfer.Hook{{Event: "Stop", Command: "echo two", Reason: notSelectedReason}},
		unchosen,
	); diff != "" {
		t.Errorf("unchosen (-want +got):\n%s", diff)
	}
}

func TestUnchosenHooksNamesChosenHooksTooWhenTheOfferIsNotAccepted(t *testing.T) {
	t.Parallel()
	first := transfer.Hook{Event: "Stop", Command: "echo one"}
	second := transfer.Hook{Event: "Stop", Command: "echo two"}
	offer := HookOffer{Runnable: []transfer.Hook{first, second}}

	unchosen := unchosenHooks(offer, []transfer.Hook{first}, false)

	// Nothing was accepted, so even the chosen hook stays on the host.
	if diff := cmp.Diff([]transfer.Hook{
		{Event: "Stop", Command: "echo one", Reason: notSelectedReason},
		{Event: "Stop", Command: "echo two", Reason: notSelectedReason},
	}, unchosen); diff != "" {
		t.Errorf("unchosen (-want +got):\n%s", diff)
	}
}

const fallbackHookScript = "#!/bin/sh\n" +
	`echo "${API_TOKEN:-$(cat secrets-v2/token)}"` + "\n"

func TestSelectHooksKeepsADeclinedUnsureScriptOutForEveryReferrer(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{"check.sh": fallbackHookScript})
	hook := seedUnsureHook("check.sh")
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{hook},
		Unsure: map[transfer.Hook]UnsureSecret{hook: {
			Line: 2, Text: `echo "${API_TOKEN:-$(cat secrets-v2/token)}"`, Variable: "API_TOKEN",
		}},
		DeclinedUnsure: map[transfer.Hook]bool{hook: true},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	selected, accepted := run.selectHooks(offer, SeedOptions{
		SelectHooks: func(HookOffer) ([]transfer.Hook, bool) { return []transfer.Hook{hook}, false },
	})

	require.False(t, accepted)
	require.Len(t, selected.leftOut, 1)
	call := hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}
	require.Equal(t, declinedSecretRefusal(2), scripts.checkUnaskable(call), "a status line does not copy it")
	require.Equal(t, declinedSecretRefusal(2), scripts.check(call))
}

func TestSelectHooksReportsADeclinedUnsureScriptAfterAnUnselectedOne(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{
		"skipped.sh": unsureHookScript, "declined.sh": unsureHookScript,
	})
	skipped, declinedHook := seedUnsureHook("skipped.sh"), seedUnsureHook("declined.sh")
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{skipped, declinedHook},
		Unsure: map[transfer.Hook]UnsureSecret{
			skipped: {Line: 2}, declinedHook: {Line: 2},
		},
		DeclinedUnsure: map[transfer.Hook]bool{declinedHook: true},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	selected, accepted := run.selectHooks(offer, SeedOptions{
		SelectHooks: func(HookOffer) ([]transfer.Hook, bool) { return nil, false },
	})

	require.False(t, accepted)
	require.Len(t, selected.leftOut, 1)
	require.Equal(t, "declined.sh", selected.leftOut[0].Script)
	require.Contains(t, selected.leftOut[0].Reason, "the copy was declined")
}

// TestSelectHooksReportsTheLeftOutWhenTurningNodeDownEmptiesTheSelection pins
// that a selection the node question empties still names every hook that stays
// out: the hook whose unsure script the question declined, and the node hook
// the user turned down.
func TestSelectHooksReportsTheLeftOutWhenTurningNodeDownEmptiesTheSelection(t *testing.T) {
	scripts := selectableHookScripts(t, map[string]string{"check.sh": unsureHookScript})
	unsure, node := seedUnsureHook("check.sh"), transfer.Hook{
		Event: "Stop", Command: "node ~/.claude/hooks/done.js", Script: "done.js",
	}
	offer := HookOffer{
		Agent: "claude-code", Runnable: []transfer.Hook{unsure, node},
		Unsure:         map[transfer.Hook]UnsureSecret{unsure: {Line: 2}},
		DeclinedUnsure: map[transfer.Hook]bool{unsure: true},
	}
	run := seedRun{profile: claudeCodeAgent(t), hookScripts: scripts}

	selected, accepted := run.selectHooks(offer, SeedOptions{
		// The question kept the declined hook out of the selection, and the
		// user turned node down, so nothing remains to import.
		SelectHooks:     func(HookOffer) ([]transfer.Hook, bool) { return []transfer.Hook{node}, true },
		ImportNodeHooks: func([]transfer.Hook) bool { return false },
	})

	require.False(t, accepted)
	if diff := cmp.Diff([]transfer.Hook{
		{Event: "Stop", Command: "bash ~/.claude/hooks/check.sh", Script: "check.sh", Reason: declinedSecretRefusal(2)},
		{Event: "Stop", Command: "node ~/.claude/hooks/done.js", Script: "done.js", Reason: needsNodeReason},
	}, selected.leftOut); diff != "" {
		t.Fatalf("leftOut (-want +got):\n%s", diff)
	}
}
