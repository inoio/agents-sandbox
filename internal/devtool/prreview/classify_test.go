package prreview

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

func classifierDeps(repoRoot string) Deps {
	return Deps{
		GH:         nil,
		Git:        nil,
		Clock:      nil,
		Sleeper:    nil,
		RepoRoot:   repoRoot,
		Classifier: nil,
	}
}

func writeClassifierScript(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "ci")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir ci: %v", err)
	}
	path := filepath.Join(dir, "classify-changes.sh")
	testutil.WriteExecutable(t, path, []byte("#!/bin/sh\n"+body+"\n"))
	return root
}

func TestClassifyChanges(t *testing.T) {
	t.Run("missing repository root names DEVTOOL_REPO_ROOT", func(t *testing.T) {
		_, err := ClassifyChanges(context.Background(), classifierDeps(""), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "DEVTOOL_REPO_ROOT") {
			t.Fatalf("err = %v, want a DEVTOOL_REPO_ROOT error", err)
		}
	})

	t.Run("missing classifier script is an error", func(t *testing.T) {
		_, err := ClassifyChanges(context.Background(), classifierDeps(t.TempDir()), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "classify-changes.sh") {
			t.Fatalf("err = %v, want a classifier location error", err)
		}
	})

	t.Run("reads code=false and writes one path per line", func(t *testing.T) {
		copied := filepath.Join(t.TempDir(), "copied-paths")
		root := writeClassifierScript(
			t,
			"cp \"$1\" '"+copied+"'\n"+
				"printf 'code=%s\\nexec=true\\nharness=false\\n' false",
		)

		hasCode, err := ClassifyChanges(
			context.Background(),
			classifierDeps(root),
			[]string{"docs/guide.md", "internal/thing.go"},
		)
		if err != nil {
			t.Fatalf("ClassifyChanges: %v", err)
		}
		if hasCode {
			t.Fatal("hasCode = true, want false")
		}
		data, err := os.ReadFile(copied)
		if err != nil {
			t.Fatalf("read copied paths: %v", err)
		}
		if got, want := string(data), "docs/guide.md\ninternal/thing.go\n"; got != want {
			t.Errorf("classifier input = %q, want %q", got, want)
		}
	})

	t.Run("reads code=true", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'code=true\\n'")

		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"internal/thing.go"})
		if err != nil {
			t.Fatalf("ClassifyChanges: %v", err)
		}
		if !hasCode {
			t.Fatal("hasCode = false, want true")
		}
	})

	t.Run("classifier failure reports its first stderr line", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'boom\\nsecond line\\n' >&2\nexit 1")

		_, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})

		if err == nil || err.Error() != "boom" {
			t.Fatalf("err = %q, want the first stderr line", err)
		}
	})

	t.Run("missing and unexpected code lines fail", func(t *testing.T) {
		for name, body := range map[string]string{
			"no code line":     "printf 'exec=true\\n'",
			"unexpected value": "printf 'code=maybe\\n'",
		} {
			root := writeClassifierScript(t, body)

			_, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})

			if err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
	})
}

func TestClassifyChangesFileErrors(t *testing.T) {
	t.Run("temp file creation failure", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'code=true\\n'")
		notDir := filepath.Join(t.TempDir(), "not-dir")
		if err := os.WriteFile(notDir, []byte("file"), 0o600); err != nil {
			t.Fatalf("write TMPDIR blocker: %v", err)
		}
		t.Setenv("TMPDIR", notDir)
		_, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "could not create a changed-files list") {
			t.Fatalf("err = %v, want temp create failure", err)
		}
	})

	t.Run("temp file write failure", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'code=true\\n'")
		previous := createClassifierTemp
		createClassifierTemp = func(string, string) (*os.File, error) {
			file, err := os.CreateTemp(t.TempDir(), "classifier-closed-*")
			if err != nil {
				return nil, err
			}
			if closeErr := file.Close(); closeErr != nil {
				return nil, closeErr
			}
			return file, nil
		}
		t.Cleanup(func() { createClassifierTemp = previous })
		_, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "could not write a changed-files list") {
			t.Fatalf("err = %v, want write failure", err)
		}
	})

	t.Run("silent classifier failure uses the exit status message", func(t *testing.T) {
		root := writeClassifierScript(t, "exit 1")
		_, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "command exited with status") {
			t.Fatalf("err = %v, want command exit status", err)
		}
	})
}
