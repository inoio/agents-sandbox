package testutil

import (
	"path/filepath"
	"testing"
)

// TestViewIsImportedOnlyFromCommand pins that only cmd/agents-sandbox wires the
// presentation package into the CLI.
func TestViewIsImportedOnlyFromCommand(t *testing.T) {
	root := moduleRoot(t)
	modulePath := moduleImportPath(t, root)
	packages := modulePackages(t, root)
	known := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		if pkg.hasNonTest {
			known[pkg.dir] = true
		}
	}
	const viewImport = "internal/view"
	for _, pkg := range packages {
		if !pkg.hasNonTest || pkg.dir == "cmd/agents-sandbox" {
			continue
		}
		imports := allFilesModuleImports(t, filepath.Join(root, pkg.dir), modulePath, known)
		if imports[viewImport] {
			t.Errorf(
				"package %s imports %s/%s; only cmd/agents-sandbox may import internal/view in non-test source",
				pkg.dir,
				modulePath,
				viewImport,
			)
		}
	}
}
