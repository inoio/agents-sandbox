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

// TestPromptRecordingEnd pins that a recording end asks the ordinary keep/quit
// question with one line instead of the change list, since no configured
// setting changed.
func TestPromptRecordingEnd(t *testing.T) {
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
	key, err := PromptRecordingEnd(ui, 1)
	if err != nil {
		t.Fatalf("PromptRecordingEnd: %v", err)
	}
	if key != keepKey {
		t.Errorf("PromptRecordingEnd key = %q, want %q", key, keepKey)
	}
	wantPrompt := "Rebuilding the project VM (learn mode recording ended)\n" +
		"Applying requires rebuilding the VM, which would disconnect 1 active session(s)."
	if gotPrompt != wantPrompt {
		t.Errorf("PromptRecordingEnd prompt = %q, want %q", gotPrompt, wantPrompt)
	}
	if len(gotChoices) != 2 || gotChoices[0].Key != keepKey || gotChoices[1].Key != quitKey {
		t.Errorf("PromptRecordingEnd choices = %+v, want keep and quit only", gotChoices)
	}
	if gotDefault != keepKey {
		t.Errorf("PromptRecordingEnd default = %q, want %q", gotDefault, keepKey)
	}
}

func TestPromptAUnchanged(t *testing.T) {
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
	key, err := PromptA(ui, changes, 1)
	if err != nil {
		t.Fatalf("PromptA: %v", err)
	}
	if key != keepKey {
		t.Errorf("PromptA key = %q, want %q", key, keepKey)
	}
	wantPrompt := "Project VM config changed:\n" +
		"  - image: old → new\n" +
		"Applying requires rebuilding the VM, which would disconnect 1 active session(s)."
	if gotPrompt != wantPrompt {
		t.Errorf("PromptA prompt = %q, want %q", gotPrompt, wantPrompt)
	}
	if !strings.Contains(gotPrompt, "rebuilding the VM") {
		t.Errorf("PromptA prompt = %q, want it to name rebuilding the VM", gotPrompt)
	}
	if len(gotChoices) != 2 || gotChoices[0].Key != keepKey || gotChoices[1].Key != quitKey {
		t.Errorf("PromptA choices = %+v, want keep and quit only", gotChoices)
	}
	if gotDefault != keepKey {
		t.Errorf("PromptA default = %q, want %q", gotDefault, keepKey)
	}
}
