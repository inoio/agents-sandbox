package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runProgram("agents-sandbox-guest", args, stdin, stdout, stderr)
}

func TestOpenDispatchesFromShimNamesAndVerb(t *testing.T) {
	for _, name := range []string{"xdg-open", "x-www-browser", "sensible-browser"} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runProgram(name, []string{"--version"}, strings.NewReader(""), &stdout, &stderr)
			if code != openExitOK {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, openExitOK, stderr.String())
			}
			want := name + " (agents-sandbox host opener shim)\n"
			if stdout.String() != want {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"open", "--version"}, strings.NewReader(""), &stdout, &stderr)
	if code != openExitOK {
		t.Fatalf("open verb exit = %d, want %d; stderr = %q", code, openExitOK, stderr.String())
	}
	want := "agents-sandbox-guest (agents-sandbox host opener shim)\n"
	if stdout.String() != want {
		t.Errorf("open verb stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunUnknownVerbIsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"nope"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Fatalf("stderr = %q, want usage", stderr.String())
	}
}

func TestRunNoArgsIsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Fatalf("stderr = %q, want usage", stderr.String())
	}
}

func TestHelperExitConstantsMatchGuestContract(t *testing.T) {
	if exitOK != guest.ExitOK ||
		exitFailure != guest.ExitFailure ||
		exitUsage != guest.ExitUsage ||
		exitConnect != guest.ExitConnect ||
		exitTimeout != guest.ExitTimeout ||
		exitHTTPStatus != guest.ExitHTTPStatus {
		t.Fatalf(
			"helper exit constants (%d,%d,%d,%d,%d,%d) do not match guest contract (%d,%d,%d,%d,%d,%d)",
			exitOK,
			exitFailure,
			exitUsage,
			exitConnect,
			exitTimeout,
			exitHTTPStatus,
			guest.ExitOK,
			guest.ExitFailure,
			guest.ExitUsage,
			guest.ExitConnect,
			guest.ExitTimeout,
			guest.ExitHTTPStatus,
		)
	}
}

// guestHomeManifestImport is the only non-stdlib package the standalone guest
// module imports: the embedded shared homemanifest package under the guest
// module path.
const guestHomeManifestImport = "agents-sandbox-guest/homemanifest"

// sharedHomeManifestImport is the repo path of the shared package whose source
// is embedded under guestcmd/homemanifest; the standalone build bridge imports
// its guest-module alias instead.
const sharedHomeManifestImport = "github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"

// TestProductionFilesImportOnlyStandardLibrary pins the helper's standalone
// source boundary: the image stage compiles these files with GOPROXY=off and no
// repo module graph, so every production file must import only the standard
// library, the shared homemanifest package under its exact guest-module path.
// Test files are excluded because they may import internal/sandbox/guest to pin
// the shared constants.
func TestProductionFilesImportOnlyStandardLibrary(t *testing.T) {
	violations, files, err := nonStandardLibraryImports(".")
	if err != nil {
		t.Fatalf("scan guestcmd production imports: %v", err)
	}
	if files == 0 {
		t.Fatal("guestcmd has no production Go files to scan")
	}
	for _, violation := range violations {
		t.Errorf(
			"guestcmd production file %s imports non-standard-library package %q; "+
				"the helper may only use stdlib and agents-sandbox-guest/ packages "+
				"for the GOPROXY=off image build",
			violation.file, violation.importPath,
		)
	}
}

// TestNonStandardLibraryImportsClassifiesFiles pins the boundary scan itself:
// stdlib imports pass, test files are ignored, and a non-stdlib production
// import is reported.
func TestNonStandardLibraryImportsClassifiesFiles(t *testing.T) {
	dir := t.TempDir()
	writeGuestCmdSource(t, dir, "ok.go", `package main

import (
	"fmt"
	"net/http"

	_ "github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	_ "agents-sandbox-guest/homemanifest"
)

var _ = fmt.Sprint
var _ http.Handler
`)
	writeGuestCmdSource(t, dir, "ok_test.go", `package main

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

func TestIgnored(t *testing.T) { _ = testing.Short; _ = guest.HelperPath }
`)
	if violations, files, err := nonStandardLibraryImports(dir); err != nil {
		t.Fatalf("scan clean fixture: %v", err)
	} else if files != 1 || len(violations) != 0 {
		t.Fatalf("clean fixture: files = %d, violations = %v; want 1 file and none", files, violations)
	}

	writeGuestCmdSource(t, dir, "bad.go", `package main

import _ "github.com/example/third-party"

func main() {}
`)
	writeGuestCmdSource(t, dir, "bad_guest.go", `package main

import _ "agents-sandbox-guest/other"

func main() {}
`)
	violations, files, err := nonStandardLibraryImports(dir)
	if err != nil {
		t.Fatalf("scan fixture with disallowed imports: %v", err)
	}
	if files != 3 || len(violations) != 2 ||
		violations[0].file != "bad.go" || violations[0].importPath != "github.com/example/third-party" ||
		violations[1].file != "bad_guest.go" || violations[1].importPath != "agents-sandbox-guest/other" {
		t.Fatalf("violations = %v (files %d), want bad.go third-party and bad_guest.go agents-sandbox-guest/other",
			violations, files)
	}
}

