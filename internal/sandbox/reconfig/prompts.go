package reconfig

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	keepKey    = "k"
	quitKey    = "q"
	restartKey = "r"
)

// PromptA handles the VM recreation prompt when there are active sessions.
func PromptA(ui termio.Prompter, changes []Change, n int) (string, error) {
	return promptVM(ui, changes, n, "rebuilding the VM")
}

// PromptRestartVM handles the VM stop/start prompt for a live mount
// modification when there are active sessions.
func PromptRestartVM(ui termio.Prompter, changes []Change, n int) (string, error) {
	return promptVM(ui, changes, n, "restarting the VM")
}

func promptVM(ui termio.Prompter, changes []Change, n int, action string) (string, error) {
	prompt := fmt.Sprintf(
		"%s\nApplying requires %s, which would disconnect %d active session(s).",
		configChangeList(changes),
		action,
		n,
	)
	return ui.Select(prompt, []termio.Choice{
		{Key: keepKey, Label: "Keep current VM", Description: "defer this change"},
		{Key: quitKey, Label: "Quit", Description: "allow finalization of other sessions"},
	}, keepKey)
}

// PromptB handles the daemon restart prompt when there are active clients.
func PromptB(ui termio.Prompter, changes []Change, n int) (string, error) {
	prompt := fmt.Sprintf(
		"%s\nApplying requires restarting the server; %d active client(s) should reconnect automatically.",
		configChangeList(changes),
		n,
	)
	return ui.Select(prompt, []termio.Choice{
		{Key: keepKey, Label: "Keep current server", Description: "defer this change"},
		{Key: quitKey, Label: "Quit", Description: "leave server running; apply later"},
		{Key: restartKey, Label: "Restart server", Description: "apply changes"},
	}, keepKey)
}
