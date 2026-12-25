package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runOpenForTest(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runOpen("xdg-open", args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func stubOpenIdentifier(t *testing.T, identifier string) {
	t.Helper()
	previous := newOpenIdentifier
	newOpenIdentifier = func() string { return identifier }
	t.Cleanup(func() { newOpenIdentifier = previous })
}

func TestOpenExitConstantsMatchXDGOpenContract(t *testing.T) {
	if openExitOK != 0 ||
		openExitUsage != 1 ||
		openExitNoLauncher != 3 ||
		openExitRefused != 4 {
		t.Fatalf(
			"open exit constants (%d,%d,%d,%d) do not match xdg-open contract (0,1,3,4)",
			openExitOK,
			openExitUsage,
			openExitNoLauncher,
			openExitRefused,
		)
	}
}

func TestOpenVersionHelpAndUsage(t *testing.T) {
	code, stdout, stderr := runOpenForTest(t, "--version")
	if code != openExitOK || stdout != "xdg-open (agents-sandbox host opener shim)\n" || stderr != "" {
		t.Fatalf("--version: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	for _, flag := range []string{"--help", "--manual"} {
		code, stdout, stderr = runOpenForTest(t, flag)
		if code != openExitUsage || stdout != "" ||
			stderr != "usage: xdg-open URL (opens URL on the host through agents-sandbox)\n" {
			t.Fatalf("%s: code %d, stdout %q, stderr %q", flag, code, stdout, stderr)
		}
	}

	for _, args := range [][]string{nil, {"a", "b"}} {
		code, stdout, stderr = runOpenForTest(t, args...)
		if code != openExitUsage || stdout != "" || stderr != "usage: xdg-open URL\n" {
			t.Fatalf("args %q: code %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}

	oversized := strings.Repeat("a", hostOpenerMaxTargetBytes+1)
	code, stdout, stderr = runOpenForTest(t, oversized)
	wantOversized := "xdg-open: target longer than 8192 bytes\n"
	if code != openExitUsage || stdout != "" || stderr != wantOversized {
		t.Fatalf("oversized: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	spool := filepath.Join(t.TempDir(), "open")
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "0")
	atLimit := strings.Repeat("a", hostOpenerMaxTargetBytes)
	code, stdout, stderr = runOpenForTest(t, atLimit)
	if code != openExitNoLauncher || stdout != "" || !strings.Contains(stderr, "no answer from the host") {
		t.Fatalf("at limit: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestOpenCannotCreateSpool(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(blocker, "open")
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	want := "xdg-open: cannot create " + spool + "; open this yourself: https://example.com\n"
	if code != openExitNoLauncher || stdout != "" || stderr != want {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestOpenResolvesSymlinkedSpoolDirectory(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "base")
	if err := os.MkdirAll(filepath.Join(base, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(base, "subdir"), link); err != nil {
		t.Fatal(err)
	}
	spool := link + "/../open"
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "1")
	stubOpenIdentifier(t, "symlink1")

	previousSleep := openSleep
	openSleep = func(time.Duration) {
		resolvedSpool := filepath.Join(base, "open")
		if _, err := os.Stat(filepath.Join(resolvedSpool, "symlink1.request")); err != nil {
			t.Fatalf("request not written to resolved spool: %v", err)
		}
		if err := os.WriteFile(filepath.Join(resolvedSpool, "symlink1.response"), []byte("ok\n"), 0o600); err != nil {
			t.Fatalf("write response: %v", err)
		}
	}
	t.Cleanup(func() { openSleep = previousSleep })

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	if code != openExitOK || stdout != "" || stderr != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestOpenFailsWhenSpoolCannotBeResolved(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "open")
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	previousEval := openEvalSymlinks
	openEvalSymlinks = func(string) (string, error) { return "", errors.New("resolve failed") }
	t.Cleanup(func() { openEvalSymlinks = previousEval })

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	want := "xdg-open: cannot create " + spool + "; open this yourself: https://example.com\n"
	if code != openExitNoLauncher || stdout != "" || stderr != want {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestOpenMapsHostVerdicts(t *testing.T) {
	const target = "https://example.com/?a=1&b=2"
	tests := []struct {
		name       string
		response   string
		wantCode   int
		wantStderr string
	}{
		{
			name:       "ok",
			response:   "ok\n",
			wantCode:   openExitOK,
			wantStderr: "",
		},
		{
			name:       "refused with reason",
			response:   "refused\tscheme not allowed\n",
			wantCode:   openExitRefused,
			wantStderr: "xdg-open: not opened on the host: scheme not allowed; open this yourself: " + target + "\n",
		},
		{
			name:       "refused without separator",
			response:   "refused\n",
			wantCode:   openExitRefused,
			wantStderr: "xdg-open: not opened on the host: refused; open this yourself: " + target + "\n",
		},
		{
			name:       "refused with empty reason",
			response:   "refused\t\n",
			wantCode:   openExitRefused,
			wantStderr: "xdg-open: not opened on the host: ; open this yourself: " + target + "\n",
		},
		{
			name:       "unexpected verdict",
			response:   "maybe\n",
			wantCode:   openExitRefused,
			wantStderr: "xdg-open: unexpected answer from the host; open this yourself: " + target + "\n",
		},
		{
			name:       "unterminated verdict",
			response:   "ok",
			wantCode:   openExitRefused,
			wantStderr: "xdg-open: unexpected answer from the host; open this yourself: " + target + "\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spool := filepath.Join(t.TempDir(), "open")
			if err := os.MkdirAll(spool, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
			t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "1")
			stubOpenIdentifier(t, "request1")
			responsePath := filepath.Join(spool, "request1.response")
			if err := os.WriteFile(responsePath, []byte(tc.response), 0o600); err != nil {
				t.Fatal(err)
			}

			code, stdout, stderr := runOpenForTest(t, target)
			if code != tc.wantCode || stdout != "" || stderr != tc.wantStderr {
				t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if _, err := os.Stat(responsePath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("response file was not removed: %v", err)
			}
			request, err := os.ReadFile(filepath.Join(spool, "request1.request"))
			if err != nil {
				t.Fatalf("read request: %v", err)
			}
			if string(request) != target+"\n" {
				t.Errorf("request = %q, want %q", request, target+"\n")
			}
			if _, err := os.Stat(filepath.Join(spool, ".request1.tmp")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("temp file was not renamed away: %v", err)
			}
		})
	}
}

func TestOpenTimesOutAndRemovesTheRequest(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "open")
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "0")
	stubOpenIdentifier(t, "timeout1")

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	want := "xdg-open: no answer from the host (opening links needs an attached agents-sandbox launcher with open-links enabled); open this yourself: https://example.com\n"
	if code != openExitNoLauncher || stdout != "" || stderr != want {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	entries, err := os.ReadDir(spool)
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("spool has leftover entries: %v", entries)
	}
}

func TestOpenPollsUntilTheResponseArrives(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "open")
	if err := os.MkdirAll(spool, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "2")
	stubOpenIdentifier(t, "poll1")

	var sleeps []time.Duration
	previousSleep := openSleep
	openSleep = func(duration time.Duration) {
		sleeps = append(sleeps, duration)
		if err := os.WriteFile(filepath.Join(spool, "poll1.response"), []byte("ok\n"), 0o600); err != nil {
			t.Fatalf("write response during poll: %v", err)
		}
	}
	t.Cleanup(func() { openSleep = previousSleep })

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	if code != openExitOK || stdout != "" || stderr != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if len(sleeps) != 1 || sleeps[0] != 100*time.Millisecond {
		t.Fatalf("sleeps = %v, want one 100ms poll wait", sleeps)
	}
}

func TestOpenReadsResponsePublishedDuringFinalPollSleep(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "open")
	if err := os.MkdirAll(spool, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "1")
	stubOpenIdentifier(t, "finalsleep1")

	previousSleep := openSleep
	openSleep = func(time.Duration) {
		if err := os.WriteFile(filepath.Join(spool, "finalsleep1.response"), []byte("ok\n"), 0o600); err != nil {
			t.Fatalf("write response: %v", err)
		}
	}
	t.Cleanup(func() { openSleep = previousSleep })

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	if code != openExitOK || stdout != "" || stderr != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(spool, "finalsleep1.response")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("response file was not removed: %v", err)
	}
}

func TestOpenIgnoresNonRegularResponseFile(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "open")
	responseDirectory := filepath.Join(spool, "dir1.response")
	if err := os.MkdirAll(responseDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "2")
	stubOpenIdentifier(t, "dir1")

	var sleeps int
	previousSleep := openSleep
	openSleep = func(time.Duration) { sleeps++ }
	t.Cleanup(func() { openSleep = previousSleep })

	code, _, stderr := runOpenForTest(t, "https://example.com")
	if code != openExitNoLauncher || !strings.Contains(stderr, "no answer from the host") {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	if sleeps != 2 {
		t.Errorf("sleeps = %d, want 2 polls", sleeps)
	}
}

func TestOpenResponseOpenerDoesNotBlockOnFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "response.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		file *os.File
		err  error
	}
	done := make(chan result, 1)
	go func() {
		file, err := openResponseFile(fifo)
		done <- result{file: file, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("open fifo: %v", got.err)
		}
		defer func() { _ = got.file.Close() }()
		info, err := got.file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().IsRegular() {
			t.Fatal("fifo stat reported a regular file")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("openResponseFile blocked on a FIFO without a writer")
	}
}

func TestOpenRejectsNonRegularResponseDescriptor(t *testing.T) {
	dir := t.TempDir()
	responsePath := filepath.Join(dir, "race1.response")
	if err := os.WriteFile(responsePath, []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "race.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	fifoFile, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	previousOpen := openResponseFile
	openResponseFile = func(string) (*os.File, error) { return fifoFile, nil }
	t.Cleanup(func() { openResponseFile = previousOpen })

	if _, found := readOpenResponse(responsePath); found {
		t.Fatal("non-regular response descriptor was accepted")
	}
}

func TestOpenRequestWriteFailuresExitWithoutDiagnostic(t *testing.T) {
	tests := []struct {
		name  string
		setup func(spool string)
	}{
		{
			name: "temporary file is a directory",
			setup: func(spool string) {
				if err := os.MkdirAll(filepath.Join(spool, ".fail1.tmp"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "request path is a directory",
			setup: func(spool string) {
				if err := os.MkdirAll(filepath.Join(spool, "fail1.request"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spool := filepath.Join(t.TempDir(), "open")
			if err := os.MkdirAll(spool, 0o755); err != nil {
				t.Fatal(err)
			}
			tc.setup(spool)
			t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
			t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "1")
			stubOpenIdentifier(t, "fail1")

			code, stdout, stderr := runOpenForTest(t, "https://example.com")
			if code != openExitNoLauncher || stdout != "" || stderr != "" {
				t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if _, err := os.Stat(filepath.Join(spool, ".fail1.tmp")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("temporary request file was left behind: %v", err)
			}
		})
	}
}

func TestOpenUnreadableResponseReportsUnexpectedAnswer(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "open")
	if err := os.MkdirAll(spool, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "1")
	stubOpenIdentifier(t, "unreadable1")
	responsePath := filepath.Join(spool, "unreadable1.response")
	if err := os.WriteFile(responsePath, []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	previousOpen := openResponseFile
	openResponseFile = func(string) (*os.File, error) { return nil, errors.New("open failed") }
	t.Cleanup(func() { openResponseFile = previousOpen })

	const target = "https://example.com"
	code, stdout, stderr := runOpenForTest(t, target)
	want := "xdg-open: unexpected answer from the host; open this yourself: " + target + "\n"
	if code != openExitRefused || stdout != "" || stderr != want {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(responsePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("response file was not removed: %v", err)
	}
}

func TestOpenCreatesSpoolAndRequestWithContractModes(t *testing.T) {
	previousUmask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	spool := filepath.Join(t.TempDir(), "open")
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", spool)
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "2")
	stubOpenIdentifier(t, "modes1")

	var spoolMode, requestMode os.FileMode
	previousSleep := openSleep
	openSleep = func(time.Duration) {
		spoolInfo, err := os.Stat(spool)
		if err != nil {
			t.Fatalf("stat spool: %v", err)
		}
		spoolMode = spoolInfo.Mode().Perm()
		requestInfo, err := os.Stat(filepath.Join(spool, "modes1.request"))
		if err != nil {
			t.Fatalf("stat request: %v", err)
		}
		requestMode = requestInfo.Mode().Perm()
		if err := os.WriteFile(filepath.Join(spool, "modes1.response"), []byte("ok\n"), 0o600); err != nil {
			t.Fatalf("write response: %v", err)
		}
	}
	t.Cleanup(func() { openSleep = previousSleep })

	code, stdout, stderr := runOpenForTest(t, "https://example.com")
	if code != openExitOK || stdout != "" || stderr != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if spoolMode != 0o755 {
		t.Errorf("spool mode = %o, want 755", spoolMode)
	}
	if requestMode != 0o644 {
		t.Errorf("request mode = %o, want 644", requestMode)
	}
}

func TestOpenEnvironmentDefaults(t *testing.T) {
	if hostOpenerSpoolPath != "/home/dev/.local/state/agents-sandbox/open" {
		t.Fatalf("default spool path = %q", hostOpenerSpoolPath)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", "")
	if got := openSpoolPath(); got != hostOpenerSpoolPath {
		t.Errorf("empty spool env = %q, want %q", got, hostOpenerSpoolPath)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_SPOOL", "/tmp/custom-open")
	if got := openSpoolPath(); got != "/tmp/custom-open" {
		t.Errorf("spool env = %q, want /tmp/custom-open", got)
	}

	if hostOpenerTimeoutTenths != 80 {
		t.Fatalf("default timeout = %d, want 80", hostOpenerTimeoutTenths)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "")
	if got := openTimeoutTenths(); got != 80 {
		t.Errorf("empty timeout env = %d, want 80", got)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "12")
	if got := openTimeoutTenths(); got != 12 {
		t.Errorf("timeout env = %d, want 12", got)
	}
	for _, raw := range []string{" 12", "12 ", "\t12\n"} {
		t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", raw)
		if got := openTimeoutTenths(); got != 12 {
			t.Errorf("whitespace timeout env %q = %d, want 12", raw, got)
		}
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "   ")
	if got := openTimeoutTenths(); got != 0 {
		t.Errorf("whitespace-only timeout env = %d, want 0", got)
	}
	for _, raw := range []string{"\u00a012", "12\u00a0"} {
		t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", raw)
		if got := openTimeoutTenths(); got != 0 {
			t.Errorf("non-ASCII whitespace timeout env %q = %d, want 0", raw, got)
		}
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "not-a-number")
	if got := openTimeoutTenths(); got != 0 {
		t.Errorf("invalid timeout env = %d, want 0", got)
	}
	t.Setenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS", "999999999999999999999999")
	if got := openTimeoutTenths(); got != 0 {
		t.Errorf("overflow timeout env = %d, want 0", got)
	}
}

func TestOpenIdentifierIsRandomHex(t *testing.T) {
	first := randomOpenIdentifier()
	second := randomOpenIdentifier()
	if len(first) != 24 {
		t.Errorf("identifier length = %d, want 24 hex characters", len(first))
	}
	for _, char := range first {
		if !strings.ContainsRune("0123456789abcdef", char) {
			t.Errorf("identifier %q has non-hex character %q", first, char)
		}
	}
	if first == second {
		t.Errorf("two random identifiers matched: %q", first)
	}
}
