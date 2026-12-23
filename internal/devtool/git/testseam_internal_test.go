package git

import "testing"

// TestSetCommandReturnsPrevious pins the setter contract the other devtool
// test packages rely on: it installs the given command and returns the previous
// one, so a caller restores the previous seam by passing it back.
func TestSetCommandReturnsPrevious(t *testing.T) {
	first := func(string, ...string) (string, error) { return "first", nil }
	second := func(string, ...string) (string, error) { return "second", nil }

	original := SetCommand(first)
	t.Cleanup(func() { SetCommand(original) })

	if got, err := Run("repo"); err != nil || got != "first" {
		t.Fatalf("first command not in effect: (%q, %v)", got, err)
	}

	returned := SetCommand(second)
	if got, err := returned("repo"); err != nil || got != "first" {
		t.Fatalf("setter did not return the previous command: (%q, %v), want first", got, err)
	}
	if got, err := Run("repo"); err != nil || got != "second" {
		t.Fatalf("second command not in effect: (%q, %v)", got, err)
	}
	if got, err := SetCommand(original)("repo"); err != nil || got != "second" {
		t.Fatalf("passing the previous command back did not restore it: (%q, %v), want second", got, err)
	}
}
