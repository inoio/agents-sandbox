package reconfig

import (
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestPromptRestartVM(t *testing.T) {
	changes := []Change{{Label: changeLabelBindMounts, Details: []string{"+ /host ← / (read-write)"}}}
	var gotPrompt string
	var gotChoices []termio.Choice
	var gotDefault string
	ui := &termiotest.Mock{
		SelectFn: func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
			gotPrompt = prompt
			gotChoices = choices
			gotDefault = defaultKey
			return quitKey, nil
		},
	}
	key, err := PromptRestartVM(ui, changes, 2)
	if err != nil {
		t.Fatalf("PromptRestartVM: %v", err)
	}
	if key != quitKey {
		t.Errorf("PromptRestartVM key = %q, want %q", key, quitKey)
	}
	wantPrompt := "Project VM config changed:\n" +
		"  - host bind mounts:\n" +
		"      + /host ← / (read-write)\n" +
		"Applying requires restarting the VM, which would disconnect 2 active session(s)."
	if gotPrompt != wantPrompt {
		t.Errorf("PromptRestartVM prompt = %q, want %q", gotPrompt, wantPrompt)
	}
	if len(gotChoices) != 2 || gotChoices[0].Key != keepKey || gotChoices[1].Key != quitKey {
		t.Errorf("PromptRestartVM choices = %+v, want keep and quit only", gotChoices)
	}
	if gotDefault != keepKey {
		t.Errorf("PromptRestartVM default = %q, want %q", gotDefault, keepKey)
	}
}

func TestPromptVMAsksToKeepOrQuit(t *testing.T) {
	changes := []Change{{Label: changeLabelImage, Old: "old", New: "new"}}
	var gotPrompt string
	var gotChoices []termio.Choice
	var gotDefault string
	ui := &termiotest.Mock{
		SelectFn: func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
			gotPrompt = prompt
			gotChoices = choices
			gotDefault = defaultKey
			return keepKey, nil
		},
	}
	key, err := promptVM(ui, configChangeList(changes), "rebuilding the VM", 1)
	if err != nil {
		t.Fatalf("promptVM: %v", err)
	}
	if key != keepKey {
		t.Errorf("promptVM key = %q, want %q", key, keepKey)
	}
	wantPrompt := "Project VM config changed:\n" +
		"  - image: old → new\n" +
		"Applying requires rebuilding the VM, which would disconnect 1 active session(s)."
	if gotPrompt != wantPrompt {
		t.Errorf("promptVM prompt = %q, want %q", gotPrompt, wantPrompt)
	}
	if !strings.Contains(gotPrompt, "rebuilding the VM") {
		t.Errorf("promptVM prompt = %q, want it to name rebuilding the VM", gotPrompt)
	}
	if len(gotChoices) != 2 || gotChoices[0].Key != keepKey || gotChoices[1].Key != quitKey {
		t.Errorf("promptVM choices = %+v, want keep and quit only", gotChoices)
	}
	if gotDefault != keepKey {
		t.Errorf("promptVM default = %q, want %q", gotDefault, keepKey)
	}
}
