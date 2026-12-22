package termio

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "github.com/inoio/agents-sandbox"

// TestTermioDoesNotReachSandboxDomain pins that non-test termio source imports
// no internal/sandbox package, directly or transitively.
func TestTermioDoesNotReachSandboxDomain(t *testing.T) {
	ctx := build.Default
	ctx.UseAllFiles = true
	visited := make(map[string]bool)
	var visit func(dir, path string) error
	visit = func(dir, importPath string) error {
		if visited[importPath] {
			return nil
		}
		visited[importPath] = true
		pkg, err := ctx.ImportDir(dir, build.ImportComment)
		if err != nil {
			if _, ok := errors.AsType[*build.NoGoError](err); ok {
				return nil
			}
			return fmt.Errorf("import dir %s: %w", dir, err)
		}
		for _, imported := range pkg.Imports {
			if imported == modulePath+"/internal/sandbox" ||
				strings.HasPrefix(imported, modulePath+"/internal/sandbox/") {
				t.Errorf("package %s reaches domain package %s through import %s", importPath, imported, imported)
				continue
			}
			local, ok := strings.CutPrefix(imported, modulePath+"/")
			if !ok {
				continue
			}
			targetDir := filepath.Join(moduleRoot(t), filepath.FromSlash(local))
			if info, statErr := os.Stat(targetDir); statErr != nil || !info.IsDir() {
				continue
			}
			if err := visit(targetDir, imported); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(".", modulePath+"/internal/termio"); err != nil {
		t.Fatalf("visit termio imports: %v", err)
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above working directory")
		}
		dir = parent
	}
}

// TestTermioDeclaresNoStatusIdentifiers pins that placement and vocabulary for
// sandbox statuses live in package msb and view, not termio.
func TestTermioDeclaresNoStatusIdentifiers(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	files := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(files, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checkDecls(t, name, parsed)
	}
}

func checkDecls(t *testing.T, filename string, file *ast.File) {
	t.Helper()
	for _, decl := range file.Decls {
		switch typed := decl.(type) {
		case *ast.FuncDecl:
			if typed.Recv == nil {
				checkStatusIdentifier(t, filename, typed.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range typed.Specs {
				switch typedSpec := spec.(type) {
				case *ast.TypeSpec:
					checkStatusIdentifier(t, filename, typedSpec.Name.Name)
				case *ast.ValueSpec:
					for _, name := range typedSpec.Names {
						checkStatusIdentifier(t, filename, name.Name)
					}
				}
			}
		}
	}
}

func checkStatusIdentifier(t *testing.T, filename, name string) {
	t.Helper()
	if name == "StyleStatus" || strings.HasPrefix(name, "Status") {
		t.Errorf(
			"package termio declares %s in %s; sandbox status vocabulary and styling belong in package msb and internal/view",
			name,
			filename,
		)
	}
}
