//go:build integration

package prreview

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func isolateGateIntegrationGitEnvironment(t *testing.T) {
	t.Helper()
	original := os.Environ()
	isolated := append(
		testutil.GitIsolationEnvironment(original),
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.attributesfile",
		"GIT_CONFIG_VALUE_0="+os.DevNull,
	)
	originalValues := make(map[string]string, len(original))
	for _, entry := range original {
		name, value, _ := strings.Cut(entry, "=")
		originalValues[name] = value
	}
	isolatedValues := make(map[string]string, len(isolated))
	for _, entry := range isolated {
		name, value, _ := strings.Cut(entry, "=")
		isolatedValues[name] = value
	}
	for name, value := range originalValues {
		if _, kept := isolatedValues[name]; !kept {
			_ = os.Unsetenv(name)
			//nolint:usetesting // t.Setenv from a cleanup registers its own cleanup that undoes the restore
			t.Cleanup(func() { _ = os.Setenv(name, value) })
		}
	}
	for name, value := range isolatedValues {
		if previous, existed := originalValues[name]; !existed || previous != value {
			t.Setenv(name, value)
		}
	}
}

func runGateIntegrationGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command(
		"git",
		append(
			[]string{
				"-C", dir,
				"-c", "user.name=Test",
				"-c", "user.email=test@example.com",
				"-c", "commit.gpgsign=false",
			},
			args...,
		)...,
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func writeGateIntegrationFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func gateIntegrationFixture(t *testing.T) (string, string, string, string) {
	t.Helper()
	isolateGateIntegrationGitEnvironment(t)
	dir := t.TempDir()
	runGateIntegrationGit(t, dir, "init", "-q", "-b", "main")
	readme := "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nline9\nline10\n"
	writeGateIntegrationFile(t, dir, "README.md", readme)
	runGateIntegrationGit(t, dir, "add", "README.md")
	runGateIntegrationGit(t, dir, "commit", "-q", "-m", "base")
	runGateIntegrationGit(t, dir, "checkout", "-q", "-b", "work")
	writeGateIntegrationFile(t, dir, "README.md", strings.Replace(readme, "line1", "line1 reviewed", 1))
	runGateIntegrationGit(t, dir, "commit", "-q", "-am", "reviewed change")
	reviewed := runGateIntegrationGit(t, dir, "rev-parse", "HEAD")
	runGateIntegrationGit(t, dir, "checkout", "-q", "main")
	writeGateIntegrationFile(t, dir, "README.md", strings.Replace(readme, "line10", "line10 main", 1))
	runGateIntegrationGit(t, dir, "commit", "-q", "-am", "main moves another hunk")
	base := runGateIntegrationGit(t, dir, "rev-parse", "HEAD")
	runGateIntegrationGit(t, dir, "checkout", "-q", "work")
	runGateIntegrationGit(t, dir, "rebase", "-q", "main")
	head := runGateIntegrationGit(t, dir, "rev-parse", "HEAD")
	return dir, base, reviewed, head
}

func TestGateIntegrationMergeTreeAndDrivers(t *testing.T) {
	dir, base, reviewed, head := gateIntegrationFixture(t)
	t.Chdir(dir)

	classify := func(context.Context, []string) (bool, error) { return true, nil }
	run := func(fake *fakeGateGH, options GateOptions) (int, string) {
		fake.view.HeadRefOid = head
		fake.view.BaseRefName = "main"
		fake.view.BaseRefOid = base
		fake.view.ChangedFiles = len(fake.files)
		var stdout, stderr bytes.Buffer
		code := Gate(context.Background(), options, Deps{
			GH:         fake,
			Git:        git.DefaultRunner(),
			Clock:      fixedStateClock(),
			Sleeper:    nil,
			RepoRoot:   "",
			Classifier: classify,
		}, &stdout, &stderr)
		return code, stdout.String()
	}

	stale := newFakeGateGH()
	stale.files = []gh.ChangedFile{changedFile("README.md", "")}
	stale.reviews = []gh.Review{delegatedGateReview(reviewed)}

	code, stdout := run(stale, GateOptions{PullRequest: 42, ExpectedHead: ""})
	assertGatePass(t, code, stdout, "review at content from delegated")

	exact := newFakeGateGH()
	exact.files = []gh.ChangedFile{changedFile("README.md", "")}
	exact.reviews = []gh.Review{delegatedGateReview(head)}
	if err := os.WriteFile(
		filepath.Join(dir, ".git", "info", "attributes"),
		[]byte("README.md merge=union\n"),
		0o600,
	); err != nil {
		t.Fatalf("write attributes: %v", err)
	}
	code, stdout = run(exact, GateOptions{PullRequest: 42, ExpectedHead: ""})
	assertGatePass(t, code, stdout, "review at head from delegated")

	code, stdout = run(stale, GateOptions{PullRequest: 42, ExpectedHead: ""})
	assertGateFail(t, code, stdout, "review-read-failed", "merge: union")
}
