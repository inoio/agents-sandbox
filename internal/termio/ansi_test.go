package termio

import "testing"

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

func TestANSIHelpers(t *testing.T) {
	cases := []struct {
		name    string
		wrapped string
		plain   string
		want    string
	}{
		{name: "green bold", wrapped: GreenBold("running"), plain: "running", want: "\x1b[1;32mrunning\x1b[0m"},
		{name: "yellow bold", wrapped: YellowBold("starting"), plain: "starting", want: "\x1b[1;33mstarting\x1b[0m"},
		{name: "red bold", wrapped: RedBold("crashed"), plain: "crashed", want: "\x1b[1;31mcrashed\x1b[0m"},
		{name: "dim", wrapped: Dim("stopped"), plain: "stopped", want: "\x1b[2mstopped\x1b[0m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wrapped != tc.want {
				t.Errorf("helper = %q, want %q", tc.wrapped, tc.want)
			}
			if got := StripANSICodes(tc.wrapped); got != tc.plain {
				t.Errorf("StripANSICodes(%q) = %q, want %q", tc.wrapped, got, tc.plain)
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
