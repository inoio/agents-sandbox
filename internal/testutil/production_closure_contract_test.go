package testutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// Production closure of the CLI: the packages `go build ./cmd/agents-sandbox`
// links, without the -test variant. `go list -deps` reads the import graph and
// prints one package path per line.
const launcherPackage = "./cmd/agents-sandbox"

// Driver closure of the shared untagged launch driver the msb suites import.
// It is test-support code that lives in non-test .go files, so the same
// "nothing test-only ships" rule must cover what it imports: a production
// package that leaked into it would link testing into every suite binary.
const driverPackage = "./test/msb/driver"

// testOnlyDependencies are the packages the production closure must not link.
// `testing` pulls in flag and os/exec's test plumbing; a test-support package
// (internal/testutil and its subtree) exists only to be imported by _test.go
// files.
var testOnlyDependencies = []string{
	"testing",
	"github.com/inoio/agents-sandbox/internal/testutil",
}

// TestProductionClosureLinksNoTesting enforces the "nothing test-only ships"
// convention on the CLI's production closure: whatever a consumer builds from
// ./cmd/agents-sandbox must not link testing or a test-support package. A
// production package that imported the untagged test-support package under
// test/ (the shared launch driver) would link testing into every binary; the
// driver's own closure is checked by TestDriverClosureLinksNoTesting.
func TestProductionClosureLinksNoTesting(t *testing.T) {
	root := moduleRoot(t)

	// Go's test cache tracks the files a test opens and the environment it
	// reads, but not what a subprocess reads, so a `go list` invocation alone
	// left the gate cache-blind: editing a production source reused a stale
	// PASS. Reading the module's production sources here makes every one of them
	// a tracked input, so changing cmd/ — the realistic regression, a
	// production import of `testing` — invalidates the cached result.
	readProductionSources(t, root)

	dependencies := productionClosure(t, root, launcherPackage)

	for _, dependency := range dependencies {
		if isTestOnlyDependency(dependency) {
			t.Errorf(
				"%s: the production closure links %s; a test-only package must not reach production code",
				launcherPackage,
				dependency,
			)
		}
	}
}

// TestDriverClosureLinksNoTesting is the sibling gate for the shared untagged
// driver: the spec names the cmd-closure check as "what keeps the shared driver
// honest", but a driver that imported a production package would not appear in
// the cmd closure at all. It reads the same production-source cache input — so
// editing a source invalidates the cached result the same way — and rejects
// testing and any test-support package from the driver's closure.
func TestDriverClosureLinksNoTesting(t *testing.T) {
	root := moduleRoot(t)

	readProductionSources(t, root)

	dependencies := productionClosure(t, root, driverPackage)

	for _, dependency := range dependencies {
		if isTestOnlyDependency(dependency) {
			t.Errorf(
				"%s: the driver closure links %s; a test-only package must not reach the shared driver's tests",
				driverPackage,
				dependency,
			)
		}
	}
}

// readProductionSources opens every non-test .go file in the module, so the test
// cache records them as inputs. It deliberately reads rather than parses: the
// content is irrelevant, only the read is, and os.ReadFile is the cheapest way
// to record it.
func readProductionSources(t *testing.T, root string) {
	t.Helper()
	productionSourcesRead.Do(func() {
		errProductionSources = openProductionSources(root)
	})
	if errProductionSources != nil {
		t.Fatalf("read production sources: %v", errProductionSources)
	}
}

var (
	productionSourcesRead sync.Once
	errProductionSources  error
)

func openProductionSources(root string) error {
	read := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root {
				if name := entry.Name(); name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		if _, err := os.ReadFile(path); err != nil {
			return err
		}
		read++
		return nil
	})
	if err != nil {
		return err
	}
	if read == 0 {
		return fmt.Errorf("no production Go sources found; is the module root correct?")
	}
	return nil
}

// productionClosure returns the package paths `go list -deps pkg` links,
// without the -test variant, memoized by (root, package).
func productionClosure(t *testing.T, root, pkg string) []string {
	t.Helper()
	key := root + "\x00" + pkg
	if cached, ok := productionClosureCache.Load(key); ok {
		return cached.([]string)
	}
	dependencies := listClosure(t, root, pkg)
	productionClosureCache.Store(key, dependencies)
	return dependencies
}

