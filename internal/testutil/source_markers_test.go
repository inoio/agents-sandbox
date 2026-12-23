package testutil

import (
	"go/ast"
	"go/token"
	"sort"
	"strings"
)

// reasonMarkers indexes the reason-bearing in-place markers a file's real
// comments carry. The marker is caller-supplied so the test-isolation gates
// (//testenv:allow) and the production host-command gate (//hostexec:allow)
// share one matching rule. Matching comments rather than raw lines means marker
// text inside a string literal is not a sanction, and the recorded column lets a
// standalone marker be told from a trailing marker on the previous statement.
type reasonMarkers struct {
	lines   []string
	onLine  map[int]bool
	columns map[int]int
	// owned records, by node start position, the nodes a marker annotates.
	owned map[token.Pos]bool
}

// newReasonMarkers collects the marker comments from a file parsed with
// parser.ParseComments, keyed on the line they sit on, and records which node
// each one annotates.
func newReasonMarkers(fset *token.FileSet, file *ast.File, lines []string, marker string) reasonMarkers {
	markers := reasonMarkers{
		lines:   lines,
		onLine:  map[int]bool{},
		columns: map[int]int{},
		owned:   make(map[token.Pos]bool),
	}
	var positions []token.Position
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if !isReasonBearingMarker(comment.Text, marker) {
				continue
			}
			position := fset.Position(comment.Pos())
			markers.onLine[position.Line] = true
			markers.columns[position.Line] = position.Column
			positions = append(positions, position)
		}
	}
	if len(positions) == 0 {
		return markers
	}
	nodes := markerAnnotatedNodes(file)
	for _, position := range positions {
		if owner := markerOwner(fset, nodes, lines, position); owner != nil {
			markers.owned[owner.Pos()] = true
		}
	}
	return markers
}

// markerAnnotatedNodes lists the nodes a marker can annotate, in source order.
// They are the syntax a reader attaches a host-command reason to: a call, a
// function value, the statement around either, and a var specification.
func markerAnnotatedNodes(file *ast.File) []ast.Node {
	var nodes []ast.Node
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.CallExpr, *ast.SelectorExpr, *ast.ExprStmt, *ast.AssignStmt, *ast.ReturnStmt,
			*ast.GenDecl, *ast.ValueSpec, *ast.DeclStmt, *ast.GoStmt, *ast.DeferStmt:
			nodes = append(nodes, typed)
		}
		return true
	})
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Pos() < nodes[j].Pos() })
	return nodes
}

// markerOwner returns the syntax a marker at position annotates, so a check asks
// only about the markers belonging to the node it judges:
//
//   - a standalone marker (only whitespace before it, at any indentation)
//     annotates the first syntax that starts after it within the innermost syntax
//     enclosing it, else that enclosing syntax, as when a marker opens a wrapped
//     call's arguments;
//   - a trailing marker annotates the call whose closing line it follows, else the
//     innermost syntax enclosing it.
//
// The enclosing syntax bounds a standalone marker, so an argument-list marker
// cannot be claimed by a launch later in the file.
func markerOwner(fset *token.FileSet, nodes []ast.Node, lines []string, position token.Position) ast.Node {
	if strings.TrimSpace(lineBefore(lines, position.Line, position.Column)) == "" {
		// A standalone marker introduces the syntax after it, so it belongs to the
		// first syntax starting after it inside the syntax that encloses it: a
		// marker opening a wrapped call's arguments belongs to that call's value,
		// never to a call later in the file. An argument the marker opens owns it
		// unless it is a literal, which names the enclosing call's own value.
		bound := enclosingNode(nodes, position, fset)
		if argument, ok := nextArgument(bound, position, fset); ok {
			if _, literal := argument.(*ast.BasicLit); literal {
				return bound
			}
			return argument
		}
		if owner := firstStartingWithin(nodes, bound, position, fset); owner != nil {
			return owner
		}
	}
	if call := callEndingOn(nodes, position, fset); call != nil {
		return call
	}
	return enclosingNode(nodes, position, fset)
}

