//go:build integration

package ciguards

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestIntegrationCIGuardsFixtureIsolatesAmbientGitEnvironment proves a hostile
// ambient GIT_DIR does not point the checker's real git calls away from the
// staged fixture.
func TestIntegrationCIGuardsFixtureIsolatesAmbientGitEnvironment(t *testing.T) {
	t.Setenv("GIT_DIR", "/nonexistent/ci-guards.git")
	f := newCIGuardsFixture(t)
	stageRealGit(t, f.root)
	ciGuardsExpectWithRunner(t, isolatedGitRunner{}, f.root, 0, "")
}

// TestIntegrationCIGuardsRealGitFixture proves the checker scans shell scripts
// tracked in a real git checkout and ignores untracked ones.
func TestIntegrationCIGuardsRealGitFixture(t *testing.T) {
	f := newCIGuardsFixture(t)
	f.write("scripts/sample.sh", "#!/usr/bin/env bash\nls | head -1\n")
	stageRealGit(t, f.root)
	ciGuardsExpectWithRunner(t, isolatedGitRunner{}, f.root, 1, "scripts/sample.sh:2 pipes a producer")
}

// TestIntegrationCIGuardsThisRepository checks the real repository through real
// git.
func TestIntegrationCIGuardsThisRepository(t *testing.T) {
	root := repositoryRoot(t)
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		// The hermetic envelope runs the suite in a copy made without .git
		// (specs/testing/test-isolation.md). There the guard cannot enumerate
		// the tracked scripts and reports that instead of passing vacuously.
		ciGuardsExpectWithRunner(t, isolatedGitRunner{}, root, 1, "cannot list the tracked shell scripts")
		return
	}
	ciGuardsExpectWithRunner(t, isolatedGitRunner{}, root, 0, "")
}

// stageRealGit turns the fixture into a real git checkout with everything so
// far staged, replacing the default suite's fake `.git` directory.
func stageRealGit(t *testing.T, root string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatalf("remove fixture .git: %v", err)
	}
	// An explicit empty template keeps a host GIT_TEMPLATE_DIR out of the fixture.
	gitRun(t, root, "init", "-q", "--template=")
	// -f, not -A alone: a host core.excludesFile naming `*.sh` would otherwise
	// leave a fixture script untracked, and the scan would not see it. The
	// attributes file is read from the host too, and -f does not cover it.
	gitRun(t, root, "-c", "core.attributesFile=/dev/null", "add", "-f", "-A")
}

// gitRun runs git in dir and fails the test on a non-zero exit.
func gitRun(tb testing.TB, dir string, args ...string) {
	tb.Helper()
	_ = testutil.RunGit(tb, dir, args...) //testenv:allow the ci-guards fixture stages a real git checkout
}

// isolatedGitRunner runs git with testutil's git isolation applied to the
// child environment. The fixtures stage their repository through
// testutil.RunGit, which strips an ambient GIT_DIR/GIT_INDEX_FILE; the checker
// must read the same fixture repository, so its git calls need the same
// isolation rather than the production runner's inherited environment.
type isolatedGitRunner struct{}

func (isolatedGitRunner) Run(ctx context.Context, repo string, args ...string) (string, error) {
	return runIsolatedGit(ctx, repo, nil, args)
}

func (isolatedGitRunner) RunInput(ctx context.Context, repo, input string, args ...string) (string, error) {
	return runIsolatedGit(ctx, repo, []byte(input), args)
}

func runIsolatedGit(ctx context.Context, repo string, stdin []byte, args []string) (string, error) {
	fullArgs := append([]string{"git", "-C", repo}, args...)
	output, err := proc.Run(ctx, fullArgs, proc.Options{
		Dir: "",
		Env: testutil.GitIsolationEnvironment(
			os.Environ(),
		), //testenv:allow the fixture runner neutralizes the inherited git environment
		Stdin:       stdin,
		Grace:       0,
		Interactive: false,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimRight(output.Stdout, "\n"), nil
}
