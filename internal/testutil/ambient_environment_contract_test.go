package testutil

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// testEnvAllowMarker sanctions one default-suite test statement's ambient use of
// the host. It mirrors the dead-code gate's //deadcode:ignore: the marker must
// carry a reason, so every sanctioned read of the host records why it is safe. A
// new accidental leak fails TestUntaggedTestsReachNoUnsanctionedEnvironment
// instead of reaching the host.
const testEnvAllowMarker = "//testenv:allow"

// ambientNetCalls are the net package's functions that open a real socket or
// resolve a real name; an httptest server is addressed through its own client,
// not these.
var ambientNetCalls = map[string]bool{
	"Dial": true, "DialTimeout": true, "Listen": true, "ListenPacket": true,
	"LookupHost": true, "LookupIP": true, "LookupAddr": true,
	"LookupCNAME": true, "LookupMX": true, "LookupNS": true,
	"LookupSRV": true, "LookupTXT": true,
}

// ambientEnvCalls are the os package's process-environment reads and writes.
// Go's testing package owns this surface: t.Setenv reads and restores through it,
// so a direct call bypasses the per-test guard and leaks across tests.
var ambientEnvCalls = map[string]bool{
	"Getenv": true, "LookupEnv": true, "Setenv": true, "Unsetenv": true, "Environ": true,
}

// ambientTimeCalls are the time package's blocking waits. A test that waits on
// the clock for an event is load-dependent; it should block on the seam's signal
// instead. A genuine dwell (a poll cadence, a negative assertion that something
// does not happen within a window) keeps the sleep under a reason-bearing
// //testenv:allow marker.
var ambientTimeCalls = map[string]bool{"Sleep": true}

// ambientDeviceCalls are the os package's file functions, flagged only when the
// path argument is a literal device path (under /dev), which is host state no
// temp-dir fixture can imitate.
var ambientDeviceCalls = map[string]bool{
	"Open": true, "OpenFile": true, "Stat": true, "Lstat": true,
	"ReadFile": true, "ReadDir": true, "Readlink": true,
}

// hostProbe identifies a module-local function that reads a real host figure
// from the machine the suite runs on (installed RAM, CPU count, available
// memory). A read reached only through production code is invisible to a scan of
// test sources, so the durable rule is to seam such a production read (as
// session's bootMaxMemoryMiB does); the direct call a test makes is flagged here
// and is then either seamed or marked with a reason.
type hostProbe struct {
	importSuffix string
	name         string
}

// hostProbeCalls lists the known host-figure readers a test must not call
// directly. Both the raw `sysinfo` reads and the seam accessors above them —
// `hostfigures.*` and `sandbox/vm.BootMaxMemoryMiB` — are listed: a direct call
// still resolves the seam's host default unless the test pins it, so it makes the
// test depend on the runner's hardware just as a raw read does. `vm` stays listed
// to keep a cross-package (non-sysinfo) case in the scanner fixture.
var hostProbeCalls = []hostProbe{
	{importSuffix: "/internal/sysinfo", name: "NumCPUs"},
	{importSuffix: "/internal/sysinfo", name: "TotalMemoryGiB"},
	{importSuffix: "/internal/sysinfo", name: "AvailableMemoryMiB"},
	{importSuffix: "/internal/hostfigures", name: "NumCPUs"},
	{importSuffix: "/internal/hostfigures", name: "TotalMemoryGiB"},
	{importSuffix: "/internal/hostfigures", name: "AvailableMemoryMiB"},
	{importSuffix: "/internal/sandbox/vm", name: "BootMaxMemoryMiB"},
}

// isHostProbe reports whether a call is a known host-figure read: the import
// path ends with the owning package and the selector is the probe's name. The
// suffix match keeps the checker independent of the module path.
func isHostProbe(importPath, name string) bool {
	for _, probe := range hostProbeCalls {
		if name == probe.name && strings.HasSuffix(importPath, probe.importSuffix) {
			return true
		}
	}
	return false
}

// ambientUse records a default-suite test source location that reaches the real
// environment without a //testenv:allow reason.
type ambientUse struct {
	pos  token.Position
	what string
}

