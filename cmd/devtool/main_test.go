package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/devtool/backport"
	"github.com/inoio/agents-sandbox/internal/devtool/changed"
	"github.com/inoio/agents-sandbox/internal/devtool/checks"
	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
	"github.com/inoio/agents-sandbox/internal/devtool/enqueue"
	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
	"github.com/inoio/agents-sandbox/internal/devtool/release"
	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func stub[T any](t *testing.T, target *T, fake T) {
	t.Helper()
	previous := *target
	*target = fake
	t.Cleanup(func() { *target = previous })
}

type testSeams struct {
	isRepository  func(context.Context, devtoolgit.Runner, string) bool
	headExists    func(context.Context, devtoolgit.Runner, string) bool
	stderr        func(error) string
	exitStatus    func(error) int
	files         func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error)
	packages      func(context.Context, devtoolgit.Runner, string, string, changed.Mode, ...string) ([]string, error)
	fullTargets   func(context.Context, proc.Runner, string, string) ([]string, error)
	mapTargets    func([]string, []string) []string
	selectAll     func([]string) []string
	latestBranch  func(context.Context, devtoolgit.Runner, string) (release.Branch, bool, error)
	getwd         func() (string, error)
	backportAudit func(context.Context, backport.AuditOptions, io.Writer, io.Writer) int
	backportOpen  func(context.Context, backport.OpenOptions, int, io.Writer, io.Writer) int
	nowEpoch      func() int64
}

func withSeams(t *testing.T, seams testSeams) {
	t.Helper()
	if seams.isRepository == nil {
		seams.isRepository = func(context.Context, devtoolgit.Runner, string) bool {
			panic("unexpected gitIsRepository call")
		}
	}
	if seams.headExists == nil {
		seams.headExists = func(context.Context, devtoolgit.Runner, string) bool {
			panic("unexpected gitHeadExists call")
		}
	}
	if seams.stderr == nil {
		seams.stderr = proc.Stderr
	}
	if seams.exitStatus == nil {
		seams.exitStatus = proc.ExitStatus
	}
	if seams.files == nil {
		seams.files = func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
			panic("unexpected changedFiles call")
		}
	}
	if seams.packages == nil {
		seams.packages = func(context.Context, devtoolgit.Runner, string, string, changed.Mode, ...string) ([]string, error) {
			panic("unexpected changedPackages call")
		}
	}
	if seams.fullTargets == nil {
		seams.fullTargets = func(context.Context, proc.Runner, string, string) ([]string, error) {
			panic("unexpected changedFullTargets call")
		}
	}
	if seams.mapTargets == nil {
		seams.mapTargets = changed.MapTargets
	}
	if seams.selectAll == nil {
		seams.selectAll = changed.SelectAll
	}
	if seams.latestBranch == nil {
		seams.latestBranch = func(context.Context, devtoolgit.Runner, string) (release.Branch, bool, error) {
			panic("unexpected releaseLatestBranch call")
		}
	}
	if seams.getwd == nil {
		seams.getwd = func() (string, error) { panic("unexpected workingDirectory call") }
	}
	if seams.backportAudit == nil {
		seams.backportAudit = func(context.Context, backport.AuditOptions, io.Writer, io.Writer) int {
			panic("unexpected backportAudit call")
		}
	}
	if seams.backportOpen == nil {
		seams.backportOpen = func(context.Context, backport.OpenOptions, int, io.Writer, io.Writer) int {
			panic("unexpected backportOpen call")
		}
	}
	if seams.nowEpoch == nil {
		seams.nowEpoch = time.Now().Unix
	}
	stub(t, &gitIsRepository, seams.isRepository)
	stub(t, &gitHeadExists, seams.headExists)
	stub(t, &gitStderr, seams.stderr)
	stub(t, &gitExitStatus, seams.exitStatus)
	stub(t, &changedFiles, seams.files)
	stub(t, &changedPackages, seams.packages)
	stub(t, &changedFullTargets, seams.fullTargets)
	stub(t, &changedMapTargets, seams.mapTargets)
	stub(t, &changedSelectAll, seams.selectAll)
	stub(t, &releaseLatestBranch, seams.latestBranch)
	stub(t, &workingDirectory, seams.getwd)
	stub(t, &backportAudit, seams.backportAudit)
	stub(t, &backportOpen, seams.backportOpen)
	stub(t, &nowEpoch, seams.nowEpoch)
}

func envMap() func(string) string {
	return func(string) string { return "" }
}

func envValues(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

type failingWriter struct {
	err error
}

func (writer failingWriter) Write([]byte) (int, error) {
	return 0, writer.err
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
	switch {
	case os.Getenv("GO_WANT_MAIN_HELPER") == "1":
		os.Args = []string{"devtool"}
	case os.Getenv("GO_WANT_MAIN_CANCEL_HELPER") == "1":
		os.Args = []string{"devtool", "pr-review-state"}
	default:
		t.Skip("helper process only")
	}
	main()
	os.Exit(0)
}

func TestMainCancellationEntry(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestMainHelperProcess")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	cmd.Env = append(os.Environ(), "GO_WANT_MAIN_CANCEL_HELPER=1")
	out, err := cmd.CombinedOutput()
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("err = %v, output = %s; want exit 2", err, out)
	}
}

func TestRunNoArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run(nil, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "devtool: expected a subcommand: changed-files, changed-packages, changed-targets, release-branch, backport-audit, open-backport-pr, pr-review-state, pr-review-record, pr-review-resolve, pr-review-gate, coderabbit-allowance, request-coderabbit, request-coderabbit-review, wait-for-checks, wait-for-review, wait-for-greptile, enqueue-pr, journeys-summary, docs-examples, check-docs, docs-linkcheck, brain-check, rebase-status, upstream-drift, reviewed-releases, new-changelog-fragment, classify-changes, cleanup-merged-branches, ci-guards, update-prs, fetch-base, coverage-patch, check-base-merge, check-deadcode, check-changelog, event-base\n"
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

func TestRunChangedHelpAndUsage(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantStatus  int
		wantStdout  string
		wantStderr  string
		wantContent string
	}{
		{
			name:        "changed-files help",
			args:        []string{"changed-files", "--help"},
			wantStatus:  0,
			wantContent: "devtool changed-files",
		},
		{
			name:        "changed-packages help",
			args:        []string{"changed-packages", "--help"},
			wantStatus:  0,
			wantContent: "devtool changed-packages",
		},
		{
			name:       "changed-packages help exit contract",
			args:       []string{"changed-packages", "-h"},
			wantStatus: 0,
			wantContent: "changed-files, whose exit 3 (unresolvable branch base) becomes ./... here while\n" +
				"its other failures propagate; 2 on a usage error or a non-repository --repo.\n",
		},
		{
			name:        "changed-targets help",
			args:        []string{"changed-targets", "--help"},
			wantStatus:  0,
			wantContent: "--make-root DIR",
		},
		{
			name:        "changed-targets help root contract",
			args:        []string{"changed-targets", "--help"},
			wantStatus:  0,
			wantContent: "The Makefile root is never derived from\n--repo or the caller's working directory.",
		},
		{
			name:       "changed-files missing mode",
			args:       []string{"changed-files"},
			wantStatus: 2,
			wantStderr: "changed-files: expected a mode: local or branch\n",
		},
		{
			name:       "changed-packages missing mode",
			args:       []string{"changed-packages"},
			wantStatus: 2,
			wantStderr: "changed-packages: expected a mode: local or branch\n",
		},
		{
			name:       "changed-targets missing mode",
			args:       []string{"changed-targets"},
			wantStatus: 2,
			wantStderr: "changed-targets: expected a mode: local or branch\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := run(tt.args, &stdout, &stderr, envMap())
			if status != tt.wantStatus {
				t.Fatalf("status = %d, want %d", status, tt.wantStatus)
			}
			if tt.wantStderr != "" && stderr.String() != tt.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tt.wantStderr)
			}
			if tt.wantContent != "" && !strings.Contains(stdout.String(), tt.wantContent) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tt.wantContent)
			}
		})
	}
}