// listClosure asks the go tool for pkg's closure in root and returns it.
func listClosure(t *testing.T, root, pkg string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", pkg)
	list.Dir = root
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", pkg, err, out)
	}
	dependencies := strings.Fields(string(out))
	if len(dependencies) == 0 {
		t.Fatalf("go list -deps %s printed no dependencies", pkg)
	}
	return dependencies
}

// productionClosureCache memoizes productionClosure by (root, package): two
// gates check the CLI closure and one checks the driver's, and each `go list
// -deps` costs seconds. The module is static for the life of a test binary, so
// a cached closure cannot go stale.
var productionClosureCache sync.Map // root+"\x00"+pkg -> []string

// fixtureLeafPackage and fixtureRootPackage make up the tiny module the cache
// tests list. The root package imports the leaf, so their closures differ in a
// path derived from the module alone rather than from the host's toolchain.
const (
	fixtureLeafPackage = "./pkgs/leaf"
	fixtureRootPackage = "./pkgs/root"
	fixtureLeafFile    = "pkgs/leaf/leaf.go"
	fixtureRootFile    = "pkgs/root/root.go"
)

// fixtureModules records the module path of every fixture root written, so the
// cache tests can name the fixture's own packages in a closure.
var fixtureModules sync.Map // root -> modulePath

// writeFixtureModule writes a minimal module at root: a leaf package whose
// named function returns the given body and a root package that imports it.
// Two fixtures with different bodies therefore have different closures without
// any host dependency, which is what makes a cache keyed on the root and the
// package observable.
func writeFixtureModule(t *testing.T, root, modulePath, body string) {
	t.Helper()
	sources := map[string]string{
		"go.mod": "module " + modulePath + "\n\ngo 1.27\n",
		fixtureLeafFile: "package leaf\n\nimport \"fmt\"\n\n" +
			"func Hello() string { return fmt.Sprint(" + body + ") }\n",
		fixtureRootFile: "package root\n\nimport \"" + modulePath + "/pkgs/leaf\"\n\n" +
			"func Use() string { return leaf.Hello() }\n",
	}
	for name, content := range sources {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	fixtureModules.Store(root, modulePath)
}

// fixtureOtherFile is a second, import-free package a fixture module can gain,
// so one root can be asked for two packages whose closures differ.
const fixtureOtherFile = "pkgs/other/other.go"

// addFixtureOtherPackage writes an import-free package into the module at root
// and returns its list pattern.
func addFixtureOtherPackage(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(fixtureOtherFile))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(
		path,
		[]byte("package other\n\nfunc Name() string { return \"other\" }\n"),
		0o644,
	); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return "./pkgs/other"
}

// forgetCachedClosures drops the root's cached entries for pkgs, so a case
// starts from an empty cache whatever ran before it and leaves none behind.
func forgetCachedClosures(t *testing.T, root string, pkgs ...string) {
	t.Helper()
	drop := func() {
		for _, pkg := range pkgs {
			productionClosureCache.Delete(root + "\x00" + pkg)
		}
	}
	drop()
	t.Cleanup(drop)
}

// fixtureClosurePackage returns the dependency entry a fixture's leaf package
// has inside the given root's closure.
func fixtureClosurePackage(t *testing.T, root string) string {
	t.Helper()
	modulePath, ok := fixtureModules.Load(root)
	if !ok {
		t.Fatalf("no fixture module written at %s", root)
	}
	return modulePath.(string) + "/pkgs/leaf"
}

// TestProductionClosureMemoizesARepeatedLookup pins the memo: two lookups of
// one (root, package) run the go tool once, and the second returns that
// result whatever the tree now holds.
func TestProductionClosureMemoizesARepeatedLookup(t *testing.T) {
	root := t.TempDir()
	writeFixtureModule(t, root, "fixture.example/memo", `"hi"`)
	forgetCachedClosures(t, root, fixtureLeafPackage, fixtureRootPackage)

	first := productionClosure(t, root, fixtureRootPackage)
	if !slices.Contains(first, fixtureClosurePackage(t, root)) {
		t.Fatalf("productionClosure(%s) = %v, want the fixture's leaf package", fixtureRootPackage, first)
	}

	selector := filepath.Join(root, filepath.FromSlash(fixtureRootFile))
	if err := os.Remove(selector); err != nil {
		t.Fatalf("remove %s: %v", selector, err)
	}

	second := productionClosure(t, root, fixtureRootPackage)
	if diff := cmp.Diff(first, second); diff != "" {
		t.Errorf("second productionClosure = %v, want the first call's %v (-want +got):\n%s", second, first, diff)
	}
}

