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
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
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
	t.Parallel()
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
			t.Parallel()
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

// TestExhaustructWorkaroundIgnoresReachOneType checks that each directive below
// reaches exactly the type exhaustruct v5 binds it to: the type a multiline
// declaration's closing token targets, the spec it shares a line with, or the
// type directly under a standalone comment. A directive spread to a neighbour
// makes the gate demand a pattern the linter never needs, and a dropped one
// lets a false finding return.
func TestExhaustructWorkaroundIgnoresReachOneType(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		decls string
		want  []string
	}{
		{
			"directive beside a multiline struct's closing brace",
			"type Alpha struct {\n\tField string\n} //exhaustruct:ignore\n",
			[]string{"example.com/mod/pkg.Alpha"},
		},
		{
			"ignore inside a struct above its closing brace",
			"type Alpha struct {\n\tField string\n\t//exhaustruct:ignore\n}\n",
			nil,
		},
		{
			"directive beside a grouped type's closing brace",
			"type (\n\tAlpha struct {\n\t\tField string\n\t} //exhaustruct:ignore\n)\n",
			[]string{"example.com/mod/pkg.Alpha"},
		},
		{
			"directive beside a grouped member's closing brace in a multi-member group",
			"type (\n\tAlpha struct {\n\t\tField string\n\t} //exhaustruct:ignore\n\tBeta struct{ Field string }\n)\n",
			[]string{"example.com/mod/pkg.Alpha"},
		},
		{
			"directive grouped with prose on a member's closing line binds the next type",
			"type (\n\tAlpha struct {\n\t\t//exhaustruct:ignore\n\t\t/* prose */ }\n\tBeta struct{}\n)\n",
			[]string{"example.com/mod/pkg.Beta"},
		},
		{
			"directive beside a line closing nested structs binds the innermost",
			"type Alpha struct {\n\tField struct {\n\t\tValue string\n\t}} //exhaustruct:ignore\n",
			nil,
		},
		{
			"directive beside an outer closing brace on its own line binds the outer struct",
			"type Alpha struct {\n\tField struct {\n\t\tValue string\n\t}\n} //exhaustruct:ignore\n",
			[]string{"example.com/mod/pkg.Alpha"},
		},
		{
			"directive beside a grouped declaration's closing parenthesis",
			"type (\n\tAlpha struct{ Field string }\n) //exhaustruct:ignore\n",
			nil,
		},
		{
			"directive above a grouped declaration's closing parenthesis",
			"type (\n\tAlpha struct{ Field string }\n\tBeta struct{ Field string }\n//exhaustruct:ignore\n)\n",
			nil,
		},
		{
			"standalone directive above a closing parenthesis sharing a member's line",
			"type (\n\tAlpha struct{ Field string }\n\tBeta struct{}\n\t//exhaustruct:ignore\n)\n",
			nil,
		},
		{
			"directive beside a closing parenthesis written on a member's line",
			"type (\n\tAlpha struct{ Field string }\n\tBee struct{ Field string }) //exhaustruct:ignore\n",
			[]string{"example.com/mod/pkg.Bee"},
		},
		{
			"local type beside a package-level directive",
			"//exhaustruct:ignore\ntype Alpha struct{ Field string }\n\nfunc build() any {\n\ttype Local struct{ Field string }\n\treturn Local{}\n}\n",
			[]string{"example.com/mod/pkg.Alpha"},
		},
		{
			"directive above a grouped declaration reaches no member",
			"//exhaustruct:ignore\ntype (\n\tAlpha struct{ Field string }\n\tBeta struct{ Field string }\n)\n",
			nil,
		},
		{
			"standalone directive between an inline one and the next type",
			"type Alpha struct {\n\tField string\n} //exhaustruct:ignore\n\n//exhaustruct:ignore\ntype Beta struct{ Field string }\n",
			[]string{"example.com/mod/pkg.Alpha", "example.com/mod/pkg.Beta"},
		},
		{
			"inline directive on a single-line type stays with it",
			"type Alpha struct{ Field string } //exhaustruct:ignore\ntype Beta struct{ Field string }\n",
			[]string{"example.com/mod/pkg.Alpha"},
		},
		{
			"inline directive on a grouped spec reaches only that spec",
			"type (\n\tAlpha struct{ Field string }\n\tBeta  struct{ Field string } //exhaustruct:ignore\n)\n",
			[]string{"example.com/mod/pkg.Beta"},
		},
		{
			"directive keeps its own type when a //line directive rewrites both onto one line",
			"//line a.go:100\ntype Alpha struct{} //exhaustruct:ignore\n//line b.go:100\ntype Beta struct{}\n",
			[]string{"example.com/mod/pkg.Alpha"},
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
			got := make([]string, 0, len(directives))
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
	t.Parallel()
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
		{`^example\.com/mod/pkg\.Confi.$`, nil, false},
		{`^example\.com/mod/pkg\.(Alpha|Confi.)$`, nil, false},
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
	t.Parallel()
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
		{"dot wildcard falls back to the regexp match", patternsFor(`^example\.com/mod/pkg\.Confi.$`), 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := len(staleExhaustructPatterns(test.patterns, directives)); got != test.want {
				t.Fatalf("stale patterns = %d, want %d", got, test.want)
			}
		})
	}
}

