package rebase

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type gitCall struct {
	ctx  context.Context
	repo string
	args []string
}

func (c gitCall) command() string {
	return strings.Join(c.args, " ")
}

type fakeRunner struct {
	t       *testing.T
	calls   []gitCall
	respond func(call gitCall) (string, error)
}

func (r *fakeRunner) Run(ctx context.Context, repo string, args ...string) (string, error) {
	call := gitCall{ctx: ctx, repo: repo, args: append([]string(nil), args...)}
	r.calls = append(r.calls, call)
	if r.respond == nil {
		r.t.Fatalf("unexpected git command: %s", call.command())
	}
	return r.respond(call)
}

func (r *fakeRunner) RunInput(
	ctx context.Context,
	repo, input string,
	args ...string,
) (string, error) {
	r.t.Fatalf("unexpected git input command: %v (input %q)", args, input)
	return "", nil
}

func cleanRepoRunner(t *testing.T, repo string, diff, status string) *fakeRunner {
	t.Helper()
	missingMerge := filepath.Join(repo, "no-rebase-merge")
	missingApply := filepath.Join(repo, "no-rebase-apply")
	return &fakeRunner{t: t, respond: func(call gitCall) (string, error) {
		switch call.command() {
		case "rev-parse --git-dir":
			return ".git", nil
		case "rev-parse --path-format=absolute --git-path rebase-merge":
			return missingMerge, nil
		case "rev-parse --path-format=absolute --git-path rebase-apply":
			return missingApply, nil
		case "diff --name-only --diff-filter=U":
			return diff, nil
		case "status --short":
			return status, nil
		default:
			return "", fmt.Errorf("unexpected git command: %s", call.command())
		}
	}}
}

func TestRunCleanRepository(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runner := cleanRepoRunner(t, repo, "", "")
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	want := "rebase status: " + repo + "\n" +
		"  state: no rebase in progress\n" +
		"  unmerged paths: 0\n" +
		"  files with conflict markers: 0\n" +
		"  working tree: 0 staged, 0 untracked\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunProbeFailure(t *testing.T) {
	t.Parallel()
	runner := &fakeRunner{t: t, respond: func(call gitCall) (string, error) {
		return "", &proc.Error{Stderr: "fatal: not a git repository\n", ExitCode: 128}
	}}
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: "/missing/repo"}, &stdout, &stderr)

	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != "rebase-status: not a git repository: /missing/repo\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if len(runner.calls) != 1 || runner.calls[0].command() != "rev-parse --git-dir" {
		t.Fatalf("calls = %v, want only the repository probe", runner.calls)
	}
}

func writeStateFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunRebaseMergePrecedence(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	mergeDir := filepath.Join(repo, "rebase-merge")
	applyDir := filepath.Join(repo, "rebase-apply")
	writeStateFile(t, mergeDir, "msgnum", "2\n")
	writeStateFile(t, mergeDir, "end", "3\n")
	writeStateFile(t, mergeDir, "onto", "deadbeef\n")
	writeStateFile(t, mergeDir, "head-name", "refs/heads/feature\n")
	writeStateFile(t, applyDir, "msgnum", "9\n")
	writeStateFile(t, applyDir, "end", "9\n")
	writeStateFile(t, applyDir, "onto", "cafebabe\n")

	runner := &fakeRunner{t: t, respond: func(call gitCall) (string, error) {
		switch call.command() {
		case "rev-parse --git-dir":
			return ".git", nil
		case "rev-parse --path-format=absolute --git-path rebase-merge":
			return mergeDir, nil
		case "rev-parse --path-format=absolute --git-path rebase-apply":
			return applyDir, nil
		case "rev-parse --short deadbeef":
			return "abc1234", nil
		case "diff --name-only --diff-filter=U":
			return "", nil
		case "status --short":
			return "", nil
		default:
			return "", fmt.Errorf("unexpected git command: %s", call.command())
		}
	}}
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	wantState := "  state: rebase in progress (step 2/3), onto abc1234  (refs/heads/feature)\n"
	if !strings.Contains(stdout.String(), wantState) {
		t.Fatalf("stdout = %q, want state line %q", stdout.String(), wantState)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunRebaseApplyFallback(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	missingMerge := filepath.Join(repo, "rebase-merge")
	applyDir := filepath.Join(repo, "rebase-apply")
	writeStateFile(t, applyDir, "msgnum", "1\n")
	writeStateFile(t, applyDir, "end", "4\n")
	writeStateFile(t, applyDir, "onto", "abc\n")
	writeStateFile(t, applyDir, "head-name", "refs/heads/apply\n")

	runner := &fakeRunner{t: t, respond: func(call gitCall) (string, error) {
		switch call.command() {
		case "rev-parse --git-dir":
			return ".git", nil
		case "rev-parse --path-format=absolute --git-path rebase-merge":
			return missingMerge, nil
		case "rev-parse --path-format=absolute --git-path rebase-apply":
			return applyDir, nil
		case "rev-parse --short abc":
			return "1234567", nil
		case "diff --name-only --diff-filter=U":
			return "", nil
		case "status --short":
			return "", nil
		default:
			return "", fmt.Errorf("unexpected git command: %s", call.command())
		}
	}}
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	wantState := "  state: rebase in progress (step 1/4), onto 1234567  (refs/heads/apply)\n"
	if !strings.Contains(stdout.String(), wantState) {
		t.Fatalf("stdout = %q, want state line %q", stdout.String(), wantState)
	}
}

func TestRunIncompleteRebaseState(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	mergeDir := filepath.Join(repo, "rebase-merge")
	if err := os.MkdirAll(mergeDir, 0o750); err != nil {
		t.Fatal(err)
	}
	runner := cleanRepoRunner(t, repo, "", "")
	runner.respond = func(call gitCall) (string, error) {
		switch call.command() {
		case "rev-parse --git-dir":
			return ".git", nil
		case "rev-parse --path-format=absolute --git-path rebase-merge":
			return mergeDir, nil
		case "rev-parse --path-format=absolute --git-path rebase-apply":
			return filepath.Join(repo, "rebase-apply"), nil
		case "diff --name-only --diff-filter=U":
			return "", nil
		case "status --short":
			return "", nil
		default:
			return "", fmt.Errorf("unexpected git command: %s", call.command())
		}
	}
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	want := "  state: rebase in progress (step ?/?), onto ?\n"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if strings.Contains(stdout.String(), "  (") {
		t.Fatalf("stdout = %q, must not print a parenthesized head-name", stdout.String())
	}
}

func TestRunOntoLookupFailure(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	mergeDir := filepath.Join(repo, "rebase-merge")
	writeStateFile(t, mergeDir, "msgnum", "1\n")
	writeStateFile(t, mergeDir, "end", "2\n")
	writeStateFile(t, mergeDir, "onto", "missing\n")
	runner := &fakeRunner{t: t, respond: func(call gitCall) (string, error) {
		switch call.command() {
		case "rev-parse --git-dir":
			return ".git", nil
		case "rev-parse --path-format=absolute --git-path rebase-merge":
			return mergeDir, nil
		case "rev-parse --path-format=absolute --git-path rebase-apply":
			return filepath.Join(repo, "rebase-apply"), nil
		case "rev-parse --short missing":
			return "", &proc.Error{Stderr: "fatal: bad object missing\n", ExitCode: 128}
		case "diff --name-only --diff-filter=U":
			return "", nil
		case "status --short":
			return "", nil
		default:
			return "", fmt.Errorf("unexpected git command: %s", call.command())
		}
	}}
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "  state: rebase in progress (step 1/2), onto ?\n") {
		t.Fatalf("stdout = %q, want onto ?", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunUnexpectedGitFailuresPropagate(t *testing.T) {
	t.Parallel()
	failingCommand := func(name string) string {
		switch name {
		case "merge-path":
			return "rev-parse --path-format=absolute --git-path rebase-merge"
		case "apply-path":
			return "rev-parse --path-format=absolute --git-path rebase-apply"
		case "diff":
			return "diff --name-only --diff-filter=U"
		case "status":
			return "status --short"
		default:
			t.Fatalf("unknown command fixture %q", name)
			return ""
		}
	}
	for _, command := range []string{"merge-path", "apply-path", "diff", "status"} {
		for _, withStderr := range []bool{true, false} {
			name := command + "/without-stderr"
			if withStderr {
				name = command + "/with-stderr"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				repo := t.TempDir()
				var failErr error
				if withStderr {
					failErr = &proc.Error{Stderr: "fatal: simulated failure\n", ExitCode: 42}
				} else {
					failErr = &proc.Error{ExitCode: 7}
				}
				runner := &fakeRunner{t: t, respond: func(call gitCall) (string, error) {
					if call.command() == failingCommand(command) {
						return "", failErr
					}
					switch call.command() {
					case "rev-parse --git-dir":
						return ".git", nil
					case "rev-parse --path-format=absolute --git-path rebase-merge":
						return filepath.Join(repo, "rebase-merge"), nil
					case "rev-parse --path-format=absolute --git-path rebase-apply":
						return filepath.Join(repo, "rebase-apply"), nil
					case "diff --name-only --diff-filter=U":
						return "", nil
					case "status --short":
						return "", nil
					default:
						return "", fmt.Errorf("unexpected git command: %s", call.command())
					}
				}}
				var stdout, stderr bytes.Buffer

				status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

				wantStatus := 7
				if withStderr {
					wantStatus = 42
				}
				if status != wantStatus {
					t.Fatalf("status = %d, want %d", status, wantStatus)
				}
				if withStderr {
					if stderr.String() != "fatal: simulated failure\n" {
						t.Fatalf("stderr = %q, want exact captured git stderr", stderr.String())
					}
				} else if stderr.Len() != 0 {
					t.Fatalf("stderr = %q, want empty", stderr.String())
				}
			})
		}
	}
}

func TestRunUnmergedPaths(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runner := cleanRepoRunner(t, repo, "b.txt\na.txt\n\nc.txt\n", "")
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	want := "  unmerged paths: 3\n    b.txt\n    a.txt\n    c.txt\n"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunWorkingTreeCounts(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	statusOutput := "\nM  a.go\nA  b.go\nD  c.go\nR  old.go -> new.go\nC  d.go\n M unstaged.go\n?? new.txt\nMM both.go\n"
	runner := cleanRepoRunner(t, repo, "", statusOutput)
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	want := "  working tree: 6 staged, 1 untracked\n"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunConflictMarkerIntegration(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeStateFile(t, repo, "z-nested.txt", "<<<<<<<\n")
	if err := os.MkdirAll(filepath.Join(repo, "nested", "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "nested", "dir", "a.txt"), []byte("=======\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hidden"), []byte(">>>>>>>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "ignored"), []byte("<<<<<<<\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := cleanRepoRunner(t, repo, "", "")
	var stdout, stderr bytes.Buffer

	status := Run(context.Background(), runner, Options{Repo: repo}, &stdout, &stderr)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	want := "  files with conflict markers: 3\n" +
		"    .hidden\n" +
		"    nested/dir/a.txt\n" +
		"    z-nested.txt\n"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunCancellationDuringMarkerScan(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeStateFile(t, repo, "conflict.txt", "<<<<<<<\n")
	ctx, cancel := context.WithCancel(context.Background())
	runner := cleanRepoRunner(t, repo, "", "")
	respond := runner.respond
	runner.respond = func(call gitCall) (string, error) {
		if call.command() == "diff --name-only --diff-filter=U" {
			cancel()
		}
		return respond(call)
	}
	var stdout, stderr bytes.Buffer

	status := Run(ctx, runner, Options{Repo: repo}, &stdout, &stderr)

	if status == 0 {
		t.Fatalf("status = %d, want nonzero", status)
	}
	if !strings.Contains(stderr.String(), "context canceled") {
		t.Fatalf("stderr = %q, want cancellation diagnostic", stderr.String())
	}
	if strings.Contains(stdout.String(), "files with conflict markers") {
		t.Fatalf("stdout = %q, must not print incomplete marker count", stdout.String())
	}
}

func TestRunPassesContextAndRepo(t *testing.T) {
	t.Parallel()
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "value")
	repo := t.TempDir()
	runner := cleanRepoRunner(t, repo, "", "")

	var stdout, stderr bytes.Buffer
	if status := Run(ctx, runner, Options{Repo: repo}, &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if len(runner.calls) == 0 {
		t.Fatal("expected git calls")
	}
	for _, call := range runner.calls {
		if call.ctx != ctx {
			t.Fatalf("call %s got context %v, want the caller's context", call.command(), call.ctx)
		}
		if call.repo != repo {
			t.Fatalf("call %s got repo %q, want %q", call.command(), call.repo, repo)
		}
	}
}

func TestStoredFileHelpers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStateFile(t, dir, "value", "hello\n\n\n")
	value, ok := readStored(dir, "value")
	if !ok || value != "hello" {
		t.Fatalf("readStored = %q, %v; want %q, true", value, ok, "hello")
	}
	if value, ok := readStored(dir, "missing"); ok || value != "" {
		t.Fatalf("readStored missing = %q, %v; want empty, false", value, ok)
	}
	if !isDirectory(dir) {
		t.Fatal("isDirectory(dir) = false, want true")
	}
	if isDirectory(filepath.Join(dir, "value")) {
		t.Fatal("isDirectory(file) = true, want false")
	}
	if isDirectory(filepath.Join(dir, "missing")) {
		t.Fatal("isDirectory(missing) = true, want false")
	}
}
