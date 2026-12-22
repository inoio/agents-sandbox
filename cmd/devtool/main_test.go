package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/changed"
	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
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
	isRepository func(string) bool
	headExists   func(string) bool
	topLevel     func(string) (string, error)
	stderr       func(error) string
	exitStatus   func(error) int
	files        func(changed.Options) ([]string, error)
	packages     func(string, string, changed.Mode) ([]string, error)
	fullTargets  func(string, string) ([]string, error)
	mapTargets   func([]string, []string) []string
	selectAll    func([]string) []string
	latestBranch func(string) (release.Branch, bool, error)
	getwd        func() (string, error)
}

func withSeams(t *testing.T, seams testSeams) {
	t.Helper()
	if seams.isRepository == nil {
		seams.isRepository = func(string) bool { panic("unexpected gitIsRepository call") }
	}
	if seams.headExists == nil {
		seams.headExists = func(string) bool { panic("unexpected gitHeadExists call") }
	}
	if seams.topLevel == nil {
		seams.topLevel = func(string) (string, error) { panic("unexpected gitTopLevel call") }
	}
	if seams.stderr == nil {
		seams.stderr = devtoolgit.Stderr
	}
	if seams.exitStatus == nil {
		seams.exitStatus = devtoolgit.ExitStatus
	}
	if seams.files == nil {
		seams.files = func(changed.Options) ([]string, error) { panic("unexpected changedFiles call") }
	}
	if seams.packages == nil {
		seams.packages = func(string, string, changed.Mode) ([]string, error) {
			panic("unexpected changedPackages call")
		}
	}
	if seams.fullTargets == nil {
		seams.fullTargets = func(string, string) ([]string, error) { panic("unexpected changedFullTargets call") }
	}
	if seams.mapTargets == nil {
		seams.mapTargets = changed.MapTargets
	}
	if seams.selectAll == nil {
		seams.selectAll = changed.SelectAll
	}
	if seams.latestBranch == nil {
		seams.latestBranch = func(string) (release.Branch, bool, error) {
			panic("unexpected releaseLatestBranch call")
		}
	}
	if seams.getwd == nil {
		seams.getwd = func() (string, error) { panic("unexpected workingDirectory call") }
	}
	stub(t, &gitIsRepository, seams.isRepository)
	stub(t, &gitHeadExists, seams.headExists)
	stub(t, &gitTopLevel, seams.topLevel)
	stub(t, &gitStderr, seams.stderr)
	stub(t, &gitExitStatus, seams.exitStatus)
	stub(t, &changedFiles, seams.files)
	stub(t, &changedPackages, seams.packages)
	stub(t, &changedFullTargets, seams.fullTargets)
	stub(t, &changedMapTargets, seams.mapTargets)
	stub(t, &changedSelectAll, seams.selectAll)
	stub(t, &releaseLatestBranch, seams.latestBranch)
	stub(t, &workingDirectory, seams.getwd)
}

func envMap() func(string) string {
	return func(string) string { return "" }
}

