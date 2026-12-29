package testutil

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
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
// file is not part of the shipped binary. Seams are collected per package
// directory, so a seam declared in one file routes calls in every file of that
// package.
func productionHostExecUses(t *testing.T, root string, dirs []string) []hostExecUse {
	t.Helper()
	var uses []hostExecUse
	for _, dir := range dirs {
		absDir := filepath.Join(root, dir)
		entries, err := os.ReadDir(absDir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		sources, err := parseProductionSources(t, absDir, dir, entries)
		if err != nil {
			t.Fatal(err)
		}
		seams := newHostExecSeams()
		for _, source := range sources {
			seams.add(source.parsed.file)
		}
		for _, source := range sources {
			uses = append(uses, hostExecUsesIn(source.parsed.fset, source.parsed.file, source.lines, seams)...)
		}
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos.String() < uses[j].pos.String() })
	return uses
}

// productionSource is one parsed non-test source file, with the source lines the
// marker scan reads.
type productionSource struct {
	parsed parsedModuleFile
	lines  []string
}

// parseProductionSources reads and parses the non-test files of one package
// directory that the host platform's default build compiles.
func parseProductionSources(
	t *testing.T,
	absDir, dir string,
	entries []os.DirEntry,
) ([]productionSource, error) {
	t.Helper()
	var sources []productionSource
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		inDefaultBuild, err := build.Default.MatchFile(absDir, name)
		if err != nil {
			return nil, fmt.Errorf("match %s: %w", filepath.Join(dir, name), err)
		}
		if !inDefaultBuild {
			continue
		}
		path := filepath.Join(absDir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		sources = append(sources, productionSource{
			parsed: cachedParseGoFile(t, path, src),
			lines:  strings.Split(string(src), "\n"),
		})
	}
	return sources, nil
}

// hostExecUsesIn reports the host-command launches and seam references in one
// parsed file. Matching the selector expression rather than only the call means
// the seam form `var execCommand = exec.Command` is flagged too, not just a
// direct call. It also reports each call routed through a package-level seam, so
// the seam's own marker cannot sanction an unmarked launch site. A selector is
// recognized through the file's own import names, so an aliased import is still
// flagged; the description uses the canonical package name. A selector whose
// base is a function-local name is skipped: a parameter named `exec` owning an
// unrelated `Command` is not the standard library's launcher, so reporting it
// would demand a marker for a call that launches no host command. A use the
// source sanctions with a reason-bearing //hostexec:allow marker is not
// reported.
func hostExecUsesIn(
	fset *token.FileSet,
	file *ast.File,
	lines []string,
	seams hostExecSeams,
) []hostExecUse {
	imports := importedPackagesByLocalName(file)
	markers := newReasonMarkers(fset, file, lines, hostExecAllowMarker)
	statements := fileStatements(file)
	calls := callSitesIn(file)

	var uses []hostExecUse
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.CallExpr:
			if seam, ok := seams.callSeam(typed); ok {
				if !directLaunchIsSanctioned(file, fset, markers, statements, typed) {
					uses = append(uses, hostExecUse{
						pos:  fset.Position(typed.Pos()),
						what: hostExecUseDetail(seam.importPath, seam.name, typed),
					})
				}
				return true
			}
		case *ast.SelectorExpr:
			importPath, ok := hostExecLauncherImport(typed, imports)
			if !ok {
				return true
			}
			call := calls.byCallee(typed)
			if launcherUseIsSanctioned(file, fset, markers, statements, typed, call) {
				return true
			}
			uses = append(uses, hostExecUse{
				pos:  fset.Position(typed.Pos()),
				what: hostExecUseDetail(importPath, typed.Sel.Name, call),
			})
		}
		return true
	})
	return uses
}