// TestUntaggedTestsReachNoUnsanctionedEnvironment enforces the ambient half of
// the test-isolation contract: a *_test.go the default build compiles must not
// open a real socket, read or write the process environment, stat a device path,
// send a signal, exec an absolute-path binary, read a host figure through a
// known host-probe function, or wait on the clock (`time.Sleep`) unless the line
// carries a reason-bearing //testenv:allow marker. The check reads the source, so
// a site is sanctioned in place rather than through a maintained allowlist; the
// fixture test below pins
// the scanner.
func TestUntaggedTestsReachNoUnsanctionedEnvironment(t *testing.T) {
	root := moduleRoot(t)
	for _, use := range ambientUses(t, root, modulePackages(t, root)) {
		t.Errorf(
			"%s: default-suite test reaches the ambient environment (%s); add `%s <reason>` if intentional, or move it behind a seam",
			use.pos,
			use.what,
			testEnvAllowMarker,
		)
	}
}

// ambientImportLiterals are the standard-library import paths a file must
// import to reach an ambient surface the scanner checks. A file naming none of
// them or of ambientImportSuffixes cannot contain an ambient use, so it skips
// the parse entirely.
var ambientImportLiterals = []string{
	"net", "os", "syscall", "time", "os/exec",
}

// ambientImportSuffixes are the module-local package path suffixes a file must
// import to reach a host-figure probe. They are matched as suffixes because a
// real import carries the module prefix.
var ambientImportSuffixes = []string{
	"/internal/sysinfo", "/internal/hostfigures", "/internal/sandbox/vm",
}

// mightReachAmbient reports whether source imports any package with an ambient
// surface, matching the stdlib paths exactly and the module-local paths by
// suffix, in either Go string literal form.
func mightReachAmbient(source []byte) bool {
	for _, path := range ambientImportLiterals {
		if bytes.Contains(source, []byte(`"`+path+`"`)) ||
			bytes.Contains(source, []byte("`"+path+"`")) {
			return true
		}
	}
	for _, suffix := range ambientImportSuffixes {
		if bytes.Contains(source, []byte(suffix+`"`)) ||
			bytes.Contains(source, []byte(suffix+"`")) {
			return true
		}
	}
	return false
}

// ambientUses returns every unsanctioned ambient-environment use in the
// *_test.go files the default build compiles. Files excluded from the default
// build (an integration- or msb-tagged file) are skipped.
func ambientUses(t *testing.T, root string, packages []modulePackage) []ambientUse {
	t.Helper()
	var uses []ambientUse
	for _, source := range defaultBuildTestSources(t, root, packages) {
		if !mightReachAmbient(source.src) {
			continue
		}
		parsed := cachedParseGoFile(t, source.path, source.src)
		var lines []string
		if bytes.Contains(source.src, []byte(testEnvAllowMarker)) {
			lines = strings.Split(string(source.src), "\n")
		}
		uses = append(
			uses,
			ambientEnvironmentUsesIn(parsed.fset, parsed.file, lines)...)
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos.String() < uses[j].pos.String() })
	return uses
}

// ambientEnvironmentUsesIn reports the ambient-environment uses in one parsed
// test file that its source lines do not sanction with a reason-bearing
// //testenv:allow marker. A marker sanctions the statement it sits in, so a
// formatter that wraps a call does not detach the marker from it.
func ambientEnvironmentUsesIn(fset *token.FileSet, file *ast.File, lines []string) []ambientUse {
	imports := importedPackagesByLocalName(file)
	var markers reasonMarkers
	var statements []ast.Stmt
	sanctionsReady := false
	var uses []ambientUse
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		base, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		what := ambientCallKind(imports[base.Name], selector.Sel.Name, call)
		if what == "" {
			return true
		}
		if !sanctionsReady {
			markers = newReasonMarkers(fset, file, lines, testEnvAllowMarker)
			statements = fileStatements(file)
			sanctionsReady = true
		}
		if callIsSanctioned(fset, markers, statements, call) {
			return true
		}
		uses = append(uses, ambientUse{pos: fset.Position(call.Pos()), what: what})
		return true
	})
	return uses
}

