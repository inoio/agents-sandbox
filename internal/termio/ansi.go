package termio

import (
	"strconv"
	"strings"
	"unicode"
)

// GreenBold wraps text in bold green SGR styling followed by a reset.
func GreenBold(text string) string { return ansiGreenBold + text + ansiReset }

// YellowBold wraps text in bold yellow SGR styling followed by a reset.
func YellowBold(text string) string { return ansiYellowBold + text + ansiReset }

// RedBold wraps text in bold red SGR styling followed by a reset.
func RedBold(text string) string { return ansiRedBold + text + ansiReset }

// Dim wraps text in dim SGR styling followed by a reset.
func Dim(text string) string { return ansiDim + text + ansiReset }

// StripANSICodes removes ANSI escape sequences from s, returning the visible
// text. It handles CSI sequences (ESC [ ... final byte) and two-byte escapes
// (ESC followed by a single character), which covers every sequence the CLI
// emits.
func StripANSICodes(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\x1b' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i >= len(s) {
			break
		}
		if s[i] == '[' {
			// CSI sequence: skip until a final byte in 0x40..0x7E.
			for i++; i < len(s); i++ {
				if s[i] >= 0x40 && s[i] <= 0x7e {
					break
				}
			}
			continue
		}
		// Two-byte escape: the ESC prefix consumes one more byte.
	}
	return b.String()
}

// EscapeControl escapes control and Unicode format characters, so a value from
// configuration can neither send terminal escape sequences, reorder the text
// (bidi overrides), nor add lines to the output it is shown in.
func EscapeControl(value string) string {
	var escaped strings.Builder
	for _, character := range value {
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) {
			quoted := strconv.QuoteRune(character)
			escaped.WriteString(quoted[1 : len(quoted)-1])
			continue
		}
		escaped.WriteRune(character)
	}
	return escaped.String()
}
