package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

const cliMakefile = "print-check-targets:\n\t@echo \"validate-fmt lint lint-changed test compile-all docs-linkcheck\"\n"

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func TestMainProcess(t *testing.T) {
	out, code := runMainHelper(t)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output: %s", code, out)
	}
	if !strings.Contains(out, "devtool: expected a subcommand") {
		t.Fatalf("output = %q, want the subcommand error", out)
	}
}

func runMainHelper(t *testing.T) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestMainHelperProcess")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	cmd.Env = append(os.Environ(), "GO_WANT_MAIN_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return string(out), exitErr.ExitCode()
		}
		t.Fatalf("running helper: %v", err)
	}
	return string(out), 0
}

func TestMainHelperProcess(t *testing.T) {
	//testenv:allow reads the helper-process guard the child sets
	if os.Getenv("GO_WANT_MAIN_HELPER") != "1" {
		t.Skip("helper process only")
	}
	os.Args = []string{"devtool"}
	main()
	os.Exit(0)
}

func TestRunNoArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run(nil, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "devtool: expected a subcommand: changed-files, changed-packages, changed-targets, release-branch\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"bogus"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "devtool: unknown subcommand: bogus\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedFilesHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-files", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devtool changed-files") {
		t.Fatalf("stdout = %q, want usage text", stdout.String())
	}
}

func TestRunChangedFilesUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-files"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "changed-files: expected a mode: local or branch\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedFilesRejectsNonRepository(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := t.TempDir()
	status := run([]string{"changed-files", "--repo", missing, "local"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if !strings.Contains(stderr.String(), "changed-files: not a git repository: "+missing) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedFilesMissingBaseExits3(t *testing.T) {
	repo := newCLIRepo(t)
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-files", "--repo", repo, "--base", "no-such-ref", "branch"},
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 3 {
		t.Fatalf("status = %d, want 3; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "changed-files: cannot resolve base ref: no-such-ref") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedFilesPrintsStatuses(t *testing.T) {
	repo := newCLIRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatalf("write new: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-files", "--repo", repo, "--status", "local"},
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "M\tbase.txt\n") {
		t.Fatalf("stdout = %q, want modified base.txt", stdout.String())
	}
	if !strings.Contains(stdout.String(), "??\tnew.txt\n") {
		t.Fatalf("stdout = %q, want untracked new.txt", stdout.String())
	}
}

func TestRunChangedFilesPropagatesGitFailure(t *testing.T) {
	repo := newCLIRepo(t)
	corruptCLIIndex(t, repo)
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-files", "--repo", repo, "local"}, &stdout, &stderr, envMap())
	if status != 128 {
		t.Fatalf("status = %d, want 128; stderr: %s", status, stderr.String())
	}
	if stderr.Len() == 0 {
		t.Fatal("git stderr was not forwarded")
	}
}

func TestRunChangedPackagesUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-packages"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "changed-packages: expected a mode: local or branch\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedPackagesHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-packages", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	help := stdout.String()
	if !strings.Contains(help, "devtool changed-packages") {
		t.Fatalf("stdout = %q, want usage text", help)
	}
	wantExit := "Exit status: 0 on success (including an empty list); the diff comes from\n" +
		"changed-files, whose exit 3 (unresolvable branch base) becomes ./... here while\n" +
		"its other failures propagate; 2 on a usage error or a non-repository --repo.\n"
	if !strings.Contains(help, wantExit) {
		t.Fatalf("help exit status = %q, want %q", help, wantExit)
	}
}

func TestRunChangedPackagesPrintsPackages(t *testing.T) {
	repo := newCLIRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o750); err != nil {
		t.Fatalf("mkdir pkg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "pkg", "pkg.go"), []byte("package pkg\n"), 0o600); err != nil {
		t.Fatalf("write pkg: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-packages", "--repo", repo, "local"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "./pkg\n" {
		t.Fatalf("stdout = %q, want ./pkg", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	status = run(
		[]string{"changed-packages", "--repo", repo, "--base", "no-such-ref", "branch"},
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 0 {
		t.Fatalf("branch status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "./...\n" {
		t.Fatalf("branch stdout = %q, want ./...", stdout.String())
	}
}

func TestRunChangedPackagesRejectsNonRepository(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := t.TempDir()
	status := run([]string{"changed-packages", "--repo", missing, "local"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if !strings.Contains(stderr.String(), "changed-packages: not a git repository: "+missing) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedPackagesPropagatesGitFailure(t *testing.T) {
	repo := newCLIRepo(t)
	corruptCLIIndex(t, repo)
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-packages", "--repo", repo, "local"}, &stdout, &stderr, envMap())
	if status != 128 {
		t.Fatalf("status = %d, want 128; stderr: %s", status, stderr.String())
	}
}

func TestRunChangedTargetsHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devtool changed-targets") {
		t.Fatalf("stdout = %q, want usage text", stdout.String())
	}
}

func TestRunChangedTargetsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "changed-targets: expected a mode: local or branch\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedTargetsRejectsNonRepository(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := t.TempDir()
	status := run([]string{"changed-targets", "--repo", missing, "local"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if !strings.Contains(stderr.String(), "changed-targets: not a git repository: "+missing) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedTargetsMapsLocalChanges(t *testing.T) {
	repo, _ := newCLIRepoWithFiles(t, map[string]string{
		"Makefile":  cliMakefile,
		"README.md": "# t\n",
	})
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# t2\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "--repo", repo, "local"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "docs-linkcheck\n" {
		t.Fatalf("stdout = %q, want docs-linkcheck", stdout.String())
	}
}

func TestRunChangedTargetsUnbornHeadSelectsAll(t *testing.T) {
	dir := newCLIUnbornRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(cliMakefile), 0o600); err != nil {
		t.Fatalf("write Makefile: %v", err)
	}
	t.Chdir(dir)
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "--repo", dir, "local"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "compile-all\ndocs-linkcheck\nlint\ntest\nvalidate-fmt\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunChangedTargetsResolvesRootFromOutsideRepo(t *testing.T) {
	repo, _ := newCLIRepoWithFiles(t, map[string]string{
		"Makefile":  cliMakefile,
		"README.md": "# t\n",
	})
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# t2\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "--repo", repo, "local"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "docs-linkcheck\n" {
		t.Fatalf("stdout = %q, want docs-linkcheck", stdout.String())
	}
}

func TestRunChangedTargetsWorkingDirectoryError(t *testing.T) {
	deleted := t.TempDir()
	t.Chdir(deleted)
	if err := os.Remove(deleted); err != nil {
		t.Skipf("cannot remove cwd: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "local"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if !strings.Contains(stderr.String(), "changed-targets: cannot determine working directory:") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedTargetsReportsUnreadableTargets(t *testing.T) {
	repo := newCLIRepo(t)
	emptyRoot := t.TempDir()
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-targets", "--repo", repo, "local"},
		&stdout,
		&stderr,
		envValues(map[string]string{"DEVTOOL_REPO_ROOT": emptyRoot}),
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "changed-targets: cannot read CHECK_TARGETS from " + filepath.Join(emptyRoot, "Makefile") + "\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunChangedTargetsUnresolvableBaseSelectsAll(t *testing.T) {
	repo, _ := newCLIRepoWithFiles(t, map[string]string{"Makefile": cliMakefile})
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-targets", "--repo", repo, "--base", "no-such-ref", "branch"},
		&stdout,
		&stderr,
		envValues(map[string]string{"DEVTOOL_REPO_ROOT": repo}),
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "compile-all\ndocs-linkcheck\nlint\ntest\nvalidate-fmt\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunChangedTargetsBareRepositoryFallsBackToRepoRoot(t *testing.T) {
	repo := t.TempDir()
	if _, err := git.PlainInit(repo, true); err != nil {
		t.Fatalf("init bare repo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "Makefile"), []byte(cliMakefile), 0o600); err != nil {
		t.Fatalf("write Makefile: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "--repo", repo, "local"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "compile-all\ndocs-linkcheck\nlint\ntest\nvalidate-fmt\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunChangedTargetsPropagatesGitFailure(t *testing.T) {
	repo, _ := newCLIRepoWithFiles(t, map[string]string{"Makefile": cliMakefile})
	corruptCLIIndex(t, repo)
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-targets", "--repo", repo, "local"},
		&stdout,
		&stderr,
		envValues(map[string]string{"DEVTOOL_REPO_ROOT": repo}),
	)
	if status != 128 {
		t.Fatalf("status = %d, want 128; stderr: %s", status, stderr.String())
	}
}

func TestRunChangedOptionsUsageErrors(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		status int
		stderr string
	}{
		{
			name:   "missing repo directory",
			args:   []string{"changed-files", "--repo"},
			status: 2,
			stderr: "changed-files: --repo needs a directory\n",
		},
		{
			name:   "missing base ref",
			args:   []string{"changed-files", "local", "--base"},
			status: 2,
			stderr: "changed-files: --base needs a ref\n",
		},
		{
			name:   "status rejected where unsupported",
			args:   []string{"changed-packages", "--status", "local"},
			status: 2,
			stderr: "changed-packages: unknown argument: --status\n",
		},
		{
			name:   "unknown argument",
			args:   []string{"changed-files", "bogus"},
			status: 2,
			stderr: "changed-files: unknown argument: bogus\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := run(tt.args, &stdout, &stderr, envMap())
			if status != tt.status {
				t.Fatalf("status = %d, want %d", status, tt.status)
			}
			if stderr.String() != tt.stderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tt.stderr)
			}
		})
	}
}

func TestRunDefaultsRepositoryToWorkingDirectory(t *testing.T) {
	t.Run("records the working directory", func(t *testing.T) {
		repo := newCLIRepo(t)
		t.Chdir(repo)
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "local"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "" {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("reports an unreadable working directory", func(t *testing.T) {
		deleted := t.TempDir()
		t.Chdir(deleted)
		if err := os.Remove(deleted); err != nil {
			t.Skipf("cannot remove cwd: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "local"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if !strings.Contains(stderr.String(), "changed-files: cannot determine working directory:") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestRunReleaseBranchUsage(t *testing.T) {
	t.Run("missing repo directory", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "release-branch: --repo needs a directory\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("help", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--help"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if stdout.String() != "Usage: devtool release-branch [--repo DIR]\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("unknown argument", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--bogus"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "release-branch: unknown argument: --bogus\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestRunReleaseBranchDefaultsToWorkingDirectory(t *testing.T) {
	repo, hash := newCLIRepoWithHash(t)
	setCLIRef(t, repo, "refs/heads/release/0.1", hash)
	t.Chdir(repo)
	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "0 1 refs/heads/release/0.1 release/0.1\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunReleaseBranchWorkingDirectoryError(t *testing.T) {
	deleted := t.TempDir()
	t.Chdir(deleted)
	if err := os.Remove(deleted); err != nil {
		t.Skipf("cannot remove cwd: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if !strings.Contains(stderr.String(), "release-branch: cannot determine working directory:") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunReleaseBranchReportsGitFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch", "--repo", missing}, &stdout, &stderr, envMap())
	if status != 128 {
		t.Fatalf("status = %d, want 128", status)
	}
	if !strings.Contains(stderr.String(), "fatal:") || !strings.Contains(stderr.String(), "cannot change to") {
		t.Fatalf("stderr = %q, want git stderr", stderr.String())
	}
}

func TestRunReleaseBranchNoBranch(t *testing.T) {
	repo := newCLIRepo(t)
	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch", "--repo", repo}, &stdout, &stderr, envMap())
	if status != 1 {
		t.Fatalf("status = %d, want 1; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "" {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunReleaseBranchRemoteWinsTie(t *testing.T) {
	repo, hash := newCLIRepoWithHash(t)
	setCLIRef(t, repo, "refs/heads/release/0.1", hash)
	setCLIRef(t, repo, "refs/remotes/origin/release/0.1", hash)

	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch", "--repo", repo}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "0 1 refs/remotes/origin/release/0.1 release/0.1\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func envMap() func(string) string {
	return func(string) string { return "" }
}

func envValues(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func newCLIRepo(t *testing.T) string {
	t.Helper()
	repo, _ := newCLIRepoWithHash(t)
	return repo
}

func newCLIRepoWithHash(t *testing.T) (string, plumbing.Hash) {
	t.Helper()
	return newCLIRepoWithFiles(t, map[string]string{"base.txt": "base\n"})
}

func newCLIRepoWithFiles(t *testing.T, files map[string]string) (string, plumbing.Hash) {
	t.Helper()
	dir, repo := initCLIRepo(t)
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(name), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := worktree.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	hash, err := worktree.Commit("base", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return dir, hash
}

func newCLIUnbornRepo(t *testing.T) string {
	t.Helper()
	dir, _ := initCLIRepo(t)
	return dir
}

func initCLIRepo(t *testing.T) (string, *git.Repository) {
	t.Helper()
	dir := t.TempDir()
	//nolint:modernize // the embedded InitOptions key is what exhaustruct needs
	options := git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
	}
	repo, err := git.PlainInitWithOptions(dir, &options)
	if err != nil {
		t.Fatalf("init repo: %v", err)
	}
	return dir, repo
}

func corruptCLIIndex(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".git", "index"), []byte("garbage"), 0o600); err != nil {
		t.Fatalf("corrupt index: %v", err)
	}
}

func setCLIRef(t *testing.T, repo string, ref string, hash plumbing.Hash) {
	t.Helper()
	r, err := git.PlainOpen(repo)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(ref), hash)); err != nil {
		t.Fatalf("set ref %s: %v", ref, err)
	}
}
