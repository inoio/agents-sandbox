package testutil

import (
	"go/ast"
	"go/token"
	"strings"
)

// reasonMarkers indexes the reason-bearing in-place markers a file's real
// comments carry. The marker is caller-supplied so the test-isolation gates
// (//testenv:allow) and the production host-command gate (//hostexec:allow)
// share one matching rule. Matching comments rather than raw lines means marker
// text inside a string literal is not a sanction, and the recorded column lets a
// standalone marker be told from a trailing marker on the previous statement.
type reasonMarkers struct {
	marker  string
	lines   []string
	onLine  map[int]bool
	columns map[int]int
}

// newReasonMarkers collects the marker comments from a file parsed with
// parser.ParseComments, keyed on the line they sit on.
func newReasonMarkers(fset *token.FileSet, file *ast.File, lines []string, marker string) reasonMarkers {
	markers := reasonMarkers{
		marker:  marker,
		lines:   lines,
		onLine:  map[int]bool{},
		columns: map[int]int{},
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if !isReasonBearingMarker(comment.Text, marker) {
				continue
			}
			position := fset.Position(comment.Pos())
			markers.onLine[position.Line] = true
			markers.columns[position.Line] = position.Column
		}
	}
	return markers
}

// isReasonBearingMarker reports whether a comment's text is marker followed by a
// reason. A bare marker, or a longer word such as "allowance", is not a
// sanction.
func isReasonBearingMarker(text, marker string) bool {
	rest, found := strings.CutPrefix(text, marker)
	if !found || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return false
	}
	reason := strings.TrimSpace(rest)
	return reason != "" && reason != "TODO" && reason != "FIXME"
}

// rangeHas reports whether any line in the inclusive 1-based range [start,end]
// carries a marker comment. Scanning the range covers a call or statement that a
// formatter wrapped, so the marker can sit anywhere in it rather than only on
// its first line.
func (m reasonMarkers) rangeHas(start, end int) bool {
	for line := start; line <= end; line++ {
		if m.onLine[line] {
			return true
		}
	}
	return false
}

// standaloneAboveHas reports whether the line immediately above start is a
// standalone marker comment (nothing but whitespace precedes it), the form that
// keeps a wrapped statement readable. A trailing marker on the previous
// statement is not a standalone marker for this one.
func (m reasonMarkers) standaloneAboveHas(start int) bool {
	line := start - 1
	column, ok := m.columns[line]
	if !ok || line < 1 || line > len(m.lines) {
		return false
	}
	prefixEnd := min(column-1, len(m.lines[line-1]))
	return strings.TrimSpace(m.lines[line-1][:prefixEnd]) == ""
}
