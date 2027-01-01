package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// resolveHome is a symlink-free temp directory with a home subdirectory, so
// plain paths resolve onto themselves on both Linux and macOS.
func resolveHome(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "home"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	return dir
}

// resolveRequest encodes paths as the resolution exec's stdin payload.
func resolveRequest(paths ...string) string {
	var request bytes.Buffer
	for _, path := range paths {
		request.WriteString(path + "\x00")
	}
	return request.String()
}

// resolveReply builds the reply resolve writes back: a location and a symlink
// per path, NUL-delimited.
func resolveReply(fields ...[2]string) string {
	var reply bytes.Buffer
	for _, field := range fields {
		reply.WriteString(field[0] + "\x00" + field[1] + "\x00")
	}
	return reply.String()
}

// splitResolveReply decodes one `<location>\x00<symlink>` pair back out of the
// resolve verb's reply.
func splitResolveReply(t *testing.T, stdout string) (location, symlink string) {
	t.Helper()
	fields := strings.Split(strings.TrimSuffix(stdout, "\x00"), "\x00")
	if len(fields) != 2 {
		t.Fatalf("reply =\n%q\nwant a location and a symlink", stdout)
	}
	return fields[0], fields[1]
}

// runResolvePayload feeds one stdin payload to the resolve verb and returns
// the exit code, the stdout and the stderr.
func runResolvePayload(stdin string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"resolve"}, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func commitFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func commitSymlink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
}

