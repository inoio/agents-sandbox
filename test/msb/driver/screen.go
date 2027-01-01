package driver

import (
	"bytes"
	"strings"

	"github.com/creack/pty"
	"github.com/tonistiigi/vt100"
)

// Screen renders the session's last screen as plain text, for a failure
// message that needs to show what the terminal showed rather than the tail of
// its raw escape stream.
func (s *Session) Screen() string {
	rows, cols := fallbackTerminalRows, fallbackTerminalCols
	if s.master != nil {
		if gotRows, gotCols, err := pty.Getsize(s.master); err == nil && gotRows > 0 && gotCols > 0 {
			rows, cols = gotRows, gotCols
		}
	}
	return RenderScreen(s.Output(), rows, cols)
}

// RenderScreen renders output into a rows-by-cols screen and returns the
// non-blank lines of its final content. The alternate screen starts clean, so
// a TUI's screen is not mixed with the launcher output printed before it.
func RenderScreen(output []byte, rows, cols int) string {
	if rows <= 0 || cols <= 0 {
		rows, cols = fallbackTerminalRows, fallbackTerminalCols
	}
	chunk := lastScreenChunk(output)
	term := vt100.NewVT100(rows, cols)
	_, _ = term.Write([]byte(stripTerminalStrings(strings.ToValidUTF8(string(chunk), ""))))

	lines := make([]string, 0, rows)
	for _, row := range term.Content {
		lines = append(lines, strings.TrimRight(string(row), " "))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return "(empty)"
	}
	return strings.Join(lines, "\n")
}

// lastScreenChunk returns the output that belongs to the screen in force at
// the end: after the last alternate-screen enter while still on it, or after
// the last leave when the harness handed the alternate screen back.
func lastScreenChunk(output []byte) []byte {
	enter := bytes.LastIndex(output, []byte(AltScreenEnter))
	leave := bytes.LastIndex(output, []byte(altScreenLeave))
	if enter > leave {
		return output[enter+len(AltScreenEnter):]
	}
	if leave >= 0 {
		return output[leave+len(altScreenLeave):]
	}
	return output
}

// stripTerminalStrings removes terminal string controls (OSC, DCS, PM, APC)
// and character-set designations, which the screen renderer would otherwise
// paint as text.
func stripTerminalStrings(text string) string {
	var cleaned strings.Builder
	cleaned.Grow(len(text))
	for index := 0; index < len(text); {
		if text[index] != EscapeByte || index+1 >= len(text) {
			cleaned.WriteByte(text[index])
			index++
			continue
		}
		switch text[index+1] {
		case ']':
			index = skipTerminalString(text, index+2, []byte{'\a'}, []byte("\x1b\\"))
		case 'P', '^', '_':
			index = skipTerminalString(text, index+2, nil, []byte("\x1b\\"))
		case '(', ')', '*', '+':
			index += min(3, len(text)-index)
		default:
			cleaned.WriteByte(text[index])
			index++
		}
	}
	return cleaned.String()
}

// skipTerminalString returns the index just past a terminal string's
// terminator, accepting either an explicit terminator or the ST sequence.
func skipTerminalString(text string, start int, bell, st []byte) int {
	for index := start; index < len(text); index++ {
		if len(bell) > 0 && text[index] == bell[0] {
			return index + 1
		}
		if st != nil && text[index] == EscapeByte && index+1 < len(text) && text[index+1] == '\\' {
			return index + 2
		}
	}
	return len(text)
}
