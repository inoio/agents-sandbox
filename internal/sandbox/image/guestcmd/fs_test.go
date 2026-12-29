package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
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

const specialModeBits = os.ModeSetuid | os.ModeSetgid | os.ModeSticky

func TestChmodGoWClearsGroupOtherWriteAndPreservesRestrictiveModes(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name        string
		path        string
		isDir       bool
		set         os.FileMode
		want        os.FileMode
		wantSpecial os.FileMode
	}{
		{name: "restrictive", path: filepath.Join(dir, "restrictive"), set: 0o700, want: 0o700},
		{name: "group traversal", path: filepath.Join(dir, "group-traversal"), set: 0o750, want: 0o750},
		{name: "group write", path: filepath.Join(dir, "group-write"), set: 0o770, want: 0o750},
		{name: "world writable", path: filepath.Join(dir, "world-writable"), set: 0o777, want: 0o755},
		{name: "file write bits", path: filepath.Join(dir, "file"), set: 0o666, want: 0o644},
		{
			name: "setgid directory", path: filepath.Join(dir, "setgid"), isDir: true,
			set: 0o775 | os.ModeSetgid, want: 0o755, wantSpecial: os.ModeSetgid,
		},
		{
			name: "sticky directory", path: filepath.Join(dir, "sticky"), isDir: true,
			set: 0o777 | os.ModeSticky, want: 0o755, wantSpecial: os.ModeSticky,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.isDir {
				if err := os.Mkdir(tc.path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(tc.path, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(tc.path, tc.set); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runFSForTest(t, "chmod", "go-w", tc.path)
			if code != exitOK || stdout != "" || stderr != "" {
				t.Fatalf("chmod go-w = (%d, %q, %q), want success with no output", code, stdout, stderr)
			}
			info, err := os.Stat(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != tc.want {
				t.Errorf("mode = %04o, want %04o", got, tc.want)
			}
			if got := info.Mode() & specialModeBits; got != tc.wantSpecial {
				t.Errorf("special bits = %v, want %v", got, tc.wantSpecial)
			}
		})
	}
}

func TestChmodAddsAllExecutePreservingOtherBits(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name        string
		path        string
		isDir       bool
		set         os.FileMode
		want        os.FileMode
		wantSpecial os.FileMode
	}{
		{name: "restrictive directory", path: filepath.Join(dir, "restrictive"), isDir: true, set: 0o700, want: 0o711},
		{name: "group traversal directory", path: filepath.Join(dir, "group"), isDir: true, set: 0o750, want: 0o751},
		{name: "file", path: filepath.Join(dir, "file"), set: 0o644, want: 0o755},
		{
			name: "special directory", path: filepath.Join(dir, "special"), isDir: true,
			set: 0o700 | os.ModeSetgid | os.ModeSticky, want: 0o711,
			wantSpecial: os.ModeSetgid | os.ModeSticky,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.isDir {
				if err := os.Mkdir(tc.path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(tc.path, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(tc.path, tc.set); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runFSForTest(t, "chmod", "a+x", tc.path)
			if code != exitOK || stdout != "" || stderr != "" {
				t.Fatalf("chmod a+x = (%d, %q, %q), want success with no output", code, stdout, stderr)
			}
			info, err := os.Stat(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != tc.want {
				t.Errorf("mode = %04o, want %04o", got, tc.want)
			}
			if got := info.Mode() & specialModeBits; got != tc.wantSpecial {
				t.Errorf("special bits = %v, want %v", got, tc.wantSpecial)
			}
		})
	}
}

func TestChmodAddsAllExecuteContinuesAfterFailureAndSanitizesDiagnostic(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(existing, 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "secret-missing-name")

	code, _, stderr := runFSForTest(t, "chmod", "a+x", missing, existing)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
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
	if got := info.Mode().Perm(); got != 0o711 {
		t.Errorf("existing mode = %04o, want 0711 despite the earlier failure", got)
	}
}

func TestChmodGoWContinuesAfterFailureAndSanitizesDiagnostic(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(existing, 0o666); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "secret-missing-name")

	code, _, stderr := runFSForTest(t, "chmod", "go-w", missing, existing)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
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
	if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("existing mode = %04o, want 0644 despite the earlier failure", got)
	}
}

func TestChmodRejectsMalformedRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	initialMode := initial.Mode().Perm()
	for name, args := range map[string][]string{
		"no arguments":     nil,
		"mode only":        {"0755"},
		"non-octal mode":   {"0899", path},
		"out of range":     {"1000", path},
		"empty path":       {"0755", ""},
		"negative mode":    {"-0755", path},
		"unknown symbolic": {"u+w", path},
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
	if got := info.Mode().Perm(); got != initialMode {
		t.Errorf("mode after rejected requests = %04o, want unchanged %04o", got, initialMode)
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
			if !strings.Contains(stderr, "flag provided but not defined") {
				t.Errorf("stderr = %q, want the flag parse error on stderr", stderr)
			}
			if got := strings.Count(stderr, "invalid request"); got != 1 {
				t.Errorf("stderr = %q, want exactly one invalid request, got %d", stderr, got)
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

func TestChownNonRecursiveCallsChown(t *testing.T) {
	root := t.TempDir()
	original := chownPath
	t.Cleanup(func() { chownPath = original })
	var calls []chownCall
	chownPath = func(path string, uid, gid int) error {
		calls = append(calls, chownCall{path: path, uid: uid, gid: gid})
		return nil
	}

	code, _, stderr := runFSForTest(t, "chown", "123:456", root)
	if code != exitOK || stderr != "" {
		t.Fatalf("chown = (%d, %q), want success", code, stderr)
	}
	if len(calls) != 1 || calls[0].path != root || calls[0].uid != 123 || calls[0].gid != 456 {
		t.Fatalf("non-recursive chown calls = %+v, want only %s at 123:456", calls, root)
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
	original := chownPath
	chownPath = func(path string, _, _ int) error {
		calls = append(calls, path)
		return os.ErrPermission
	}
	t.Cleanup(func() { chownPath = original })

	second := filepath.Join(t.TempDir(), "second")
	code, _, stderr := runFSForTest(t, "chown", "1:1", path, second)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "chown failed: permission denied\n" {
		t.Errorf("stderr = %q, want sanitized permission diagnostic", stderr)
	}
	if diff := cmp.Diff([]string{path, second}, calls, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("failed chown attempted %v, want every path (-want +got):\n%s", calls, diff)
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

func TestRunFSRequiresAKnownVerb(t *testing.T) {
	const usage = "usage: agents-sandbox-guest <verb> [flags] [arguments...]\n"
	for name, args := range map[string][]string{
		"no verb":      nil,
		"unknown verb": {"bogus"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := runFS(args, &stderr)
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d", code, exitUsage)
			}
			if stderr.String() != usage {
				t.Errorf("stderr = %q, want %q", stderr.String(), usage)
			}
		})
	}
}

func TestParseFSFlagsReturnsTheArgumentsAndZeroCodeOnSuccess(t *testing.T) {
	var stderr bytes.Buffer
	flags := newFSFlagSet("chmod", "<octal-mode> <path>...", &stderr)
	args, code, ok := parseFSFlags(flags, []string{"0755", "/path"}, &stderr)
	if !ok {
		t.Fatal("parseFSFlags ok = false, want true")
	}
	if code != 0 {
		t.Errorf("parseFSFlags code = %d, want 0 on success", code)
	}
	if diff := cmp.Diff([]string{"0755", "/path"}, args, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("parseFSFlags args = %v, want [0755 /path] (-want +got):\n%s", args, diff)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on success", stderr.String())
	}
}

func TestParseFSModeAcceptsOnlyThreeOctalDigits(t *testing.T) {
	for _, tc := range []struct {
		raw       string
		wantMode  os.FileMode
		wantValid bool
	}{
		{raw: "0750", wantMode: 0o750, wantValid: true},
		{raw: "0777", wantMode: 0o777, wantValid: true},
		{raw: "0", wantMode: 0, wantValid: true},
		{raw: "0000755", wantMode: 0o755, wantValid: true},
		{raw: "", wantValid: false},
		{raw: "0899", wantValid: false},
		{raw: "0788", wantValid: false},
		{raw: "1000", wantValid: false},
		{raw: "-1", wantValid: false},
		{raw: "777777777777777777777777", wantValid: false},
	} {
		mode, valid := parseFSMode(tc.raw)
		if valid != tc.wantValid || mode != tc.wantMode {
			t.Errorf("parseFSMode(%q) = (%04o, %v), want (%04o, %v)", tc.raw, mode, valid, tc.wantMode, tc.wantValid)
		}
	}
}

func TestParseOwnerRequiresUserAndGroup(t *testing.T) {
	for _, tc := range []struct {
		raw       string
		want      ownerSpec
		wantValid bool
	}{
		{raw: "123:456", want: ownerSpec{user: "123", group: "456"}, wantValid: true},
		{raw: "alice:staff", want: ownerSpec{user: "alice", group: "staff"}, wantValid: true},
		{raw: "", wantValid: false},
		{raw: "1", wantValid: false},
		{raw: ":1", wantValid: false},
		{raw: "1:", wantValid: false},
		{raw: "1:1:1", wantValid: false},
	} {
		got, valid := parseOwner(tc.raw)
		if valid != tc.wantValid || got != tc.want {
			t.Errorf("parseOwner(%q) = (%+v, %v), want (%+v, %v)", tc.raw, got, valid, tc.want, tc.wantValid)
		}
	}
}

func TestIsUnsignedDecimalRejectsEmptyAndNonDigits(t *testing.T) {
	for _, raw := range []string{"", "12a", "-1", "+1", " 1"} {
		if isUnsignedDecimal(raw) {
			t.Errorf("isUnsignedDecimal(%q) = true, want false", raw)
		}
	}
	if !isUnsignedDecimal("4294967295") {
		t.Error("isUnsignedDecimal rejects a decimal digit string")
	}
}

func TestParseNumericIDAcceptsOnlyUnsignedDecimal(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		want   int
		wantOK bool
	}{
		{raw: "", want: 0, wantOK: false},
		{raw: "0", want: 0, wantOK: true},
		{raw: "123", want: 123, wantOK: true},
		{raw: "-1", want: 0, wantOK: false},
		{raw: "+1", want: 0, wantOK: false},
		{raw: "12a", want: 0, wantOK: false},
		{raw: strconv.Itoa(maxLinuxID), want: maxLinuxID, wantOK: true},
		{raw: strconv.Itoa(maxLinuxID + 1), want: 0, wantOK: false},
		{raw: "4294967296", want: 0, wantOK: false},
		{raw: "999999999999999999999999", want: 0, wantOK: false},
	} {
		id, ok := parseNumericID(tc.raw)
		if ok != tc.wantOK || id != tc.want {
			t.Errorf("parseNumericID(%q) = (%d, %v), want (%d, %v)", tc.raw, id, ok, tc.want, tc.wantOK)
		}
	}
}

func TestResolveIdentifiersAndPropagateLookupErrors(t *testing.T) {
	originalUser, originalGroup := lookupUser, lookupGroup
	t.Cleanup(func() { lookupUser, lookupGroup = originalUser, originalGroup })

	for _, tc := range []struct {
		name    string
		lookup  func(string) (*user.User, error)
		wantID  int
		wantErr string
	}{
		{
			name:    "lookup error",
			lookup:  func(string) (*user.User, error) { return nil, errors.New("lookup boom") },
			wantID:  0,
			wantErr: "lookup boom",
		},
		{
			name:    "non-numeric id",
			lookup:  func(string) (*user.User, error) { return &user.User{Uid: "not-a-number"}, nil },
			wantID:  0,
			wantErr: "invalid user id",
		},
		{
			name:    "negative id",
			lookup:  func(string) (*user.User, error) { return &user.User{Uid: "-1"}, nil },
			wantID:  0,
			wantErr: "invalid user id",
		},
		{
			name:    "above linux range",
			lookup:  func(string) (*user.User, error) { return &user.User{Uid: "4294967295"}, nil },
			wantID:  0,
			wantErr: "invalid user id",
		},
		{
			name:   "zero id",
			lookup: func(string) (*user.User, error) { return &user.User{Uid: "0"}, nil },
			wantID: 0,
		},
		{
			name:   "valid id",
			lookup: func(string) (*user.User, error) { return &user.User{Uid: "1001"}, nil },
			wantID: 1001,
		},
		{
			name:   "max linux id",
			lookup: func(string) (*user.User, error) { return &user.User{Uid: "4294967294"}, nil },
			wantID: maxLinuxID,
		},
	} {
		t.Run("user "+tc.name, func(t *testing.T) {
			lookupUser = tc.lookup
			id, err := resolveUserID("whoever")
			if id != tc.wantID {
				t.Errorf("resolveUserID = %d, want %d", id, tc.wantID)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("resolveUserID error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("resolveUserID error = %v, want %q", err, tc.wantErr)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		lookup  func(string) (*user.Group, error)
		wantID  int
		wantErr string
	}{
		{
			name:    "lookup error",
			lookup:  func(string) (*user.Group, error) { return nil, errors.New("group lookup boom") },
			wantID:  0,
			wantErr: "group lookup boom",
		},
		{
			name:    "non-numeric id",
			lookup:  func(string) (*user.Group, error) { return &user.Group{Gid: "not-a-number"}, nil },
			wantID:  0,
			wantErr: "invalid group id",
		},
		{
			name:    "negative id",
			lookup:  func(string) (*user.Group, error) { return &user.Group{Gid: "-1"}, nil },
			wantID:  0,
			wantErr: "invalid group id",
		},
		{
			name:    "above linux range",
			lookup:  func(string) (*user.Group, error) { return &user.Group{Gid: "4294967295"}, nil },
			wantID:  0,
			wantErr: "invalid group id",
		},
		{
			name:   "zero id",
			lookup: func(string) (*user.Group, error) { return &user.Group{Gid: "0"}, nil },
			wantID: 0,
		},
		{
			name:   "valid id",
			lookup: func(string) (*user.Group, error) { return &user.Group{Gid: "2002"}, nil },
			wantID: 2002,
		},
		{
			name:   "max linux id",
			lookup: func(string) (*user.Group, error) { return &user.Group{Gid: "4294967294"}, nil },
			wantID: maxLinuxID,
		},
	} {
		t.Run("group "+tc.name, func(t *testing.T) {
			lookupGroup = tc.lookup
			id, err := resolveGroupID("whoever")
			if id != tc.wantID {
				t.Errorf("resolveGroupID = %d, want %d", id, tc.wantID)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("resolveGroupID error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("resolveGroupID error = %v, want %q", err, tc.wantErr)
			}
		})
	}

	t.Run("numeric id above linux range is rejected without lookup", func(t *testing.T) {
		lookupUser = func(string) (*user.User, error) {
			t.Fatal("lookupUser called for an out-of-range numeric id")
			return nil, errors.New("unreachable")
		}
		if id, err := resolveUserID(
			"4294967295",
		); err == nil || !strings.Contains(err.Error(), "invalid user id") ||
			id != 0 {
			t.Fatalf("resolveUserID(4294967295) = (%d, %v), want (0, invalid user id)", id, err)
		}
		lookupGroup = func(string) (*user.Group, error) {
			t.Fatal("lookupGroup called for an out-of-range numeric id")
			return nil, errors.New("unreachable")
		}
		if id, err := resolveGroupID(
			"4294967295",
		); err == nil || !strings.Contains(err.Error(), "invalid group id") ||
			id != 0 {
			t.Fatalf("resolveGroupID(4294967295) = (%d, %v), want (0, invalid group id)", id, err)
		}
	})

	t.Run("resolveOwner propagates user error", func(t *testing.T) {
		lookupUser = func(string) (*user.User, error) { return nil, errors.New("user boom") }
		lookupGroup = func(string) (*user.Group, error) { return &user.Group{Gid: "2"}, nil }
		uid, gid, err := resolveOwner(ownerSpec{user: "alice", group: "staff"})
		if uid != 0 || gid != 0 || err == nil || !strings.Contains(err.Error(), "user boom") {
			t.Fatalf("resolveOwner = (%d, %d, %v), want user error", uid, gid, err)
		}
	})

	t.Run("resolveOwner propagates group error", func(t *testing.T) {
		lookupUser = func(string) (*user.User, error) { return &user.User{Uid: "1"}, nil }
		lookupGroup = func(string) (*user.Group, error) { return nil, errors.New("group boom") }
		uid, gid, err := resolveOwner(ownerSpec{user: "alice", group: "staff"})
		if uid != 0 || gid != 0 || err == nil || !strings.Contains(err.Error(), "group boom") {
			t.Fatalf("resolveOwner = (%d, %d, %v), want group error", uid, gid, err)
		}
	})

	t.Run("resolveOwner resolves both", func(t *testing.T) {
		lookupUser = func(string) (*user.User, error) { return &user.User{Uid: "1001"}, nil }
		lookupGroup = func(string) (*user.Group, error) { return &user.Group{Gid: "2002"}, nil }
		uid, gid, err := resolveOwner(ownerSpec{user: "alice", group: "staff"})
		if uid != 1001 || gid != 2002 || err != nil {
			t.Fatalf("resolveOwner = (%d, %d, %v), want (1001, 2002, nil)", uid, gid, err)
		}
	})
}

func TestKeepFirstErrorKeepsTheFirstNonNilError(t *testing.T) {
	first := errors.New("first")
	second := errors.New("second")
	for name, tc := range map[string]struct {
		first, candidate, want error
	}{
		"both nil":         {want: nil},
		"candidate only":   {candidate: first, want: first},
		"first only":       {first: first, want: first},
		"first and second": {first: first, candidate: second, want: first},
	} {
		t.Run(name, func(t *testing.T) {
			got := keepFirstError(tc.first, tc.candidate)
			if !errors.Is(got, tc.want) {
				t.Errorf("keepFirstError = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestChownTreeNonRecursiveError(t *testing.T) {
	original := chownPath
	t.Cleanup(func() { chownPath = original })
	sentinel := errors.New("chown boom")
	chownPath = func(string, int, int) error { return sentinel }
	if err := chownTree(1, 2, false, "/any"); !errors.Is(err, sentinel) {
		t.Fatalf("chownTree = %v, want non-recursive chown error", err)
	}
}

func TestChmodPreservesTheFirstFailureDiagnostic(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	obstruction := filepath.Join(dir, "regular")
	if err := os.WriteFile(obstruction, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runFSForTest(t, "chmod", "0755", missing, filepath.Join(obstruction, "child"))
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "chmod failed: not found\n" {
		t.Errorf("stderr = %q, want the first path's not-found diagnostic", stderr)
	}
}

func TestChownPreservesTheFirstFailureDiagnostic(t *testing.T) {
	original := chownPath
	chownPath = func(path string, _, _ int) error {
		if filepath.Base(path) == "first" {
			return os.ErrPermission
		}
		return os.ErrNotExist
	}
	t.Cleanup(func() { chownPath = original })

	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	code, _, stderr := runFSForTest(t, "chown", "1:1", first, second)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "chown failed: permission denied\n" {
		t.Errorf("stderr = %q, want the first path's permission diagnostic", stderr)
	}
}

func TestMkdirPreservesTheFirstFailureDiagnostic(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	readOnly := filepath.Join(t.TempDir(), "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	obstruction := filepath.Join(t.TempDir(), "regular")
	if err := os.WriteFile(obstruction, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runFSForTest(t, "mkdir", filepath.Join(readOnly, "child"), filepath.Join(obstruction, "child"))
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr != "mkdir failed: permission denied\n" {
		t.Errorf("stderr = %q, want the first path's permission diagnostic", stderr)
	}
}

func TestReplaceSymlinkErrorBranches(t *testing.T) {
	originalLstat, originalRemove := lstatPath, removePath
	t.Cleanup(func() { lstatPath, removePath = originalLstat, originalRemove })

	t.Run("lstat non-not-exist error", func(t *testing.T) {
		sentinel := errors.New("lstat boom")
		lstatPath = func(string) (os.FileInfo, error) { return nil, sentinel }
		if err := replaceSymlink("/target", "/link"); !errors.Is(err, sentinel) {
			t.Fatalf("replaceSymlink = %v, want lstat error", err)
		}
	})

	t.Run("lstat parent not a directory", func(t *testing.T) {
		lstatPath, removePath = originalLstat, originalRemove
		parent := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(parent, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := replaceSymlink("/target", filepath.Join(parent, "link")); err == nil {
			t.Fatal("replaceSymlink = nil, want the lstat error for a non-directory parent")
		}
	})

	t.Run("remove existing target error", func(t *testing.T) {
		lstatPath, removePath = originalLstat, originalRemove
		sentinel := errors.New("remove boom")
		dir := t.TempDir()
		link := filepath.Join(dir, "link")
		if err := os.WriteFile(link, []byte("file"), 0o644); err != nil {
			t.Fatal(err)
		}
		removePath = func(string) error { return sentinel }
		if err := replaceSymlink("/target", link); !errors.Is(err, sentinel) {
			t.Fatalf("replaceSymlink = %v, want remove error", err)
		}
	})
}
