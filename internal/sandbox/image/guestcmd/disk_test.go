package main

import (
	"bytes"
	"errors"
	"strings"
	"syscall"
	"testing"
)

func runDiskForTest(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"disk"}, args...), strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func stubStatfs(t *testing.T, reply func(path string) (syscall.Statfs_t, error)) {
	t.Helper()
	previous := statfs
	statfs = func(path string, buf *syscall.Statfs_t) error {
		stats, err := reply(path)
		if err == nil {
			*buf = stats
		}
		return err
	}
	t.Cleanup(func() { statfs = previous })
}

func TestDiskPrintsSizeUsedAvailAndPathForRequestedPaths(t *testing.T) {
	stubStatfs(t, func(path string) (syscall.Statfs_t, error) {
		switch path {
		case "/":
			return syscall.Statfs_t{Bsize: 4096, Blocks: 1000, Bfree: 400, Bavail: 300}, nil
		case "/workspace":
			return syscall.Statfs_t{Bsize: 1024, Blocks: 131072, Bfree: 28672, Bavail: 28672}, nil
		default:
			t.Fatalf("unexpected path %q", path)
			return syscall.Statfs_t{}, nil
		}
	})

	code, stdout, stderr := runDiskForTest(t, "/", "/workspace")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	want := "4000 2400 1200 /\n" +
		"131072 102400 28672 /workspace\n"
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestDiskStatfsFailureExitsFailureAndWritesNoLine(t *testing.T) {
	stubStatfs(t, func(path string) (syscall.Statfs_t, error) {
		return syscall.Statfs_t{}, errors.New("no such file or directory")
	})

	code, stdout, stderr := runDiskForTest(t, "/missing")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "statfs") || !strings.Contains(stderr, "/missing") {
		t.Fatalf("stderr = %q, want a statfs diagnostic naming the path", stderr)
	}
}

func TestDiskRequiresAtLeastOnePath(t *testing.T) {
	code, stdout, stderr := runDiskForTest(t)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "invalid request") {
		t.Fatalf("stderr = %q, want invalid request", stderr)
	}
}

func TestDiskRejectsUnknownFlag(t *testing.T) {
	code, stdout, stderr := runDiskForTest(t, "--nope", "/")
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "invalid request") {
		t.Fatalf("stderr = %q, want invalid request", stderr)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write boom") }

func TestDiskHelpPrintsUsageWithoutReportingAnInvalidRequest(t *testing.T) {
	code, stdout, stderr := runDiskForTest(t, "--help")
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "Usage of disk") {
		t.Fatalf("stderr = %q, want flag usage on the given stderr writer", stderr)
	}
	if strings.Contains(stderr, "invalid request") {
		t.Fatalf("stderr = %q, help must not report an invalid request", stderr)
	}
}

func TestDiskReportsAStdoutWriteFailure(t *testing.T) {
	stubStatfs(t, func(string) (syscall.Statfs_t, error) {
		return syscall.Statfs_t{Bsize: 4096, Blocks: 1000, Bfree: 400, Bavail: 300}, nil
	})
	var stderr bytes.Buffer
	code := run([]string{"disk", "/"}, strings.NewReader(""), failWriter{}, &stderr)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if stderr.String() != "write failed\n" {
		t.Fatalf("stderr = %q, want the write-failed diagnostic", stderr.String())
	}
}
