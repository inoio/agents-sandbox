package journeys

import (
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestSnapshotScopeRecordsEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	missing, err := snapshotScope(filepath.Join(root, "missing"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("a missing scope: snapshot = %v, err = %v, want empty", missing, err)
	}

	scope := filepath.Join(root, "scope")
	writeTestFile(t, filepath.Join(scope, "env.secret.yaml"), "TOKEN: {}\n")
	writeTestFile(t, filepath.Join(scope, "home", ".keep"), "x")
	if err := os.Symlink("env.secret.yaml", filepath.Join(scope, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := snapshotScope(scope)
	if err != nil {
		t.Fatalf("snapshotScope: %v", err)
	}
	want := map[string]string{
		"env.secret.yaml": "TOKEN: {}\n",
		"home":            scopeSnapshotDirectory,
		"home/.keep":      "x",
		"link":            scopeSnapshotSymlink + "env.secret.yaml>",
	}
	if !maps.Equal(got, want) {
		t.Errorf("snapshot = %v, want %v", got, want)
	}
}

func TestSnapshotScopeReportsReadFailures(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // uid 0 reads files regardless of their mode.
	}
	scope := filepath.Join(t.TempDir(), "scope")
	writeTestFile(t, filepath.Join(scope, "secret"), "value")
	if err := os.Chmod(filepath.Join(scope, "secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(scope, "secret"), 0o600) })
	if _, err := snapshotScope(scope); err == nil || !errors.Is(err, os.ErrPermission) {
		t.Errorf("an unreadable entry: err = %v, want the permission cause", err)
	}

	if err := os.Remove(filepath.Join(scope, "secret")); err != nil {
		t.Fatal(err)
	}
	unreadableDir := filepath.Join(scope, "unreadable")
	if err := os.MkdirAll(unreadableDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadableDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadableDir, 0o700) })
	if _, err := snapshotScope(scope); err == nil || !errors.Is(err, os.ErrPermission) {
		t.Errorf("an unreadable directory: err = %v, want the permission cause", err)
	}
}

func TestSnapshotScopeReportsSymlinkReadFailures(t *testing.T) {
	t.Parallel()
	scope := t.TempDir()
	link := filepath.Join(scope, "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("readlink failed")
	got, err := snapshotScopeWithReadlink(scope, func(path string) (string, error) {
		if path != link {
			t.Errorf("Readlink path = %q, want %q", path, link)
		}
		return "", cause
	})
	if err == nil || !errors.Is(err, cause) {
		t.Fatalf("a symlink read failure: snapshot = %v, err = %v, want the readlink cause", got, err)
	}
}

func TestCompareScopeSnapshotsReportsEveryDifference(t *testing.T) {
	t.Parallel()
	before := map[string]string{"c-same": "a", "b-changed": "old", "a-removed": "x"}
	after := map[string]string{"c-same": "a", "b-changed": "new", "d-added": "y"}
	err := compareScopeSnapshots(before, after)
	if err == nil {
		t.Fatal("a changed scope: got nil error")
	}
	const want = "the per-slug scope changed: added d-added, changed b-changed, removed a-removed"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
	for _, want := range []string{
		"added d-added",
		"changed b-changed",
		"removed a-removed",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "new") || strings.Contains(err.Error(), "old") {
		t.Errorf("error = %v, want no contents named", err)
	}
	if err := compareScopeSnapshots(before, maps.Clone(before)); err != nil {
		t.Errorf("an unchanged scope: %v", err)
	}
}

func TestStepCaptureScopeBaselineThenAssertUnchanged(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, opencode2AgentName), 0o750); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Root: root, Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir()}
	dir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatal(err)
	}

	if err := StepAssertScopeUnchanged().Run(c); err == nil ||
		!strings.Contains(err.Error(), "no per-slug scope baseline") {
		t.Fatalf("without a baseline: err = %v, want the missing-baseline error", err)
	}
	if err := StepCaptureScopeBaseline().Run(c); err != nil {
		t.Fatalf("StepCaptureScopeBaseline: %v", err)
	}
	if err := StepAssertScopeUnchanged().Run(c); err != nil {
		t.Errorf("an absent scope left absent: %v", err)
	}

	writeTestFile(t, filepath.Join(dir, "env.secret.yaml"), "OTHER: {}\n")
	if err := StepAssertScopeUnchanged().Run(c); err == nil ||
		!strings.Contains(err.Error(), "added env.secret.yaml") {
		t.Errorf("an added file: err = %v, want the added entry named", err)
	}

	if err := StepCaptureScopeBaseline().Run(c); err != nil {
		t.Fatalf("StepCaptureScopeBaseline after write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte("OTHER: {}\nTOKEN: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StepAssertScopeUnchanged().Run(c); err == nil ||
		!strings.Contains(err.Error(), "changed env.secret.yaml") {
		t.Errorf("a changed file: err = %v, want the changed entry named", err)
	}

	if err := StepCaptureScopeBaseline().Run(c); err != nil {
		t.Fatalf("StepCaptureScopeBaseline before removal: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "env.secret.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := StepAssertScopeUnchanged().Run(c); err == nil ||
		!strings.Contains(err.Error(), "removed env.secret.yaml") {
		t.Errorf("a removed file: err = %v, want the removed entry named", err)
	}
}

func TestScopeSnapshotStepsNeedAProject(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Home: t.TempDir()}
	_, cause := journeyScopeDir(c)
	if err := StepCaptureScopeBaseline().Run(c); cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("capture without a project: error = %v, want %v", err, cause)
	}
	c.scopeBaseline = map[string]string{}
	if err := StepAssertScopeUnchanged().Run(c); cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("assert without a project: error = %v, want %v", err, cause)
	}
}

func TestScopeStepErrors(t *testing.T) {
	// UNIX socket paths are short, so keep the test's temporary home under /tmp.
	t.Setenv("TMPDIR", "/tmp")
	newContext := func(t *testing.T) (*Context, string) {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(driver.ProjectDir(root, opencode2AgentName), 0o750); err != nil {
			t.Fatal(err)
		}
		c := &Context{TB: t, Root: root, Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir()}
		dir, err := journeyScopeDir(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return c, dir
	}
	listenOnUnixSocket := func(t *testing.T, path string) {
		t.Helper()
		//testenv:allow the fixture uses an unopenable Unix socket to exercise snapshot read errors
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
	}

	t.Run("capture", func(t *testing.T) {
		c, dir := newContext(t)
		listenOnUnixSocket(t, filepath.Join(dir, "socket"))
		err := StepCaptureScopeBaseline().Run(c)
		if err == nil || !strings.Contains(err.Error(), "snapshot the per-slug scope") {
			t.Errorf("capture with an unreadable entry: error = %v, want the snapshot error", err)
		}
	})

	t.Run("assert", func(t *testing.T) {
		c, dir := newContext(t)
		writeTestFile(t, filepath.Join(dir, "baseline"), "contents")
		if err := StepCaptureScopeBaseline().Run(c); err != nil {
			t.Fatalf("capture baseline: %v", err)
		}
		listenOnUnixSocket(t, filepath.Join(dir, "socket"))
		err := StepAssertScopeUnchanged().Run(c)
		if err == nil || !strings.Contains(err.Error(), "snapshot the per-slug scope") {
			t.Errorf("assert with an unreadable entry: error = %v, want the snapshot error", err)
		}
	})
}
