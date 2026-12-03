package testutil

import (
	"go/ast"
	"go/build"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// hostExecAllowMarker sanctions one production host-command launch. The
// launcher prefers the in-process SDK (docker, microsandbox, go-git) over the
// corresponding CLI, so a production shell-out is a deliberate exception rather
// than a default. The marker must carry a reason. The package's single exec seam
// carries one too, but that marker sanctions only the seam declaration: each
// launch routed through the seam needs its own reason, so a new command cannot
// slip in under an already-marked seam.
const hostExecAllowMarker = "//hostexec:allow"

// hostExecLaunchers names the stdlib calls that start a host process or locate
// one. os/exec's Command and CommandContext are the constructors; os.StartProcess
// and syscall.Exec/ForkExec bypass os/exec; LookPath is included because probing
// for a host executable is the same boundary crossing.
var hostExecLaunchers = map[string]map[string]string{
	"os/exec": {
		"Command":        "exec.Command",
		"CommandContext": "exec.CommandContext",
		"LookPath":       "exec.LookPath",
	},
	"os":      {"StartProcess": "os.StartProcess"},
	"syscall": {"Exec": "syscall.Exec", "ForkExec": "syscall.ForkExec"},
}

// hostExecUse records a production source that launches or locates a host
// command.
type hostExecUse struct {
	pos  token.Position
	what string
}

// TestProductionCodeLaunchesNoUnsanctionedHostCommand keeps the launcher's
// host-command surface at the four packages that own it (opener, notify,
// hostenv, runtime). It scans the packages the CLI binary links and fails on
// every os/exec, os.StartProcess or syscall.Exec/ForkExec use unless the use's
// statement carries, or has immediately above it, a reason-bearing
// //hostexec:allow marker. The rule is in-place, so it needs no hand-maintained
// allowlist: a new package that shells out fails whether or not someone
// remembered to update a list. The fixture tests below pin the scanner.
func TestProductionCodeLaunchesNoUnsanctionedHostCommand(t *testing.T) {
	root := moduleRoot(t)
	modulePath := moduleImportPath(t, root)

	// The package set comes from `go list`, which the test cache does not track;
	// reading every production source makes each one an input so an edit reruns
	// the gate instead of reusing a stale PASS.
	readProductionSources(t, root)

	for _, use := range productionHostExecUses(t, root, productionPackageDirs(t, root, modulePath)) {
		t.Errorf(
			"%s: production code launches a host command (%s); route it through the package's exec seam and mark the launch `%s <reason>`, or keep the work in-process",
			use.pos,
			use.what,
			hostExecAllowMarker,
		)
	}
}

// productionPackageDirs returns the module-local directories in the CLI's
// production closure, as slash-separated paths relative to the module root.
func productionPackageDirs(t *testing.T, root, modulePath string) []string {
	t.Helper()
	var dirs []string
	for _, dependency := range productionClosure(t, root, launcherPackage) {
		switch {
		case dependency == modulePath:
			dirs = append(dirs, ".")
		case strings.HasPrefix(dependency, modulePath+"/"):
			dirs = append(dirs, strings.TrimPrefix(dependency, modulePath+"/"))
		}
	}
	sort.Strings(dirs)
	return dirs
}

// productionHostExecUses returns every host-command launch in the non-test .go
// files of dirs that the default build compiles. A *_test.go file is skipped:
// the test-isolation gates own test sources, and an integration- or msb-tagged
// file is not part of the shipped binary.
func productionHostExecUses(t *testing.T, root string, dirs []string) []hostExecUse {
	t.Helper()
	var uses []hostExecUse
	for _, dir := range dirs {
		absDir := filepath.Join(root, dir)
		entries, err := os.ReadDir(absDir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			inDefaultBuild, err := build.Default.MatchFile(absDir, name)
			if err != nil {
				t.Fatalf("match %s: %v", filepath.Join(dir, name), err)
			}
			if !inDefaultBuild {
				continue
			}
			path := filepath.Join(absDir, name)
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			parsed := cachedParseGoFile(t, path, src)
			uses = append(uses, hostExecUsesIn(parsed.fset, parsed.file, strings.Split(string(src), "\n"))...)
		}
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos.String() < uses[j].pos.String() })
	return uses
}

