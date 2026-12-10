package scripts

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The trimpath exhaustruct workaround duplicates every //exhaustruct:ignore
// declaration as an ignore-pattern, because exhaustruct cannot read a trimmed
// export-data position (GaijinEntertainment/go-exhaustruct#174). The two lists
// must agree: a directive with no pattern becomes a nondeterministic false
// finding once its package is loaded from export data, and a pattern with no
// directive silently ignores a type that no longer needs it. This test owns
// that contract; see .operator-shared/specs/ci/quality-gates.md.

const (
	exhaustructWorkaroundBegin = "# BEGIN trimpath exhaustruct workaround"
	exhaustructWorkaroundEnd   = "# END trimpath exhaustruct workaround"
	exhaustructDirectiveStem   = "exhaustruct:"
)

// exhaustructPattern is one ignore-pattern in the workaround block. The gate
// checks each type name the pattern covers, so a grouped pattern like
// `pkg\.(Alpha|Beta)$` is validated per alternative: a stale ignore for one type
// cannot hide behind a sibling alternative that keeps the pattern matching.
type exhaustructPattern struct {
	source string
	expr   *regexp.Regexp
}

type exhaustructDirective struct {
	fqn  string
	file string
}

// TestExhaustructWorkaroundCoversDirectives is the repo gate: every
// declaration-scoped //exhaustruct:ignore has a matching pattern in the marked
// workaround block, and every pattern in that block matches one.
func TestExhaustructWorkaroundCoversDirectives(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)

	patterns, err := readExhaustructWorkaroundPatterns(filepath.Join(root, ".golangci.yml"))
	if err != nil {
		t.Fatalf("read the exhaustruct workaround patterns: %v", err)
	}
	if len(patterns) == 0 {
		t.Fatal("the trimpath exhaustruct workaround block has no ignore-patterns")
	}
	directives, err := collectExhaustructDeclarationDirectives(root)
	if err != nil {
		t.Fatalf("collect //exhaustruct:ignore declarations: %v", err)
	}
	if len(directives) == 0 {
		t.Fatal("no declaration-scoped //exhaustruct:ignore directives found; the extractor is broken")
	}

	for _, directive := range directives {
		if matchingPattern(patterns, directive.fqn) == nil {
			t.Errorf(
				"%s: %s carries //exhaustruct:ignore but the trimpath workaround block has no pattern for it; "+
					"add ^%s$ to the block in .golangci.yml (group neighbouring types in one pattern)",
				directive.file, directive.fqn, regexp.QuoteMeta(directive.fqn),
			)
		}
	}
	for _, stale := range staleExhaustructPatterns(patterns, directives) {
		t.Errorf(
			".golangci.yml: stale pattern %s in the trimpath workaround block %s; drop the type from the pattern when its directive goes",
			stale.pattern.source,
			stale.reason,
		)
	}
}

// staleExhaustructPattern records why a workaround pattern is stale: a grouped
// alternative without a directive still names the type, or a pattern matches no
// directive at all.
type staleExhaustructPattern struct {
	pattern exhaustructPattern
	reason  string
}

// staleExhaustructPatterns reports every pattern in the workaround block that no
// longer agrees with the directives. For an enumerable pattern it checks each
// alternative name individually, so a stale ignore for one type cannot hide
// behind a sibling that keeps the pattern matching. A pattern whose coverage
// cannot be enumerated is stale when it matches no directive at all.
func staleExhaustructPatterns(
	patterns []exhaustructPattern,
	directives []exhaustructDirective,
) []staleExhaustructPattern {
	directiveSet := make(map[string]struct{}, len(directives))
	for _, directive := range directives {
		directiveSet[directive.fqn] = struct{}{}
	}
	var stale []staleExhaustructPattern
	for _, pattern := range patterns {
		targets, enumerable := exhaustructPatternTargets(pattern.source)
		if !enumerable {
			if !matchesAnyDirective(pattern.expr, directives) {
				stale = append(stale, staleExhaustructPattern{pattern, "matches no //exhaustruct:ignore declaration"})
			}
			continue
		}
		for _, target := range targets {
			if _, ok := directiveSet[target]; !ok {
				stale = append(stale, staleExhaustructPattern{
					pattern,
					fmt.Sprintf("still matches %s, which carries no //exhaustruct:ignore directive", target),
				})
			}
		}
	}
	return stale
}

