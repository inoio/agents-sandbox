package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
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
	if !slices.Equal(args, []string{"0755", "/path"}) {
		t.Errorf("parseFSFlags args = %v, want [0755 /path]", args)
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
		{raw: strconv.Itoa(math.MaxInt), want: math.MaxInt, wantOK: true},
		{raw: strconv.FormatUint(uint64(math.MaxInt)+1, 10), want: 0, wantOK: false},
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
			name:   "zero id",
			lookup: func(string) (*user.User, error) { return &user.User{Uid: "0"}, nil },
			wantID: 0,
		},
		{
			name:   "valid id",
			lookup: func(string) (*user.User, error) { return &user.User{Uid: "1001"}, nil },
			wantID: 1001,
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
			name:   "zero id",
			lookup: func(string) (*user.Group, error) { return &user.Group{Gid: "0"}, nil },
			wantID: 0,
		},
		{
			name:   "valid id",
			lookup: func(string) (*user.Group, error) { return &user.Group{Gid: "2002"}, nil },
			wantID: 2002,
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

func TestChownTreeErrorPaths(t *testing.T) {
	originalLchown, originalLstat := lchown, lstatPath
	t.Cleanup(func() { lchown, lstatPath = originalLchown, originalLstat })

	t.Run("lstat error", func(t *testing.T) {
		sentinel := errors.New("lstat boom")
		lstatPath = func(string) (os.FileInfo, error) { return nil, sentinel }
		if err := chownTree(1, 2, true, "/any"); !errors.Is(err, sentinel) {
			t.Fatalf("chownTree = %v, want lstat error", err)
		}
	})

	t.Run("root lchown error", func(t *testing.T) {
		lstatPath = originalLstat
		sentinel := errors.New("chown boom")
		dir := t.TempDir()
		lchown = func(string, int, int) error { return sentinel }
		if err := chownTree(1, 2, true, dir); !errors.Is(err, sentinel) {
			t.Fatalf("chownTree = %v, want root lchown error", err)
		}
	})

	t.Run("non-recursive lchown error", func(t *testing.T) {
		sentinel := errors.New("chown boom")
		lchown = func(string, int, int) error { return sentinel }
		if err := chownTree(1, 2, false, "/any"); !errors.Is(err, sentinel) {
			t.Fatalf("chownTree = %v, want non-recursive lchown error", err)
		}
	})

	t.Run("read dir error", func(t *testing.T) {
		lstatPath = originalLstat
		dir := t.TempDir()
		lchown = func(path string, _, _ int) error { return os.Remove(path) }
		if err := chownTree(1, 2, true, dir); err == nil {
			t.Fatal("chownTree = nil, want the read-dir error after the directory disappears")
		}
	})

	t.Run("child errors keep the first and continue", func(t *testing.T) {
		lstatPath = originalLstat
		root := t.TempDir()
		for _, name := range []string{"a", "b"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		first := errors.New("first child boom")
		second := errors.New("second child boom")
		var chowned []string
		lchown = func(path string, _, _ int) error {
			chowned = append(chowned, filepath.Base(path))
			switch filepath.Base(path) {
			case "a":
				return first
			case "b":
				return second
			default:
				return nil
			}
		}
		err := chownTree(1, 2, true, root)
		if !errors.Is(err, first) || errors.Is(err, second) {
			t.Fatalf("chownTree = %v, want the first child error only", err)
		}
		if len(chowned) != 3 {
			t.Errorf("chowned = %v, want the root and both children attempted", chowned)
		}
	})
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
	original := lchown
	lchown = func(path string, _, _ int) error {
		if filepath.Base(path) == "first" {
			return os.ErrPermission
		}
		return os.ErrNotExist
	}
	t.Cleanup(func() { lchown = original })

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