// launcherUseIsSanctioned reports whether the source sanctions a launcher
// selector. call is the call the selector is the function of, or nil when the
// selector is only passed as a value.
//
// A selector that is a call's function is a launch, judged by
// directLaunchIsSanctioned. A selector that is only referenced passes the launcher
// on: it launches nothing yet, so the marker of the call that receives it does not
// cover it. The reference's own marker sanctions it, and so does the marker of the
// package-level declaration that gives it a name (the seam form).
func launcherUseIsSanctioned(
	file *ast.File,
	fset *token.FileSet,
	markers reasonMarkers,
	statements []ast.Stmt,
	selector *ast.SelectorExpr,
	call *ast.CallExpr,
) bool {
	if call == nil || unwrapParens(call.Fun) != ast.Expr(selector) {
		// The code only references the launcher, so only a marker on the reference
		// itself, or one of the declaration that gives it a name, sanctions it. A
		// marker on the call that receives the value, or above the statement that
		// does, sanctions that call, not the reference.
		if markers.hasOwnMarker(fset, selector) || markers.standaloneAboveHasOwned(fset, selector) {
			return true
		}
		declaration := declaringNode(file, selector)
		if declaration == nil {
			return false
		}
		return markers.hasOwnMarker(fset, declaration) || markers.standaloneAboveHasOwned(fset, declaration)
	}
	return directLaunchIsSanctioned(file, fset, markers, statements, call)
}

// declaringNode returns the package-level var declaration that gives selector a
// name — the node a seam form carries its marker on, either on the declaration's
// line or on a standalone line above it — or nil when the reference is not one. The
// file's declarations hold only package-level values, so a local `var` naming the
// launcher is not a seam.
func declaringNode(file *ast.File, selector *ast.SelectorExpr) ast.Node {
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.VAR || general.Pos() > selector.Pos() || selector.Pos() >= general.End() {
			continue
		}
		for _, specification := range general.Specs {
			value, ok := specification.(*ast.ValueSpec)
			if !ok || value.Pos() > selector.Pos() || selector.Pos() >= value.End() {
				continue
			}
			if len(value.Values) != 1 || unwrapParens(value.Values[0]) != ast.Expr(selector) {
				// The initializer receives the launcher (`var command = register(exec.Command)`):
				// the declaration does not name it as a seam.
				return nil
			}
			if len(general.Specs) == 1 && len(value.Names) == 1 {
				return general // a single declaration owns its standalone marker
			}
			return value
		}
	}
	return nil
}

// directLaunchIsSanctioned reports whether the source sanctions a launch call,
// whether it calls the standard library directly (`exec.Command(...)`) or through
// a seam (`execCommand(...)`). The launch is sanctioned by a marker on its own
// lines, on a standalone line above it, on the line it closes on (a wrapped
// initializer closes there), or — when the call is the whole work of its statement
// — anywhere in that statement. A launch nested inside another call
// (`collect(execCommand(...))`) is not the statement's work, so the marker that
// sanctions that statement does not sanction this launch.
func directLaunchIsSanctioned(
	file *ast.File,
	fset *token.FileSet,
	markers reasonMarkers,
	statements []ast.Stmt,
	call *ast.CallExpr,
) bool {
	statement := innermostContainingStatement(statements, call)
	if statement != nil && !statementWorkIs(statement, call) {
		// The call is only part of its statement's work (`collect(execCommand(...))`).
		// A marker that opens, closes or covers that statement sanctions the
		// statement, not this launch, so only the launch's own markers count.
		return markers.hasOwnMarker(fset, call) || markers.standaloneAboveHasOwned(fset, call)
	}
	if markers.hasOwnMarker(fset, call) || markers.standaloneAboveHasOwned(fset, call) {
		return true
	}
	if statement == nil {
		// A package-level declaration that gives one variable one initializer
		// declares that initializer as its whole work, so its own marker applies.
		return packageDeclaring(fset, markers, file, call)
	}
	return markers.standaloneAboveHasOwned(fset, statement) || markers.hasOwnMarker(fset, statement)
}

