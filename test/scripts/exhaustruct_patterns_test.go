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
	exhaustructDirectivePrefix = "//exhaustruct:ignore"
)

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
		if matchingPattern(patterns, directive.fqn) == "" {
			t.Errorf(
				"%s: %s carries //exhaustruct:ignore but the trimpath workaround block has no pattern for it; "+
					"add ^%s$ to the block in .golangci.yml (group neighbouring types in one pattern)",
				directive.file, directive.fqn, regexp.QuoteMeta(directive.fqn),
			)
		}
	}
	for _, pattern := range patterns {
		if !patternMatchesAnyDirective(pattern, directives) {
			t.Errorf(
				".golangci.yml: stale pattern %s in the trimpath workaround block matches no //exhaustruct:ignore declaration; "+
					"remove it when the directive goes, or add the directive it was written for",
				pattern.source,
			)
		}
	}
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

// TestCollectExhaustructDeclarationDirectives covers the shapes exhaustruct
// accepts and rejects. A directive attached to a type declaration (single or
// grouped, on the decl or the spec) is collected; a directive attached to a
// composite literal inside a function body and one above a non-type declaration
// are not, because exhaustruct reads those from the analysed file itself and
// they need no pattern.
func TestCollectExhaustructDeclarationDirectives(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "go.mod"), "module example.com/mod\n\ngo 1.27\n")
	writeFixtureFile(t, filepath.Join(root, "pkg", "decls.go"), `package pkg

// Alpha does something.
//
//exhaustruct:ignore
type Alpha struct{ Field string }

//exhaustruct:ignore // Beta is built field-wise elsewhere
type Beta struct{ Field string }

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
		if !bytes.Contains(content, []byte(exhaustructDirectivePrefix)) {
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
	file, err := parser.ParseFile(token.NewFileSet(), path, content, parser.ParseComments)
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
			if hasExhaustructDirective(declaration.Doc) || hasExhaustructDirective(typeSpec.Doc) {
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

func hasExhaustructDirective(group *ast.CommentGroup) bool {
	if group == nil {
		return false
	}
	for _, comment := range group.List {
		if strings.HasPrefix(strings.TrimSpace(comment.Text), exhaustructDirectivePrefix) {
			return true
		}
	}
	return false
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

func matchingPattern(patterns []exhaustructPattern, fqn string) string {
	for _, pattern := range patterns {
		if pattern.expr.MatchString(fqn) {
			return pattern.source
		}
	}
	return ""
}

func patternMatchesAnyDirective(pattern exhaustructPattern, directives []exhaustructDirective) bool {
	for _, directive := range directives {
		if pattern.expr.MatchString(directive.fqn) {
			return true
		}
	}
	return false
}
