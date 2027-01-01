package journeys

import (
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// The journey's host config must hold the three runnable commands and the one
// blocked entry the command question asserts on.
func TestOpencode2CommandsHostConfigHoldsTheOfferedEntries(t *testing.T) {
	t.Parallel()
	files, err := opencode2CommandsHostConfig(&Context{})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(files[opencodeHostConfigRelPath])
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, data, len(data))
	if err != nil {
		t.Fatal(err)
	}
	policy, reviewed := transfer.PolicyFor(opencode2AgentName)
	if !reviewed {
		t.Fatal("opencode2 has no reviewed transfer policy")
	}
	review, ok := transfer.ReviewCommands(policy, document)
	if !ok {
		t.Fatalf("no local MCP commands reviewed in %s", files[opencodeHostConfigRelPath])
	}
	if len(review.Runnable) != opencode2CommandsRunnable {
		t.Errorf("runnable = %+v, want %d", review.Runnable, opencode2CommandsRunnable)
	}
	if len(review.Blocked) != 1 || review.Blocked[0].Slot != "mcp.servers.fixall" ||
		review.Blocked[0].Reason != "deno is not in the sandbox image" {
		t.Errorf("blocked = %+v, want only mcp.servers.fixall", review.Blocked)
	}
	for _, runnable := range review.Runnable {
		if runnable.Slot == opencode2CommandsSleepSlot && runnable.Detail != opencode2CommandsSleepDetail {
			t.Errorf("sleep detail = %q, want %q", runnable.Detail, opencode2CommandsSleepDetail)
		}
	}
}

func TestCommandOfferProblemRequiresBlockedReasonAndEveryRunnableEntry(t *testing.T) {
	t.Parallel()
	const (
		leftOut  = "These cannot run in the sandbox and are left out:\n  " + opencode2CommandsBlockedLine + "\n"
		runnable = "These can run there:\n  " + opencode2CommandsSleepSlot + ": " + opencode2CommandsSleepCommand +
			"\n    " + opencode2CommandsSleepDetail +
			"\n  " + opencode2CommandsKeepSlot + ": " + opencode2CommandsKeepCommand +
			"\n  " + opencode2CommandsDeclinedSlot + ": echo declined\n  " + opencode2CommandQuestion
		complete = leftOut + runnable
	)
	if err := commandOfferProblem(complete); err != nil {
		t.Errorf("complete offer: %v", err)
	}
	for name, prompt := range map[string]string{
		"reason missing":  strings.ReplaceAll(complete, "(deno is not in the sandbox image)", ""),
		"blocked missing": strings.ReplaceAll(complete, opencode2CommandsBlockedLine, "mcp.servers.fixall: deno fmt"),
		"no blocked heading": strings.ReplaceAll(complete,
			"These cannot run in the sandbox and are left out:\n", ""),
		"runnable missing":   strings.ReplaceAll(complete, opencode2CommandsKeepSlot+": "+opencode2CommandsKeepCommand, ""),
		"detail missing":     strings.ReplaceAll(complete, "    "+opencode2CommandsSleepDetail, ""),
		"declined missing":   strings.ReplaceAll(complete, opencode2CommandsDeclinedSlot+": echo declined", ""),
		"no command heading": strings.ReplaceAll(complete, "These can run there:", ""),
		"no question":        strings.ReplaceAll(complete, opencode2CommandQuestion, ""),
	} {
		if err := commandOfferProblem(prompt); err == nil {
			t.Errorf("%s: no problem reported for %q", name, prompt)
		}
	}
}
