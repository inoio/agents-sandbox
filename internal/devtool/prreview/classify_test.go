package prreview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(""), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "DEVTOOL_REPO_ROOT") {
			t.Fatalf("err = %v, want a DEVTOOL_REPO_ROOT error", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})

	t.Run("missing classifier script is an error", func(t *testing.T) {
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(t.TempDir()), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "cannot read classifier") ||
			!strings.Contains(err.Error(), "classify-changes.sh") {
			t.Fatalf("err = %v, want a classifier location error", err)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("err = %v, want it to wrap the stat error", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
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

		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})

		if err == nil || err.Error() != "boom" {
			t.Fatalf("err = %q, want the first stderr line", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})

	t.Run("missing and unexpected code lines fail", func(t *testing.T) {
		for name, testCase := range map[string]struct {
			body     string
			wantText string
		}{
			"no code line": {
				body:     "printf 'exec=true\\n'",
				wantText: "printed no code= line",
			},
			"unexpected value": {
				body:     "printf 'code=maybe\\n'",
				wantText: "unexpected code= value: maybe",
			},
		} {
			root := writeClassifierScript(t, testCase.body)

			hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})

			if err == nil || !strings.Contains(err.Error(), testCase.wantText) {
				t.Errorf("%s: err = %v, want %q", name, err, testCase.wantText)
			}
			if hasCode {
				t.Errorf("%s: hasCode = true, want false on error", name)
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
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "could not create a changed-files list") {
			t.Fatalf("err = %v, want temp create failure", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})

	t.Run("temp file creation failure wraps its error", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'code=true\\n'")
		sentinel := errors.New("create temp failed")
		previous := createClassifierTemp
		createClassifierTemp = func(string, string) (*os.File, error) { return nil, sentinel }
		t.Cleanup(func() { createClassifierTemp = previous })
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped create failure", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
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
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "could not write a changed-files list") {
			t.Fatalf("err = %v, want write failure", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})

	t.Run("write failure with a successful close", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'code=true\\n'")
		path := filepath.Join(t.TempDir(), "read-only-paths")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("write temp path: %v", err)
		}
		previous := createClassifierTemp
		createClassifierTemp = func(string, string) (*os.File, error) {
			return os.Open(path)
		}
		t.Cleanup(func() { createClassifierTemp = previous })
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "could not write a changed-files list") {
			t.Fatalf("err = %v, want write failure", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})

	t.Run("close failure wraps its error", func(t *testing.T) {
		root := writeClassifierScript(t, "printf 'code=true\\n'")
		sentinel := errors.New("close failed")
		previous := closeClassifierTemp
		closeClassifierTemp = func(*os.File) error { return sentinel }
		t.Cleanup(func() { closeClassifierTemp = previous })
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "could not write a changed-files list") ||
			!errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped close failure", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})

	t.Run("silent classifier failure uses the exit status message", func(t *testing.T) {
		root := writeClassifierScript(t, "exit 1")
		hasCode, err := ClassifyChanges(context.Background(), classifierDeps(root), []string{"a.go"})
		if err == nil || !strings.Contains(err.Error(), "command exited with status") {
			t.Fatalf("err = %v, want command exit status", err)
		}
		if hasCode {
			t.Error("hasCode = true, want false on error")
		}
	})
}

func TestCloseClassifierTempPropagatesCloseError(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "classifier-closed-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if err := closeClassifierTemp(file); err != nil {
		t.Fatalf("closeClassifierTemp on an open file: %v", err)
	}
	if err := closeClassifierTemp(file); err == nil {
		t.Fatal("closeClassifierTemp on a closed file returned nil")
	}
}

func TestClassifyChangesKeepsDefaultGraceOnCancellation(t *testing.T) {
	root := t.TempDir()
	started := filepath.Join(root, "started")
	finished := filepath.Join(root, "finished")
	// The started marker comes from the sleep child, so the shell is already
	// waiting on a child in its process group when the test cancels.
	longSleep := filepath.Join(root, "long-sleep")
	testutil.WriteExecutable(t, longSleep,
		[]byte("#!/bin/sh\n: > '"+started+"'\nexec sleep 60\n"))
	scriptRoot := writeClassifierScript(t,
		"trap 'i=0; while [ \"$i\" -lt 10000 ]; do i=$((i+1)); done; touch \""+finished+"\"; exit 0' TERM\n"+
			"'"+longSleep+"'",
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan struct {
		hasCode bool
		err     error
	}, 1)
	go func() {
		hasCode, err := ClassifyChanges(ctx, classifierDeps(scriptRoot), []string{"a.go"})
		result <- struct {
			hasCode bool
			err     error
		}{hasCode: hasCode, err: err}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("classifier script never started")
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow polls for the fixture script's started marker
	}
	cancel()
	select {
	case outcome := <-result:
		if outcome.err == nil || outcome.hasCode {
			t.Fatalf("ClassifyChanges = %t, %v; want false and a cancellation error", outcome.hasCode, outcome.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ClassifyChanges did not return after cancellation")
	}
	if _, err := os.Stat(finished); err != nil {
		t.Fatalf("termination trap did not finish within the default grace: %v", err)
	}
}

func TestDefaultDepsAndWithDefaults(t *testing.T) {
	t.Setenv("DEVTOOL_REPO_ROOT", "/trusted/checkout")
	defaults := DefaultDeps()
	if defaults.GH == nil || defaults.Git == nil || defaults.Clock == nil ||
		defaults.Sleeper == nil || defaults.RepoRoot != "/trusted/checkout" {
		t.Fatalf("DefaultDeps = %+v", defaults)
	}
	zero := (Deps{}).withDefaults()
	if zero.GH == nil || zero.Git == nil || zero.Clock == nil || zero.Sleeper == nil {
		t.Fatalf("withDefaults(Deps{}) = %+v", zero)
	}
	if zero.RepoRoot != "/trusted/checkout" {
		t.Fatalf("withDefaults(Deps{}) RepoRoot = %q, want the environment value", zero.RepoRoot)
	}
	explicitRoot := (Deps{RepoRoot: "/explicit/checkout"}).withDefaults()
	if explicitRoot.RepoRoot != "/explicit/checkout" {
		t.Fatalf("withDefaults explicit RepoRoot = %q, want it preserved", explicitRoot.RepoRoot)
	}
	partialGH := (Deps{GH: defaults.GH, Git: defaults.Git}).withDefaults()
	if partialGH.Clock == nil || partialGH.Sleeper == nil {
		t.Fatalf("withDefaults(partial GH/Git) = %+v", partialGH)
	}
	partialClock := (Deps{Clock: defaults.Clock, Sleeper: defaults.Sleeper}).withDefaults()
	if partialClock.GH == nil || partialClock.Git == nil {
		t.Fatalf("withDefaults(partial Clock/Sleeper) = %+v", partialClock)
	}
}