// TestResolveAnswersPlainAndMissingPathsInOrder pins the identity floor of the
// resolution: every requested path in order, missing components resolved onto
// their deepest existing ancestor as-is.
func TestResolveAnswersPlainAndMissingPathsInOrder(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	file := filepath.Join(home, "settings.json")
	missingDeep := filepath.Join(home, ".local", "missing", "sub", "file.json")
	commitFile(t, file, "content")

	code, stdout, stderr := runResolvePayload(resolveRequest(file, missingDeep, "/"))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply(
		[2]string{file, ""},
		[2]string{missingDeep, ""},
		[2]string{"/", ""},
	)
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveResolvesSymlinkChainsWhereTheyPoint covers the redirects a write
// follows: relative targets, link-to-link chains, absolute targets, a missing
// tail behind an existing link, and dot components inside and behind the
// resolved prefix.
func TestResolveResolvesSymlinkChainsWhereTheyPoint(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	realDir := filepath.Join(home, "real")
	commitFile(t, filepath.Join(realDir, "agents.toml"), "content")

	commitSymlink(t, filepath.Join(home, "cfg"), "real")
	commitSymlink(t, filepath.Join(home, "cfg2"), "cfg")
	commitSymlink(t, filepath.Join(home, "abs"), filepath.Join(realDir, "agents.toml"))

	code, stdout, stderr := runResolvePayload(resolveRequest(
		filepath.Join(home, "cfg/agents.toml"),
		filepath.Join(home, "cfg2/agents.toml"),
		filepath.Join(home, "abs"),
		filepath.Join(home, "cfg/missing.toml"),
		home+"/real/../real/agents.toml",
		home+"/missing/../real/agents.toml",
		home+"/absent/./deeper",
	))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply(
		[2]string{filepath.Join(realDir, "agents.toml"), filepath.Join(home, "cfg")},
		[2]string{filepath.Join(realDir, "agents.toml"), filepath.Join(home, "cfg2")},
		[2]string{filepath.Join(realDir, "agents.toml"), filepath.Join(home, "abs")},
		[2]string{filepath.Join(realDir, "missing.toml"), filepath.Join(home, "cfg")},
		[2]string{filepath.Join(realDir, "agents.toml"), ""},
		[2]string{filepath.Join(realDir, "agents.toml"), ""},
		[2]string{filepath.Join(home, "absent", "deeper"), ""},
	)
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveNamesTheDeepestLinkOnTheRawPath pins the symlink field: the walk
// records each symlink of the requested path as it follows it and keeps the
// last — the deepest raw component reached.
func TestResolveNamesTheDeepestLinkOnTheRawPath(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	realDir := filepath.Join(home, "real")
	commitFile(t, filepath.Join(realDir, "leaf.toml"), "content")

	commitSymlink(t, filepath.Join(home, "outer"), filepath.Join(home, "mid"))
	commitSymlink(t, filepath.Join(home, "mid"), "real")

	code, stdout, stderr := runResolvePayload(resolveRequest(
		filepath.Join(home, "outer/leaf.toml"),
	))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	// The walk follows outer into mid into real, and the requested path's own
	// link is outer, the first redirect on it.
	want := resolveReply([2]string{
		filepath.Join(realDir, "leaf.toml"),
		filepath.Join(home, "outer"),
	})
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// probedFileInfo stands in for a lstat result the walk probes through its
// filesystem seams, so a test can name a path the test sandbox cannot place.
type probedFileInfo struct{ mode os.FileMode }

func (probedFileInfo) Name() string        { return "" }
func (probedFileInfo) Size() int64         { return 0 }
func (f probedFileInfo) Mode() os.FileMode { return f.mode }
func (probedFileInfo) ModTime() time.Time  { return time.Time{} }
func (probedFileInfo) IsDir() bool         { return false }
func (probedFileInfo) Sys() any            { return nil }

// TestResolveNamesTheLinkOfAOneComponentPath pins the symlink field for a
// path with no directory left to sit in: a link directly at the root is the
// requested path's own deepest component. The probes run through the seams
// because the test sandbox cannot create an entry at the filesystem root.
func TestResolveNamesTheLinkOfAOneComponentPath(t *testing.T) {
	restoreLstat, restoreReadlink := lstatPath, readlinkPath
	t.Cleanup(func() { lstatPath, readlinkPath = restoreLstat, restoreReadlink })
	lstatPath = func(path string) (os.FileInfo, error) {
		switch path {
		case "/placed.json":
			return probedFileInfo{mode: os.ModeSymlink}, nil
		case "/settled.json":
			return probedFileInfo{}, nil
		default:
			return restoreLstat(path)
		}
	}
	readlinkPath = func(path string) (string, error) {
		if path == "/placed.json" {
			return "settled.json", nil
		}
		return restoreReadlink(path)
	}

	code, stdout, stderr := runResolvePayload(resolveRequest("/placed.json"))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply([2]string{"/settled.json", "/placed.json"})
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveFollowsADanglingTarget pins that dangling links do not fail the
// resolution: a missing target, even with its parent missing, resolves to
// where the link points.
func TestResolveFollowsADanglingTarget(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	link := filepath.Join(home, ".gitconfig")
	dangling := filepath.Join(home, "dotfiles", "gitconfig")
	commitSymlink(t, link, dangling)

	code, stdout, stderr := runResolvePayload(resolveRequest(link))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply([2]string{dangling, link})
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveFollowsADanglingLinkThroughAFile pins that a target passing
// through a non-directory is a missing tail like any dangling link — the
// kernel has nothing to follow through a regular file — so the resolution
// answers the raw tail on the resolved prefix instead of failing the whole
// batched answer.
func TestResolveFollowsADanglingLinkThroughAFile(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	file := filepath.Join(home, "file")
	commitFile(t, file, "content")
	behindFile := filepath.Join(file, "child")
	link := filepath.Join(home, "tool")
	commitSymlink(t, link, behindFile)

	code, stdout, stderr := runResolvePayload(resolveRequest(link, behindFile))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply(
		[2]string{behindFile, link},
		[2]string{behindFile, ""},
	)
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// commitRedirectChain creates a relative redirecting symlink chain in dir: the
// first link points at the second, the last at target, and the file the chain
// settles on is target as a path under dir. It returns the first link's path.
func commitRedirectChain(t *testing.T, dir string, hops int) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for i := 1; i < hops; i++ {
		commitSymlink(t,
			filepath.Join(dir, fmt.Sprintf("hop%02d", i)),
			fmt.Sprintf("hop%02d", i+1),
		)
	}
	commitSymlink(t, filepath.Join(dir, fmt.Sprintf("hop%02d", hops)), "settled.json")
	return filepath.Join(dir, "hop01")
}

// TestResolveResolvesAChainThatSettlesWithinTheHopBound pins the hop bound's
// resolving side: a chain the walk settles inside its bound resolves to where
// the redirect chain points.
func TestResolveResolvesAChainThatSettlesWithinTheHopBound(t *testing.T) {
	dir := filepath.Join(resolveHome(t), "chain-that-settles")
	settled := filepath.Join(dir, "settled.json")
	commitFile(t, settled, "content")
	first := commitRedirectChain(t, dir, 40)

	code, stdout, stderr := runResolvePayload(resolveRequest(first))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply([2]string{settled, first})
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveStopsAChainPastTheHopBound pins the hop bound's stopping side: a
// chain one redirect past the walk's bound answers the raw path the walk
// reached, without following the overrun link to its settled target.
func TestResolveStopsAChainPastTheHopBound(t *testing.T) {
	dir := filepath.Join(resolveHome(t), "chain-past-its-bound")
	settled := filepath.Join(dir, "settled.json")
	commitFile(t, settled, "content")
	first := commitRedirectChain(t, dir, 41)

	code, stdout, stderr := runResolvePayload(resolveRequest(first))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	// The walk stops at the reached link and answers it as written; the
	// overrun link's own target is never followed.
	want := resolveReply([2]string{dir + "/hop41", first})
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveFollowsALoopToItsReachedPath pins that a symlink loop does not
// fail the resolution either: the walk stops at its hop bound and answers the
// project path it reached.
func TestResolveFollowsALoopToItsReachedPath(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	first := filepath.Join(home, "loop-a")
	second := filepath.Join(home, "loop-b")
	commitSymlink(t, first, "loop-b")
	commitSymlink(t, second, "loop-a")

	code, stdout, stderr := runResolvePayload(resolveRequest(first))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	location, symlink := splitResolveReply(t, stdout)
	// Where a cycle has no settled endpoint, the location stays on the project
	// paths it passed through, which is all the mount check judges it by.
	if location != first && location != second {
		t.Errorf("location = %q, want %q or %q", location, first, second)
	}
	if symlink != first {
		t.Errorf("symlink = %q, want %q", symlink, first)
	}
}

// TestResolveKeepsSpecialCharactersInPaths pins that newlines and tabs survive
// both directions of the NUL protocol, which the old line/tab exchange broke.
func TestResolveKeepsSpecialCharactersInPaths(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	weird := filepath.Join(home, "a\nb\tc.json")
	commitFile(t, weird, "{}")

	code, stdout, stderr := runResolvePayload(resolveRequest(weird))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q, want success", code, stderr)
	}
	want := resolveReply([2]string{weird, ""})
	if stdout != want {
		t.Errorf("stdout =\n%q\nwant\n%q", stdout, want)
	}
}

// TestResolveRejectsAnInvalidRequest pins the fail-closed input contract: a
// relative, empty-element, or emptiness-only request fails the verb instead of
// answering wrong locations, and arguments are refused.
func TestResolveRejectsAnInvalidRequest(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	file := filepath.Join(home, "first.json")
	for name, tc := range map[string]struct {
		arguments []string
		stdin     string
	}{
		"arguments":      {arguments: []string{"--help"}},
		"no paths":       {},
		"relative":       {stdin: resolveRequest("boot.json")},
		"empty element":  {stdin: resolveRequest(file, "", file)},
		"bare separator": {stdin: "\x00"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(setResolveArguments(tc.arguments), strings.NewReader(tc.stdin), &stdout, &stderr)
			if code != exitFailure {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			got := stderr.String()
			if tc.arguments == nil && !strings.Contains(got, "is not an absolute path") {
				t.Errorf("stderr = %q, want the offending path named", got)
			}
			if tc.arguments != nil && !strings.Contains(got, "invalid request") {
				t.Errorf("stderr = %q, want an invalid request", got)
			}
		})
	}
}

// setResolveArguments tags the resolve verb onto the arguments a test sends.
func setResolveArguments(verbArguments []string) []string {
	return append([]string{"resolve"}, verbArguments...)
}

var errProbeBoom = errors.New("probe boom")

type failingResolveReader struct{}

func (failingResolveReader) Read([]byte) (int, error) { return 0, errProbeBoom }

type failingResolveWriter struct{}

func (failingResolveWriter) Write([]byte) (int, error) { return 0, errProbeBoom }

// TestResolveFailsClosedOnIOErrors pins the fail-closed transport contract: a
// failed stdin read or stdout write answers nothing and fails the verb. The
// request resolves through the real lstat seam, so it names a temporary path
// the test sandbox owns and a host cannot vary.
func TestResolveFailsClosedOnIOErrors(t *testing.T) {
	home := resolveHome(t)
	for name, tc := range map[string]struct {
		reader io.Reader
		writer io.Writer
	}{
		"read":  {reader: failingResolveReader{}, writer: io.Discard},
		"write": {reader: strings.NewReader(resolveRequest(filepath.Join(home, "home", "a.json"))), writer: failingResolveWriter{}},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := runResolve(nil, tc.reader, tc.writer, &stderr); code != exitFailure {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
			}
			if !strings.Contains(stderr.String(), errProbeBoom.Error()) {
				t.Errorf("stderr = %q, want %v named", stderr.String(), errProbeBoom)
			}
		})
	}
}

// TestResolveFailsClosedOnAPathThatCannotBeProbed pins the only failure path
// the resolution keeps: a component that cannot be probed, and a link that
// cannot be read, fail the verb with the cause named.
func TestResolveFailsClosedOnAPathThatCannotBeProbed(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	link := filepath.Join(home, "link")
	commitSymlink(t, link, filepath.Join(home, "target"))

	for _, tc := range []struct {
		name       string
		path       string
		probe      string
		limitedL   func(string) (os.FileInfo, error)
		limitedR   func(string) (string, error)
		wantStderr string
	}{
		{
			name:       "unprobeable component",
			path:       filepath.Join(home, "plain"),
			probe:      filepath.Join(home, "plain"),
			limitedL:   func(string) (os.FileInfo, error) { return nil, errProbeBoom },
			wantStderr: "could not check " + filepath.Join(home, "plain"),
		},
		{
			name:       "unreadable link",
			path:       link,
			probe:      link,
			limitedR:   func(string) (string, error) { return "", errProbeBoom },
			wantStderr: "could not read " + link,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restoreLstat, restoreReadlink := lstatPath, readlinkPath
			t.Cleanup(func() { lstatPath, readlinkPath = restoreLstat, restoreReadlink })
			if tc.limitedL != nil {
				lstatPath = func(path string) (os.FileInfo, error) {
					if path == tc.probe {
						return tc.limitedL(path)
					}
					return restoreLstat(path)
				}
			}
			if tc.limitedR != nil {
				readlinkPath = func(path string) (string, error) {
					if path == tc.probe {
						return tc.limitedR(path)
					}
					return restoreReadlink(path)
				}
			}

			code, stdout, stderr := runResolvePayload(resolveRequest(tc.path))
			if code != exitFailure {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantStderr)
			}
		})
	}
}

// TestResolvePathKeepsTheProbeFailureCause pins that a failed probe's error
// is reported with its cause: the caller reads the original error through the
// wrap, so a resolution failure names what could not be probed and why.
func TestResolvePathKeepsTheProbeFailureCause(t *testing.T) {
	home := filepath.Join(resolveHome(t), "home")
	link := filepath.Join(home, "link")
	commitSymlink(t, link, filepath.Join(home, "target"))
	restoreLstat, restoreReadlink := lstatPath, readlinkPath
	t.Cleanup(func() { lstatPath, readlinkPath = restoreLstat, restoreReadlink })
	lstatPath = func(path string) (os.FileInfo, error) {
		if path == filepath.Join(home, "plain") {
			return nil, errProbeBoom
		}
		return restoreLstat(path)
	}
	readlinkPath = func(path string) (string, error) {
		if path == link {
			return "", errProbeBoom
		}
		return restoreReadlink(path)
	}

	for name, path := range map[string]string{
		"unprobeable component": filepath.Join(home, "plain"),
		"unreadable link":       link,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := resolvePath(path); !errors.Is(err, errProbeBoom) {
				t.Errorf("resolvePath error = %v, want it to wrap %v", err, errProbeBoom)
			}
		})
	}
}

// TestResolvePathRejectsARelativePath covers the direct call's own guard,
// which the verb's request parsing rejects before it.
func TestResolvePathRejectsARelativePath(t *testing.T) {
	location, symlink, err := resolvePath("boot.json")
	if err == nil || !strings.Contains(err.Error(), "is not an absolute path") {
		t.Fatalf("resolvePath error = %v, want the non-absolute rejection", err)
	}
	if location != "" || symlink != "" {
		t.Errorf("location, symlink = %q, %q; want empty", location, symlink)
	}
}