// packageDeclaring reports whether the package-level declaration the call
// initializes gives it a marker: the declaration of one variable from one value is
// the initializer's whole work, so a marker on its lines or above it sanctions the
// launch. A declaration of several variables or values is left to each
// initializer's own marker.
func packageDeclaring(fset *token.FileSet, markers reasonMarkers, file *ast.File, call *ast.CallExpr) bool {
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.VAR || general.Pos() > call.Pos() || call.Pos() >= general.End() {
			continue
		}
		if len(general.Specs) != 1 {
			return false
		}
		value, ok := general.Specs[0].(*ast.ValueSpec)
		if !ok || len(value.Names) != 1 || len(value.Values) != 1 {
			return false
		}
		if !expressionWorks(value.Values[0], call) {
			// The call is only part of the initializer (`var commands = collect(exec.Command(...))`),
			// so the declaration's marker sanctions the declaration, not this launch.
			return false
		}
		return markers.standaloneAboveHasOwned(fset, general) || markers.hasOwnMarker(fset, general)
	}
	return false
}

// statementWorkIs reports whether the statement's work is the launch call or a
// method called on its result (`exec.Command(...).Output()`).
func statementWorkIs(statement ast.Stmt, call *ast.CallExpr) bool {
	return expressionWorks(statementExpression(statement), call)
}

// expressionWorks reports whether expression's work is the launch call or a method
// called on its result, walking down the call chain (`exec.Command(...).Output()`).
func expressionWorks(expression ast.Expr, call *ast.CallExpr) bool {
	work := expression
	for {
		switch typed := work.(type) {
		case *ast.CallExpr:
			if typed == call {
				return true
			}
			base, ok := typed.Fun.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			work = base.X
		case *ast.ParenExpr:
			work = typed.X
		default:
			return false
		}
	}
}

// statementExpression returns the expression a statement is built around when its
// call is the statement's whole work, and nil for a control statement.
func statementExpression(statement ast.Stmt) ast.Expr {
	switch typed := statement.(type) {
	case *ast.AssignStmt:
		if len(typed.Rhs) == 1 {
			return typed.Rhs[0]
		}
	case *ast.ReturnStmt:
		if len(typed.Results) == 1 {
			return typed.Results[0]
		}
	case *ast.ExprStmt:
		return typed.X
	case *ast.GoStmt:
		return typed.Call
	case *ast.DeferStmt:
		return typed.Call
	case *ast.DeclStmt:
		return singleInitializer(typed)
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt,
		*ast.TypeSwitchStmt, *ast.SelectStmt, *ast.SendStmt, *ast.IncDecStmt, *ast.BlockStmt:
	}
	return nil
}

// singleInitializer returns the initializer of a local `var` declaration that
// declares exactly one variable from one value, so a statement-level marker
// sanctions it as the declaration's whole work. A declaration of several variables
// or several values returns nil, leaving each initializer to its own marker.
func singleInitializer(declaration *ast.DeclStmt) ast.Expr {
	general, ok := declaration.Decl.(*ast.GenDecl)
	if !ok || general.Tok != token.VAR || len(general.Specs) != 1 {
		return nil
	}
	value, ok := general.Specs[0].(*ast.ValueSpec)
	if !ok || len(value.Names) != 1 || len(value.Values) != 1 {
		return nil
	}
	return value.Values[0]
}

// hostExecLauncherImport returns the import path a launcher selector's base
// names, when selector is a launcher lookup (`exec.Command`) or a reference to
// its function value (the seam form `var execCommand = exec.Command`). A base
// that resolves to a declared object is a function-local name — a parameter,
// result, `:=` or `var` declaration or a local type — that happens to share the
// import's name; the standard library package is an import, which the parser
// leaves unresolved, so it has no object.
func hostExecLauncherImport(selector *ast.SelectorExpr, imports map[string]string) (string, bool) {
	base, ok := unwrapParens(selector.X).(*ast.Ident)
	if !ok || base.Obj != nil {
		return "", false
	}
	importPath, ok := imports[base.Name]
	if !ok {
		return "", false
	}
	if _, ok := hostExecLaunchers[importPath][selector.Sel.Name]; !ok {
		return "", false
	}
	return importPath, true
}

// callSites lists a file's calls, so a launcher selector finds the call it is the
// function of rather than whichever expression encloses it.
type callSites []*ast.CallExpr

