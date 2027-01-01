package termio

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestIsInteractive(t *testing.T) {
	t.Run("returns false when stdin is not a terminal", func(t *testing.T) {
		ui := New(nil, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return false }
		if p.IsInteractive() {
			t.Fatal("expected false when stdin is not a terminal")
		}
	})

	t.Run("returns false when yes flag is set", func(t *testing.T) {
		ui := New(nil, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, true)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }
		if p.IsInteractive() {
			t.Fatal("expected false when yes flag is set")
		}
	})

	t.Run("returns true when stdin is a terminal and yes flag is not set", func(t *testing.T) {
		ui := New(nil, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }
		if !p.IsInteractive() {
			t.Fatal("expected true when stdin is a terminal and yes flag is not set")
		}
	})

	t.Run("SetAssumeYes makes it non-interactive", func(t *testing.T) {
		ui := New(nil, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }
		if !p.IsInteractive() {
			t.Fatal("expected interactive before SetAssumeYes")
		}
		ui.SetAssumeYes(true)
		if p.IsInteractive() {
			t.Fatal("expected non-interactive after SetAssumeYes")
		}
	})
}

// TestHasTerminal reports the stdin-TTY capability itself, ignoring --yes: a
// step that needs the operator's terminal must not be refused under --yes.
func TestHasTerminal(t *testing.T) {
	for _, tc := range []struct {
		name       string
		isTerminal bool
		assumeYes  bool
		want       bool
	}{
		{name: "terminal", isTerminal: true, want: true},
		{name: "terminal with --yes", isTerminal: true, assumeYes: true, want: true},
		{name: "no terminal", isTerminal: false, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := New(nil, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, tc.assumeYes)
			p := ui.(*printer)
			p.isTerminal = func(int) bool { return tc.isTerminal }
			if got := p.HasTerminal(); got != tc.want {
				t.Errorf("HasTerminal() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestHasTerminalProbeTargetsStdin pins the descriptors HasTerminal probes: the
// reader's stdin (fd 0) once a stdin reader is set, and the process's os.Stdin
// without one — not a negative or arbitrary descriptor. A fake isTerminal makes
// both probes return the same answer, and under a test runner the os.Stdin
// descriptor happens to be 0 too, so a mutation run cannot see the difference;
// this asserts the probed descriptor itself.
func TestHasTerminalProbeTargetsStdin(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stdin     io.Reader
		wantFD    int
		assumeYes bool
	}{
		{name: "stdin reader", stdin: bytes.NewReader(nil), wantFD: 0},
		{name: "stdin reader with --yes", stdin: bytes.NewReader(nil), wantFD: 0, assumeYes: true},
		{name: "no stdin reader", stdin: nil, wantFD: int(os.Stdin.Fd())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var probed []int
			ui := New(tc.stdin, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, tc.assumeYes)
			p := ui.(*printer)
			p.isTerminal = func(fd int) bool {
				probed = append(probed, fd)
				return true
			}

			if !p.HasTerminal() {
				t.Fatal("HasTerminal() = false, want the isTerminal result")
			}
			if diff := cmp.Diff([]int{tc.wantFD}, probed); diff != "" {
				t.Errorf("HasTerminal probed fds %v, want %v (-want +got):\n%s", probed, []int{tc.wantFD}, diff)
			}
		})
	}
}

func TestSelectWithoutADefaultAsksAgainOnAnEmptyLine(t *testing.T) {
	stderr := &bytes.Buffer{}
	ui := New(strings.NewReader("\nnot a choice\nt\n"), &bytes.Buffer{}, stderr, false, LevelInfo, false, false)
	ui.(*printer).isTerminal = func(int) bool { return true }

	choices := []Choice{
		{Label: "Take over", Key: "t", Description: "copy it into the sandbox"},
		{Label: "Leave out", Key: "l", Description: "it stays on your host"},
	}
	got, err := ui.Select("What to do?", choices, "")
	if err != nil || got != "t" {
		t.Fatalf("got %q, %v; want t", got, err)
	}
	if !strings.Contains(stderr.String(), "no default: enter one of t, l: ") {
		t.Errorf("want the no-default question with the choice keys, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "invalid input ''") {
		t.Errorf("the bare Enter is no wrong answer, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), " (default)") || strings.Contains(stderr.String(), "default [") {
		t.Errorf("want no default line, got %q", stderr.String())
	}
}

// TestSelectKeepsTheInvalidInputComplaintForAWrongAnswer pins that a line that
// is not a choice keeps the invalid-input complaint: the no-default question is
// for the bare Enter alone.
func TestSelectKeepsTheInvalidInputComplaintForAWrongAnswer(t *testing.T) {
	stderr := &bytes.Buffer{}
	ui := New(strings.NewReader("x\nl\n"), &bytes.Buffer{}, stderr, false, LevelInfo, false, false)
	ui.(*printer).isTerminal = func(int) bool { return true }

	choices := []Choice{
		{Label: "Take over", Key: "t", Description: "copy it into the sandbox"},
		{Label: "Leave out", Key: "l", Description: "it stays on your host"},
	}
	got, err := ui.Select("What to do?", choices, "")
	if err != nil || got != "l" {
		t.Fatalf("got %q, %v; want l", got, err)
	}
	if !strings.Contains(stderr.String(), "invalid input 'x', please try again: ") {
		t.Errorf("want the invalid-input complaint, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "no default:") {
		t.Errorf("a wrong answer is not a bare Enter, got %q", stderr.String())
	}
}

// TestSelectWithoutChoicesKeepsTheInvalidInputComplaint pins the degenerate
// Select with no choices: the no-default question would name nothing, so an
// empty line keeps the invalid-input complaint until the retries run out.
func TestSelectWithoutChoicesKeepsTheInvalidInputComplaint(t *testing.T) {
	stderr := &bytes.Buffer{}
	ui := New(strings.NewReader("\n\n\n\n\n"), &bytes.Buffer{}, stderr, false, LevelInfo, false, false)
	ui.(*printer).isTerminal = func(int) bool { return true }

	_, err := ui.Select("What to do?", nil, "")
	if !errors.Is(err, errTooManyInvalidInputs) {
		t.Fatalf("got err %v; want the too-many-invalid-inputs error", err)
	}
	if !strings.Contains(stderr.String(), "invalid input ''") {
		t.Errorf("want the invalid-input complaint, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "no default:") {
		t.Errorf("the question would name no choice, got %q", stderr.String())
	}
}

// TestSelectNamesASingleChoiceOnABareEnter pins the boundary of the no-default
// question: one choice is already enough to name it.
func TestSelectNamesASingleChoiceOnABareEnter(t *testing.T) {
	stderr := &bytes.Buffer{}
	ui := New(strings.NewReader("\nk\n"), &bytes.Buffer{}, stderr, false, LevelInfo, false, false)
	ui.(*printer).isTerminal = func(int) bool { return true }

	choices := []Choice{{Label: "Keep", Key: "k", Description: "Keep the worktree"}}
	got, err := ui.Select("What to do?", choices, "")
	if err != nil || got != "k" {
		t.Fatalf("got %q, %v; want k", got, err)
	}
	if !strings.Contains(stderr.String(), "no default: enter one of k: ") {
		t.Errorf("want the no-default question naming the single choice, got %q", stderr.String())
	}
}

func TestSelect(t *testing.T) {
	choices := []Choice{
		{Label: "Keep", Key: "k", Description: "Keep the worktree"},
		{Label: "Remove", Key: "r", Description: "Remove the worktree"},
	}

	t.Run("returns default in non-interactive mode", func(t *testing.T) {
		var stderr bytes.Buffer
		ui := New(strings.NewReader("r\n"), &bytes.Buffer{}, &stderr, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return false }

		got, err := ui.Select("What to do?", choices, "k")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "k" {
			t.Fatalf("expected default key k, got %q", got)
		}
		if !strings.Contains(stderr.String(), "using default 'k'") {
			t.Errorf("expected default message on stderr, got %q", stderr.String())
		}
	})

	t.Run("returns matched key in interactive mode", func(t *testing.T) {
		ui := New(strings.NewReader("r\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Select("What to do?", choices, "k")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "r" {
			t.Fatalf("expected key r, got %q", got)
		}
	})

	t.Run("matches keys case-insensitively", func(t *testing.T) {
		ui := New(strings.NewReader("R\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Select("What to do?", choices, "k")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "r" {
			t.Fatalf("expected key r, got %q", got)
		}
	})

	t.Run("marks the default choice inline", func(t *testing.T) {
		var stderr bytes.Buffer
		ui := New(strings.NewReader("\n"), &bytes.Buffer{}, &stderr, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		_, err := ui.Select("What to do?", choices, "k")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(stderr.String(), "k) Keep (default) - Keep the worktree") {
			t.Errorf("expected default-marked listing, got %q", stderr.String())
		}
		if strings.Contains(stderr.String(), "r) Remove (default)") {
			t.Errorf("non-default choice should not be marked default: %q", stderr.String())
		}
	})

	t.Run("uses default when user presses enter", func(t *testing.T) {
		ui := New(strings.NewReader("\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Select("What to do?", choices, "k")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "k" {
			t.Fatalf("expected default key k, got %q", got)
		}
	})

	t.Run("retries on invalid input", func(t *testing.T) {
		ui := New(strings.NewReader("x\nfoo\nr\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Select("What to do?", choices, "k")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "r" {
			t.Fatalf("expected key r after retries, got %q", got)
		}
	})

	t.Run("returns error after too many retries", func(t *testing.T) {
		ui := New(
			strings.NewReader("x\nx\nx\nx\nx\nx\n"),
			&bytes.Buffer{},
			&bytes.Buffer{},
			false,
			LevelInfo,
			false,
			false,
		)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		_, err := ui.Select("What to do?", choices, "k")
		if err == nil {
			t.Fatal("expected error after max retries")
		}
	})

	t.Run("returns error when reading fails", func(t *testing.T) {
		ui := New(&failingReader{}, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		_, err := ui.Select("What to do?", choices, "k")
		if err == nil {
			t.Fatal("expected error when reading fails")
		}
	})

	t.Run("placeholder for a choice without a description", func(t *testing.T) {
		var stderr bytes.Buffer
		ui := New(strings.NewReader("\n"), &bytes.Buffer{}, &stderr, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		bare := []Choice{{Label: "Keep", Key: "k"}}
		if _, err := ui.Select("What to do?", bare, "k"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(stderr.String(), "k) Keep (default) - -") {
			t.Errorf("expected a '-' placeholder for a missing description, got %q", stderr.String())
		}
	})
}

func TestInput(t *testing.T) {
	t.Run("returns default in non-interactive mode", func(t *testing.T) {
		ui := New(nil, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return false }

		got, err := ui.Input("Branch name:", "main")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "main" {
			t.Fatalf("expected default main, got %q", got)
		}
	})

	t.Run("returns user input", func(t *testing.T) {
		ui := New(strings.NewReader("feature\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Input("Branch name:", "main")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "feature" {
			t.Fatalf("expected feature, got %q", got)
		}
	})

	t.Run("returns default on empty input", func(t *testing.T) {
		ui := New(strings.NewReader("\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Input("Branch name:", "main")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "main" {
			t.Fatalf("expected default main, got %q", got)
		}
	})

	t.Run("returns error when reading fails", func(t *testing.T) {
		ui := New(&failingReader{}, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		_, err := ui.Input("Branch name:", "main")
		if err == nil {
			t.Fatal("expected error when reading fails")
		}
	})
}

func TestConfirm(t *testing.T) {
	t.Run("assume-yes returns true without reading stdin", func(t *testing.T) {
		var stdout bytes.Buffer
		ui := New(strings.NewReader("never read\n"), &stdout, &bytes.Buffer{}, false, LevelInfo, false, true)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Confirm("Remove it?", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got {
			t.Fatal("expected true when assume-yes is set")
		}
		if stdout.Len() != 0 {
			t.Errorf("assume-yes should not write any output, got %q", stdout.String())
		}
	})

	t.Run("returns true for y", func(t *testing.T) {
		ui := New(strings.NewReader("y\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Confirm("Remove it?", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got {
			t.Fatal("expected true for y")
		}
	})

	t.Run("returns true for YES case-insensitively", func(t *testing.T) {
		ui := New(strings.NewReader("YES\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Confirm("Remove it?", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got {
			t.Fatal("expected true for YES")
		}
	})

	t.Run("returns false for n", func(t *testing.T) {
		ui := New(strings.NewReader("n\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Confirm("Remove it?", true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got {
			t.Fatal("expected false for n")
		}
	})

	t.Run("empty input returns defaultYes", func(t *testing.T) {
		ui := New(strings.NewReader("\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		got, err := ui.Confirm("Remove it?", true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got {
			t.Fatal("expected default true on empty input")
		}
	})

	t.Run("returns error when reading fails", func(t *testing.T) {
		ui := New(&failingReader{}, &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return true }

		_, err := ui.Confirm("Remove it?", false)
		if err == nil {
			t.Fatal("expected error when reading fails")
		}
	})

	t.Run("non-interactive without assume-yes requires confirmation", func(t *testing.T) {
		ui := New(strings.NewReader("y\n"), &bytes.Buffer{}, &bytes.Buffer{}, false, LevelInfo, false, false)
		p := ui.(*printer)
		p.isTerminal = func(int) bool { return false }

		got, err := ui.Confirm("Remove it?", false)
		if !errors.Is(err, ErrConfirmationRequired) {
			t.Fatalf("expected ErrConfirmationRequired, got %v", err)
		}
		if got {
			t.Fatal("expected false when confirmation is required")
		}
	})
}

type failingReader struct{}

func (f *failingReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func TestSelectShowsTheDefaultBeforeAsking(t *testing.T) {
	stderr := &bytes.Buffer{}
	ui := New(strings.NewReader("\n"), &bytes.Buffer{}, stderr, false, LevelInfo, false, false)
	ui.(*printer).isTerminal = func(int) bool { return true }

	got, err := ui.Select("What to do?", []Choice{{Label: "Keep", Key: "k", Description: "Keep it"}}, "k")
	if err != nil || got != "k" {
		t.Fatalf("got %q, %v; want k", got, err)
	}
	if !strings.Contains(stderr.String(), "default [k]") {
		t.Errorf("want the default line, got %q", stderr.String())
	}
}