// fileStatements returns every statement in the file, so a call can find the
// statements whose source range contains it.
func fileStatements(file *ast.File) []ast.Stmt {
	var statements []ast.Stmt
	ast.Inspect(file, func(node ast.Node) bool {
		if statement, ok := node.(ast.Stmt); ok {
			statements = append(statements, statement)
		}
		return true
	})
	return statements
}

// callIsSanctioned reports whether a reason-bearing marker sanctions node: on a
// line within the node itself, or on a line of the innermost statement that
// contains it (or immediately above that statement). The innermost statement is
// the unit a reader reasons about ("this statement intentionally touches the
// host"); a marker elsewhere in the enclosing function must not sanction it.
func callIsSanctioned(fset *token.FileSet, markers reasonMarkers, statements []ast.Stmt, node ast.Node) bool {
	start, end := fset.Position(node.Pos()).Line, fset.Position(node.End()).Line
	if markers.rangeHas(start, end) || markers.standaloneAboveHas(start) {
		return true
	}
	statement := innermostContainingStatement(statements, node)
	if statement == nil {
		return false
	}
	start = fset.Position(statement.Pos()).Line
	end = statementMarkerEndLine(fset, statement)
	return markers.standaloneAboveHas(start) || markers.rangeHas(start, end)
}

// statementMarkerEndLine is the last line a marker may sit on to sanction a call
// in statement. A control statement stops at its body's opening brace, so its
// header is the only part a marker can sanction: a marker inside the body must
// not approve an unmarked read in the condition. Every other statement ends at
// its own end, so a wrapped statement keeps its trailing marker.
func statementMarkerEndLine(fset *token.FileSet, statement ast.Stmt) int {
	switch typed := statement.(type) {
	case *ast.IfStmt:
		return fset.Position(typed.Body.Lbrace).Line
	case *ast.ForStmt:
		return fset.Position(typed.Body.Lbrace).Line
	case *ast.RangeStmt:
		return fset.Position(typed.Body.Lbrace).Line
	case *ast.SwitchStmt:
		return fset.Position(typed.Body.Lbrace).Line
	case *ast.TypeSwitchStmt:
		return fset.Position(typed.Body.Lbrace).Line
	case *ast.SelectStmt:
		return fset.Position(typed.Body.Lbrace).Line
	}
	return fset.Position(statement.End()).Line
}

// innermostContainingStatement returns the smallest non-block statement whose
// source range contains node. Block, case and comm clauses are containers, not
// the statement a reader attaches intent to, so a marker inside one must not
// sanction every call in the whole function.
func innermostContainingStatement(statements []ast.Stmt, node ast.Node) ast.Stmt {
	var innermost ast.Stmt
	for _, statement := range statements {
		switch statement.(type) {
		case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
			continue
		}
		if statement.Pos() > node.Pos() || node.End() > statement.End() {
			continue
		}
		if innermost == nil || statement.End()-statement.Pos() < innermost.End()-innermost.Pos() {
			innermost = statement
		}
	}
	return innermost
}

// ambientCallKind classifies one selector call against the ambient surfaces,
// returning a human-readable description or "" for a call that is not ambient.
func ambientCallKind(importPath, name string, call *ast.CallExpr) string {
	switch {
	case importPath == "net" && ambientNetCalls[name]:
		return "net." + name
	case importPath == "os" && ambientEnvCalls[name]:
		return "os." + name
	case importPath == "os" && ambientDeviceCalls[name] && isDevPath(stringLiteralArg(call, 0)):
		return "os." + name + "(device path)"
	case importPath == "syscall" && name == "Kill":
		return "syscall.Kill"
	case importPath == "time" && ambientTimeCalls[name]:
		return "time." + name
	case importPath == "os/exec" && (name == "Command" || name == "CommandContext"):
		toolIndex := 0
		if name == "CommandContext" {
			toolIndex = 1
		}
		if tool := stringLiteralArg(call, toolIndex); strings.HasPrefix(tool, "/") {
			return "exec." + name + "(" + tool + ")"
		}
	case isHostProbe(importPath, name):
		return path.Base(importPath) + "." + name
	}
	return ""
}

