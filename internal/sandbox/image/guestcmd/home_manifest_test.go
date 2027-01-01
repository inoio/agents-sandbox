package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
)

func TestHomeManifestVerbPrintsEncodedManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte("name = \"test\"\n"), 0o640); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "data"), []byte("payload\n"), 0o600); err != nil {
		t.Fatalf("write sub data: %v", err)
	}
	if err := os.Symlink("config.toml", filepath.Join(root, "link")); err != nil {
		t.Fatalf("symlink link: %v", err)
	}

	manifest, err := homemanifest.Walk(root)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	encoded, err := manifest.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-manifest", root},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	if got, want := stdout.String(), string(encoded)+"\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if _, err := homemanifest.Parse(bytes.TrimSpace(stdout.Bytes())); err != nil {
		t.Fatalf("Parse(stdout): %v", err)
	}
}

func TestHomeManifestVerbRejectsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		{"home-manifest"},
		{"home-manifest", "one", "two"},
	} {
		var stdout, stderr bytes.Buffer
		code := runProgram(
			"agents-sandbox-guest",
			args,
			strings.NewReader(""),
			&stdout,
			&stderr,
		)
		if code != exitUsage {
			t.Fatalf("%v exit = %d, want %d; stderr = %q", args, code, exitUsage, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("%v stdout = %q, want empty", args, stdout.String())
		}
		if !strings.Contains(stderr.String(), "home-manifest") {
			t.Fatalf("%v stderr = %q, want usage naming home-manifest", args, stderr.String())
		}
	}
}

func TestHomeManifestVerbReportsFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	var stdout, stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-manifest", missing},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "stat home root") || !strings.Contains(stderr.String(), missing) {
		t.Fatalf("stderr = %q, want the walk failure naming the missing root", stderr.String())
	}
}

func TestHomeManifestVerbReportsEncodeFailure(t *testing.T) {
	root := t.TempDir()
	original := encodeHomeManifest
	encodeHomeManifest = func(mergeManifest) ([]byte, error) {
		return nil, errors.New("encode boom")
	}
	t.Cleanup(func() { encodeHomeManifest = original })

	var stdout, stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-manifest", root},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "encode boom") {
		t.Fatalf("stderr = %q, want encode error", stderr.String())
	}
}

func TestHomeManifestVerbReportsWriteFailure(t *testing.T) {
	root := t.TempDir()
	var stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-manifest", root},
		strings.NewReader(""),
		failWriter{},
		&stderr,
	)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
	}
	if !strings.Contains(stderr.String(), "write manifest") {
		t.Fatalf("stderr = %q, want write failure", stderr.String())
	}
}
