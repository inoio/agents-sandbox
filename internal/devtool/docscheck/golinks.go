package docscheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/docslink"
)

type goDocTarget struct {
	Line   int
	Page   string
	Anchor string
}

var (
	goPagePattern   = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)
	goAnchorPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	goLiteralURL    = regexp.MustCompile(
		regexp.QuoteMeta(docslink.BaseURL) + `/([A-Za-z0-9/._-]+?)\.html#([A-Za-z0-9._-]+)`,
	)
)

func parseGoDocTargets(rel, content string) ([]goDocTarget, error) {
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, rel, content, 0)
	if err != nil {
		return nil, err
	}
	var targets []goDocTarget
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.CallExpr:
			if target, ok := sectionURLCallTarget(fileSet, typed); ok {
				targets = append(targets, target)
			}
		case *ast.BasicLit:
			if typed.Kind != token.STRING {
				return true
			}
			targets = append(targets, literalURLTargets(fileSet, typed)...)
		}
		return true
	})
	slices.SortFunc(targets, func(left, right goDocTarget) int {
		if left.Line != right.Line {
			return left.Line - right.Line
		}
		if left.Page != right.Page {
			return strings.Compare(left.Page, right.Page)
		}
		return strings.Compare(left.Anchor, right.Anchor)
	})
	return targets, nil
}

func sectionURLCallTarget(fileSet *token.FileSet, call *ast.CallExpr) (goDocTarget, bool) {
	if !isSectionURL(calleeName(call.Fun)) || len(call.Args) != 2 {
		return goDocTarget{}, false
	}
	page, ok := stringLiteralValue(call.Args[0])
	if !ok || !goPagePattern.MatchString(page) {
		return goDocTarget{}, false
	}
	anchor, ok := stringLiteralValue(call.Args[1])
	if !ok || !goAnchorPattern.MatchString(anchor) {
		return goDocTarget{}, false
	}
	return goDocTarget{
		Line:   fileSet.Position(call.Pos()).Line,
		Page:   page,
		Anchor: anchor,
	}, true
}

func calleeName(function ast.Expr) string {
	switch typed := function.(type) {
	case *ast.Ident:
		return typed.Name
	case *ast.SelectorExpr:
		return typed.Sel.Name
	default:
		return ""
	}
}

func isSectionURL(name string) bool {
	return name == "SectionURL"
}

func stringLiteralValue(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

func literalURLTargets(fileSet *token.FileSet, literal *ast.BasicLit) []goDocTarget {
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return nil
	}
	startLine := fileSet.Position(literal.Pos()).Line
	var targets []goDocTarget
	for _, match := range goLiteralURL.FindAllStringSubmatchIndex(value, -1) {
		line := startLine + strings.Count(value[:match[0]], "\n")
		targets = append(targets, goDocTarget{
			Line:   line,
			Page:   value[match[2]:match[3]],
			Anchor: value[match[4]:match[5]],
		})
	}
	return targets
}

func (c *checker) checkGoTarget(rel string, target goDocTarget) []Violation {
	pageRel := "docs/" + target.Page + ".md"
	if !isRegularFile(filepath.Join(c.root, filepath.FromSlash(pageRel))) {
		return violation(rel, target.Line, fmt.Sprintf("doc link points at missing page %s", pageRel))
	}
	return c.checkFragment(rel, target.Line, pageRel, target.Anchor, pageRel)
}

func goSourceFiles(root string) ([]string, error) {
	var files []string
	for _, tree := range []string{"cmd", "internal"} {
		treeDir := filepath.Join(root, tree)
		info, err := os.Stat(treeDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		err = filepath.WalkDir(treeDir, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".go") {
				return nil
			}
			relative, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			files = append(files, filepath.ToSlash(relative))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(files)
	return files, nil
}