// isDevPath reports whether path names a device under /dev, which resolves to
// real host state rather than to a test's temp tree.
func isDevPath(path string) bool {
	return strings.HasPrefix(path, "/dev/")
}

// testSourcePrefix names the module subtree whose non-test .go files are test
// code. The shared untagged driver package lives under test/, so its non-test
// files carry the same ambient escapes a *_test.go file would and must be
// scanned. A non-test file elsewhere is production code these gates do not own.
// The dead-code gate defines the same rule in internal/devtool/deadcodecheck/deadcodecheck.go; keep the
// two in sync.
const testSourcePrefix = "test/"

// scansNonTestSources reports whether a package's non-test .go files are test
// sources the ambient gates own. Only the test/ subtree qualifies; a package
// elsewhere contributes its *_test.go files alone.
func scansNonTestSources(pkgDir string) bool {
	return strings.HasPrefix(pkgDir, testSourcePrefix)
}

// scanDefaultBuildTestSources returns the source of every default-build file a
// scanner reads: each *_test.go file, plus every non-test .go file under test/,
// where the shared untagged driver package keeps test code in non-test files.
// The default-build guard keeps an integration- or msb-tagged file out of the
// scan, so a scanner can read both the AST and the raw lines.
func scanDefaultBuildTestSources(t *testing.T, root string, packages []modulePackage) []testSource {
	t.Helper()
	var sources []testSource
	for _, pkg := range packages {
		scansNonTest := scansNonTestSources(pkg.dir)
		if !pkg.hasTests && !scansNonTest {
			continue
		}
		dir := filepath.Join(root, pkg.dir)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", pkg.dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") {
				continue
			}
			if !strings.HasSuffix(name, "_test.go") && !scansNonTest {
				continue
			}
			inDefaultBuild, err := build.Default.MatchFile(dir, name)
			if err != nil {
				t.Fatalf("match %s: %v", filepath.Join(pkg.dir, name), err)
			}
			if !inDefaultBuild {
				continue
			}
			path := filepath.Join(dir, name)
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			sources = append(sources, testSource{path: path, src: src})
		}
	}
	return sources
}

// testSource is one default-build test file's path and contents.
type testSource struct {
	path string
	src  []byte
}

// TestAmbientEnvironmentUses pins the scanner: each ambient surface is flagged
// (a socket, the process environment, a device path, a signal, an absolute-path
// exec, a host-figure probe, a clock wait), a //testenv:allow marker with a
// reason on the statement sanctions it, a marker without a reason does not, a
// device-path check is flagged while an ordinary temp path is not, and an
// absolute-path exec is flagged while a bare non-ambient tool and os.Args[0]
// are not. The
// default-build file filter itself is exercised by TestRealCommandUses.
func TestAmbientEnvironmentUses(t *testing.T) {
	tests := []struct {
		name string
		file string
		want []string
	}{
		{
			name: "a real socket bind is flagged",
			file: `package example
import (
	"net"
	"testing"
)
func TestX(t *testing.T) { _, _ = net.Listen("tcp", "127.0.0.1:0") }
`,
			want: []string{"net.Listen"},
		},
		{
			name: "a name lookup is flagged",
			file: `package example
import (
	"net"
	"testing"
)
func TestX(t *testing.T) { _, _ = net.LookupHost("example.com") }
`,
			want: []string{"net.LookupHost"},
		},
		{
			name: "a process-environment read is flagged",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _ = os.Getenv("HOME") }
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "a process-environment write is flagged",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _ = os.Unsetenv("HOME") }
`,
			want: []string{"os.Unsetenv"},
		},
		{
			name: "a device-path stat is flagged",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _, _ = os.Stat("/dev/kvm") }
`,
			want: []string{"os.Stat(device path)"},
		},
		{
			name: "an ordinary temp-dir path is not flagged",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _, _ = os.Stat("/tmp/whatever") }
`,
			want: nil,
		},
		{
			name: "a process signal is flagged",
			file: `package example
import (
	"syscall"
	"testing"
)
func TestX(t *testing.T) { _ = syscall.Kill(1, syscall.SIGINT) }
`,
			want: []string{"syscall.Kill"},
		},
		{
			name: "a time.Sleep wait is flagged",
			file: `package example
