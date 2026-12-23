package main

import (
	"bytes"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func runFSForTest(t *testing.T, verb string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{verb}, args...), strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestChmodAppliesModeToEveryPath(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	code, stdout, stderr := runFSForTest(t, "chmod", "0750", first, second)
	if code != exitOK || stdout != "" || stderr != "" {
		t.Fatalf("chmod = (%d, %q, %q), want success with no output", code, stdout, stderr)
	}
	for _, path := range []string{first, second} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o750 {
			t.Errorf("%s mode = %04o, want 0750", path, got)
		}
	}
}

func TestChmodRejectsMalformedRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"no arguments":   nil,
		"mode only":      {"0755"},
		"non-octal mode": {"0899", path},
		"out of range":   {"1000", path},
		"empty path":     {"0755", ""},
		"negative mode":  {"-0755", path},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runFSForTest(t, "chmod", args...)
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d", code, exitUsage)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "invalid request") {
				t.Errorf("stderr = %q, want invalid request", stderr)
			}
		})
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("mode after rejected requests = %04o, want 0644", got)
	}
}

func TestChmodContinuesAfterFailureAndSanitizesDiagnostic(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "secret-missing-name")

	code, stdout, stderr := runFSForTest(t, "chmod", "0700", missing, existing)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, exitFailure, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if stderr != "chmod failed: not found\n" {
		t.Errorf("stderr = %q, want sanitized not-found diagnostic", stderr)
	}
	if strings.Contains(stderr, missing) {
		t.Errorf("stderr %q leaked the path", stderr)
	}
	info, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("existing mode = %04o, want 0700 despite the earlier failure", got)
	}
}

func TestChmodReportsPermissionFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	code, _, stderr := runFSForTest(t, "chmod", "0755", path)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "chmod failed: permission denied\n" {
		t.Errorf("stderr = %q, want sanitized permission diagnostic", stderr)
	}
}

func TestFSVerbsPrintUsageOnHelpAndUnknownFlags(t *testing.T) {
	for _, verb := range []string{"chmod", "chown", "mkdir", "ln"} {
		t.Run(verb+" help", func(t *testing.T) {
			code, stdout, stderr := runFSForTest(t, verb, "--help")
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d", code, exitUsage)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "usage: agents-sandbox-guest "+verb) {
				t.Errorf("stderr = %q, want %s usage", stderr, verb)
			}
			if strings.Contains(stderr, "invalid request") {
				t.Errorf("stderr = %q, help must not report an invalid request", stderr)
			}
		})
		t.Run(verb+" unknown flag", func(t *testing.T) {
			code, _, stderr := runFSForTest(t, verb, "--not-a-flag")
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d", code, exitUsage)
			}
			if !strings.Contains(stderr, "invalid request") {
				t.Errorf("stderr = %q, want invalid request", stderr)
			}
		})
	}
}

func TestMkdirCreatesParentsAndIsIdempotent(t *testing.T) {
	previousUmask := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	dir := t.TempDir()
	nested := filepath.Join(dir, "one", "two", "three")
	existing := filepath.Join(dir, "existing")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		code, stdout, stderr := runFSForTest(t, "mkdir", nested, existing)
		if code != exitOK || stdout != "" || stderr != "" {
			t.Fatalf("mkdir = (%d, %q, %q), want success with no output", code, stdout, stderr)
		}
	}
	for _, created := range []string{
		filepath.Join(dir, "one"),
		filepath.Join(dir, "one", "two"),
		nested,
	} {
		info, err := os.Stat(created)
		if err != nil {
			t.Fatalf("created directory %s missing: %v", created, err)
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", created)
		}
		if got := info.Mode().Perm(); got != 0o755 {
			t.Errorf("%s mode = %04o, want 0755", created, got)
		}
	}
}

func TestMkdirRejectsMalformedRequests(t *testing.T) {
	for name, args := range map[string][]string{
		"no arguments": nil,
		"empty path":   {""},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runFSForTest(t, "mkdir", args...)
			if code != exitUsage || stdout != "" || stderr != "invalid request\n" {
				t.Fatalf("mkdir = (%d, %q, %q), want usage and invalid request", code, stdout, stderr)
			}
		})
	}
}