// nextArgument returns the first argument of call that starts after position, and
// whether call has one, so a marker opening the argument list owns that argument.
func nextArgument(call ast.Node, position token.Position, fset *token.FileSet) (ast.Expr, bool) {
	callExpression, ok := call.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	for _, argument := range callExpression.Args {
		if fset.Position(argument.Pos()).Offset > position.Offset {
			return argument, true
		}
	}
	return nil, false
}

// enclosingNode returns the innermost annotated node that encloses position (or
// ends on its line), which bounds what a standalone marker may introduce.
func enclosingNode(nodes []ast.Node, position token.Position, fset *token.FileSet) ast.Node {
	return innermost(nodes, func(node ast.Node) bool { return encloses(node, position, fset) }, fset)
}

// firstStartingWithin returns the syntax that starts first after position without
// ending past bound's end. A nil bound allows any node after position.
func firstStartingWithin(nodes []ast.Node, bound ast.Node, position token.Position, fset *token.FileSet) ast.Node {
	var owner ast.Node
	for _, node := range nodes {
		start := fset.Position(node.Pos())
		if start.Offset <= position.Offset || (bound != nil && node.End() > bound.End()) {
			continue
		}
		if owner == nil || start.Offset < fset.Position(owner.Pos()).Offset {
			owner = node
		}
	}
	return owner
}

// callEndingOn returns the call whose closing parenthesis the marker follows: the
// call that ends furthest right on the marker's line.
func callEndingOn(nodes []ast.Node, position token.Position, fset *token.FileSet) ast.Node {
	var owner ast.Node
	for _, node := range nodes {
		if _, ok := node.(*ast.CallExpr); !ok || fset.Position(node.End()).Line != position.Line {
			continue
		}
		if owner == nil || fset.Position(node.End()).Column > fset.Position(owner.End()).Column {
			owner = node
		}
	}
	return owner
}

// encloses reports whether node starts at or before position and still reaches its
// line.
func encloses(node ast.Node, position token.Position, fset *token.FileSet) bool {
	return fset.Position(node.Pos()).Offset <= position.Offset && position.Line <= fset.Position(node.End()).Line
}

// innermost returns the last match in source order. Nodes are handed over in start
// order, so of nested candidates the inner one comes last; two that start together
// (a call and the statement around it) resolve to the call.
func innermost(nodes []ast.Node, match func(ast.Node) bool, fset *token.FileSet) ast.Node {
	var best ast.Node
	for _, node := range nodes {
		if match(node) && (best == nil || fset.Position(node.Pos()).Offset >= fset.Position(best.Pos()).Offset) {
			best = node
		}
	}
	return best
}

// lineBefore returns the text of line before column, the part of a line a marker
// comment must follow.
func lineBefore(lines []string, line, column int) string {
	if line < 1 || line > len(lines) {
		return ""
	}
	return lines[line-1][:min(column-1, len(lines[line-1]))]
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
// carries a marker comment, whoever it annotates. See hasOwnMarker for the
// ownership-aware form.
func (m reasonMarkers) rangeHas(start, end int) bool {
	for line := start; line <= end; line++ {
		if m.onLine[line] {
			return true
		}
	}
	return false
}

// hasOwnMarker reports whether a marker the node owns sits on one of the node's
// lines. rangeHas answers the same over raw lines, so a marker annotating syntax
// inside the node's span counts; hasOwnMarker asks only about markers that
// annotate the node itself.
func (m reasonMarkers) hasOwnMarker(fset *token.FileSet, node ast.Node) bool {
	if !m.owned[node.Pos()] {
		return false
	}
	start, end := fset.Position(node.Pos()).Line, fset.Position(node.End()).Line
	for line := start; line <= end; line++ {
		if m.onLine[line] {
			return true
		}
	}
	return false
}

// standaloneAboveHasOwned reports whether the node owns a standalone marker on the
// line immediately above it, the form that introduces the syntax below.
func (m reasonMarkers) standaloneAboveHasOwned(fset *token.FileSet, node ast.Node) bool {
	return m.owned[node.Pos()] && m.standaloneAboveHas(fset.Position(node.Pos()).Line)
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