func matchesAnyDirective(expr *regexp.Regexp, directives []exhaustructDirective) bool {
	for _, directive := range directives {
		if expr.MatchString(directive.fqn) {
			return true
		}
	}
	return false
}

// TestReadExhaustructWorkaroundPatterns covers the marked-block scan: comments
// and blank lines inside the block are allowed, and a missing marker, an
// unterminated block, a malformed regexp, or a non-list line is an error rather
// than a silently empty list.
func TestReadExhaustructWorkaroundPatterns(t *testing.T) {
	t.Parallel()
	const validBlock = `
linters:
  settings:
    exhaustruct_v5:
      ignore-patterns:
        - ^net/http.Client$
        # BEGIN trimpath exhaustruct workaround
        # the comment explains the block
        - ^example\.com/mod/pkg\.(Alpha|beta)$

        - ^example\.com/mod/other\.Gamma$
        # END trimpath exhaustruct workaround
        - ^example\.com/mod/intentional\.Partial$
`
	tests := []struct {
		name        string
		content     string
		wantSources []string
		wantErr     string
	}{
		{
			"marked block",
			validBlock,
			[]string{`^example\.com/mod/pkg\.(Alpha|beta)$`, `^example\.com/mod/other\.Gamma$`},
			"",
		},
		{"missing begin marker", "ignore-patterns:\n  - ^x\\.Y$\n", nil, exhaustructWorkaroundBegin},
		{
			"unterminated block",
			strings.Replace(validBlock, "        # END trimpath exhaustruct workaround\n", "", 1),
			nil,
			"unterminated",
		},
		{
			"malformed regexp",
			strings.Replace(validBlock, `^example\.com/mod/other\.Gamma$`, `^example\.com/mod/(\.Gamma$`, 1),
			nil,
			"compile",
		},
		{
			"non-list line",
			strings.Replace(validBlock, "        # the comment explains the block", "        not-a-list-item", 1),
			nil,
			"unexpected line",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), ".golangci.yml")
			if err := os.WriteFile(path, []byte(test.content), 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			patterns, err := readExhaustructWorkaroundPatterns(path)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var sources []string
			for _, pattern := range patterns {
				sources = append(sources, pattern.source)
			}
			if strings.Join(sources, "\n") != strings.Join(test.wantSources, "\n") {
				t.Fatalf("patterns = %q, want %q", sources, test.wantSources)
			}
		})
	}
}

// TestExhaustructWorkaroundChecksEachGroupedAlternative guards the grouped-pattern
// case: a pattern like `pkg\.(Alpha|Beta)$` must fail once either alternative's
// directive is gone, even while the sibling alternative still has one. Otherwise
// a removed directive for one type hides behind the group and leaves a silent
// ignore. It drives staleExhaustructPatterns — the helper the gate uses — over a
// fixture repo, so a regression to any-match in the gate fails here too.
func TestExhaustructWorkaroundChecksEachGroupedAlternative(t *testing.T) {
	const groupedPattern = `^example\.com/mod/pkg\.(Alpha|Beta)$`

	tests := []struct {
		name       string
		decls      string
		wantDirect []string
		wantStale  []string
	}{
		{
			"both directives present",
			"//exhaustruct:ignore\ntype Alpha struct{ Field string }\n\n//exhaustruct:ignore\ntype Beta struct{ Field string }\n",
			[]string{"example.com/mod/pkg.Alpha", "example.com/mod/pkg.Beta"},
			nil,
		},
		{
			"one grouped alternative lost its directive",
			"//exhaustruct:ignore\ntype Alpha struct{ Field string }\n\ntype Beta struct{ Field string }\n",
			[]string{"example.com/mod/pkg.Alpha"},
			[]string{"still matches example.com/mod/pkg.Beta"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixtureFile(t, filepath.Join(root, "go.mod"), "module example.com/mod\n\ngo 1.27\n")
			writeFixtureFile(t, filepath.Join(root, "pkg", "decls.go"), "package pkg\n\n"+test.decls)

			directives, err := collectExhaustructDeclarationDirectives(root)
			if err != nil {
				t.Fatalf("collect directives: %v", err)
			}
			var gotDirect []string
			for _, directive := range directives {
				gotDirect = append(gotDirect, directive.fqn)
			}
			if strings.Join(gotDirect, "\n") != strings.Join(test.wantDirect, "\n") {
				t.Fatalf("directives = %q, want %q", gotDirect, test.wantDirect)
			}
			patterns := []exhaustructPattern{{source: groupedPattern, expr: regexp.MustCompile(groupedPattern)}}
			var reasons []string
			for _, stale := range staleExhaustructPatterns(patterns, directives) {
				reasons = append(reasons, stale.reason)
			}
			joined := strings.Join(reasons, "\n")
			if test.wantStale == nil && len(reasons) != 0 {
				t.Fatalf("stale reasons = %q, want none", reasons)
			}
			if test.wantStale != nil && !strings.Contains(joined, strings.Join(test.wantStale, "\n")) {
				t.Fatalf("stale reasons = %q, want %q", reasons, test.wantStale)
			}
			for _, directive := range directives {
				if matchingPattern(patterns, directive.fqn) == nil {
					t.Errorf("directive %s has no matching pattern", directive.fqn)
				}
			}
		})
	}
}

