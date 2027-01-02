package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeClassifyList(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "changed.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write changed list: %v", err)
	}
	return path
}

func TestRunClassifyChangesHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"somepath", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runClassifyChanges(args, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if !strings.Contains(stdout.String(), "devtool classify-changes") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunClassifyChangesUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no args":   nil,
		"two paths": {"a.txt", "b.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runClassifyChanges(args, &stdout, &stderr)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			want := "classify-changes: usage: devtool classify-changes <changed-files-list>\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunClassifyChangesReadFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist.txt")
	var stdout, stderr bytes.Buffer
	status := runClassifyChanges([]string{missing}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	want := "classify-changes: cannot read changed-files list: " + missing + "\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if strings.Contains(stdout.String(), "code=") {
		t.Fatalf("stdout = %q, want no code= line", stdout.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunClassifyChangesOutput(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{name: "empty", content: "", want: "code=false\nexec=false\nharness=false\nimage=false\n"},
		{name: "docs only", content: "docs/guide.md\n", want: "code=false\nexec=true\nharness=false\nimage=false\n"},
		{name: "code only", content: "internal/thing.go\n", want: "code=true\nexec=true\nharness=false\nimage=false\n"},
		{
			name:    "inert only",
			content: "README.md\n.gitignore\n",
			want:    "code=false\nexec=false\nharness=false\nimage=false\n",
		},
		{
			name:    "image-sensitive agent path",
			content: "internal/agent/opencode2.go\n",
			want:    "code=true\nexec=true\nharness=true\nimage=true\n",
		},
		{name: "image-inert sdk pin", content: "go.mod\n", want: "code=true\nexec=true\nharness=true\nimage=false\n"},
		{
			name:    "image-sensitive guest path",
			content: "internal/sandbox/guest/helper.go\n",
			want:    "code=true\nexec=true\nharness=false\nimage=true\n",
		},
		{
			name:    "interior blank line is code",
			content: "README.md\n\nREADME.md\n",
			want:    "code=true\nexec=true\nharness=false\nimage=false\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeClassifyList(t, tc.content)
			var stdout, stderr bytes.Buffer
			status := runClassifyChanges([]string{path}, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if stdout.String() != tc.want {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.want)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunClassifyChangesLargeList(t *testing.T) {
	var builder strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&builder, "internal/sandbox/pkg/file_%d.go\n", i)
	}
	content := builder.String()
	if len(content) <= 65536 {
		t.Fatalf("fixture is %d bytes, want > 65536", len(content))
	}
	path := writeClassifyList(t, content)
	var stdout, stderr bytes.Buffer
	status := runClassifyChanges([]string{path}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "code=true\nexec=true\nharness=false\nimage=false\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunDispatchesClassifyChanges(t *testing.T) {
	path := writeClassifyList(t, "docs/guide.md\n")
	var stdout, stderr bytes.Buffer
	status := run([]string{"classify-changes", path}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "code=false\nexec=true\nharness=false\nimage=false\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunClassifyChangesWriteFailure(t *testing.T) {
	path := writeClassifyList(t, "internal/thing.go\n")
	var stderr bytes.Buffer
	status := runClassifyChanges([]string{path}, failingWriter{err: errors.New("write failed")}, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	want := "classify-changes: cannot write output: write failed\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}
