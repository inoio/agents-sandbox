package main

import (
	"bytes"
	"encoding/json"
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
	if stderr.Len() == 0 {
		t.Fatal("stderr is empty, want failure detail")
	}
}

func TestHomeMergeVerbRemovesBaseMatchingEntry(t *testing.T) {
	volume := t.TempDir()
	if err := os.WriteFile(filepath.Join(volume, "old.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatalf("write old.txt: %v", err)
	}
	base, err := homemanifest.Walk(volume)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	theirs := homemanifest.Manifest{Version: homemanifest.Version}
	requestJSON, err := json.Marshal(homemanifest.MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-merge", volume},
		bytes.NewReader(requestJSON),
		&stdout,
		&stderr,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	var result homemanifest.MergeResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result); err != nil {
		t.Fatalf("decode result %q: %v", stdout.String(), err)
	}
	if len(result.Conflicts) != 0 || result.Kept != 0 {
		t.Fatalf("result = %+v, want no conflicts and kept 0", result)
	}
	if _, err := os.Lstat(filepath.Join(volume, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old.txt lstat error = %v, want not exist", err)
	}
}

func TestHomeMergeVerbPreManifestCountsKept(t *testing.T) {
	volume := t.TempDir()
	if err := os.WriteFile(filepath.Join(volume, "keep.txt"), []byte("keep\n"), 0o640); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}
	theirs, err := homemanifest.Walk(volume)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	requestJSON, err := json.Marshal(homemanifest.MergeRequest{Theirs: theirs})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if strings.Contains(string(requestJSON), `"base"`) {
		t.Fatalf("pre-manifest request JSON = %s, want base omitted", requestJSON)
	}

	var stdout, stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-merge", volume},
		bytes.NewReader(requestJSON),
		&stdout,
		&stderr,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	var result homemanifest.MergeResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result); err != nil {
		t.Fatalf("decode result %q: %v", stdout.String(), err)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("Conflicts = %v, want none", result.Conflicts)
	}
	if result.Kept != 1 {
		t.Fatalf("Kept = %d, want 1", result.Kept)
	}
	data, err := os.ReadFile(filepath.Join(volume, "keep.txt"))
	if err != nil {
		t.Fatalf("read keep.txt: %v", err)
	}
	if string(data) != "keep\n" {
		t.Fatalf("keep.txt = %q, want unchanged", data)
	}
}

func TestHomeMergeVerbRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{
			name: "no arguments",
			args: []string{"home-merge"},
		},
		{
			name: "too many arguments",
			args: []string{"home-merge", "one", "two"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runProgram(
				"agents-sandbox-guest",
				tc.args,
				strings.NewReader(tc.stdin),
				&stdout,
				&stderr,
			)
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitUsage, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(stderr.String(), "home-merge") {
				t.Fatalf("stderr = %q, want usage naming home-merge", stderr.String())
			}
		})
	}

	failures := []struct {
		name  string
		root  string
		stdin string
	}{
		{
			name:  "malformed request JSON",
			stdin: "{",
		},
		{
			name:  "malformed manifest in request",
			stdin: `{"theirs":{"v":1,"e":[{"p":"../escape","k":"dir","m":493}]}}`,
		},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			volume := t.TempDir()
			if err := os.WriteFile(filepath.Join(volume, "keep.txt"), []byte("keep\n"), 0o644); err != nil {
				t.Fatalf("write keep.txt: %v", err)
			}
			var stdout, stderr bytes.Buffer
			code := runProgram(
				"agents-sandbox-guest",
				[]string{"home-merge", volume},
				strings.NewReader(tc.stdin),
				&stdout,
				&stderr,
			)
			if code != exitFailure {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("stderr is empty, want failure detail")
			}
			data, err := os.ReadFile(filepath.Join(volume, "keep.txt"))
			if err != nil {
				t.Fatalf("read keep.txt: %v", err)
			}
			if string(data) != "keep\n" {
				t.Fatalf("keep.txt = %q, want unchanged", data)
			}
		})
	}

	t.Run("missing root", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runProgram(
			"agents-sandbox-guest",
			[]string{"home-merge", filepath.Join(t.TempDir(), "missing")},
			strings.NewReader(`{"theirs":{"v":1}}`),
			&stdout,
			&stderr,
		)
		if code != exitFailure {
			t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if stderr.Len() == 0 {
			t.Fatal("stderr is empty, want failure detail")
		}
	})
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

func TestHomeMergeVerbReportsWriteFailure(t *testing.T) {
	volume := t.TempDir()
	var stderr bytes.Buffer
	code := runProgram(
		"agents-sandbox-guest",
		[]string{"home-merge", volume},
		strings.NewReader(`{"theirs":{"v":1}}`),
		failWriter{},
		&stderr,
	)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
	}
	if !strings.Contains(stderr.String(), "write result") {
		t.Fatalf("stderr = %q, want write failure", stderr.String())
	}
}
