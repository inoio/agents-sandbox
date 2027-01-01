package driver

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestRenderScreenRendersTheLastScreenOfCursorAddressedOutput pins that the
// quit-timeout diagnostic shows what the terminal shows: cursor positioning
// places text, the alternate screen starts clean, and terminal-title OSC
// sequences stay out of the screen text.
func TestRenderScreenRendersTheLastScreenOfCursorAddressedOutput(t *testing.T) {
	t.Parallel()
	output := []byte(
		"launcher line\r\n" +
			"\x1b[?1049h" +
			"\x1b]0;\xe2\xa0\xb8 workspace\a" +
			"\x1b[2J\x1b[1;1Hhello" +
			"\x1b[2;1Hstub default \xc2\xb7 /workspace" +
			"\x1b[3;1Htab to queue message" +
			"\x1b[?25l",
	)

	got := RenderScreen(output, 10, 60)
	want := "hello\nstub default \xc2\xb7 /workspace\ntab to queue message"
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("RenderScreen (-want +got):\n%s", diff)
	}
}

// TestRenderScreenAppliesErasuresAndTrimsTrailingBlanks pins that an erase
// clears what was painted behind the cursor and that the diagnostic does not
// carry the blank tail of a full-screen terminal.
func TestRenderScreenAppliesErasuresAndTrimsTrailingBlanks(t *testing.T) {
	t.Parallel()
	output := []byte("\x1b[1;1Habcdef\x1b[1;1H\x1b[Kxy   \x1b[5;1H\r\n")

	got := RenderScreen(output, 10, 20)
	if diff := cmp.Diff("xy", got); diff != "" {
		t.Errorf("RenderScreen (-want +got):\n%s", diff)
	}
}

// TestRenderScreenEmptyOutputNamesAnEmptyScreen pins the error-message form for
// a session that produced nothing renderable.
func TestRenderScreenEmptyOutputNamesAnEmptyScreen(t *testing.T) {
	t.Parallel()
	if got, want := RenderScreen(nil, 10, 20), "(empty)"; got != want {
		t.Errorf("RenderScreen = %q, want %q", got, want)
	}
}

// TestRenderScreenTrimsBlankRowsAndSupportsFallbackDimensions pins the
// diagnostic's compact form and the fallback when no terminal size is given.
func TestRenderScreenTrimsBlankRowsAndSupportsFallbackDimensions(t *testing.T) {
	t.Parallel()
	output := []byte("\x1b[3;1Hhello\x1b[5;1Hworld   ")
	if diff := cmp.Diff("hello\n\nworld", RenderScreen(output, 10, 20)); diff != "" {
		t.Errorf("RenderScreen (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff("hello", RenderScreen([]byte("hello"), 0, 0)); diff != "" {
		t.Errorf("RenderScreen fallback dimensions (-want +got):\n%s", diff)
	}
}

// TestRenderScreenUsesTheScreenAfterTheAlternateScreenIsLeft pins that a
// launcher prompt printed after the TUI handed the screen back is what the
// diagnostic shows.
func TestRenderScreenUsesTheScreenAfterTheAlternateScreenIsLeft(t *testing.T) {
	t.Parallel()
	output := []byte("before\x1b[?1049h\x1b[2J\x1b[1;1HTUI\x1b[?1049lafter")
	if diff := cmp.Diff("after", RenderScreen(output, 10, 20)); diff != "" {
		t.Errorf("RenderScreen (-want +got):\n%s", diff)
	}
}

// TestRenderScreenSkipsTerminalStringsAndCharsetDesignations pins that DCS
// strings and charset designations never leak into the rendered screen.
func TestRenderScreenSkipsTerminalStringsAndCharsetDesignations(t *testing.T) {
	t.Parallel()
	output := []byte("a\x1b]0;title\x1b\\b\x1bPignored\x1b\\c\x1b(0d\x1b]unterminated")
	if diff := cmp.Diff("abcd", RenderScreen(output, 10, 20)); diff != "" {
		t.Errorf("RenderScreen (-want +got):\n%s", diff)
	}
}