func TestMkdirReportsFileObstructionAndPermissionFailure(t *testing.T) {
	dir := t.TempDir()
	obstructing := filepath.Join(dir, "file")
	if err := os.WriteFile(obstructing, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runFSForTest(t, "mkdir", filepath.Join(obstructing, "child"))
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "mkdir failed\n" {
		t.Errorf("stderr = %q, want sanitized failure", stderr)
	}

	if os.Geteuid() == 0 {
		return
	}
	readOnly := filepath.Join(t.TempDir(), "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	code, _, stderr = runFSForTest(t, "mkdir", filepath.Join(readOnly, "child"))
	if code != exitFailure {
		t.Fatalf("permission exit = %d, want %d", code, exitFailure)
	}
	if stderr != "mkdir failed: permission denied\n" {
		t.Errorf("stderr = %q, want sanitized permission diagnostic", stderr)
	}
}

func TestChownAppliesOwnerAndRecurses(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	var calls []chownCall
	original := lchown
	lchown = func(path string, uid, gid int) error {
		calls = append(calls, chownCall{path: path, uid: uid, gid: gid})
		return nil
	}
	t.Cleanup(func() { lchown = original })

	code, _, stderr := runFSForTest(t, "chown", "123:456", root)
	if code != exitOK || stderr != "" {
		t.Fatalf("chown = (%d, %q), want success", code, stderr)
	}
	if len(calls) != 1 || calls[0].path != root || calls[0].uid != 123 || calls[0].gid != 456 {
		t.Fatalf("non-recursive chown calls = %+v, want only %s at 123:456", calls, root)
	}

	calls = nil
	code, _, stderr = runFSForTest(t, "chown", "--recursive", "123:456", root)
	if code != exitOK || stderr != "" {
		t.Fatalf("recursive chown = (%d, %q), want success", code, stderr)
	}
	var paths []string
	for _, call := range calls {
		if call.uid != 123 || call.gid != 456 {
			t.Errorf("chown %s = %d:%d, want 123:456", call.path, call.uid, call.gid)
		}
		paths = append(paths, call.path)
	}
	slices.Sort(paths)
	want := []string{file, link, root, sub}
	slices.Sort(want)
	if !slices.Equal(paths, want) {
		t.Errorf("recursive chown paths = %v, want %v", paths, want)
	}
}

func TestChownAppliesCurrentOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	owner := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	code, _, stderr := runFSForTest(t, "chown", owner, path)
	if code != exitOK || stderr != "" {
		t.Fatalf("chown %s = (%d, %q), want success", owner, code, stderr)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("file ownership is unavailable on this platform")
	}
	if int(stat.Uid) != os.Getuid() || int(stat.Gid) != os.Getgid() {
		t.Errorf("owner = %d:%d, want %d:%d", stat.Uid, stat.Gid, os.Getuid(), os.Getgid())
	}
}

func TestChownRejectsMalformedRequestsAndSanitizesFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"no arguments":   nil,
		"owner only":     {"1:1"},
		"missing colon":  {"1", path},
		"missing user":   {":1", path},
		"missing group":  {"1:", path},
		"extra colon":    {"1:1:1", path},
		"empty path":     {"1:1", ""},
		"recursive only": {"--recursive"},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runFSForTest(t, "chown", args...)
			if code != exitUsage || stdout != "" || stderr != "invalid request\n" {
				t.Fatalf("chown = (%d, %q, %q), want usage and invalid request", code, stdout, stderr)
			}
		})
	}

	var calls []string
	original := lchown
	lchown = func(path string, _, _ int) error {
		calls = append(calls, path)
		return os.ErrPermission
	}
	t.Cleanup(func() { lchown = original })

	second := filepath.Join(t.TempDir(), "second")
	code, _, stderr := runFSForTest(t, "chown", "1:1", path, second)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "chown failed: permission denied\n" {
		t.Errorf("stderr = %q, want sanitized permission diagnostic", stderr)
	}
	if !slices.Equal(calls, []string{path, second}) {
		t.Errorf("failed chown attempted %v, want every path", calls)
	}
}

type chownCall struct {
	path string
	uid  int
	gid  int
}

