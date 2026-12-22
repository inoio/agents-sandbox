package options

import (
	"errors"
	"go/build"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

var (
	// A minimal Logger+Prompter implementation satisfies the seam, so widening
	// RuntimeHomeMigrationUI to require extra methods fails compilation.
	_ RuntimeHomeMigrationUI = struct {
		termio.Logger
		termio.Prompter
	}{}
	// The seam provides at least Logger+Prompter, so narrowing it below those
	// two roles fails compilation.
	_ interface {
		termio.Logger
		termio.Prompter
	} = RuntimeHomeMigrationUI(nil)
)

const (
	modulePrefix = "github.com/inoio/agents-sandbox/"
	statePackage = modulePrefix + "internal/sandbox/state"
	// notify is the one deliberate documented edge to state (client-injection.md);
	// options consumes only its Config value type, so the walk does not descend into
	// it. Every other route to state is forbidden.
	deliberateStateEdgePackage = modulePrefix + "internal/notify"
)

// TestPackageImportClosureDoesNotReachState pins issue #532: the run-options
// aggregate must not depend on the state persistence package. The ProjectVMLock
// seam takes the leaf ProjectVMKey type, and vm adapts it to state.Key, so
// options stays clear of the state package's lock and state model. The walk
// follows module-local imports so a seam typed with a feature package that
// reaches state cannot bypass the boundary.
func TestPackageImportClosureDoesNotReachState(t *testing.T) {
	root := moduleRoot(t)
	visited := map[string]bool{}
	var walk func(dir, trail string)
	walk = func(dir, trail string) {
		if visited[dir] {
			return
		}
		visited[dir] = true
		pkg, err := build.Default.ImportDir(dir, build.ImportComment)
		if err != nil {
			if _, ok := errors.AsType[*build.NoGoError](err); ok {
				return
			}
			t.Fatalf("import dir %s: %v", dir, err)
		}
		for _, imported := range pkg.Imports {
			if imported == statePackage {
				t.Errorf(
					"options reaches %s via %s; keep seam types local or leaf",
					statePackage,
					trail+" -> "+imported,
				)
				continue
			}
			if imported == deliberateStateEdgePackage {
				continue
			}
			relative, ok := strings.CutPrefix(imported, modulePrefix)
			if !ok {
				continue
			}
			walk(filepath.Join(root, filepath.FromSlash(relative)), trail+" -> "+imported)
		}
	}
	walk(".", "options")
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the options package")
		}
		dir = parent
	}
}