// hostExecUsesIn reports the host-command launches and seam references in one
// parsed file. Matching the selector expression rather than only the call means
// the seam form `var execCommand = exec.Command` is flagged too, not just a
// direct call. It also tracks a package-level identifier initialized from a
// launcher selector and reports each call routed through it, so the seam's own
// marker cannot sanction an unmarked launch site. A selector is recognized
// through the file's own import names, so an aliased import is still flagged;
// the description uses the canonical package name. A use the source sanctions
// with a reason-bearing //hostexec:allow marker is not reported.
func hostExecUsesIn(fset *token.FileSet, file *ast.File, lines []string) []hostExecUse {
	imports := importedPackagesByLocalName(file)
	markers := newReasonMarkers(fset, file, lines, hostExecAllowMarker)
	statements := fileStatements(file)
	callsByFunction := make(map[token.Pos]*ast.CallExpr)
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			callsByFunction[selector.Pos()] = call
		}
		return true
	})
	seams := hostExecSeams(file, imports)

	var uses []hostExecUse
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if seam, ok := seams[callThroughSeam(call)]; ok {
				if !callIsSanctioned(fset, markers, statements, call) {
					uses = append(uses, hostExecUse{
						pos:  fset.Position(call.Pos()),
						what: hostExecUseDetail(seam.importPath, seam.name, call),
					})
				}
				return true
			}
		}
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		base, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		call := callsByFunction[selector.Pos()]
		what := hostExecUseDetail(imports[base.Name], selector.Sel.Name, call)
		if what == "" {
			return true
		}
		sanctioned := ast.Node(selector)
		if call != nil {
			sanctioned = call
		}
		if callIsSanctioned(fset, markers, statements, sanctioned) {
			return true
		}
		uses = append(uses, hostExecUse{pos: fset.Position(selector.Pos()), what: what})
		return true
	})
	return uses
}

// hostExecSeam is a package-level identifier initialized from a launcher
// selector, the injection point a package routes its host commands through.
type hostExecSeam struct {
	importPath string
	name       string
}

// hostExecSeams indexes the package-level identifiers a file initializes from a
// launcher selector, keyed on the identifier's resolved object so a local
// variable that shadows the seam is not mistaken for it.
//
//nolint:staticcheck // parser-resolved objects identify this file's own package-level seams; no type information is needed
func hostExecSeams(file *ast.File, imports map[string]string) map[*ast.Object]hostExecSeam {
	seams := map[*ast.Object]hostExecSeam{}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.VAR {
			continue
		}
		for _, specification := range general.Specs {
			value, ok := specification.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for index, name := range value.Names {
				if name.Obj == nil || index >= len(value.Values) {
					continue
				}
				selector, ok := value.Values[index].(*ast.SelectorExpr)
				if !ok {
					continue
				}
				base, ok := selector.X.(*ast.Ident)
				if !ok {
					continue
				}
				if _, ok := hostExecLaunchers[imports[base.Name]][selector.Sel.Name]; !ok {
					continue
				}
				seams[name.Obj] = hostExecSeam{importPath: imports[base.Name], name: selector.Sel.Name}
			}
		}
	}
	return seams
}

// callThroughSeam returns the resolved object behind a call whose callee is a
// plain identifier, or nil when the call is not of that form.
//
//nolint:staticcheck // parser-resolved objects tell the seam from a shadowing local without type information
func callThroughSeam(call *ast.CallExpr) *ast.Object {
	ident, ok := call.Fun.(*ast.Ident)
	if !ok {
		return nil
	}
	return ident.Obj
}

// hostExecUseDetail describes the matching selector or seam call, naming the
// command when the call spells it as a string literal. A seam declaration has no
// call.
func hostExecUseDetail(importPath, name string, call *ast.CallExpr) string {
	detail, ok := hostExecLaunchers[importPath][name]
	if !ok {
		return ""
	}
	if call == nil {
		return detail
	}
	toolIndex := 0
	if name == "CommandContext" {
		toolIndex = 1
	}
	if tool := stringLiteralArg(call, toolIndex); tool != "" {
		return detail + "(" + tool + ")"
	}
	return detail
}

