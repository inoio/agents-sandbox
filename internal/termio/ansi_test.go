package termio

import (
	"testing"
)

func TestStripANSICodes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "running", "running"},
		{"green bold", "\x1b[1;32mrunning\x1b[0m", "running"},
		{"dim", "\x1b[2mstopped\x1b[0m", "stopped"},
		{"yellow bold", "\x1b[1;33mdraining\x1b[0m", "draining"},
		{"red bold", "\x1b[1;31mcrashed\x1b[0m", "crashed"},
		{"mixed", "a\x1b[1;32mb\x1b[0mc", "abc"},
		{"no escapes", "hello world", "hello world"},
		{"empty", "", ""},
		{"lone trailing esc", "x\x1b", "x"},
		{"two-byte escape", "a\x1bMb", "ab"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripANSICodes(tc.in); got != tc.want {
				t.Errorf("StripANSICodes(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestGenericANSIHelpers(t *testing.T) {
	cases := []struct {
		name string
		got  string
		text string
		want string
	}{
		{"green bold", GreenBold("running"), "running", "\x1b[1;32mrunning\x1b[0m"},
		{"yellow bold", YellowBold("draining"), "draining", "\x1b[1;33mdraining\x1b[0m"},
		{"red bold", RedBold("crashed"), "crashed", "\x1b[1;31mcrashed\x1b[0m"},
		{"dim", Dim("stopped"), "stopped", "\x1b[2mstopped\x1b[0m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("helper = %q, want %q", tc.got, tc.want)
			}
			if got := StripANSICodes(tc.got); got != tc.text {
				t.Errorf("StripANSICodes(helper) = %q, want %q", got, tc.text)
			}
		})
	}
}

func TestEscapeControlEscapesControlAndFormatCharacters(t *testing.T) {
	got := EscapeControl("/a\x1b[2J\n\u202eb ← ok")
	want := `/a\x1b[2J\n\u202eb ← ok`
	if got != want {
		t.Errorf("EscapeControl = %q, want %q", got, want)
	}
}
