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
	if !strings.Contains(string(hostOpenerShimScript()), "/home/dev/"+opener.SpoolRelativePath) {
		t.Fatalf("shim spool path differs from opener.SpoolRelativePath %q", opener.SpoolRelativePath)
	}
}

func TestHostOpenerShimRoundTrip(t *testing.T) {
	var opened []string
	code, stderr := runShim(t, func(_ context.Context, target string) error {
		opened = append(opened, target)
		return nil
	}, true, "https://example.com/?a=1&b=2")
	if code != 0 || len(opened) != 1 || opened[0] != "https://example.com/?a=1&b=2" {
		t.Fatalf("code %d, opened %q, stderr %s", code, opened, stderr)
	}
}

func TestHostOpenerShimReportsRefusal(t *testing.T) {
	code, stderr := runShim(t, opener.NewHostHandler(func(string) error {
		t.Fatal("refused target must not be opened")
		return nil
	}, nil), true, "file:///etc/passwd")
	if code != 4 || !strings.Contains(stderr, "scheme not allowed") || !strings.Contains(stderr, "file:///etc/passwd") {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
}

func TestHostOpenerShimUsage(t *testing.T) {
	if code, _ := runShim(t, nil, false); code != 1 {
		t.Fatalf("no argument: code %d, want 1", code)
	}
	if code, _ := runShim(t, nil, false, "a", "b"); code != 1 {
		t.Fatalf("two arguments: code %d, want 1", code)
	}
	if code, _ := runShim(t, nil, false, strings.Repeat("a", opener.MaxTargetBytes+1)); code != 1 {
		t.Fatalf("oversized target: code %d, want 1", code)
	}
}

func TestHostOpenerShimTimesOutWithoutLauncher(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "1")
	code, stderr := runShim(t, nil, false, "https://example.com")
	if code != 3 || !strings.Contains(stderr, "open-links") {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
}

// runShim runs the shim against a spool in a temporary home volume served by a
// real opener.Watcher with handle, and returns its exit code and stderr.
func runShim(t *testing.T, handle opener.Handler, serve bool, arguments ...string) (int, string) {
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
	command := exec.Command("sh", append([]string{hostOpenerShimPath}, arguments...)...)
	//testenv:allow the shim child needs the parent's environment
	command.Env = append(os.Environ(),
		"AGENTS_SANDBOX_OPEN_SPOOL="+filepath.Join(homeVolume, opener.SpoolRelativePath),
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err := command.Run()
	if exitError, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitError.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatalf("run shim: %v", err)
	}
	return 0, stderr.String()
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
	files          map[string][]byte
	readDirErr     error
	readFileErrors map[string]error
}

func (t fakeGuestHelperTree) Open(string) (fs.File, error) {
	return nil, fs.ErrNotExist
}

func (t fakeGuestHelperTree) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != guestHelperSourceDir {
		return nil, fmt.Errorf("unexpected ReadDir(%q)", name)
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

func TestGuestHelperSourceFilesFiltersSortsAndReads(t *testing.T) {
	original := guestHelperSources
	t.Cleanup(func() { guestHelperSources = original })

	tree := fakeGuestHelperTree{
		entries: []fs.DirEntry{
			fakeGuestHelperDirEntry{name: "sse.go"},
			fakeGuestHelperDirEntry{name: "nested.go", dir: true},
			fakeGuestHelperDirEntry{name: "README.md"},
			fakeGuestHelperDirEntry{name: "main.go"},
			fakeGuestHelperDirEntry{name: "http_test.go"},
			fakeGuestHelperDirEntry{name: "http.go"},
		},
		files: map[string][]byte{
			"guestcmd/http.go":   []byte("package main\n// http"),
			"guestcmd/main.go":   []byte("package main\n// main"),
			"guestcmd/sse.go":    []byte("package main\n// sse"),
			"guestcmd/nested.go": []byte("directory contents must not be read"),
		},
	}
	guestHelperSources = tree

	got := guestHelperSourceFiles()
	wantNames := []string{"guestcmd/http.go", "guestcmd/main.go", "guestcmd/sse.go"}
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
