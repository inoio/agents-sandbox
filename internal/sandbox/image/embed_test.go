package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/opener"
)

// TestGuestHelperGoVersionMatchesRepo pins the rendered Go toolchain version to
// the module's .go-version so a Go bump cannot leave the helper stage on a stale
// compiler.
func TestGuestHelperGoVersionMatchesRepo(t *testing.T) {
	data, err := os.ReadFile("../../../.go-version")
	if err != nil {
		t.Fatalf("read .go-version: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != guestHelperGoVersion {
		t.Errorf("guestHelperGoVersion = %q, want the repo Go version %q", guestHelperGoVersion, got)
	}
	majorMinor := strings.Join(strings.SplitN(guestHelperGoVersion, ".", 3)[:2], ".")
	if want := "go " + majorMinor + `\n`; !strings.Contains(guestStage(), want) {
		t.Errorf("guest helper stage go.mod directive missing %q", want)
	}
}

// guestHelperProductionSourceNames returns the guest helper's production .go
// files on disk, so the context tests assert against the real package contents
// rather than the embedded list.
func guestHelperProductionSourceNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("guestcmd")
	if err != nil {
		t.Fatalf("read guestcmd: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func TestAgentsSandboxPathMergeScript(t *testing.T) {
	cases := []struct {
		name      string
		path      string
		imagePath string
		setImage  bool
		sources   int
		want      string
	}{
		{
			name:      "appends missing image entries in image order",
			path:      "/usr/local/bin:/usr/bin",
			imagePath: "/usr/local/bin:/opt/agents-sandbox/bin:/usr/local/go/bin",
			setImage:  true,
			sources:   1,
			want:      "/usr/local/bin:/usr/bin:/opt/agents-sandbox/bin:/usr/local/go/bin",
		},
		{
			name:      "preserves login additions and their order",
			path:      "/.msb/scripts:/usr/local/bin:/usr/bin",
			imagePath: "/usr/local/go/bin:/usr/local/bin",
			setImage:  true,
			sources:   1,
			want:      "/.msb/scripts:/usr/local/bin:/usr/bin:/usr/local/go/bin",
		},
		{
			name:      "adds nothing when all entries present",
			path:      "/usr/local/bin:/opt/agents-sandbox/bin",
			imagePath: "/usr/local/bin:/opt/agents-sandbox/bin",
			setImage:  true,
			sources:   1,
			want:      "/usr/local/bin:/opt/agents-sandbox/bin",
		},
		{
			name:      "prefix of an existing entry is still appended",
			path:      "/opt/agents-sandbox/bin",
			imagePath: "/opt",
			setImage:  true,
			sources:   1,
			want:      "/opt/agents-sandbox/bin:/opt",
		},
		{
			name:     "no-op when image path is unset",
			path:     "/usr/local/bin:/usr/bin",
			setImage: false,
			sources:  1,
			want:     "/usr/local/bin:/usr/bin",
		},
		{
			name:      "no-op when image path is empty",
			path:      "/usr/local/bin",
			imagePath: "",
			setImage:  true,
			sources:   1,
			want:      "/usr/local/bin",
		},
		{
			name:      "idempotent when sourced twice",
			path:      "/usr/local/bin:/usr/bin",
			imagePath: "/usr/local/bin:/opt/agents-sandbox/bin",
			setImage:  true,
			sources:   2,
			want:      "/usr/local/bin:/usr/bin:/opt/agents-sandbox/bin",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runMergeScript(t, tc.path, tc.imagePath, tc.setImage, tc.sources)
			if got != tc.want {
				t.Errorf("PATH = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestVendoredTrustHelperMatchesRecordedHash enforces the verbatim-vendoring
// contract: the helper is upstream's file unmodified, and the hash beside it
// names the revision we shipped. Re-syncing the script has to update the
// recorded hash; hand-editing it — a tempting way to "fix" the messages that say
// `sh msb-trust.sh` — fails here instead of silently making the license lie.
func TestVendoredTrustHelperMatchesRecordedHash(t *testing.T) {
	script, err := os.ReadFile(vendoredTrustHelperPath)
	if err != nil {
		t.Fatalf("read vendored trust helper: %v", err)
	}
	license, err := os.ReadFile(vendoredTrustHelperLicensePath)
	if err != nil {
		t.Fatalf("read trust helper license: %v", err)
	}

	want := recordedTrustHelperHash(t, string(license))
	if got := fmt.Sprintf("%x", sha256.Sum256(script)); got != want {
		t.Errorf(
			"%s hashes to %s, but %s records %s",
			vendoredTrustHelperPath,
			got,
			vendoredTrustHelperLicensePath,
			want,
		)
	}
}

func TestHostOpenerShimUsesTheLauncherSpoolPath(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(guestHelperSourceDir, "open.go"))
	if err != nil {
		t.Fatalf("read guest open source: %v", err)
	}
	want := `"/home/dev/` + opener.SpoolRelativePath + `"`
	if !strings.Contains(string(source), want) {
		t.Fatalf("guest open spool path differs from opener.SpoolRelativePath %q", opener.SpoolRelativePath)
	}
}

// TestHostOpenerShimRoundTrip drives the compiled helper through every shim
// name against a real opener.Watcher. The child runs with PATH pointing nowhere,
// so the hand-over must work on a custom base with no guest coreutils.
func TestHostOpenerShimRoundTrip(t *testing.T) {
	for _, invocation := range []string{"xdg-open", "x-www-browser", "sensible-browser"} {
		t.Run(invocation, func(t *testing.T) {
			opened := make(chan string, 1)
			code, stdout, stderr := runCompiledShim(t, invocation, func(_ context.Context, target string) error {
				opened <- target
				return nil
			}, true, "https://example.com/?a=1&b=2")
			if code != 0 || stdout != "" {
				t.Fatalf("code %d, stdout %q, stderr %s", code, stdout, stderr)
			}
			select {
			case target := <-opened:
				if target != "https://example.com/?a=1&b=2" {
					t.Fatalf("opened = %q", target)
				}
			default:
				t.Fatal("the host opener did not receive the target")
			}
		})
	}
}

func TestHostOpenerOpenVerb(t *testing.T) {
	opened := make(chan string, 1)
	code, stdout, stderr := runCompiledShim(t, "agents-sandbox-guest", func(_ context.Context, target string) error {
		opened <- target
		return nil
	}, true, "open", "https://example.com/?a=1&b=2")
	if code != 0 || stdout != "" {
		t.Fatalf("code %d, stdout %q, stderr %s", code, stdout, stderr)
	}
	select {
	case target := <-opened:
		if target != "https://example.com/?a=1&b=2" {
			t.Fatalf("opened = %q", target)
		}
	default:
		t.Fatal("the host opener did not receive the target")
	}
}

func TestHostOpenerShimReportsRefusal(t *testing.T) {
	opened := make(chan struct{}, 1)
	code, stdout, stderr := runCompiledShim(t, "xdg-open", opener.NewHostHandler(func(string) error {
		opened <- struct{}{}
		return nil
	}, nil), true, "file:///etc/passwd")
	select {
	case <-opened:
		t.Fatal("refused target must not be opened")
	default:
	}
	if code != 4 || stdout != "" || !strings.Contains(stderr, "scheme not allowed") ||
		!strings.Contains(stderr, "file:///etc/passwd") {
		t.Fatalf("code %d, stdout %q, stderr %s", code, stdout, stderr)
	}
}

func TestHostOpenerShimUsageAndHelp(t *testing.T) {
	if code, _, _ := runCompiledShim(t, "xdg-open", nil, false); code != 1 {
		t.Fatalf("no argument: code %d, want 1", code)
	}
	if code, _, _ := runCompiledShim(t, "xdg-open", nil, false, "a", "b"); code != 1 {
		t.Fatalf("two arguments: code %d, want 1", code)
	}
	if code, _, _ := runCompiledShim(
		t,
		"xdg-open",
		nil,
		false,
		strings.Repeat("a", opener.MaxTargetBytes+1),
	); code != 1 {
		t.Fatalf("oversized target: code %d, want 1", code)
	}
	code, stdout, stderr := runCompiledShim(t, "xdg-open", nil, false, "--version")
	if code != 0 || stdout != "xdg-open (agents-sandbox host opener shim)\n" || stderr != "" {
		t.Fatalf("--version: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = runCompiledShim(t, "xdg-open", nil, false, "--help")
	if code != 1 || stdout != "" ||
		!strings.Contains(stderr, "usage: xdg-open URL (opens URL on the host through agents-sandbox)") {
		t.Fatalf("--help: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestHostOpenerShimTimesOutWithoutLauncher(t *testing.T) {
	homeVolume := t.TempDir()
	spool := filepath.Join(homeVolume, opener.SpoolRelativePath)
	code, stdout, stderr := runCompiledHelper(t, "xdg-open", []string{
		"PATH=/nonexistent",
		"AGENTS_SANDBOX_OPEN_SPOOL=" + spool,
		"AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS=1",
	}, "https://example.com")
	if code != 3 || stdout != "" || !strings.Contains(stderr, "open-links") {
		t.Fatalf("code %d, stdout %q, stderr %s", code, stdout, stderr)
	}
	entries, err := os.ReadDir(spool)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("timed-out request left files in the spool: %v", entries)
	}
}

var (
	compiledGuestHelperOnce sync.Once
	compiledGuestHelperDir  string
	compiledGuestHelperFile string
	errCompiledGuestHelper  error
)

// compiledGuestHelper builds the real guest helper binary once per test binary,
// so the shim tests exercise the same compiled artifact the image installs.
func compiledGuestHelper(t *testing.T) string {
	t.Helper()
	compiledGuestHelperOnce.Do(func() {
		//nolint:usetesting // shared package-wide by every shim test; main_test removes it after m.Run
		dir, err := os.MkdirTemp("", "agents-sandbox-guest-helper-")
		if err != nil {
			errCompiledGuestHelper = fmt.Errorf("create guest helper test dir: %w", err)
			return
		}
		compiledGuestHelperDir = dir
		binary := filepath.Join(dir, "agents-sandbox-guest")
		build := exec.Command("go", "build", "-trimpath", "-o", binary, "./guestcmd")
		build.Env = append(os.Environ(), //testenv:allow the build inherits the test toolchain environment
			"CGO_ENABLED=0",
			"GOTOOLCHAIN=local",
			"GOPROXY=off",
		)
		if output, err := build.CombinedOutput(); err != nil {
			errCompiledGuestHelper = fmt.Errorf("build guest helper: %w\n%s", err, output)
			return
		}
		compiledGuestHelperFile = binary
	})
	if errCompiledGuestHelper != nil {
		t.Fatal(errCompiledGuestHelper)
	}
	return compiledGuestHelperFile
}

func removeCompiledGuestHelper() {
	if compiledGuestHelperDir != "" {
		_ = os.RemoveAll(compiledGuestHelperDir)
	}
}

// runCompiledHelper runs the compiled guest helper under invocationName with a
// controlled environment and returns its exit code, stdout, and stderr.
func runCompiledHelper(t *testing.T, invocationName string, env []string, arguments ...string) (int, string, string) {
	t.Helper()
	command := exec.Command(compiledGuestHelper(t), arguments...)
	command.Args[0] = invocationName
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if exitError, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitError.ExitCode(), stdout.String(), stderr.String()
	}
	if err != nil {
		t.Fatalf(
			"run compiled helper as %s: %v (stdout %q, stderr %q)",
			invocationName, err, stdout.String(), stderr.String(),
		)
	}
	return 0, stdout.String(), stderr.String()
}

// runCompiledShim runs the compiled shim against a spool in a temporary home
// volume served by a real opener.Watcher with handle, and returns its exit code,
// stdout, and stderr.
func runCompiledShim(
	t *testing.T,
	invocationName string,
	handle opener.Handler,
	serve bool,
	arguments ...string,
) (int, string, string) {
	t.Helper()
	homeVolume := t.TempDir()
	if serve {
		ctx, cancel := context.WithCancel(context.Background())
		watcher := &opener.Watcher{HomeVolumePath: homeVolume, Handle: handle, PollInterval: 10 * time.Millisecond}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = watcher.Watch(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
	return runCompiledHelper(t, invocationName, []string{
		"PATH=/nonexistent",
		"AGENTS_SANDBOX_OPEN_SPOOL=" + filepath.Join(homeVolume, opener.SpoolRelativePath),
	}, arguments...)
}

// runMergeScript sources data/agents-sandbox-path.sh in a fresh POSIX shell
// with the given environment and returns the resulting PATH. A source count > 1
// exercises re-sourcing (nested login shells).
func runMergeScript(t *testing.T, path, imagePath string, setImage bool, sources int) string {
	t.Helper()
	script, err := filepath.Abs("data/agents-sandbox-path.sh")
	if err != nil {
		t.Fatalf("abs script path: %v", err)
	}
	shell := ". " + script
	if sources > 1 {
		shell += "; . " + script
	}
	shell += `; printf '%s' "$PATH"`

	cmd := exec.Command("sh", "-c", shell)
	cmd.Env = []string{"PATH=" + path}
	if setImage {
		cmd.Env = append(cmd.Env, "AGENTS_SANDBOX_IMAGE_PATH="+imagePath)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("sh merge script: %v", err)
	}
	return string(out)
}

// recordedTrustHelperHash returns the SHA-256 recorded in the license file's
// provenance header.
func recordedTrustHelperHash(t *testing.T, license string) string {
	t.Helper()
	for line := range strings.SplitSeq(license, "\n") {
		hash, found := strings.CutPrefix(strings.TrimSpace(line), "SHA-256:")
		if found {
			return strings.TrimSpace(hash)
		}
	}
	t.Fatalf("%s records no SHA-256 line", vendoredTrustHelperLicensePath)
	return ""
}

type fakeGuestHelperDirEntry struct {
	name string
	dir  bool
}

func (e fakeGuestHelperDirEntry) Name() string { return e.name }
func (e fakeGuestHelperDirEntry) IsDir() bool  { return e.dir }
func (e fakeGuestHelperDirEntry) Type() fs.FileMode {
	if e.dir {
		return fs.ModeDir
	}
	return 0
}

func (e fakeGuestHelperDirEntry) Info() (fs.FileInfo, error) {
	return nil, errors.New("fake dir entry has no FileInfo")
}

type fakeGuestHelperTree struct {
	entries        []fs.DirEntry
	nestedEntries  map[string][]fs.DirEntry
	files          map[string][]byte
	readDirErr     error
	readFileErrors map[string]error
}

func (t fakeGuestHelperTree) Open(string) (fs.File, error) {
	return nil, fs.ErrNotExist
}

func (t fakeGuestHelperTree) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != guestHelperSourceDir {
		entries, ok := t.nestedEntries[name]
		if !ok {
			return nil, fmt.Errorf("unexpected ReadDir(%q)", name)
		}
		return entries, nil
	}
	if t.readDirErr != nil {
		return nil, t.readDirErr
	}
	return t.entries, nil
}

func (t fakeGuestHelperTree) ReadFile(name string) ([]byte, error) {
	if err := t.readFileErrors[name]; err != nil {
		return nil, err
	}
	content, ok := t.files[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return content, nil
}

func TestGuestHelperSourceLessIsStrictWeakOrder(t *testing.T) {
	a := buildContextFile{name: "guestcmd/a.go"}
	b := buildContextFile{name: "guestcmd/b.go"}
	if !guestHelperSourceLess(a, b) {
		t.Error("guestHelperSourceLess(a, b) = false, want true")
	}
	if guestHelperSourceLess(b, a) {
		t.Error("guestHelperSourceLess(b, a) = true, want false")
	}
	if guestHelperSourceLess(a, a) {
		t.Error("guestHelperSourceLess(a, a) = true, want false for equal names")
	}
}

func TestGuestHelperSourceFilesFiltersSortsAndReads(t *testing.T) {
	original := guestHelperSources
	t.Cleanup(func() { guestHelperSources = original })

	tree := fakeGuestHelperTree{
		entries: []fs.DirEntry{
			fakeGuestHelperDirEntry{name: "sse.go"},
			fakeGuestHelperDirEntry{name: "homemanifest", dir: true},
			fakeGuestHelperDirEntry{name: "README.md"},
			fakeGuestHelperDirEntry{name: "main.go"},
			fakeGuestHelperDirEntry{name: "http_test.go"},
			fakeGuestHelperDirEntry{name: "http.go"},
		},
		nestedEntries: map[string][]fs.DirEntry{
			"guestcmd/homemanifest": {
				fakeGuestHelperDirEntry{name: "manifest_test.go"},
				fakeGuestHelperDirEntry{name: "manifest.go"},
			},
		},
		files: map[string][]byte{
			"guestcmd/http.go":                       []byte("package main\n// http"),
			"guestcmd/main.go":                       []byte("package main\n// main"),
			"guestcmd/sse.go":                        []byte("package main\n// sse"),
			"guestcmd/homemanifest/manifest.go":      []byte("package homemanifest\n// manifest"),
			"guestcmd/homemanifest/manifest_test.go": []byte("package homemanifest\n// test"),
		},
	}
	guestHelperSources = tree

	got := guestHelperSourceFiles()
	wantNames := []string{
		"guestcmd/homemanifest/manifest.go",
		"guestcmd/http.go",
		"guestcmd/main.go",
		"guestcmd/sse.go",
	}
	if len(got) != len(wantNames) {
		t.Fatalf("guestHelperSourceFiles() returned %d files, want %d: %+v", len(got), len(wantNames), got)
	}
	for index, name := range wantNames {
		file := got[index]
		if file.name != name {
			t.Errorf("file %d name = %q, want %q", index, file.name, name)
		}
		if !bytes.Equal(file.content, tree.files[name]) {
			t.Errorf("file %s content = %q, want %q", name, file.content, tree.files[name])
		}
		if file.mode != dockerfileMode {
			t.Errorf("file %s mode = %o, want %o", name, file.mode, dockerfileMode)
		}
	}
}

func TestGuestHelperSourceFilesIncludesSharedHomemanifest(t *testing.T) {
	files := guestHelperSourceFiles()
	names := make([]string, len(files))
	for index, file := range files {
		names[index] = file.name
	}
	if !slices.Contains(names, "guestcmd/homemanifest/manifest.go") {
		t.Errorf("guest helper sources %v omit guestcmd/homemanifest/manifest.go", names)
	}
	if slices.Contains(names, "guestcmd/homemanifest/manifest_test.go") {
		t.Errorf("guest helper sources %v include the homemanifest test file", names)
	}
}

// TestGuestHelperSourcesCompileStandalone pins that the embedded build-context
// sources compile as the standalone agents-sandbox-guest module with the image
// stage's gueststandalone tag, exercising the guest-module homemanifest bridge.
func TestGuestHelperSourcesCompileStandalone(t *testing.T) {
	dir := t.TempDir()
	moduleDir := filepath.Join(dir, "guestcmd")
	if err := os.MkdirAll(moduleDir, 0o750); err != nil {
		t.Fatalf("mkdir module dir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(moduleDir, "go.mod"),
		[]byte("module agents-sandbox-guest\n\ngo 1.27\n"),
		0o600,
	); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	for _, file := range guestHelperSourceFiles() {
		path := filepath.Join(dir, filepath.FromSlash(file.name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("mkdir for %s: %v", file.name, err)
		}
		if err := os.WriteFile(path, file.content, 0o600); err != nil {
			t.Fatalf("write %s: %v", file.name, err)
		}
	}
	binary := filepath.Join(t.TempDir(), "agents-sandbox-guest")
	build := exec.Command("go", "build", "-tags", "gueststandalone", "-o", binary, ".")
	build.Dir = moduleDir
	build.Env = append(os.Environ(), //testenv:allow the build inherits the test toolchain environment
		"CGO_ENABLED=0",
		"GOTOOLCHAIN=local",
		"GOPROXY=off",
	)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build standalone guest helper: %v\n%s", err, output)
	}
}

func TestGuestHelperSourceFilesPanicsOnReadDirError(t *testing.T) {
	original := guestHelperSources
	t.Cleanup(func() { guestHelperSources = original })

	guestHelperSources = fakeGuestHelperTree{readDirErr: errors.New("readdir boom")}
	recovered := capturePanic(func() { _ = guestHelperSourceFiles() })
	if recovered == nil {
		t.Fatal("guestHelperSourceFiles did not panic on a ReadDir error")
	}
	if message := fmt.Sprint(recovered); !strings.Contains(message, "read embedded guestcmd sources") ||
		!strings.Contains(message, "readdir boom") {
		t.Errorf("guestHelperSourceFiles panic = %q, want the ReadDir failure", message)
	}
}

func TestGuestHelperSourceFilesPanicsOnReadFileError(t *testing.T) {
	original := guestHelperSources
	t.Cleanup(func() { guestHelperSources = original })

	guestHelperSources = fakeGuestHelperTree{
		entries:        []fs.DirEntry{fakeGuestHelperDirEntry{name: "http.go"}},
		readFileErrors: map[string]error{"guestcmd/http.go": errors.New("readfile boom")},
	}
	recovered := capturePanic(func() { _ = guestHelperSourceFiles() })
	if recovered == nil {
		t.Fatal("guestHelperSourceFiles did not panic on a ReadFile error")
	}
	if message := fmt.Sprint(recovered); !strings.Contains(message, "read embedded guestcmd/http.go") ||
		!strings.Contains(message, "readfile boom") {
		t.Errorf("guestHelperSourceFiles panic = %q, want the ReadFile failure", message)
	}
}

func capturePanic(run func()) (recovered any) {
	defer func() { recovered = recover() }()
	run()
	return nil
}