// TestHostExecUses pins the scanner: each launching form is flagged, an aliased
// import is still recognized, a description names a literal command, a marked
// seam does not sanction an unmarked call through it, and only a
// reason-bearing marker on or immediately above the statement sanctions the
// call.
func TestHostExecUses(t *testing.T) {
	tests := []struct {
		name string
		file string
		want []string
	}{
		{
			name: "direct os/exec Command",
			file: `package example

import "os/exec"

func run() {
	exec.Command("git", "commit")
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "os/exec CommandContext names its literal command",
			file: `package example

import (
	"context"
	"os/exec"
)

func run() {
	exec.CommandContext(context.Background(), "msb", "--version")
}
`,
			want: []string{"exec.CommandContext(msb)"},
		},
		{
			name: "a command passed as a variable is still flagged",
			file: `package example

import "os/exec"

func run(path string) {
	exec.Command(path, "--version")
}
`,
			want: []string{"exec.Command"},
		},
		{
			name: "an aliased import is recognized",
			file: `package example

import ex "os/exec"

func run() {
	ex.Command("git", "status")
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "LookPath is a host-command probe",
			file: `package example

import "os/exec"

func run(name string) {
	exec.LookPath(name)
}
`,
			want: []string{"exec.LookPath"},
		},
		{
			name: "os.StartProcess bypasses os/exec and is flagged",
			file: `package example

import "os"

func run(path string) {
	os.StartProcess(path, nil, nil)
}
`,
			want: []string{"os.StartProcess"},
		},
		{
			name: "syscall.Exec is flagged",
			file: `package example

import "syscall"

func run(path string) {
	syscall.Exec(path, nil, nil)
}
`,
			want: []string{"syscall.Exec"},
		},
		{
			name: "syscall.ForkExec is flagged",
			file: `package example

import "syscall"

func run() {
	syscall.ForkExec("docker", nil, nil)
}
`,
			want: []string{"syscall.ForkExec(docker)"},
		},
		{
			name: "a trailing marker with a reason sanctions the seam",
			file: `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the host opener is the only portable way to hand a link to the desktop
`,
			want: nil,
		},
		{
			name: "a marker on a wrapped package-level initializer sanctions it",
			file: `package example

import "os/exec"

var versionCommand = exec.Command(
	"msb", "--version",
) //hostexec:allow the installed binary reports its own version
`,
			want: nil,
		},
		{
			name: "a standalone marker above the seam sanctions it",
			file: `package example

import "os/exec"

//hostexec:allow the installed runtime binary reports its own version
var execCommand = exec.Command
`,
			want: nil,
		},
		{
			name: "a marked seam does not sanction an unmarked call through it",
			file: `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener

func run() {
	execCommand("curl", "https://example.com")
}
`,
			want: []string{"exec.Command(curl)"},
		},
		{
			name: "a marked call through a marked seam is sanctioned",
			file: `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener

func run() {
	execCommand("curl", "https://example.com") //hostexec:allow the host's handler follows the user's proxy
}
`,
			want: nil,
		},
		{
			name: "a standalone marker above a statement inside a seam function sanctions it",
			file: `package example

import "os/exec"

var runVersion = func(path string) {
	//hostexec:allow only the installed binary reports its own version
	exec.Command(path, "--version")
}
`,
			want: nil,
		},
		{
			name: "an unmarked top-level exec seam is flagged",
			file: `package example

import "os/exec"

// execCommand is a test seam; production uses exec.Command
var execCommand = exec.Command
`,
			want: []string{"exec.Command"},
		},
		{
			name: "an unmarked statement inside a seam function is flagged",
			file: `package example

import "os/exec"

var runVersion = func(path string) {
	exec.Command(path, "--version")
}
`,
			want: []string{"exec.Command"},
		},
		{
			name: "a marker without a reason does not sanction",
			file: `package example

import "os/exec"

func run() {
	exec.Command("git", "status") //hostexec:allow
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "a marker with only TODO does not sanction",
			file: `package example

import "os/exec"

func run() {
	exec.Command("git", "status") //hostexec:allow TODO
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "a marker elsewhere in the function does not sanction an unrelated call",
			file: `package example

import "os/exec"

func run() {
	//hostexec:allow this marker belongs to the call below
	exec.Command("git", "status")
	exec.Command("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixtureFile(t, root, "internal/example/example.go", tt.file)

			var got []string
			for _, use := range productionHostExecUses(t, root, []string{"internal/example"}) {
				got = append(got, use.what)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("productionHostExecUses() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestHostExecScanSkipsNonProductionSources pins the scan scope: a test file and
// a build-tagged production file are not part of the shipped binary, so neither
// is scanned; the default-build file beside them is.
func TestHostExecScanSkipsNonProductionSources(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "internal/example/example.go", `package example

import "os/exec"

func run() { exec.Command("git", "status") }
`)
	writeFixtureFile(t, root, "internal/example/example_test.go", `package example

import (
	"os/exec"
	"testing"
)

func TestRun(t *testing.T) { exec.Command("git", "status") }
`)
	writeFixtureFile(t, root, "internal/example/tagged.go", `//go:build integration

package example

import "os/exec"

func tagged() { exec.Command("docker", "info") }
`)

	var got []string
	for _, use := range productionHostExecUses(t, root, []string{"internal/example"}) {
		got = append(got, use.what)
	}
	want := []string{"exec.Command(git)"}
	if !slices.Equal(got, want) {
		t.Errorf("productionHostExecUses() = %v, want %v", got, want)
	}
}