func TestSymlinkReplacesExistingTargets(t *testing.T) {
	dir := t.TempDir()
	firstTarget := filepath.Join(dir, "first-target")
	secondTarget := filepath.Join(dir, "second-target")
	for _, path := range []string{firstTarget, secondTarget} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")

	code, _, stderr := runFSForTest(t, "ln", firstTarget, link)
	if code != exitOK || stderr != "" {
		t.Fatalf("ln new link = (%d, %q), want success", code, stderr)
	}
	if got, err := os.Readlink(link); err != nil || got != firstTarget {
		t.Fatalf("link = %q (err %v), want %q", got, err, firstTarget)
	}

	code, _, stderr = runFSForTest(t, "ln", secondTarget, link)
	if code != exitOK || stderr != "" {
		t.Fatalf("ln replace link = (%d, %q), want success", code, stderr)
	}
	if got, err := os.Readlink(link); err != nil || got != secondTarget {
		t.Fatalf("replaced link = %q (err %v), want %q", got, err, secondTarget)
	}

	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runFSForTest(t, "ln", firstTarget, regular)
	if code != exitOK || stderr != "" {
		t.Fatalf("ln replace file = (%d, %q), want success", code, stderr)
	}
	if got, err := os.Readlink(regular); err != nil || got != firstTarget {
		t.Fatalf("replaced file link = %q (err %v), want %q", got, err, firstTarget)
	}
}

func TestSymlinkRefusesADirectoryAndSanitizesFailures(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(dir, "directory")
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runFSForTest(t, "ln", target, directory)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "ln failed: is a directory\n" {
		t.Errorf("stderr = %q, want directory diagnostic", stderr)
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() {
		t.Fatalf("directory was removed or replaced: %v, %v", info, err)
	}

	code, _, stderr = runFSForTest(t, "ln", target, filepath.Join(dir, "missing", "link"))
	if code != exitFailure {
		t.Fatalf("missing parent exit = %d, want %d", code, exitFailure)
	}
	if stderr != "ln failed: not found\n" {
		t.Errorf("stderr = %q, want sanitized not-found diagnostic", stderr)
	}
	if strings.Contains(stderr, "missing") {
		t.Errorf("stderr %q leaked the path", stderr)
	}
}

func TestSymlinkRejectsMalformedRequests(t *testing.T) {
	for name, args := range map[string][]string{
		"no arguments": nil,
		"one argument": {"target"},
		"three args":   {"target", "link", "extra"},
		"empty target": {"", "link"},
		"empty link":   {"target", ""},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runFSForTest(t, "ln", args...)
			if code != exitUsage || stdout != "" || stderr != "invalid request\n" {
				t.Fatalf("ln = (%d, %q, %q), want usage and invalid request", code, stdout, stderr)
			}
		})
	}
}

func TestChownResolvesNumericAndNamedOwners(t *testing.T) {
	numeric, ok := parseOwner("123:456")
	if !ok {
		t.Fatal("parseOwner(123:456) = invalid, want valid")
	}
	uid, gid, err := resolveOwner(numeric)
	if err != nil || uid != 123 || gid != 456 {
		t.Fatalf("resolveOwner(123:456) = %d:%d, %v; want 123:456", uid, gid, err)
	}

	originalUser, originalGroup := lookupUser, lookupGroup
	lookupUser = func(name string) (*user.User, error) {
		if name != "alice" {
			return nil, user.UnknownUserError(name)
		}
		return &user.User{Uid: "1001"}, nil
	}
	lookupGroup = func(name string) (*user.Group, error) {
		if name != "staff" {
			return nil, user.UnknownGroupError(name)
		}
		return &user.Group{Gid: "2002"}, nil
	}
	t.Cleanup(func() { lookupUser, lookupGroup = originalUser, originalGroup })

	named, ok := parseOwner("alice:staff")
	if !ok {
		t.Fatal("parseOwner(alice:staff) = invalid, want valid")
	}
	uid, gid, err = resolveOwner(named)
	if err != nil || uid != 1001 || gid != 2002 {
		t.Fatalf("resolveOwner(alice:staff) = %d:%d, %v; want 1001:2002", uid, gid, err)
	}

	code, _, stderr := runFSForTest(t, "chown", "nobody:nogroup", filepath.Join(t.TempDir(), "file"))
	if code != exitFailure {
		t.Fatalf("unknown owner exit = %d, want %d", code, exitFailure)
	}
	if stderr != "chown failed\n" {
		t.Errorf("unknown owner stderr = %q, want sanitized failure", stderr)
	}
}