func callSitesIn(file *ast.File) callSites {
	var calls callSites
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

// byCallee returns the call whose function is selector, or nil when the selector
// is referenced without being called. Only parentheses around the function value
// are looked through: `(exec.Command)(...)` is that call, while the selector in
// `build(exec.Command)` is not build's function.
func (calls callSites) byCallee(selector *ast.SelectorExpr) *ast.CallExpr {
	for _, call := range calls {
		if unwrapParens(call.Fun) == ast.Expr(selector) {
			return call
		}
	}
	return nil
}

// hostExecSeam is a package-level identifier initialized from a launcher
// selector, the injection point a package routes its host commands through.
type hostExecSeam struct {
	importPath string
	name       string
}

// hostExecSeams indexes a package's seams. A same-file reference resolves to the
// declaration's object, which the object index matches so a local variable that
// shadows the seam is not mistaken for it. A cross-file reference is left
// unresolved by the parser, so the name index catches it.
type hostExecSeams struct {
	byObject map[*ast.Object]hostExecSeam //nolint:staticcheck // same-file references resolve to the declaration's object; no type information is needed
	byName   map[string]hostExecSeam
}

func newHostExecSeams() hostExecSeams {
	return hostExecSeams{
		byObject: map[*ast.Object]hostExecSeam{}, //nolint:staticcheck // see the field
		byName:   map[string]hostExecSeam{},
	}
}

// add indexes the package-level launcher seams one file declares.
func (s hostExecSeams) add(file *ast.File) {
	imports := importedPackagesByLocalName(file)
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
				if index >= len(value.Values) {
					continue
				}
				selector, ok := unwrapParens(value.Values[index]).(*ast.SelectorExpr)
				if !ok {
					continue
				}
				base, ok := unwrapParens(selector.X).(*ast.Ident)
				if !ok {
					continue
				}
				if _, ok := hostExecLaunchers[imports[base.Name]][selector.Sel.Name]; !ok {
					continue
				}
				seam := hostExecSeam{importPath: imports[base.Name], name: selector.Sel.Name}
				s.byName[name.Name] = seam
				if name.Obj != nil {
					s.byObject[name.Obj] = seam
				}
			}
		}
	}
}

// callSeam reports the seam a call routes through, if any. A same-file local
// that shadows the seam resolves to its own object, which byObject does not hold.
func (s hostExecSeams) callSeam(call *ast.CallExpr) (hostExecSeam, bool) {
	ident, ok := unwrapParens(call.Fun).(*ast.Ident)
	if !ok {
		return hostExecSeam{}, false
	}
	if ident.Obj != nil {
		seam, ok := s.byObject[ident.Obj]
		return seam, ok
	}
	seam, ok := s.byName[ident.Name]
	return seam, ok
}

// unwrapParens strips redundant parentheses from an expression.
func unwrapParens(expression ast.Expr) ast.Expr {
	for {
		parenthesized, ok := expression.(*ast.ParenExpr)
		if !ok {
			return expression
		}
		expression = parenthesized.X
	}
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
	if tool := parenthesizedStringLiteralArg(call, toolIndex); tool != "" {
		return detail + "(" + tool + ")"
	}
	return detail
}