func TestRunChangedFiles(t *testing.T) {
	t.Run("non-repository", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(_ context.Context, _ devtoolgit.Runner, repo string) bool {
				if repo != "/repo" {
					t.Fatalf("repo = %q, want /repo", repo)
				}
				return false
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "--repo", "/repo", "local"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "changed-files: not a git repository: /repo\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("missing base exits 3", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, changed.ErrUnresolvableBase
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-files", "--repo", "/repo", "--base", "no-such-ref", "branch"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 3 {
			t.Fatalf("status = %d, want 3; stderr: %s", status, stderr.String())
		}
		if stderr.String() != "changed-files: cannot resolve base ref: no-such-ref\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("prints files and forwards options", func(t *testing.T) {
		var gotOptions changed.Options
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(_ context.Context, _ devtoolgit.Runner, options changed.Options) ([]string, error) {
				gotOptions = options
				return []string{"M\tbase.txt", "??\tnew.txt"}, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-files", "--repo", "/repo", "--base", "main", "--status", "branch"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "M\tbase.txt\n??\tnew.txt\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		want := changed.Options{Repo: "/repo", Base: "main", Mode: changed.Branch, WithStatus: true}
		if gotOptions != want {
			t.Fatalf("options = %+v, want %+v", gotOptions, want)
		}
	})

	t.Run("defaults repository to working directory", func(t *testing.T) {
		var gotRepo string
		withSeams(t, testSeams{
			getwd:        func() (string, error) { return "/cwd", nil },
			isRepository: func(_ context.Context, _ devtoolgit.Runner, repo string) bool { gotRepo = repo; return true },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "local"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if gotRepo != "/cwd" {
			t.Fatalf("repo = %q, want /cwd", gotRepo)
		}
		if stdout.String() != "" {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("reports unreadable working directory", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd: func() (string, error) { return "", errors.New("gone") },
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "local"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "changed-files: cannot determine working directory: gone\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("propagates git failure with stderr and status", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, &proc.Error{Stderr: "fatal: bad index\n", ExitCode: 128}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "--repo", "/repo", "local"}, &stdout, &stderr, envMap())
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stderr.String() != "fatal: bad index\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("propagates failure without stderr", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, errors.New("plain failure")
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "--repo", "/repo", "local"}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "" {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})
}

func TestRunChangedPackages(t *testing.T) {
	t.Run("non-repository", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(_ context.Context, _ devtoolgit.Runner, repo string) bool {
				if repo != "/repo" {
					t.Fatalf("repo = %q, want /repo", repo)
				}
				return false
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "--repo", "/repo", "local"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "changed-packages: not a git repository: /repo\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("prints packages and forwards options", func(t *testing.T) {
		var gotRepo, gotBase string
		var gotMode changed.Mode
		var gotTags []string
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			packages: func(_ context.Context, _ devtoolgit.Runner, repo, base string, mode changed.Mode, tags ...string) ([]string, error) {
				gotRepo, gotBase, gotMode, gotTags = repo, base, mode, tags
				return []string{"./pkg"}, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{
				"changed-packages", "--repo", "/repo", "--base", "main",
				"--tags", "integration,msb microsandbox_ffi_path", "branch",
			},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "./pkg\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if gotRepo != "/repo" || gotBase != "main" || gotMode != changed.Branch {
			t.Fatalf("got repo=%q base=%q mode=%q", gotRepo, gotBase, gotMode)
		}
		if diff := cmp.Diff([]string{"integration", "msb", "microsandbox_ffi_path"}, gotTags); diff != "" {
			t.Fatalf("tags = %v, want integration msb microsandbox_ffi_path (-want +got):\n%s", gotTags, diff)
		}
	})

	t.Run("defaults repository to working directory", func(t *testing.T) {
		var gotRepo string
		var gotTags []string
		withSeams(t, testSeams{
			getwd:        func() (string, error) { return "/cwd", nil },
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			packages: func(_ context.Context, _ devtoolgit.Runner, repo, _ string, _ changed.Mode, tags ...string) ([]string, error) {
				gotRepo, gotTags = repo, tags
				return nil, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "local"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if gotRepo != "/cwd" {
			t.Fatalf("repo = %q, want /cwd", gotRepo)
		}
		if gotTags != nil {
			t.Fatalf("tags = %#v, want nil", gotTags)
		}
	})

	t.Run("reports unreadable working directory", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd: func() (string, error) { return "", errors.New("gone") },
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "local"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "changed-packages: cannot determine working directory: gone\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("propagates git failure with stderr and status", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			packages: func(context.Context, devtoolgit.Runner, string, string, changed.Mode, ...string) ([]string, error) {
				return nil, &proc.Error{Stderr: "fatal: bad index\n", ExitCode: 128}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "--repo", "/repo", "local"}, &stdout, &stderr, envMap())
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stderr.String() != "fatal: bad index\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("propagates failure without stderr", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			packages: func(context.Context, devtoolgit.Runner, string, string, changed.Mode, ...string) ([]string, error) {
				return nil, errors.New("plain failure")
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "--repo", "/repo", "local"}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "" {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})
}

func TestRunChangedTargetsRootAuthority(t *testing.T) {
	t.Run("non-repository", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(_ context.Context, _ devtoolgit.Runner, repo string) bool {
				if repo != "/repo" {
					t.Fatalf("repo = %q, want /repo", repo)
				}
				return false
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/trusted", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "changed-targets: not a git repository: /repo\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("explicit make root wins", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets: func(_ context.Context, _ proc.Runner, root, makeCommand string) ([]string, error) {
				if root != "/explicit" || makeCommand != "gmake" {
					t.Fatalf("fullTargets(%q, %q), want (/explicit, gmake)", root, makeCommand)
				}
				return []string{"lint", "test"}, nil
			},
			headExists: func(context.Context, devtoolgit.Runner, string) bool { return false },
			selectAll: func(targets []string) []string {
				if fmt.Sprint(targets) != fmt.Sprint([]string{"lint", "test"}) {
					t.Fatalf("selectAll(%v)", targets)
				}
				return []string{"lint", "test"}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/inspected", "--make-root", "/explicit", "local"},
			&stdout,
			&stderr,
			envValues(map[string]string{
				"DEVTOOL_REPO_ROOT": "/env",
				"MAKE":              "gmake",
			}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "lint\ntest\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("env make root wins over working directory", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets: func(_ context.Context, _ proc.Runner, root, makeCommand string) ([]string, error) {
				if root != "/env" || makeCommand != "gmake" {
					t.Fatalf("fullTargets(%q, %q), want (/env, gmake)", root, makeCommand)
				}
				return []string{"lint"}, nil
			},
			headExists: func(context.Context, devtoolgit.Runner, string) bool { return false },
			selectAll: func(targets []string) []string {
				if fmt.Sprint(targets) != fmt.Sprint([]string{"lint"}) {
					t.Fatalf("selectAll(%v)", targets)
				}
				return []string{"lint"}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/inspected", "local"},
			&stdout,
			&stderr,
			envValues(map[string]string{
				"DEVTOOL_REPO_ROOT": "/env",
				"MAKE":              "gmake",
			}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "lint\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("missing make root does not fall back to working directory", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(_ context.Context, _ devtoolgit.Runner, repo string) bool {
				if repo != "/inspected" {
					t.Fatalf("isRepository(%q), want /inspected", repo)
				}
				return true
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/inspected", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "changed-targets: missing Makefile root; pass --make-root DIR or set DEVTOOL_REPO_ROOT\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})
}

func TestRunChangedTargetsRootErrors(t *testing.T) {
	t.Run("missing make root names make root options", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/inspected", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "changed-targets: missing Makefile root; pass --make-root DIR or set DEVTOOL_REPO_ROOT\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("unreadable target list", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
				return nil, errors.New("make failed")
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "changed-targets: cannot read CHECK_TARGETS from /root/Makefile\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})
}

func TestRunChangedTargetsSelection(t *testing.T) {
	t.Run("local unborn head selects all", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
				return []string{"lint", "test"}, nil
			},
			headExists: func(context.Context, devtoolgit.Runner, string) bool { return false },
			selectAll: func(targets []string) []string {
				if fmt.Sprint(targets) != fmt.Sprint([]string{"lint", "test"}) {
					t.Fatalf("selectAll(%v)", targets)
				}
				return []string{"lint", "test"}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "lint\ntest\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("local head exists maps files", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
				return []string{"lint", "test"}, nil
			},
			headExists: func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(_ context.Context, _ devtoolgit.Runner, options changed.Options) ([]string, error) {
				if options.Repo != "/repo" || options.Mode != changed.Local || options.WithStatus {
					t.Fatalf("options = %+v", options)
				}
				return []string{"README.md"}, nil
			},
			mapTargets: func(files, allTargets []string) []string {
				if fmt.Sprint(files) != fmt.Sprint([]string{"README.md"}) ||
					fmt.Sprint(allTargets) != fmt.Sprint([]string{"lint", "test"}) {
					t.Fatalf("files=%v allTargets=%v", files, allTargets)
				}
				return []string{"docs-linkcheck"}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "docs-linkcheck\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("branch does not consult head existence", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
			files: func(_ context.Context, _ devtoolgit.Runner, options changed.Options) ([]string, error) {
				if options.Mode != changed.Branch || options.Base != "origin/main" {
					t.Fatalf("options = %+v", options)
				}
				return []string{"README.md"}, nil
			},
			mapTargets: func([]string, []string) []string { return []string{"docs-linkcheck"} },
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "branch"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "docs-linkcheck\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("branch unresolvable base selects all", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
				return []string{"lint", "test"}, nil
			},
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, changed.ErrUnresolvableBase
			},
			selectAll: func(targets []string) []string {
				if fmt.Sprint(targets) != fmt.Sprint([]string{"lint", "test"}) {
					t.Fatalf("selectAll(%v)", targets)
				}
				return []string{"lint", "test"}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "--base", "missing", "branch"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "lint\ntest\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.String() != "changed-files: cannot resolve base ref: missing\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("branch git failure propagates", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, &proc.Error{Stderr: "fatal: branch\n", ExitCode: 128}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "branch"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stderr.String() != "fatal: branch\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("local unresolvable base propagates as error", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
			headExists:   func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, changed.ErrUnresolvableBase
			},
			selectAll: func([]string) []string {
				t.Fatal("local ErrUnresolvableBase must not select all")
				return nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "" {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("local git failure propagates", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
			headExists:   func(context.Context, devtoolgit.Runner, string) bool { return true },
			files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
				return nil, &proc.Error{Stderr: "fatal: local\n", ExitCode: 9}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 9 {
			t.Fatalf("status = %d, want 9", status)
		}
		if stderr.String() != "fatal: local\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("empty mapping prints nothing", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
			fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
			headExists:   func(context.Context, devtoolgit.Runner, string) bool { return true },
			files:        func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) { return nil, nil },
			mapTargets:   func([]string, []string) []string { return nil },
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "" {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})
}

func TestRunChangedTargetsWorkingDirectoryError(t *testing.T) {
	withSeams(t, testSeams{
		getwd: func() (string, error) { return "", errors.New("gone") },
	})
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "local"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "changed-targets: cannot determine working directory: gone\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedTargetsDefaultsRepositoryToWorkingDirectory(t *testing.T) {
	var gotRepo string
	withSeams(t, testSeams{
		getwd:        func() (string, error) { return "/cwd", nil },
		isRepository: func(_ context.Context, _ devtoolgit.Runner, repo string) bool { gotRepo = repo; return true },
		fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
		headExists:   func(context.Context, devtoolgit.Runner, string) bool { return false },
		selectAll:    func([]string) []string { return []string{"lint"} },
	})
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-targets", "--make-root", "/root", "local"},
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if gotRepo != "/cwd" {
		t.Fatalf("repo = %q, want /cwd", gotRepo)
	}
}

func TestRunChangedHandlersCancelSilently(t *testing.T) {
	for _, args := range [][]string{
		{"changed-files", "--repo", "/repo", "branch"},
		{"changed-packages", "--repo", "/repo", "branch"},
		{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
		{"release-branch", "--repo", "/repo"},
	} {
		t.Run("pre-canceled "+args[0], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			withSeams(t, testSeams{})
			var stdout, stderr bytes.Buffer
			status := runContext(ctx, args, &stdout, &stderr, envMap())
			if status != 1 || stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf(
					"status=%d stdout=%q stderr=%q, want silent status 1",
					status,
					stdout.String(),
					stderr.String(),
				)
			}
		})
	}

	tests := []struct {
		name  string
		args  []string
		seams func(context.CancelFunc) testSeams
	}{
		{
			name: "changed-files branch during repository check",
			args: []string{"changed-files", "--repo", "/repo", "--base", "main", "branch"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool {
						cancel()
						return true
					},
				}
			},
		},
		{
			name: "changed-files branch during file discovery",
			args: []string{"changed-files", "--repo", "/repo", "--base", "main", "branch"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
					files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
						cancel()
						return nil, changed.ErrUnresolvableBase
					},
				}
			},
		},
		{
			name: "changed-packages branch during repository check",
			args: []string{"changed-packages", "--repo", "/repo", "--base", "main", "branch"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool {
						cancel()
						return true
					},
				}
			},
		},
		{
			name: "changed-packages branch during file discovery",
			args: []string{"changed-packages", "--repo", "/repo", "--base", "main", "branch"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
					packages: func(
						context.Context,
						devtoolgit.Runner,
						string,
						string,
						changed.Mode,
						...string,
					) ([]string, error) {
						cancel()
						return []string{"./..."}, nil
					},
				}
			},
		},
		{
			name: "changed-targets local during repository check",
			args: []string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool {
						cancel()
						return true
					},
				}
			},
		},
		{
			name: "changed-targets local during full target listing",
			args: []string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
					fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
						cancel()
						return []string{"lint"}, nil
					},
				}
			},
		},
		{
			name: "changed-targets local during head check",
			args: []string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
					fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
						return []string{"lint"}, nil
					},
					headExists: func(context.Context, devtoolgit.Runner, string) bool {
						cancel()
						return false
					},
					selectAll: func([]string) []string { return []string{"lint"} },
				}
			},
		},
		{
			name: "changed-targets branch during file discovery",
			args: []string{
				"changed-targets",
				"--repo", "/repo",
				"--make-root", "/root",
				"--base", "main",
				"branch",
			},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
					fullTargets: func(context.Context, proc.Runner, string, string) ([]string, error) {
						return []string{"lint"}, nil
					},
					files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
						cancel()
						return nil, changed.ErrUnresolvableBase
					},
					selectAll: func([]string) []string { return []string{"lint"} },
				}
			},
		},
		{
			name: "release-branch during branch lookup",
			args: []string{"release-branch", "--repo", "/repo"},
			seams: func(cancel context.CancelFunc) testSeams {
				return testSeams{
					latestBranch: func(
						context.Context,
						devtoolgit.Runner,
						string,
					) (release.Branch, bool, error) {
						cancel()
						return release.Branch{
							Major: "0",
							Minor: "1",
							Ref:   "refs/heads/release/0.1",
							Name:  "release/0.1",
						}, true, nil
					},
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			withSeams(t, tt.seams(cancel))
			var stdout, stderr bytes.Buffer
			status := runContext(ctx, tt.args, &stdout, &stderr, envMap())
			if status != 1 || stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf(
					"status=%d stdout=%q stderr=%q, want silent status 1",
					status,
					stdout.String(),
					stderr.String(),
				)
			}
		})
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
			name:   "make root rejected where unsupported files",
			args:   []string{"changed-files", "--make-root", "/root", "local"},
			status: 2,
			stderr: "changed-files: unknown argument: --make-root\n",
		},
		{
			name:   "make root rejected where unsupported packages",
			args:   []string{"changed-packages", "--make-root", "/root", "local"},
			status: 2,
			stderr: "changed-packages: unknown argument: --make-root\n",
		},
		{
			name:   "missing make root directory",
			args:   []string{"changed-targets", "--make-root"},
			status: 2,
			stderr: "changed-targets: --make-root needs a directory\n",
		},
		{
			name:   "status rejected where unsupported",
			args:   []string{"changed-packages", "--status", "local"},
			status: 2,
			stderr: "changed-packages: unknown argument: --status\n",
		},
		{
			name:   "missing tag list",
			args:   []string{"changed-packages", "--tags"},
			status: 2,
			stderr: "changed-packages: --tags needs a tag list\n",
		},
		{
			name:   "tags rejected where unsupported",
			args:   []string{"changed-files", "--tags", "integration", "local"},
			status: 2,
			stderr: "changed-files: unknown argument: --tags\n",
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

func TestRunReleaseBranch(t *testing.T) {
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

	t.Run("prints branch line", func(t *testing.T) {
		var gotRepo string
		withSeams(t, testSeams{
			latestBranch: func(_ context.Context, _ devtoolgit.Runner, repo string) (release.Branch, bool, error) {
				gotRepo = repo
				return release.Branch{
					Major: "0",
					Minor: "1",
					Ref:   "refs/heads/release/0.1",
					Name:  "release/0.1",
				}, true, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo", "/repo"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if gotRepo != "/repo" {
			t.Fatalf("repo = %q, want /repo", gotRepo)
		}
		if stdout.String() != "0 1 refs/heads/release/0.1 release/0.1\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("no release branch exits 1", func(t *testing.T) {
		withSeams(t, testSeams{
			latestBranch: func(context.Context, devtoolgit.Runner, string) (release.Branch, bool, error) {
				return release.Branch{}, false, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo", "/repo"}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout.String() != "" || stderr.String() != "" {
			t.Fatalf("stdout=%q stderr=%q, want empty", stdout.String(), stderr.String())
		}
	})

	t.Run("defaults to working directory", func(t *testing.T) {
		var gotRepo string
		withSeams(t, testSeams{
			getwd: func() (string, error) { return "/cwd", nil },
			latestBranch: func(_ context.Context, _ devtoolgit.Runner, repo string) (release.Branch, bool, error) {
				gotRepo = repo
				return release.Branch{}, false, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch"}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if gotRepo != "/cwd" {
			t.Fatalf("repo = %q, want /cwd", gotRepo)
		}
	})

	t.Run("working directory error", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd: func() (string, error) { return "", errors.New("gone") },
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "release-branch: cannot determine working directory: gone\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("git failure with stderr", func(t *testing.T) {
		withSeams(t, testSeams{
			latestBranch: func(context.Context, devtoolgit.Runner, string) (release.Branch, bool, error) {
				return release.Branch{}, false, &proc.Error{
					Stderr:   "fatal: bad repo\n",
					ExitCode: 128,
				}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo", "/repo"}, &stdout, &stderr, envMap())
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stderr.String() != "fatal: bad repo\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("git failure without stderr", func(t *testing.T) {
		withSeams(t, testSeams{
			latestBranch: func(context.Context, devtoolgit.Runner, string) (release.Branch, bool, error) {
				return release.Branch{}, false, errors.New("plain failure")
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo", "/repo"}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "" {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})
}

func TestRunOutputWriteErrors(t *testing.T) {
	writeErr := errors.New("write failed")
	tests := []struct {
		name string
		seam testSeams
		args []string
	}{
		{
			name: "changed-files",
			seam: testSeams{
				isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
				files: func(context.Context, devtoolgit.Runner, changed.Options) ([]string, error) {
					return []string{"a.go"}, nil
				},
			},
			args: []string{"changed-files", "--repo", "/repo", "local"},
		},
		{
			name: "changed-packages",
			seam: testSeams{
				isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
				packages: func(context.Context, devtoolgit.Runner, string, string, changed.Mode, ...string) ([]string, error) {
					return []string{"./pkg"}, nil
				},
			},
			args: []string{"changed-packages", "--repo", "/repo", "local"},
		},
		{
			name: "changed-targets",
			seam: testSeams{
				isRepository: func(context.Context, devtoolgit.Runner, string) bool { return true },
				fullTargets:  func(context.Context, proc.Runner, string, string) ([]string, error) { return []string{"lint"}, nil },
				headExists:   func(context.Context, devtoolgit.Runner, string) bool { return false },
				selectAll:    func([]string) []string { return []string{"lint"} },
			},
			args: []string{"changed-targets", "--repo", "/repo", "--make-root", "/root", "local"},
		},
		{
			name: "release-branch",
			seam: testSeams{
				latestBranch: func(context.Context, devtoolgit.Runner, string) (release.Branch, bool, error) {
					return release.Branch{
						Major: "0",
						Minor: "1",
						Ref:   "refs/heads/release/0.1",
						Name:  "release/0.1",
					}, true, nil
				},
			},
			args: []string{"release-branch", "--repo", "/repo"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withSeams(t, tt.seam)
			var stderr bytes.Buffer
			status := run(tt.args, failingWriter{err: writeErr}, &stderr, envMap())
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			want := tt.name + ": cannot write output: write failed\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

func TestRunRootHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		var stdout, stderr bytes.Buffer
		status := run([]string{arg}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("%s status = %d, want 0", arg, status)
		}
		for _, want := range []string{"backport-audit", "open-backport-pr", "journeys-summary", "check-docs", "docs-linkcheck", "brain-check", "rebase-status", "upstream-drift", "reviewed-releases", "new-changelog-fragment", "classify-changes", "cleanup-merged-branches", "ci-guards", "update-prs", "fetch-base", "coverage-patch", "check-base-merge", "check-deadcode", "check-changelog", "event-base", "exit"} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("%s stdout = %q, want %q", arg, stdout.String(), want)
			}
		}
		if stderr.Len() != 0 {
			t.Errorf("%s stderr = %q, want empty", arg, stderr.String())
		}
	}
}

func TestRunDirectSubcommandHelp(t *testing.T) {
	for _, command := range []string{
		"journeys-summary",
		"check-docs",
		"docs-linkcheck",
		"brain-check",
		"rebase-status",
		"upstream-drift",
		"new-changelog-fragment",
		"update-prs",
		"fetch-base",
		"coverage-patch",
		"check-base-merge",
		"check-deadcode",
		"check-changelog",
		"event-base",
	} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runContext(context.Background(), []string{command, "--help"}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
			}
			if stdout.Len() == 0 {
				t.Fatal("stdout is empty, want help")
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestParsePullRequestNumber(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
	}{
		{value: "1", want: 1},
		{value: "7", want: 7},
		{value: "9", want: 9},
		{value: "10", want: 10},
		{value: "99", want: 99},
	} {
		got, ok := parsePullRequestNumber(test.value)
		if !ok || got != test.want {
			t.Errorf("parsePullRequestNumber(%q) = (%d, %v), want (%d, true)", test.value, got, ok, test.want)
		}
	}
	for _, value := range []string{
		"", "0", "07", "7a", "7:", "7/", "-1", "+1", "a7", "1 ", "1.2", "7_",
		"999999999999999999999999999999999999",
	} {
		got, ok := parsePullRequestNumber(value)
		if ok || got != 0 {
			t.Errorf("parsePullRequestNumber(%q) = (%d, %v), want (0, false)", value, got, ok)
		}
	}
}

func TestParseEnvironmentIntegers(t *testing.T) {
	var stderr bytes.Buffer
	value, ok := parseEnvironmentInteger("9223372036854775807", "LIMIT", &stderr)
	if !ok || value != 9223372036854775807 {
		t.Fatalf("parseEnvironmentInteger(max int64) = (%d, %v), want (9223372036854775807, true)", value, ok)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	value, ok = parseEnvironmentInteger("not-a-number", "LIMIT", &stderr)
	if ok || value != 0 {
		t.Fatalf("parseEnvironmentInteger(invalid) = (%d, %v), want (0, false)", value, ok)
	}
	stderr.Reset()
	intValue, intOK := parseEnvironmentInt(func(string) string { return "not-a-number" }, "LIMIT", 0, &stderr)
	if intOK || intValue != 0 {
		t.Fatalf("parseEnvironmentInt(invalid) = (%d, %v), want (0, false)", intValue, intOK)
	}
}

func TestNowEpochDefault(t *testing.T) {
	before := time.Now().Unix()
	got := nowEpoch()
	after := time.Now().Unix()
	if got < before || got > after {
		t.Fatalf("nowEpoch() = %d, want between %d and %d", got, before, after)
	}
}

func TestRunBackportAudit(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help"} {
			withSeams(t, testSeams{})
			var stdout, stderr bytes.Buffer
			status := run([]string{"backport-audit", arg}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			if !strings.Contains(stdout.String(), "devtool backport-audit") {
				t.Errorf("%s stdout = %q", arg, stdout.String())
			}
		}
	})

	t.Run("unknown argument", func(t *testing.T) {
		withSeams(t, testSeams{})
		var stdout, stderr bytes.Buffer
		status := run([]string{"backport-audit", "bogus"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if want := "backport-audit: unexpected argument: bogus\n"; stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("defaults", func(t *testing.T) {
		var got backport.AuditOptions
		withSeams(t, testSeams{
			backportAudit: func(_ context.Context, options backport.AuditOptions, stdout, stderr io.Writer) int {
				got = options
				return 0
			},
			nowEpoch: func() int64 { return 1234 },
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"backport-audit"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		want := backport.AuditOptions{
			Repo: ".", DefaultBranch: "main", Label: "needs-backport",
			GraceSeconds: 7200, NowEpoch: 1234, PageLimit: 5000,
		}
		if got != want {
			t.Fatalf("options = %+v, want %+v", got, want)
		}
	})

	t.Run("env overrides", func(t *testing.T) {
		var got backport.AuditOptions
		withSeams(t, testSeams{
			backportAudit: func(_ context.Context, options backport.AuditOptions, stdout, stderr io.Writer) int {
				got = options
				return 0
			},
		})
		env := envValues(map[string]string{
			"BACKPORT_AUDIT_REPO":           "/repo",
			"BACKPORT_AUDIT_DEFAULT_BRANCH": "develop",
			"BACKPORT_AUDIT_LABEL":          "backport-me",
			"BACKPORT_AUDIT_GRACE_SECONDS":  "9",
			"BACKPORT_AUDIT_NOW":            "42",
			"BACKPORT_AUDIT_PAGE_LIMIT":     "7",
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"backport-audit"}, &stdout, &stderr, env)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		want := backport.AuditOptions{
			Repo: "/repo", DefaultBranch: "develop", Label: "backport-me",
			GraceSeconds: 9, NowEpoch: 42, PageLimit: 7,
		}
		if got != want {
			t.Fatalf("options = %+v, want %+v", got, want)
		}
	})

	t.Run("invalid env values", func(t *testing.T) {
		for _, name := range []string{
			"BACKPORT_AUDIT_GRACE_SECONDS",
			"BACKPORT_AUDIT_NOW",
			"BACKPORT_AUDIT_PAGE_LIMIT",
		} {
			withSeams(t, testSeams{})
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"backport-audit"}, &stdout, &stderr,
				envValues(map[string]string{name: "not-a-number"}),
			)
			if status != 2 {
				t.Fatalf("%s status = %d, want 2", name, status)
			}
			if !strings.Contains(stderr.String(), name) {
				t.Errorf("%s stderr = %q, want env var named", name, stderr.String())
			}
		}
		for _, name := range []string{"BACKPORT_AUDIT_GRACE_SECONDS", "BACKPORT_AUDIT_NOW", "BACKPORT_AUDIT_PAGE_LIMIT"} {
			withSeams(t, testSeams{})
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"backport-audit"}, &stdout, &stderr,
				envValues(map[string]string{name: "999999999999999999999999999999999999"}),
			)
			if status != 2 {
				t.Fatalf("%s overflow status = %d, want 2", name, status)
			}
			if !strings.Contains(stderr.String(), name) {
				t.Errorf("%s overflow stderr = %q, want env var named", name, stderr.String())
			}
		}
	})

	t.Run("propagates status", func(t *testing.T) {
		withSeams(t, testSeams{
			backportAudit: func(context.Context, backport.AuditOptions, io.Writer, io.Writer) int { return 7 },
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"backport-audit"}, &stdout, &stderr, envMap())
		if status != 7 {
			t.Fatalf("status = %d, want 7", status)
		}
	})
}

func TestRunOpenBackportPR(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help"} {
			withSeams(t, testSeams{})
			var stdout, stderr bytes.Buffer
			status := run([]string{"open-backport-pr", arg}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			if !strings.Contains(stdout.String(), "devtool open-backport-pr") {
				t.Errorf("%s stdout = %q", arg, stdout.String())
			}
		}
	})

	t.Run("missing argument", func(t *testing.T) {
		withSeams(t, testSeams{})
		var stdout, stderr bytes.Buffer
		status := run([]string{"open-backport-pr"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if want := "open-backport-pr: expected a pull request number\n"; stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("extra argument", func(t *testing.T) {
		withSeams(t, testSeams{})
		var stdout, stderr bytes.Buffer
		status := run([]string{"open-backport-pr", "7", "8"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if want := "open-backport-pr: expected a pull request number\n"; stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("invalid argument", func(t *testing.T) {
		for _, value := range []string{"0", "7a", "-1", "07", "999999999999999999999999999999999999"} {
			withSeams(t, testSeams{})
			var stdout, stderr bytes.Buffer
			status := run([]string{"open-backport-pr", value}, &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("%q status = %d, want 2", value, status)
			}
			want := "open-backport-pr: expected a pull request number: " + value + "\n"
			if stderr.String() != want {
				t.Fatalf("%q stderr = %q, want %q", value, stderr.String(), want)
			}
		}
	})

	t.Run("defaults", func(t *testing.T) {
		var gotOptions backport.OpenOptions
		var gotNumber int
		withSeams(t, testSeams{
			backportOpen: func(_ context.Context, options backport.OpenOptions, number int, stdout, stderr io.Writer) int {
				gotOptions = options
				gotNumber = number
				return 0
			},
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"open-backport-pr", "7"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		want := backport.OpenOptions{Repo: ".", BranchPrefix: "backport/"}
		if gotOptions != want || gotNumber != 7 {
			t.Fatalf("options=%+v number=%d, want %+v 7", gotOptions, gotNumber, want)
		}
	})

	t.Run("env overrides", func(t *testing.T) {
		var gotOptions backport.OpenOptions
		withSeams(t, testSeams{
			backportOpen: func(_ context.Context, options backport.OpenOptions, number int, stdout, stderr io.Writer) int {
				gotOptions = options
				return 0
			},
		})
		env := envValues(map[string]string{
			"BACKPORT_REPO":           "/repo",
			"BACKPORT_RELEASE_BRANCH": "release/1.2",
			"BACKPORT_BRANCH_PREFIX":  "port/",
			"BACKPORT_TRACKER_ISSUE":  "42",
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"open-backport-pr", "7"}, &stdout, &stderr, env)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		want := backport.OpenOptions{
			Repo: "/repo", ReleaseBranch: "release/1.2", BranchPrefix: "port/", TrackerIssue: "42",
		}
		if gotOptions != want {
			t.Fatalf("options = %+v, want %+v", gotOptions, want)
		}
	})

	t.Run("propagates status", func(t *testing.T) {
		withSeams(t, testSeams{
			backportOpen: func(context.Context, backport.OpenOptions, int, io.Writer, io.Writer) int { return 3 },
		})
		var stdout, stderr bytes.Buffer
		status := run([]string{"open-backport-pr", "7"}, &stdout, &stderr, envMap())
		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
	})
}

func TestCommandHonorsCancellation(t *testing.T) {
	for _, command := range []string{
		"backport-audit",
		"open-backport-pr",
		"pr-review-state",
		"pr-review-record",
		"pr-review-resolve",
		"pr-review-gate",
		"coderabbit-allowance",
		"request-coderabbit",
		"request-coderabbit-review",
		"wait-for-checks",
		"wait-for-review",
		"wait-for-greptile",
		"enqueue-pr",
		"reviewed-releases",
		"update-prs",
	} {
		if !commandHonorsCancellation([]string{command}) {
			t.Errorf("%s does not honor cancellation", command)
		}
	}
	for _, args := range [][]string{
		nil,
		{""},
		{"--help"},
		{"changed-files"},
		{"changed-packages"},
		{"changed-targets"},
		{"release-branch"},
		{"journeys-summary"},
		{"check-docs"},
		{"docs-linkcheck"},
		{"brain-check"},
		{"rebase-status"},
		{"upstream-drift"},
		{"new-changelog-fragment"},
		{"classify-changes"},
		{"ci-guards"},
		{"fetch-base"},
		{"coverage-patch"},
		{"check-base-merge"},
		{"check-deadcode"},
		{"check-changelog"},
		{"event-base"},
		{"unknown"},
	} {
		if commandHonorsCancellation(args) {
			t.Errorf("args %v unexpectedly honor cancellation", args)
		}
	}
}

func TestCommandCancelsChildrenOnSignal(t *testing.T) {
	for _, command := range []string{
		changedFilesCommand,
		changedPackagesCommand,
		changedTargetsCommand,
		releaseBranchCommand,
		"rebase-status",
		"upstream-drift",
		"new-changelog-fragment",
		"cleanup-merged-branches",
		"ci-guards",
		"fetch-base",
		"coverage-patch",
		"check-base-merge",
		"check-deadcode",
		"event-base",
	} {
		if !commandCancelsChildrenOnSignal([]string{command}) {
			t.Errorf("%s does not cancel its children on signal", command)
		}
	}
	for _, args := range [][]string{nil, {}, {"--help"}, {"bogus"}} {
		if commandCancelsChildrenOnSignal(args) {
			t.Errorf("args %v unexpectedly cancel children on signal", args)
		}
	}
}

func TestRunEntry(t *testing.T) {
	t.Run("non-cancellation-aware command runs directly", func(t *testing.T) {
		notifyCalled := false
		var stdout, stderr bytes.Buffer
		status := runEntry(
			[]string{"bogus"},
			&stdout,
			&stderr,
			envMap(),
			func(chan<- os.Signal, ...os.Signal) { notifyCalled = true },
			func(chan<- os.Signal) { t.Error("stop called for a direct command") },
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if notifyCalled {
			t.Error("signal notify was registered for a direct command")
		}
		if stderr.String() != "devtool: unknown subcommand: bogus\n" {
			t.Errorf("stderr = %q", stderr.String())
		}
	})

	t.Run("cancellation-aware command runs through the signal wrapper", func(t *testing.T) {
		var capture waitForReviewCapture
		capture.status = 7
		stubWaitForReview(t, &capture)
		var registered []os.Signal
		stopCalled := false
		var stdout, stderr bytes.Buffer
		status := runEntry(
			[]string{"wait-for-review", "42", waitForReviewTestHead},
			&stdout,
			&stderr,
			envMap(),
			func(_ chan<- os.Signal, signals ...os.Signal) { registered = signals },
			func(chan<- os.Signal) { stopCalled = true },
		)
		if status != 7 {
			t.Fatalf("status = %d, want 7", status)
		}
		if !stopCalled {
			t.Error("stopCalled = false, want true")
		}
		for _, wantSignal := range []os.Signal{syscall.SIGTERM, os.Interrupt, syscall.SIGHUP} {
			if !slices.Contains(registered, wantSignal) {
				t.Errorf("registered signals = %v, want %v", registered, wantSignal)
			}
		}
	})
}

func TestRunContextThreadsContextToCancellationAwareCommands(t *testing.T) {
	head := strings.Repeat("a", 40)
	type contextKey struct{}
	cases := []struct {
		name    string
		args    []string
		install func(*testing.T, func(context.Context))
	}{
		{
			name: "backport-audit",
			args: []string{"backport-audit"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &backportAudit, func(
					ctx context.Context,
					_ backport.AuditOptions,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "open-backport-pr",
			args: []string{"open-backport-pr", "7"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &backportOpen, func(
					ctx context.Context,
					_ backport.OpenOptions,
					_ int,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "pr-review-state",
			args: []string{"pr-review-state", "12"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &prReviewState, func(
					ctx context.Context,
					_ prreview.StateOptions,
					_ prreview.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "pr-review-record",
			args: []string{"pr-review-record", "42", "delegated", head, "--body-file", "body.md"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &prReviewRecord, func(
					ctx context.Context,
					_ prreview.RecordOptions,
					_ prreview.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "pr-review-resolve",
			args: []string{"pr-review-resolve", "42", "PRRT_1", "--reply", "fixed"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &prReviewResolve, func(
					ctx context.Context,
					_ prreview.ResolveOptions,
					_ prreview.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "pr-review-gate",
			args: []string{"pr-review-gate", "42"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &prReviewGate, func(
					ctx context.Context,
					_ prreview.GateOptions,
					_ prreview.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "coderabbit-allowance",
			args: []string{"coderabbit-allowance"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &coderabbitAllowance, func(
					ctx context.Context,
					_ coderabbit.Deps,
					_, _ io.Writer,
				) (coderabbit.AllowanceResult, int) {
					record(ctx)
					var result coderabbit.AllowanceResult
					return result, 0
				})
			},
		},
		{
			name: "request-coderabbit",
			args: []string{"request-coderabbit", "42"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &coderabbitRequest, func(
					ctx context.Context,
					_ coderabbit.RequestOptions,
					_ coderabbit.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "request-coderabbit-review",
			args: []string{"request-coderabbit-review", "--once"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &requestCoderabbitReview, func(
					ctx context.Context,
					_ coderabbit.RequestReviewOptions,
					_ coderabbit.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "wait-for-checks",
			args: []string{"wait-for-checks", "42", head},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &waitForChecks, func(
					ctx context.Context,
					_ checks.Options,
					_ checks.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "wait-for-greptile",
			args: []string{"wait-for-greptile", "42", head},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &waitForGreptile, func(
					ctx context.Context,
					_ prreview.WaitGreptileOptions,
					_ prreview.RecordEvaluator,
					_ prreview.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
		{
			name: "enqueue-pr",
			args: []string{"enqueue-pr", "42"},
			install: func(t *testing.T, record func(context.Context)) {
				stub(t, &enqueuePR, func(
					ctx context.Context,
					_ enqueue.Options,
					_ enqueue.Deps,
					_, _ io.Writer,
				) int {
					record(ctx)
					return 0
				})
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sentinel := context.WithValue(context.Background(), contextKey{}, testCase.name)
			called := false
			testCase.install(t, func(ctx context.Context) {
				called = true
				if got := ctx.Value(contextKey{}); got != testCase.name {
					t.Errorf("context marker = %v, want %s", got, testCase.name)
				}
			})
			var stdout, stderr bytes.Buffer
			status := runContext(sentinel, testCase.args, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if !called {
				t.Fatal("command seam was not called")
			}
		})
	}
}

type testSignal string

func (s testSignal) String() string { return string(s) }
func (s testSignal) Signal()        {}

func TestRunCancellationAware(t *testing.T) {
	t.Run("no signal returns the command status", func(t *testing.T) {
		var capture waitForReviewCapture
		capture.status = 7
		stubWaitForReview(t, &capture)
		var signals chan<- os.Signal
		stopCalled := false
		var stdout, stderr bytes.Buffer
		status := runCancellationAware(
			[]string{"wait-for-review", "42", waitForReviewTestHead},
			&stdout, &stderr, envMap(),
			func(ch chan<- os.Signal, _ ...os.Signal) { signals = ch },
			func(chan<- os.Signal) { stopCalled = true },
		)
		if status != 7 || !stopCalled || signals == nil {
			t.Fatalf("status = %d stopCalled = %v signals = %v", status, stopCalled, signals)
		}
	})

	for _, tc := range []struct {
		name   string
		signal os.Signal
		want   int
	}{
		{"SIGTERM", syscall.SIGTERM, 143},
		{"SIGINT", syscall.SIGINT, 130},
		{"SIGHUP", syscall.SIGHUP, 129},
		{"custom signal", testSignal("custom"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			stub(t, &waitForReview, func(
				ctx context.Context,
				_ prreview.WaitOptions,
				_ prreview.GateEvaluator,
				_ prreview.Deps,
				_, _ io.Writer,
			) int {
				close(started)
				<-ctx.Done()
				return 1
			})
			var signalChannel chan<- os.Signal
			results := make(chan int, 1)
			go func() {
				var stdout, stderr bytes.Buffer
				results <- runCancellationAware(
					[]string{"wait-for-review", "42", waitForReviewTestHead},
					&stdout, &stderr, envMap(),
					func(ch chan<- os.Signal, _ ...os.Signal) { signalChannel = ch },
					func(chan<- os.Signal) {},
				)
			}()
			<-started
			signalChannel <- tc.signal
			select {
			case got := <-results:
				if got != tc.want {
					t.Fatalf("status = %d, want %d", got, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("runCancellationAware did not return after signal")
			}
		})
	}

	t.Run("signal waits for command cleanup", func(t *testing.T) {
		started := make(chan struct{})
		cleanupEntered := make(chan struct{})
		releaseCleanup := make(chan struct{})
		stub(t, &waitForReview, func(
			ctx context.Context,
			_ prreview.WaitOptions,
			_ prreview.GateEvaluator,
			_ prreview.Deps,
			_, _ io.Writer,
		) int {
			close(started)
			<-ctx.Done()
			close(cleanupEntered)
			<-releaseCleanup
			return 1
		})
		var signalChannel chan<- os.Signal
		results := make(chan int, 1)
		go func() {
			var stdout, stderr bytes.Buffer
			results <- runCancellationAware(
				[]string{"wait-for-review", "42", waitForReviewTestHead},
				&stdout, &stderr, envMap(),
				func(ch chan<- os.Signal, _ ...os.Signal) { signalChannel = ch },
				func(chan<- os.Signal) {},
			)
		}()
		<-started
		signalChannel <- syscall.SIGTERM
		<-cleanupEntered
		select {
		case got := <-results:
			t.Fatalf("status = %d returned before command cleanup finished", got)
		case <-time.After(100 * time.Millisecond):
		}
		close(releaseCleanup)
		select {
		case got := <-results:
			if got != 143 {
				t.Fatalf("status = %d, want 143", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("runCancellationAware did not return after cleanup")
		}
	})

	t.Run("pending signal after result wins", func(t *testing.T) {
		var capture waitForReviewCapture
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := runCancellationAware(
			[]string{"wait-for-review", "42", waitForReviewTestHead},
			&stdout, &stderr, envMap(),
			func(chan<- os.Signal, ...os.Signal) {},
			func(ch chan<- os.Signal) { ch <- syscall.SIGTERM },
		)
		if status != 143 {
			t.Fatalf("status = %d, want 143", status)
		}
	})

	t.Run("pending non-system signal falls back to result", func(t *testing.T) {
		var capture waitForReviewCapture
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := runCancellationAware(
			[]string{"wait-for-review", "42", waitForReviewTestHead},
			&stdout, &stderr, envMap(),
			func(chan<- os.Signal, ...os.Signal) {},
			func(ch chan<- os.Signal) { ch <- testSignal("custom") },
		)
		if status != 1 {
			t.Fatalf("status = %d, want fallback signal status 1", status)
		}
	})
}