// TestProductionClosureSeparatesRootsAndPackages pins the cache key on both
// its parts, each on a fixture where only that part differs. Two roots with
// different module paths, and two packages within one root, must each answer
// for themselves: a key that dropped either part would serve the driver gate
// the CLI closure, or one fixture's closure for another's.
func TestProductionClosureSeparatesRootsAndPackages(t *testing.T) {
	sharedRoot := t.TempDir()
	writeFixtureModule(t, sharedRoot, "fixture.example/shared", `"shared"`)
	otherPackage := addFixtureOtherPackage(t, sharedRoot)
	forgetCachedClosures(t, sharedRoot, fixtureRootPackage, otherPackage)

	firstRoot := t.TempDir()
	secondRoot := t.TempDir()
	writeFixtureModule(t, firstRoot, "fixture.example/first", `"first"`)
	writeFixtureModule(t, secondRoot, "fixture.example/second", `"second"`)
	forgetCachedClosures(t, firstRoot, fixtureLeafPackage, fixtureRootPackage)
	forgetCachedClosures(t, secondRoot, fixtureLeafPackage, fixtureRootPackage)

	firstRootClosure := productionClosure(t, firstRoot, fixtureRootPackage)
	firstRootLeaf := productionClosure(t, firstRoot, fixtureLeafPackage)
	secondRootClosure := productionClosure(t, secondRoot, fixtureRootPackage)
	sharedRootClosure := productionClosure(t, sharedRoot, fixtureRootPackage)
	sharedOtherClosure := productionClosure(t, sharedRoot, otherPackage)

	for _, tc := range []struct {
		name   string
		got    []string
		want   []string
		absent []string
	}{
		{
			name:   "one root's root package",
			got:    firstRootClosure,
			want:   []string{fixtureClosurePackage(t, firstRoot)},
			absent: []string{fixtureClosurePackage(t, secondRoot)},
		},
		{
			name:   "another root's root package",
			got:    secondRootClosure,
			want:   []string{fixtureClosurePackage(t, secondRoot)},
			absent: []string{fixtureClosurePackage(t, firstRoot)},
		},
		{
			name:   "one root's leaf package",
			got:    firstRootLeaf,
			want:   []string{"fmt", "io", fixtureClosurePackage(t, firstRoot)},
			absent: []string{fixtureClosurePackage(t, secondRoot)},
		},
		{
			name:   "a module's root package",
			got:    sharedRootClosure,
			want:   []string{fixtureClosurePackage(t, sharedRoot)},
			absent: []string{"fixture.example/shared/pkgs/other"},
		},
		{
			name:   "another package in the same module",
			got:    sharedOtherClosure,
			want:   []string{"fixture.example/shared/pkgs/other"},
			absent: []string{fixtureClosurePackage(t, sharedRoot)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, dependency := range tc.want {
				if !slices.Contains(tc.got, dependency) {
					t.Errorf("closure %v does not list %s", tc.got, dependency)
				}
			}
			for _, dependency := range tc.absent {
				if slices.Contains(tc.got, dependency) {
					t.Errorf(
						"closure %v lists %s, want another fixture's or another package's closure",
						tc.got,
						dependency,
					)
				}
			}
		})
	}
}

// isTestOnlyDependency reports whether the dependency path is one the production
// closure must not link: `testing` itself, a package whose final path element is
// testing (a dependency's own test helper), or an internal/testutil package and
// its subtree. The trailing slash on the testutil prefix keeps an unrelated
// `internal/testutilx` from matching.
func isTestOnlyDependency(path string) bool {
	if slices.Contains(testOnlyDependencies, path) {
		return true
	}
	if strings.HasSuffix(path, "/testing") {
		return true
	}
	return strings.HasPrefix(path, "github.com/inoio/agents-sandbox/internal/testutil/")
}