// TestExhaustructWorkaroundDoNotChain checks that a directive on its own line
// below a type reaches only the next declaration: exhaustruct fires a stale
// suppress warning for a neighbouring declaration it never ignored, so the
// gate would otherwise report agreement while that warning returns.
func TestExhaustructWorkaroundDoNotChain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		decls string
		want  []string
	}{
		{
			"directive above a type and below another",
			"type Alpha struct{ Field string }\n\n//exhaustruct:ignore\ntype Beta struct{ Field string }\n",
			[]string{"example.com/mod/pkg.Beta"},
		},
		{
			"directive inline on a grouped spec",
			"type (\n\tAlpha struct{ Field string }\n\tBeta  struct{ Field string } //exhaustruct:ignore\n)\n",
			[]string{"example.com/mod/pkg.Beta"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFixtureFile(t, filepath.Join(root, "go.mod"), "module example.com/mod\n\ngo 1.27\n")
			writeFixtureFile(t, filepath.Join(root, "pkg", "decls.go"), "package pkg\n\n"+test.decls)

			directives, err := collectExhaustructDeclarationDirectives(root)
			if err != nil {
				t.Fatalf("collect directives: %v", err)
			}
			var got []string
			for _, directive := range directives {
				got = append(got, directive.fqn)
			}
			sort.Strings(got)
			if strings.Join(got, "\n") != strings.Join(test.want, "\n") {
				t.Fatalf("directives = %q, want %q", got, test.want)
			}
		})
	}
}

// TestExhaustructPatternTargets covers the pattern-to-type expansion: grouped
// alternatives expand to each member, a single anchored name is its own target,
// and any other shape reports enumerable == false so it falls back rather than
// minting a bogus target.
func TestExhaustructPatternTargets(t *testing.T) {
	const module = "example.com/mod"
	tests := []struct {
		source     string
		want       []string
		enumerable bool
	}{
		{`^example\.com/mod/pkg\.(Alpha|Beta)$`, []string{module + "/pkg.Alpha", module + "/pkg.Beta"}, true},
		{`^example\.com/mod/pkg\.Gamma$`, []string{module + "/pkg.Gamma"}, true},
		{`^example\.com/mod/other\..+$`, nil, false},
		{`^example\.com/mod/other\.(Opt$|Gone)$`, nil, false},
		{`^example\.com/mod/other\.Opt\$`, nil, false},
		{`^example\.com/mod/other\.(Opt|\d+)$`, nil, false},
		{`^example\.com/mod/pkg\.Table{1}$`, nil, false},
		{`^example\.com/mod/pkg\.(Alpha|Table{1})$`, nil, false},
	}
	for _, test := range tests {
		regexp.MustCompile(test.source)
		got, enumerable := exhaustructPatternTargets(test.source)
		if enumerable != test.enumerable {
			t.Errorf("enumerable(%q) = %v, want %v", test.source, enumerable, test.enumerable)
		}
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(test.want, "\n") {
			t.Errorf("targets(%q) = %q, want %q", test.source, got, test.want)
		}
	}
}