import (
	"testing"
	"time"
)
func TestX(t *testing.T) { time.Sleep(time.Millisecond) }
`,
			want: []string{"time.Sleep"},
		},
		{
			name: "a marker sanctions a genuine dwell",
			file: `package example
import (
	"testing"
	"time"
)
func TestX(t *testing.T) { time.Sleep(time.Millisecond) } //testenv:allow proves the proxy refuses after Stop
`,
			want: nil,
		},
		{
			name: "an absolute-path exec is flagged",
			file: `package example
import (
	"os/exec"
	"testing"
)
func TestX(t *testing.T) { _ = exec.Command("/bin/true") }
`,
			want: []string{"exec.Command(/bin/true)"},
		},
		{
			name: "an absolute-path exec through CommandContext is flagged",
			file: `package example
import (
	"context"
	"os/exec"
	"testing"
)
func TestX(t *testing.T) { _ = exec.CommandContext(context.Background(), "/bin/true") }
`,
			want: []string{"exec.CommandContext(/bin/true)"},
		},
		{
			name: "a host-probe read is flagged",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/sysinfo"
)
func TestX(t *testing.T) { _ = sysinfo.NumCPUs() }
`,
			want: []string{"sysinfo.NumCPUs"},
		},
		{
			name: "a host-probe read through another package is flagged",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/sandbox/vm"
)
func TestX(t *testing.T) { _ = vm.BootMaxMemoryMiB() }
`,
			want: []string{"vm.BootMaxMemoryMiB"},
		},
		{
			name: "a host-figure seam accessor read is flagged",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/hostfigures"
)
func TestX(t *testing.T) { _ = hostfigures.TotalMemoryGiB() }
`,
			want: []string{"hostfigures.TotalMemoryGiB"},
		},
		{
			name: "a marker sanctions a host-probe read",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/sysinfo"
)
func TestX(t *testing.T) { _ = sysinfo.NumCPUs() } //testenv:allow asserts the host CPU default
`,
			want: nil,
		},
		{
			name: "a bare shell interpreter and os.Args[0] are not flagged",
			file: `package example
import (
	"os"
	"os/exec"
	"testing"
)
func TestX(t *testing.T) {
	_ = exec.Command("sh", "-c", "true")
	_ = exec.Command(os.Args[0], "-test.run=TestX")
}
`,
			want: nil,
		},
		{
			name: "a marker with a reason sanctions the call",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _ = os.Getenv("MSB_HOME") //testenv:allow the assertion pins the value ApplyHome wrote
}
`,
			want: nil,
		},
		{
			name: "a marker without a reason does not sanction the call",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _ = os.Getenv("HOME") //testenv:allow
}
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "a marker on a wrapped statement's closing line still sanctions it",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	_ = os.Getenv(
		"HOME",
	) //testenv:allow the statement keeps its marker when wrapped
}
`,
			want: nil,
		},
		{
			name: "a marker elsewhere in the same function does not sanction the call",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	_ = os.Getenv("SANCTIONED") //testenv:allow the first call is intentional
	_ = os.Getenv("ACCIDENTAL")
}
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "a marker on an enclosing block does not sanction a call in the block header",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	if got := os.Getenv(
		"HOME",
	); got != "" {
		_ = got
	} //testenv:allow this marker belongs to the body, not the init call
}
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "a standalone marker above the statement sanctions it",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	//testenv:allow a standalone marker sanctions the statement below
	_ = os.Getenv("HOME")
}
`,
			want: nil,
		},
		{
			name: "a marker that is only a prefix of a longer word does not sanction the call",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) { _ = os.Getenv("HOME") //testenv:allowance is not a marker
}
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "marker text inside a string literal does not sanction the call",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	_ = append(os.Environ(), "//testenv:allow this is fixture text, not a comment")
}
`,
			want: []string{"os.Environ"},
		},
		{
			name: "a marker in a control statement's body does not sanction its condition",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	if os.Getenv("HOME") != "" {
		_ = "value" //testenv:allow this marker is in the body, not on the condition
	}
}
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "a marker on a control statement's condition sanctions it",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	if os.Getenv("HOME") != "" { //testenv:allow the condition read is intentional
		_ = "value"
	}
}
`,
			want: nil,
		},
		{
			name: "a standalone marker above a control statement sanctions its condition",
			file: `package example
import (
	"os"
	"testing"
)
func TestX(t *testing.T) {
	//testenv:allow the condition read is intentional
	if os.Getenv("HOME") != "" {
		_ = "value"
	}
}
`,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "example_test.go", tt.file, parser.ParseComments)
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			var got []string
			for _, use := range ambientEnvironmentUsesIn(fset, file, strings.Split(tt.file, "\n")) {
				got = append(got, use.what)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ambientEnvironmentUsesIn() = %v, want %v (-want +got):\n%s", got, tt.want, diff)
			}
		})
	}
}

