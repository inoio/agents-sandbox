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

// SelectUI is the role set PromptA and PromptB need: one interactive choice.
type SelectUI interface {
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
}

// PromptA handles the VM recreation prompt when there are active sessions.
func PromptA(ui SelectUI, changes []Change, n int) (string, error) {
	prompt := fmt.Sprintf(
		"%s\nApplying requires rebuilding the VM, which would disconnect %d active session(s).",
		configChangeList(changes),
		n,
	)
	return ui.Select(prompt, []termio.Choice{
		{Key: keepKey, Label: "Keep current VM", Description: "defer this change"},
		{Key: quitKey, Label: "Quit", Description: "allow finalization of other sessions"},
	}, keepKey)
}

// PromptB handles the daemon restart prompt when there are active clients.
func PromptB(ui SelectUI, changes []Change, n int) (string, error) {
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