// TestStaleExhaustructPatterns covers the gate's stale detection: an enumerable
// pattern is stale per alternative once one loses its directive, and a pattern
// whose coverage cannot be enumerated is stale when it matches no directive.
func TestStaleExhaustructPatterns(t *testing.T) {
	const module = "example.com/mod"
	directives := []exhaustructDirective{
		{fqn: module + "/pkg.Alpha"},
		{fqn: module + "/pkg.Beta"},
		{fqn: module + "/other.Opt"},
	}
	patternsFor := func(sources ...string) []exhaustructPattern {
		patterns := make([]exhaustructPattern, 0, len(sources))
		for _, source := range sources {
			patterns = append(patterns, exhaustructPattern{source: source, expr: regexp.MustCompile(source)})
		}
		return patterns
	}
	tests := []struct {
		name     string
		patterns []exhaustructPattern
		want     int
	}{
		{"all enumerable alternatives carry directives", patternsFor(`^example\.com/mod/pkg\.(Alpha|Beta)$`), 0},
		{"one grouped alternative lost its directive", patternsFor(`^example\.com/mod/pkg\.(Alpha|Gamma)$`), 1},
		{"non-enumerable pattern matches a directive", patternsFor(`^example\.com/mod/other\..+$`), 0},
		{"non-enumerable pattern matches no directive", patternsFor(`^example\.com/mod/gone\..+$`), 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := len(staleExhaustructPatterns(test.patterns, directives)); got != test.want {
				t.Fatalf("stale patterns = %d, want %d", got, test.want)
			}
		})
	}
}

// TestCollectExhaustructDeclarationDirectives covers the shapes exhaustruct
// accepts and rejects. A directive reaches a type declaration (single or
// grouped) when it is written on the type's line, inline on the declaration
// line, or in a comment group directly above it — in either `//` or `/*` form.
// A directive attached to a composite literal inside a function body and one
// above a non-type declaration are not collected, because exhaustruct reads
// those from the analysed file itself and they need no pattern. A space after
// the `//` is tolerated here even though exhaustruct reads that form as prose:
// ignoring it is the safe direction for the gate.
func TestCollectExhaustructDeclarationDirectives(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "go.mod"), "module example.com/mod\n\ngo 1.27\n")
	writeFixtureFile(t, filepath.Join(root, "pkg", "decls.go"), `package pkg

// Alpha does something.
//
//exhaustruct:ignore
type Alpha struct{ Field string }

//exhaustruct:ignore
type Gamma struct{ Field string } // was flagged before the directive

//exhaustruct:ignore // Beta is built field-wise elsewhere
type Beta struct{ Field string }

type Delta struct{ Field string } /*exhaustruct:ignore*/

/*exhaustruct:ignore*/
type Epsilon struct{ Field string }

type Zeta struct{ Field string } //exhaustruct:ignore

//exhaustruct:enforce,ignore
type Eta struct{ Field string }

// exhaustruct:ignore
type Theta struct{ Field string }

//exhaustruct:ignore
var notAType = 1

func build() any {
	//exhaustruct:ignore // the literal sets only what it needs
	return Alpha{}
}
`)
	writeFixtureFile(t, filepath.Join(root, "grouped", "grouped.go"), `package grouped

type (
	//exhaustruct:ignore
	First struct{ Field string }

	Second struct{ Field string }
)
`)
	writeFixtureFile(t, filepath.Join(root, "skipped", "testdata", "fixture.go"), `package testdata

//exhaustruct:ignore
type IgnoredFixture struct{ Field string }
`)
	writeFixtureFile(t, filepath.Join(root, "skipped", "vendor", "dep", "dep.go"), `package dep

//exhaustruct:ignore
type Vendored struct{ Field string }
`)

	directives, err := collectExhaustructDeclarationDirectives(root)
	if err != nil {
		t.Fatalf("collect directives: %v", err)
	}
	var got []string
	for _, directive := range directives {
		got = append(got, directive.fqn)
	}
	sort.Strings(got)
	want := []string{
		"example.com/mod/grouped.First",
		"example.com/mod/pkg.Alpha",
		"example.com/mod/pkg.Beta",
		"example.com/mod/pkg.Delta",
		"example.com/mod/pkg.Epsilon",
		"example.com/mod/pkg.Eta",
		"example.com/mod/pkg.Gamma",
		"example.com/mod/pkg.Theta",
		"example.com/mod/pkg.Zeta",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("directives = %q, want %q", got, want)
	}
}

func writeFixtureFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create fixture directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
}