type nonStandardLibraryImport struct {
	file       string
	importPath string
}

// nonStandardLibraryImports scans every production Go file in dir, including
// files behind build constraints, and classifies its imports against the Go
// standard library. It returns the violations and the number of files scanned.
func nonStandardLibraryImports(dir string) ([]nonStandardLibraryImport, int, error) {
	standardLibrary, err := standardLibraryImportPaths()
	if err != nil {
		return nil, 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", dir, err)
	}
	var violations []nonStandardLibraryImport
	files := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		file, parseErr := parser.ParseFile(
			token.NewFileSet(), filepath.Join(dir, name), nil, parser.ImportsOnly,
		)
		if parseErr != nil {
			return nil, files, fmt.Errorf("parse %s: %w", name, parseErr)
		}
		for _, spec := range file.Imports {
			importPath, unquoteErr := strconv.Unquote(spec.Path.Value)
			if unquoteErr != nil {
				return nil, files, fmt.Errorf("unquote import in %s: %w", name, unquoteErr)
			}
			if standardLibrary[importPath] ||
				importPath == sharedHomeManifestImport ||
				importPath == guestHomeManifestImport {
				continue
			}
			violations = append(violations, nonStandardLibraryImport{file: name, importPath: importPath})
		}
	}
	return violations, files, nil
}

var (
	standardLibraryOnce  sync.Once
	standardLibraryCache map[string]bool
	errStandardLibrary   error
)

// standardLibraryImportPaths asks the active Go toolchain for the standard
// library package set, so classification stays correct under -trimpath builds
// where runtime.GOROOT and build.Default.GOROOT are empty.
func standardLibraryImportPaths() (map[string]bool, error) {
	standardLibraryOnce.Do(func() {
		//testenv:allow the boundary test asks the active Go toolchain for the stdlib package list
		output, err := exec.Command("go", "list", "std").CombinedOutput()
		if err != nil {
			errStandardLibrary = fmt.Errorf("list standard library packages: %w\n%s", err, output)
			return
		}
		standardLibraryCache = map[string]bool{}
		for importPath := range strings.FieldsSeq(string(output)) {
			standardLibraryCache[importPath] = true
		}
		if len(standardLibraryCache) == 0 {
			errStandardLibrary = fmt.Errorf("go list std returned no packages")
		}
	})
	return standardLibraryCache, errStandardLibrary
}

func writeGuestCmdSource(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestRunDispatchesHTTPVerb(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"http", "--help"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Usage of http:") {
		t.Errorf("stderr = %q, want http flag usage", stderr.String())
	}
}

func TestMainEntrypointExitsWithUsage(t *testing.T) {
	//testenv:allow the re-exec helper selects its child branch through the process environment
	if os.Getenv("GUESTCMD_TEST_MAIN") == "1" {
		os.Args = []string{"agents-sandbox-guest"}
		main()
		return
	}

	command := exec.Command(os.Args[0], "-test.run=^TestMainEntrypointExitsWithUsage$")
	//testenv:allow the child helper process inherits the parent environment plus its branch selector
	command.Env = append(os.Environ(), "GUESTCMD_TEST_MAIN=1")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("run helper main: %v (stdout %q, stderr %q)", err, stdout.String(), stderr.String())
	}
	if exitErr.ExitCode() != exitUsage {
		t.Errorf(
			"helper exit code = %d, want %d (stdout %q, stderr %q)",
			exitErr.ExitCode(), exitUsage, stdout.String(), stderr.String(),
		)
	}
	if stdout.Len() != 0 {
		t.Errorf("helper stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "usage: agents-sandbox-guest") {
		t.Errorf("helper stderr = %q, want usage", stderr.String())
	}
}

func TestMainEntrypointRunsVerbAfterProgramName(t *testing.T) {
	//testenv:allow the re-exec helper selects its child branch through the process environment
	if os.Getenv("GUESTCMD_TEST_MAIN_RUN_OPEN_VERSION") == "1" {
		os.Args = []string{"agents-sandbox-guest", "open", "--version"}
		main()
		return
	}

	command := exec.Command(os.Args[0], "-test.run=^TestMainEntrypointRunsVerbAfterProgramName$")
	//testenv:allow the child helper process inherits the parent environment plus its branch selector
	command.Env = append(os.Environ(), "GUESTCMD_TEST_MAIN_RUN_OPEN_VERSION=1")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("run helper main: %v (stdout %q, stderr %q)", err, stdout.String(), stderr.String())
	}
	want := "agents-sandbox-guest (agents-sandbox host opener shim)\n"
	if stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("helper stdout = %q, stderr = %q; want %q and empty", stdout.String(), stderr.String(), want)
	}
}