// TestAmbientScanCoversNonTestSourcesUnderTest pins the scan scope: a non-test
// .go file under test/ is scanned like a *_test.go file, so the shared untagged
// driver package cannot hide an ambient read behind a non-test file name. A
// file outside test/ is still scanned only when it is a *_test.go file, and the
// default-build guard keeps an msb-tagged file under test/ out of the scan.
func TestAmbientScanCoversNonTestSourcesUnderTest(t *testing.T) {
	tests := []struct {
		name string
		rel  string
		file string
		want []string
	}{
		{
			name: "a non-test file under test/ is scanned",
			rel:  "test/foo/helper.go",
			file: `package foo
import "os"
func Helper() string { return os.Getenv("HOME") }
`,
			want: []string{"os.Getenv"},
		},
		{
			name: "a marker sanctions a non-test file under test/",
			rel:  "test/foo/helper.go",
			file: `package foo
import "os"
func Helper() string { return os.Getenv("HOME") } //testenv:allow the caller pins the home it reads
`,
			want: nil,
		},
		{
			name: "an msb-tagged file under test/ is not scanned",
			rel:  "test/foo/helper.go",
			file: `//go:build msb

package foo
import "os"
func Helper() string { return os.Getenv("HOME") }
`,
			want: nil,
		},
		{
			name: "a non-test file outside test/ is not scanned",
			rel:  "internal/foo/helper.go",
			file: `package foo
import "os"
func Helper() string { return os.Getenv("HOME") }
`,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixtureFile(t, root, tt.rel, tt.file)

			var got []string
			for _, use := range ambientUses(t, root, modulePackages(t, root)) {
				got = append(got, use.what)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ambientUses() = %v, want %v (-want +got):\n%s", got, tt.want, diff)
			}
		})
	}
}

// TestAmbientUsesPrefilterCoversQualifiedHostProbeImports pins the source
// prefilter: a real module-local import carries the module prefix, so the
// suffix match must keep those files in the scan instead of skipping them.
func TestAmbientUsesPrefilterCoversQualifiedHostProbeImports(t *testing.T) {
	tests := []struct {
		name string
		file string
		want []string
	}{
		{
			name: "a module-qualified sysinfo import is scanned",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/sysinfo"
)
func TestX(t *testing.T) { _ = sysinfo.NumCPUs() }
`,
			want: []string{"sysinfo.NumCPUs"},
		},
		{
			name: "a module-qualified hostfigures import is scanned",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/hostfigures"
)
func TestX(t *testing.T) { _ = hostfigures.TotalMemoryGiB() }
`,
			want: []string{"hostfigures.TotalMemoryGiB"},
		},
		{
			name: "a module-qualified sandbox/vm import is scanned",
			file: `package example
import (
	"testing"

	"example.com/mod/internal/sandbox/vm"
)
func TestX(t *testing.T) { _ = vm.BootMaxMemoryMiB() }
`,
			want: []string{"vm.BootMaxMemoryMiB"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixtureFile(t, root, "example_test.go", tt.file)

			var got []string
			for _, use := range ambientUses(t, root, modulePackages(t, root)) {
				got = append(got, use.what)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ambientUses() = %v, want %v (-want +got):\n%s", got, tt.want, diff)
			}
		})
	}
}