func readExhaustructWorkaroundPatterns(path string) ([]exhaustructPattern, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(content), "\n")
	inBlock := false
	sawBlock := false
	var patterns []exhaustructPattern
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, exhaustructWorkaroundBegin):
			inBlock = true
			sawBlock = true
		case strings.HasPrefix(trimmed, exhaustructWorkaroundEnd):
			inBlock = false
		case !inBlock:
			continue
		case strings.HasPrefix(trimmed, "- "):
			source := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			expr, err := regexp.Compile(source)
			if err != nil {
				return nil, fmt.Errorf("%s:%d: compile ignore-pattern %q: %w", path, index+1, source, err)
			}
			patterns = append(patterns, exhaustructPattern{source: source, expr: expr})
		case trimmed != "" && !strings.HasPrefix(trimmed, "#"):
			return nil, fmt.Errorf("%s:%d: unexpected line in the workaround block: %q", path, index+1, line)
		}
	}
	if !sawBlock {
		return nil, fmt.Errorf("%s: no %q marker", path, exhaustructWorkaroundBegin)
	}
	if inBlock {
		return nil, fmt.Errorf("%s: unterminated workaround block, missing %q", path, exhaustructWorkaroundEnd)
	}
	return patterns, nil
}

func collectExhaustructDeclarationDirectives(root string) ([]exhaustructDirective, error) {
	module, err := readModulePath(root)
	if err != nil {
		return nil, err
	}
	var directives []exhaustructDirective
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root && skipExhaustructScanDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(content, []byte(exhaustructDirectiveStem)) {
			return nil
		}
		found, err := exhaustructDirectivesInFile(module, root, path, content)
		if err != nil {
			return err
		}
		directives = append(directives, found...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(directives, func(i, j int) bool {
		if directives[i].fqn == directives[j].fqn {
			return directives[i].file < directives[j].file
		}
		return directives[i].fqn < directives[j].fqn
	})
	return directives, nil
}

func exhaustructDirectivesInFile(module, root, path string, content []byte) ([]exhaustructDirective, error) {
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, path, content, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	relativeDir, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	importPath := module
	if relativeDir != "." {
		importPath += "/" + filepath.ToSlash(relativeDir)
	}
	if strings.HasSuffix(file.Name.Name, "_test") {
		importPath += "_test"
	}
	relativeFile, err := filepath.Rel(root, path)
	if err != nil {
		return nil, err
	}

	var directives []exhaustructDirective
	ast.Inspect(file, func(node ast.Node) bool {
		declaration, ok := node.(*ast.GenDecl)
		if !ok || declaration.Tok != token.TYPE {
			return true
		}
		for _, spec := range declaration.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			if exhaustructIgnoresTypeAtLine(file.Comments, fileSet, declaration, typeSpec) {
				directives = append(directives, exhaustructDirective{
					fqn:  importPath + "." + typeSpec.Name.Name,
					file: filepath.ToSlash(relativeFile),
				})
			}
		}
		return false
	})
	return directives, nil
}

// exhaustructIgnoresTypeAtLine reports whether an //exhaustruct:ignore applies to
// typeSpec, mirroring the line-based lookup of exhaustruct v5: a directive
// reaches the type when it is written on the type's own line, or in a comment
// group that ends on the line directly above it, and either `//` or `/*` comment
// form counts. A grouped declaration's doc reaches every type in it.
func exhaustructIgnoresTypeAtLine(
	comments []*ast.CommentGroup,
	fileSet *token.FileSet,
	declaration *ast.GenDecl,
	typeSpec *ast.TypeSpec,
) bool {
	typeLine := fileSet.Position(typeSpec.Pos()).Line
	declarationLine := fileSet.Position(declaration.Pos()).Line
	for _, group := range comments {
		if !hasExhaustructIgnore(group) {
			continue
		}
		first := fileSet.Position(group.Pos()).Line
		last := fileSet.Position(group.End()).Line
		writtenOnTypeLine := first <= typeLine && typeLine <= last
		writtenDirectlyAbove := last+1 == typeLine || (declaration.Doc == group && last+1 == declarationLine)
		if writtenOnTypeLine || writtenDirectlyAbove {
			return true
		}
	}
	return false
}

// hasExhaustructIgnore reports whether a comment in group is the ignore
// directive, in either comment form and alone or ahead of a comma-separated
// directive list.
func hasExhaustructIgnore(group *ast.CommentGroup) bool {
	for _, comment := range group.List {
		directive, found := strings.CutPrefix(exhaustructCommentBody(comment.Text), exhaustructDirectiveStem)
		if !found {
			continue
		}
		nameAndProse, _, _ := strings.Cut(directive, " ")
		if slices.Contains(strings.Split(nameAndProse, ","), "ignore") {
			return true
		}
	}
	return false
}

