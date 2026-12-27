package journeys

import (
	"errors"
	"testing"
)

func TestExceptOn(t *testing.T) {
	failure := errors.New("ran")
	step := ExceptOn(codexAgentName, Step{Name: "a step", Run: func(*Context) error { return failure }})
	if step.Name != "a step, except on codex" {
		t.Errorf("name = %q", step.Name)
	}
	if err := step.Run(&Context{Agent: codexAgentName}); err != nil {
		t.Errorf("on the excepted harness: %v", err)
	}
	if err := step.Run(&Context{Agent: piAgentName}); !errors.Is(err, failure) {
		t.Errorf("on another harness: %v", err)
	}
}