func envValues(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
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
			wantContent: "The Makefile root is never derived from --repo.",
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
			isRepository: func(repo string) bool {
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
			isRepository: func(string) bool { return true },
			files: func(changed.Options) ([]string, error) {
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
			isRepository: func(string) bool { return true },
			files: func(options changed.Options) ([]string, error) {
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
			isRepository: func(repo string) bool { gotRepo = repo; return true },
			files: func(changed.Options) ([]string, error) {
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
			isRepository: func(string) bool { return true },
			files: func(changed.Options) ([]string, error) {
				return nil, &devtoolgit.CommandError{Stderr: "fatal: bad index\n", ExitCode: 128}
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
			isRepository: func(string) bool { return true },
			files: func(changed.Options) ([]string, error) {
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
			isRepository: func(repo string) bool {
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
		withSeams(t, testSeams{
			isRepository: func(string) bool { return true },
			packages: func(repo, base string, mode changed.Mode) ([]string, error) {
				gotRepo, gotBase, gotMode = repo, base, mode
				return []string{"./pkg"}, nil
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-packages", "--repo", "/repo", "--base", "main", "branch"},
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
	})

	t.Run("defaults repository to working directory", func(t *testing.T) {
		var gotRepo string
		withSeams(t, testSeams{
			getwd:        func() (string, error) { return "/cwd", nil },
			isRepository: func(string) bool { return true },
			packages: func(repo, _ string, _ changed.Mode) ([]string, error) {
				gotRepo = repo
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
			isRepository: func(string) bool { return true },
			packages: func(string, string, changed.Mode) ([]string, error) {
				return nil, &devtoolgit.CommandError{Stderr: "fatal: bad index\n", ExitCode: 128}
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
			isRepository: func(string) bool { return true },
			packages: func(string, string, changed.Mode) ([]string, error) {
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
			isRepository: func(repo string) bool {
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
			isRepository: func(string) bool { return true },
			fullTargets: func(root, makeCommand string) ([]string, error) {
				if root != "/explicit" || makeCommand != "gmake" {
					t.Fatalf("fullTargets(%q, %q), want (/explicit, gmake)", root, makeCommand)
				}
				return []string{"lint", "test"}, nil
			},
			headExists: func(string) bool { return false },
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
			isRepository: func(string) bool { return true },
			fullTargets: func(root, makeCommand string) ([]string, error) {
				if root != "/env" || makeCommand != "gmake" {
					t.Fatalf("fullTargets(%q, %q), want (/env, gmake)", root, makeCommand)
				}
				return []string{"lint"}, nil
			},
			headExists: func(string) bool { return false },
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

	t.Run("working directory top level is the make root not repo", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd: func() (string, error) { return "/caller", nil },
			topLevel: func(repo string) (string, error) {
				if repo != "/caller" {
					t.Fatalf("TopLevel(%q), want /caller", repo)
				}
				return "/trusted", nil
			},
			isRepository: func(repo string) bool {
				if repo != "/inspected" {
					t.Fatalf("isRepository(%q), want /inspected", repo)
				}
				return true
			},
			fullTargets: func(root, _ string) ([]string, error) {
				if root != "/trusted" {
					t.Fatalf("fullTargets root = %q, want /trusted", root)
				}
				return []string{"lint", "test"}, nil
			},
			headExists: func(string) bool { return true },
			files: func(options changed.Options) ([]string, error) {
				if options.Repo != "/inspected" || options.Mode != changed.Local {
					t.Fatalf("files options = %+v", options)
				}
				return []string{"README.md"}, nil
			},
			mapTargets: func(files, allTargets []string) []string {
				if fmt.Sprint(files) != fmt.Sprint([]string{"README.md"}) {
					t.Fatalf("files = %v", files)
				}
				if fmt.Sprint(allTargets) != fmt.Sprint([]string{"lint", "test"}) {
					t.Fatalf("allTargets = %v", allTargets)
				}
				return []string{"docs-linkcheck"}
			},
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", "/inspected", "local"},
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
}

func TestRunChangedTargetsRootErrors(t *testing.T) {
	t.Run("top level error names make root options", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd:        func() (string, error) { return "/caller", nil },
			topLevel:     func(string) (string, error) { return "/stale", errors.New("not a repo") },
			isRepository: func(string) bool { return true },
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
		want := "changed-targets: cannot resolve the Makefile root from working directory /caller; " +
			"pass --make-root DIR or set DEVTOOL_REPO_ROOT\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("empty top level names make root options", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd:        func() (string, error) { return "/caller", nil },
			topLevel:     func(string) (string, error) { return "", nil },
			isRepository: func(string) bool { return true },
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
		if !strings.Contains(stderr.String(), "pass --make-root DIR or set DEVTOOL_REPO_ROOT") {
			t.Fatalf("stderr = %q, want actionable hint", stderr.String())
		}
	})

	t.Run("working directory error while resolving make root", func(t *testing.T) {
		withSeams(t, testSeams{
			getwd:        func() (string, error) { return "", errors.New("gone") },
			isRepository: func(string) bool { return true },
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
		want := "changed-targets: cannot determine the working directory to locate the Makefile root: gone; " +
			"pass --make-root DIR or set DEVTOOL_REPO_ROOT\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("unreadable target list", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(string) bool { return true },
			fullTargets: func(string, string) ([]string, error) {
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint", "test"}, nil },
			headExists:   func(string) bool { return false },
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint", "test"}, nil },
			headExists:   func(string) bool { return true },
			files: func(options changed.Options) ([]string, error) {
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint"}, nil },
			files: func(options changed.Options) ([]string, error) {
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint", "test"}, nil },
			files: func(changed.Options) ([]string, error) {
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
	})

	t.Run("branch git failure propagates", func(t *testing.T) {
		withSeams(t, testSeams{
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint"}, nil },
			files: func(changed.Options) ([]string, error) {
				return nil, &devtoolgit.CommandError{Stderr: "fatal: branch\n", ExitCode: 128}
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint"}, nil },
			headExists:   func(string) bool { return true },
			files: func(changed.Options) ([]string, error) {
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint"}, nil },
			headExists:   func(string) bool { return true },
			files: func(changed.Options) ([]string, error) {
				return nil, &devtoolgit.CommandError{Stderr: "fatal: local\n", ExitCode: 9}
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
			isRepository: func(string) bool { return true },
			fullTargets:  func(string, string) ([]string, error) { return []string{"lint"}, nil },
			headExists:   func(string) bool { return true },
			files:        func(changed.Options) ([]string, error) { return nil, nil },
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
		isRepository: func(repo string) bool { gotRepo = repo; return true },
		fullTargets:  func(string, string) ([]string, error) { return []string{"lint"}, nil },
		headExists:   func(string) bool { return false },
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
			latestBranch: func(repo string) (release.Branch, bool, error) {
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
			latestBranch: func(string) (release.Branch, bool, error) {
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
			latestBranch: func(repo string) (release.Branch, bool, error) {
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
			latestBranch: func(string) (release.Branch, bool, error) {
				return release.Branch{}, false, &devtoolgit.CommandError{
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
			latestBranch: func(string) (release.Branch, bool, error) {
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
