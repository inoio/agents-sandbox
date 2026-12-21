package git

import (
	"errors"
	"testing"
)

func TestIsRepository(t *testing.T) {
	if IsRepository(t.TempDir()) {
		t.Fatal("plain directory reported as repository")
	}
}

func TestExitStatus(t *testing.T) {
	if got := ExitStatus(errors.New("plain error")); got != 1 {
		t.Fatalf("ExitStatus(plain error) = %d, want 1", got)
	}
}