// exhaustructCommentBody strips a comment's delimiters, tolerating the space a
// writer of `// exhaustruct:ignore` adds, which exhaustruct reads as prose.
func exhaustructCommentBody(text string) string {
	if body, ok := strings.CutPrefix(text, "//"); ok {
		return strings.TrimSpace(body)
	}
	body, _ := strings.CutPrefix(text, "/*")
	body, _ = strings.CutSuffix(body, "*/")
	return strings.TrimSpace(body)
}

func skipExhaustructScanDir(name string) bool {
	if name == "testdata" || name == "vendor" {
		return true
	}
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func readModulePath(root string) (string, error) {
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" {
			return fields[1], nil
		}
	}
	return "", fmt.Errorf("%s: no module directive", filepath.Join(root, "go.mod"))
}

func matchingPattern(patterns []exhaustructPattern, fqn string) *exhaustructPattern {
	for index := range patterns {
		if patterns[index].expr.MatchString(fqn) {
			return &patterns[index]
		}
	}
	return nil
}

// exhaustructPatternTargets returns the type names an enumerable pattern is
// written to cover: `^prefix\.(Alpha|Beta)$` expands to `prefix.Alpha` and
// `prefix.Beta`, and a plain `^prefix\.Alpha$` is its own target. A pattern that
// is not exactly that shape reports enumerable == false, so its coverage is
// judged by which directives it matches rather than by a guessed expansion.
func exhaustructPatternTargets(source string) (targets []string, enumerable bool) {
	prefix, alternatives, ok := splitExhaustructAlternation(source)
	if !ok {
		return nil, false
	}
	targets = make([]string, 0, len(alternatives))
	for _, alternative := range alternatives {
		targets = append(targets, unescapeExhaustructPatternLiteral(prefix+alternative))
	}
	return targets, true
}

// unescapeExhaustructPatternLiteral turns the escaped regexp literal that a
// decomposable pattern divides into (for example `example\.com/mod/pkg\.Alpha`,
// with escaped dots) back into the plain type name exhaustruct reports.
func unescapeExhaustructPatternLiteral(literal string) string {
	return strings.ReplaceAll(literal, `\.`, ".")
}

// splitExhaustructAlternation splits a pattern of exactly the shape
// `^prefix\.(Alpha|Beta|…)$` or `^prefix\.Alpha$` into its escaped literal prefix
// and its member names. Anything else — an escaped final `$`, a `$` inside the
// body, a quantifier (`*`, `+`, `?`, `{n}`), a character class, or a backslash
// escape other than `\.` — reports ok == false so the caller takes the fallback
// instead of minting bogus targets.
func splitExhaustructAlternation(source string) (prefix string, alternatives []string, ok bool) {
	if !strings.HasPrefix(source, "^") || !strings.HasSuffix(source, "$") || strings.HasSuffix(source, `\$`) {
		return "", nil, false
	}
	body := source[1 : len(source)-1]
	if strings.Contains(body, "$") || strings.ContainsAny(body, "[]*+?{}") {
		return "", nil, false
	}
	groupStart := strings.LastIndex(body, "(")
	if groupStart == -1 {
		if strings.ContainsAny(body, "()|") || !isExhaustructLiteral(body) {
			return "", nil, false
		}
		return body, []string{""}, true
	}
	if body[len(body)-1] != ')' {
		return "", nil, false
	}
	prefix, group := body[:groupStart], body[groupStart+1:len(body)-1]
	if strings.ContainsAny(prefix, "()|") || strings.ContainsAny(group, "()") || !isExhaustructLiteral(prefix) {
		return "", nil, false
	}
	members := strings.Split(group, "|")
	if slices.Contains(members, "") {
		return "", nil, false
	}
	for _, member := range members {
		if !isExhaustructLiteral(member) {
			return "", nil, false
		}
	}
	return prefix, members, true
}

// isExhaustructLiteral reports whether part is a plain regexp literal: no
// metacharacters (quantifier braces included) and no backslash escape other
// than `\.`.
func isExhaustructLiteral(part string) bool {
	rest := strings.ReplaceAll(part, `\.`, ".")
	return !strings.ContainsAny(rest, `\[]()|*+?{}$^`)
}