// TestCollectExhaustructDeclarationDirectives covers the shapes exhaustruct
// accepts and rejects. A directive reaches a type declaration (single or
// parenthesized) when it is written on the type's line, inline on the
// declaration line, or in a comment group directly above it — in either `//` or
// `/*` form.
// `Gamma` carries a directive on the same line as its closing brace, which v5
// retargets to the line the declaration opens on; an ignore inside the struct
// above that brace belongs to a field, not to `Gamma`. A directive above a
// grouped declaration's `type (` binds to that line, where no type starts, so
// it reaches no member; a directive above a member binds to that member, and a
// group holding one type still opens on its own line. The directive name ends
// at a space, tab, or newline, so `//exhaustruct:ignore<TAB>partial` is a
// directive. A directive attached to a composite literal inside a function
// body and one above a non-type declaration are not collected, because
// exhaustruct reads those from the analysed file itself and they need no
// pattern. A space after the delimiter makes the comment prose (`Theta`), as
// v5 reads it.
func TestCollectExhaustructDeclarationDirectives(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "go.mod"), "module example.com/mod\n\ngo 1.27\n")
	writeFixtureFile(t, filepath.Join(root, "pkg", "decls.go"), `package pkg

// Alpha does something.
//
//exhaustruct:ignore
type Alpha struct{ Field string }

type Gamma struct {
	//exhaustruct:ignore
	Field string
} //exhaustruct:ignore

//exhaustruct:ignore // Beta is built field-wise elsewhere
type Beta struct{ Field string }

type Delta struct{ Field string } /*exhaustruct:ignore*/

/*exhaustruct:ignore*/
type Epsilon struct{ Field string }

type Zeta struct{ Field string } //exhaustruct:ignore

//exhaustruct:enforce,ignore
type Eta struct{ Field string }

//exhaustruct:ignore	only the fields it reads
type Iota struct{ Field string }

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

//exhaustruct:ignore
type (
	First struct{ Field string }

	//exhaustruct:ignore
	Second struct{ Field string }

	Third struct{ Field string } //exhaustruct:ignore
)
`)
	writeFixtureFile(t, filepath.Join(root, "single", "single.go"), `package single

type (
	//exhaustruct:ignore
	Only struct{ Field string }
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
		"example.com/mod/grouped.Second",
		"example.com/mod/grouped.Third",
		"example.com/mod/pkg.Alpha",
		"example.com/mod/pkg.Beta",
		"example.com/mod/pkg.Delta",
		"example.com/mod/pkg.Epsilon",
		"example.com/mod/pkg.Eta",
		"example.com/mod/pkg.Gamma",
		"example.com/mod/pkg.Iota",
		"example.com/mod/pkg.Zeta",
		"example.com/mod/single.Only",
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
	var paths []string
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
		if filepath.Ext(path) == ".go" {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	workers := max(runtime.GOMAXPROCS(0), 4)
	results := make([][]exhaustructDirective, len(paths))
	errs := make([]error, len(paths))
	slots := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for index, path := range paths {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			content, err := os.ReadFile(path)
			if err != nil {
				errs[index] = err
				return
			}
			if !bytes.Contains(content, []byte(exhaustructDirectiveStem)) {
				return
			}
			found, err := exhaustructDirectivesInFile(module, root, path, content)
			if err != nil {
				errs[index] = err
				return
			}
			results[index] = found
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	var directives []exhaustructDirective
	for _, found := range results {
		directives = append(directives, found...)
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
			if exhaustructIgnoresTypeAtLine(file, fileSet, typeSpec) {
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
// typeSpec, mirroring the line-based lookup of exhaustruct v5. A type is looked
// up by the line its name is written on. Every line here is the file's physical
// line (token.FileSet.PositionFor without adjustment), as v5 reads positions
// through astutil.PhysicalPosition, so a //line directive cannot move two
// declarations onto one line. A directive reaches it when the line
// its own comment targets is that line: code can share either end of the
// comment, and code on a line retargets to itself when something opens there or
// else to the line the innermost multiline construct closing there opened on. A
// directive sharing no code line targets the line after its comment group ends.
// A directive standing inside the struct therefore binds nothing, and one beside
// a line closing several constructs binds only the construct that opened last.
// Nothing above a grouped declaration's `type (` reaches its members, and a `)`
// on a line of its own retargets to the group's opening line, reaching no
// member; written on a member's line it binds that member.
func exhaustructIgnoresTypeAtLine(file *ast.File, fileSet *token.FileSet, typeSpec *ast.TypeSpec) bool {
	openLine := fileSet.PositionFor(typeSpec.Name.Pos(), false).Line
	for _, group := range file.Comments {
		comment := exhaustructDirectiveComment(group)
		if comment == nil {
			continue
		}
		if exhaustructDirectiveTargetLine(file, fileSet, group, comment) == openLine {
			return true
		}
	}
	return false
}

// exhaustructDirectiveTargetLine returns the line v5 looks a type up by for the
// directive written in comment. Code can sit against either end of the comment,
// so each of those lines is asked first; a comment that shares no code line
// targets the line after its comment group ends.
func exhaustructDirectiveTargetLine(
	file *ast.File,
	fileSet *token.FileSet,
	group *ast.CommentGroup,
	comment *ast.Comment,
) int {
	first := fileSet.PositionFor(comment.Pos(), false).Line
	last := fileSet.PositionFor(comment.End(), false).Line
	for _, line := range [2]int{first, last} {
		if target, ok := exhaustructCodeLineTarget(file, fileSet, line); ok {
			return target
		}
	}
	return fileSet.PositionFor(group.End(), false).Line + 1
}

// exhaustructCodeLineTarget returns what v5 retargets a line to: itself when
// something opens on it, else the line the innermost construct closing there
// opened on. A line carrying no code reports ok == false.
func exhaustructCodeLineTarget(file *ast.File, fileSet *token.FileSet, line int) (int, bool) {
	target, carriesCode := 0, false
	ast.Inspect(file, func(node ast.Node) bool {
		switch node.(type) {
		case nil, *ast.Comment, *ast.CommentGroup:
			return false
		}
		start := fileSet.PositionFor(node.Pos(), false).Line
		if end := fileSet.PositionFor(node.End(), false).Line; end != start && end == line {
			if !carriesCode || start > target {
				target, carriesCode = start, true
			}
		}
		if start == line {
			target, carriesCode = line, true
		}
		return true
	})
	return target, carriesCode
}

// exhaustructDirectiveComment returns the first comment in group carrying the
// ignore directive, the one v5 reads; a later directive in the same group is
// dropped as a conflict upstream.
func exhaustructDirectiveComment(group *ast.CommentGroup) *ast.Comment {
	for _, comment := range group.List {
		if exhaustructIsIgnoreDirective(comment.Text) {
			return comment
		}
	}
	return nil
}

// exhaustructIsIgnoreDirective reports whether text is the ignore directive, in
// either comment form and alone or ahead of a comma-separated directive list.
func exhaustructIsIgnoreDirective(text string) bool {
	directive, found := strings.CutPrefix(exhaustructCommentBody(text), exhaustructDirectiveStem)
	if !found {
		return false
	}
	nameAndProse, _, _ := strings.Cut(directive, " ")
	nameAndProse, _, _ = strings.Cut(nameAndProse, "\t")
	nameAndProse, _, _ = strings.Cut(nameAndProse, "\n")
	return slices.Contains(strings.Split(nameAndProse, ","), "ignore")
}

// exhaustructCommentBody strips a comment's delimiters without trimming
// whitespace: v5 requires the directive to open the comment, so
// `// exhaustruct:ignore` and `/* exhaustruct:ignore */` are prose.
func exhaustructCommentBody(text string) string {
	if body, ok := strings.CutPrefix(text, "//"); ok {
		return body
	}
	body, _ := strings.CutPrefix(text, "/*")
	body, _ = strings.CutSuffix(body, "*/")
	return body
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
// body, a quantifier (`*`, `+`, `?`, `{n}`), a dot that is not escaped (it
// matches any byte, so the name it would yield is a guess), a character class,
// or a backslash escape other than `\.` — reports ok == false so the caller
// takes the fallback instead of minting bogus targets.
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
// metacharacters (quantifier braces included), only dots escaped as `\.`, and
// no backslash escape other than `\.`.
func isExhaustructLiteral(part string) bool {
	return !strings.ContainsAny(shallowedExhaustructDot(part), `\[]()|*+?{}$^.`)
}

// shallowedExhaustructDot blanks each escaped dot so a later search for a bare
// dot sees only the unescaped ones.
func shallowedExhaustructDot(part string) string {
	return strings.ReplaceAll(part, `\.`, " ")
}