// parenthesizedStringLiteralArg returns argument index of call when it is a
// string literal, with any parentheses stripped.
func parenthesizedStringLiteralArg(call *ast.CallExpr, index int) string {
	if index >= len(call.Args) {
		return ""
	}
	arrayed := *call
	arrayed.Args = slices.Clone(call.Args)
	arrayed.Args[index] = unwrapParens(call.Args[index])
	return stringLiteralArg(&arrayed, index)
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
			name: "a parameter shadowing an imported package name is not a launcher",
			file: `package example

import "os/exec"

type runner struct{}

func (runner) Command(name string) error { return nil }

func run(exec runner) {
	_ = exec.Command("git")
}
`,
			want: nil,
		},
		{
			name: "a local variable shadowing an imported package name is not a launcher",
			file: `package example

import "os/exec"

type runner struct{}

func (runner) Command(name string) error { return nil }

func run() {
	exec := runner{}
	_ = exec.Command("git")
}
`,
			want: nil,
		},
		{
			name: "a var declaration shadowing an imported package name is not a launcher",
			file: `package example

import "os/exec"

type runner struct{}

func (runner) Command(name string) error { return nil }

func run() {
	var exec runner
	_ = exec.Command("git")
}
`,
			want: nil,
		},
		{
			name: "a parameter shadow does not hide a launch in another function",
			file: `package example

import "os/exec"

type runner struct{}

func (runner) Command(name string) error { return nil }

func local(exec runner) {
	_ = exec.Command("git")
}

func launch() {
	exec.Command("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
		{
			name: "a result shadow does not hide a launch in another function",
			file: `package example

import "os/exec"

type runner struct{}

func (runner) Command(name string) error { return nil }

func local() (exec runner) {
	_ = exec.Command("git")
	return exec
}

func launch() {
	exec.Command("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
		{
			name: "a local type shadow does not hide a launch in another function",
			file: `package example

import "os/exec"

func local() {
	type exec struct{}
	_ = exec{}
}

func launch() {
	exec.Command("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
		{
			name: "a parenthesized locally shadowed selector is not a launcher",
			file: `package example

import "os/exec"

func run(exec interface{ Command(string) error }) {
	_ = (exec).Command("git")
}
`,
			want: nil,
		},
		{
			name: "an indented standalone marker above a local initializer sanctions it",
			file: `package example

import "os/exec"

func run() {
	//hostexec:allow the installed binary reports its own version
	var versionCommand = exec.Command("msb", "--version")
	_ = versionCommand
}
`,
			want: nil,
		},
		{
			name: "a trailing marker on a wrapped package-level initializer sanctions it",
			file: `package example

import "os/exec"

var versionCommand = exec.Command(
	"msb", "--version",
) //hostexec:allow the installed binary reports its own version
`,
			want: nil,
		},
		{
			name: "a marked package-level declaration does not sanction several initializers",
			file: `package example

import "os/exec"

//hostexec:allow these report their own versions
var msbVersion, gitVersion = exec.Command("msb"), exec.Command("git")
`,
			want: []string{"exec.Command(msb)", "exec.Command(git)"},
		},
		{
			name: "a marked package-level declaration does not sanction a launch inside a wrapper",
			file: `package example

import "os/exec"

func collect(commands ...*exec.Cmd) []*exec.Cmd { return commands }

//hostexec:allow the helper only forwards the commands it was given
var commands = collect(exec.Command("git", "status"))
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "a standalone marker on an undeclared reference sanctions it",
			file: `package example

import "os/exec"

func register(command func(string, ...string) *exec.Cmd) {}

func run() {
	register(
		//hostexec:allow the host opener is deliberate
		exec.Command,
	)
}
`,
			want: nil,
		},
		{
			name: "a marked package-level var does not sanction a reference its initializer receives",
			file: `package example

import "os/exec"

func register(command func(string, ...string) *exec.Cmd) *exec.Cmd { return command("git") }

//hostexec:allow registration does not launch a process
var command = register(exec.Command)
`,
			want: []string{"exec.Command"},
		},
		{
			name: "a marker on a receiving call does not sanction a launcher reference",
			file: `package example

import "os/exec"

func register(command func(string, ...string) *exec.Cmd) {}

func run() {
	register(exec.Command) //hostexec:allow registration does not launch a process
}
`,
			want: []string{"exec.Command"},
		},
		{
			name: "a standalone marker above a receiving call does not sanction a launcher reference",
			file: `package example

import "os/exec"

func register(command func(string, ...string) *exec.Cmd) {}

func run() {
	//hostexec:allow registration does not launch a process
	register(exec.Command)
}
`,
			want: []string{"exec.Command"},
		},
		{
			name: "an argument-list marker stays with the literal it opens",
			file: `package example

import (
	"os/exec"
	"strings"
)

func run() {
	_ = exec.Command(
		//hostexec:allow the installed binary reports its version
		"git", strings.TrimSpace("--version"),
	)
}
`,
			want: nil,
		},
		{
			name: "a wrapped package-level initializer without a marker is flagged",
			file: `package example

import "os/exec"

var versionCommand = exec.Command(
	"msb", "--version",
)
`,
			want: []string{"exec.Command(msb)"},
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
			name: "a marker on a wrapping call does not sanction a bare function value it passes",
			file: `package example

import "os/exec"

func record(commands ...*exec.Cmd) []*exec.Cmd { return commands }

func run() []*exec.Cmd {
	return record(
		exec.Command,
	) //hostexec:allow the helper only forwards the commands it was given
}
`,
			want: []string{"exec.Command"},
		},
		{
			name: "a nested launch under a marked call still needs its own marker",
			file: `package example

import "os/exec"

type process struct{}

func (process) Output() []byte { return nil }

func collect(processes ...any) {}

func run() {
	collect(
		exec.Command("git", "status").Output(),
	) //hostexec:allow collecting the results is not itself a host command
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "an unmarked outer launch is flagged though its argument is marked",
			file: `package example

import "os/exec"

func wrap(value string, err error) string { return value }

func run() {
	_ = exec.Command(wrap(
		//hostexec:allow the tool is probed before it runs
		exec.LookPath("git"),
	))
}
`,
			want: []string{"exec.Command"},
		},
		{
			name: "a trailing marker on the outer call's closing line sanctions it",
			file: `package example

import "os/exec"

func wrap(value string) string { return value }

func run() {
	_ = exec.Command(wrap(
		"git", "status",
	)) //hostexec:allow the host git reports its version
}
`,
			want: nil,
		},
		{
			name: "an inner launch with its own marker is sanctioned",
			file: `package example

import "os/exec"

func run() {
	_ = exec.Command(
		//hostexec:allow the host git reports its version
		"git", "status",
	)
}
`,
			want: nil,
		},
		{
			name: "an argument-list marker sanctions its launch, not a later one",
			file: `package example

import "os/exec"

func collect(args ...any) {}

func run() {
	collect(
		//hostexec:allow the host git reports its version
		exec.Command("git", "status"),
	)
	exec.Command("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
		{
			name: "an argument-list marker stays with its launch, not a later call",
			file: `package example

import "os/exec"

func run() {
	_ = exec.Command(
		//hostexec:allow the host git reports its version
		"git", "status",
	)
	exec.Command("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
		{
			name: "a column-1 standalone marker sanctions a package-level initializer",
			file: `package example

import "os/exec"

//hostexec:allow the installed binary reports its own version
var versionCommand = exec.Command("msb", "--version")
`,
			want: nil,
		},
		{
			name: "a marked local var declaration sanctions its single initializer",
			file: `package example

import "os/exec"

func run() {
	//hostexec:allow the host git reports its version
	var command = exec.Command("git", "status")
	_ = command
}
`,
			want: nil,
		},
		{
			name: "a marked local var declaration does not sanction several initializers",
			file: `package example

import "os/exec"

func run() {
	//hostexec:allow the host git reports its version
	var first, second = exec.Command("git"), exec.Command("docker")
	_, _ = first, second
}
`,
			want: []string{"exec.Command(git)", "exec.Command(docker)"},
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
			name: "a wrapped package-level initializer's marker does not sanction a later call",
			file: `package example

import "os/exec"

var versionCommand = exec.Command(
	"msb", "--version",
) //hostexec:allow the installed binary reports its own version

func run() {
	exec.Command("git", "status")
}
`,
			want: []string{"exec.Command(git)"},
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
			name: "a marked statement does not sanction a seam launch nested in it",
			file: `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener

func collect(args ...any) {}

func run() {
	collect(
		execCommand("git", "status"),
	) //hostexec:allow collecting the results is not itself a host command
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "a seam launch nested with its own standalone marker is sanctioned",
			file: `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener

func collect(args ...any) {}

func run() {
	collect(
		//hostexec:allow the nested launch is deliberate
		execCommand("git", "status"),
	)
}
`,
			want: nil,
		},
		{
			name: "a direct launch nested with its own standalone marker is sanctioned",
			file: `package example

import "os/exec"

type process struct{}

func (process) Output() []byte { return nil }

func collect(args ...any) {}

func run() {
	collect(
		//hostexec:allow the nested launch is deliberate
		exec.Command("git", "status").Output(),
	)
}
`,
			want: nil,
		},
		{
			name: "a seam launch wrapped in a marked call still needs its own marker",
			file: `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener

func record(args ...any) []any { return args }

func run() []any {
	return record(
		execCommand("git", "status"),
	) //hostexec:allow the helper only forwards the commands it was given
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "parenthesized seam forms are recognized",
			file: `package example

import "os/exec"

var execCommand = (exec.Command) //hostexec:allow the desktop handler is the only portable opener

func run() {
	(execCommand)("curl", "https://example.com")
}
`,
			want: []string{"exec.Command(curl)"},
		},
		{
			name: "a parenthesized selector base is still recognized",
			file: `package example

import "os/exec"

func run() {
	(exec).Command("git", "status")
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "a parenthesized seam declaration and selector base are recognized",
			file: `package example

import "os/exec"

var execCommand = (exec.Command) //hostexec:allow the desktop handler is the only portable opener

func run() {
	execCommand("docker", "info")
}
`,
			want: []string{"exec.Command(docker)"},
		},
		{
			name: "a parenthesized command literal is still named",
			file: `package example

import "os/exec"

func run() {
	exec.Command(("git"), "status")
}
`,
			want: []string{"exec.Command(git)"},
		},
		{
			name: "a parenthesized callee takes the direct-call sanction",
			file: `package example

import "os/exec"

func run() {
	(exec.Command)(
		"git",
		"status",
	) //hostexec:allow the host git reports its version
}
`,
			want: nil,
		},
		{
			name: "a parenthesized callee still names its literal command",
			file: `package example

import "os/exec"

func run() {
	(exec.Command)("git", "status")
}
`,
			want: []string{"exec.Command(git)"},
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
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("productionHostExecUses() = %v, want %v (-want +got):\n%s", got, tt.want, diff)
			}
		})
	}
}

// TestHostExecSeamSpansPackageFiles pins the package scope: a seam declared and
// marked in one file routes a call in a sibling file, which the parser leaves
// unresolved. That call needs its own marker; the seam's marker does not cover
// it.
func TestHostExecSeamSpansPackageFiles(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "internal/example/seam.go", `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener
`)
	writeFixtureFile(t, root, "internal/example/launch.go", `package example

func run() {
	execCommand("curl", "https://example.com")
}
`)

	var got []string
	for _, use := range productionHostExecUses(t, root, []string{"internal/example"}) {
		got = append(got, use.what)
	}
	want := []string{"exec.Command(curl)"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("productionHostExecUses() = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestHostExecSeamShadowIsNotRouted pins the object guard: a same-file local and
// a same-file function parameter named like the seam resolve to their own
// object, so neither is reported as a routed call.
func TestHostExecSeamShadowIsNotRouted(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "internal/example/seam.go", `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener

func local() {
	execCommand := func(string, ...string) *exec.Cmd { return nil }
	execCommand("curl", "https://example.com")
}
`)
	writeFixtureFile(t, root, "internal/example/launch.go", `package example

import "os/exec"

func routed(execCommand func(string, ...string) *exec.Cmd) {
	execCommand("curl", "https://example.com")
}

func run() {
	//hostexec:allow the desktop handler is the only portable opener
	exec.Command("xdg-open", "https://example.com")
}
`)

	var got []string
	for _, use := range productionHostExecUses(t, root, []string{"internal/example"}) {
		got = append(got, use.what)
	}
	if got != nil {
		t.Errorf("productionHostExecUses() = %v, want no uses", got)
	}
}

// TestHostExecShadowedSeamNameSpansPackageFiles pins the cross-file limit a
// parameter creates: the parser resolves a same-file parameter callee to its own
// object, so it is not reported, and it is not mistaken for the seam declared in
// the sibling file either.
func TestHostExecShadowedSeamNameSpansPackageFiles(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "internal/example/seam.go", `package example

import "os/exec"

var execCommand = exec.Command //hostexec:allow the desktop handler is the only portable opener
`)
	writeFixtureFile(t, root, "internal/example/launch.go", `package example

func launch(execCommand func(string, ...string) *exec.Cmd) {
	execCommand("curl", "https://example.com")
}
`)

	var got []string
	for _, use := range productionHostExecUses(t, root, []string{"internal/example"}) {
		got = append(got, use.what)
	}
	if got != nil {
		t.Errorf("productionHostExecUses() = %v, want no uses", got)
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
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("productionHostExecUses() = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}
