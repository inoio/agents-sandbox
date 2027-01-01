package changed

import (
	"context"
	"errors"
	"go/build"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type fakeGitRunner struct {
	run func(repo string, args []string) (string, error)
}

func (runner fakeGitRunner) Run(_ context.Context, repo string, args ...string) (string, error) {
	return runner.run(repo, args)
}

func (fakeGitRunner) RunInput(context.Context, string, string, ...string) (string, error) {
	panic("unexpected RunInput call")
}

func stubGit(t *testing.T, handler func(repo string, args ...string) (string, error)) devtoolgit.Runner {
	t.Helper()
	return fakeGitRunner{run: func(repo string, args []string) (string, error) {
		return handler(repo, args...)
	}}
}

func stubMake(handler func(ctx context.Context, name string, args, env []string) (string, error)) proc.RunnerFunc {
	return func(ctx context.Context, argv []string, opts proc.Options) (proc.Output, error) {
		if len(argv) == 0 {
			return proc.Output{}, errors.New("empty make argv")
		}
		output, err := handler(ctx, argv[0], argv[1:], opts.Env)
		return proc.Output{Stdout: output}, err
	}
}

func gitKey(args []string) string {
	return strings.Join(args, " ")
}

type localGitFixture struct {
	headExists      bool
	diffOutput      string
	diffErr         error
	untrackedOutput string
	untrackedErr    error
	recordRepo      *string
	recordDiff      *bool
	recordDiffArgs  *[]string
}

func stubLocalGit(t *testing.T, fixture localGitFixture) devtoolgit.Runner {
	t.Helper()
	return stubGit(t, func(repo string, args ...string) (string, error) {
		if fixture.recordRepo != nil {
			*fixture.recordRepo = repo
		}
		switch gitKey(args) {
		case "rev-parse --verify --quiet HEAD":
			if fixture.headExists {
				return "abc\n", nil
			}
			return "", errors.New("unborn")
		case "diff --no-renames --name-only HEAD", "diff --no-renames --name-status HEAD":
			if fixture.recordDiff != nil {
				*fixture.recordDiff = true
			}
			if fixture.recordDiffArgs != nil {
				*fixture.recordDiffArgs = slices.Clone(args)
			}
			return fixture.diffOutput, fixture.diffErr
		case "ls-files --others --exclude-standard":
			return fixture.untrackedOutput, fixture.untrackedErr
		default:
			t.Fatalf("unexpected git command: %v", args)
			return "", nil
		}
	})
}

type branchGitFixture struct {
	base            string
	mergeBaseOutput string
	mergeBaseErr    error
	diffOutput      string
	diffErr         error
	untrackedOutput string
}

func stubBranchGit(t *testing.T, fixture branchGitFixture) devtoolgit.Runner {
	t.Helper()
	if fixture.base == "" {
		fixture.base = "main"
	}
	return stubGit(t, func(_ string, args ...string) (string, error) {
		switch gitKey(args) {
		case "merge-base " + fixture.base + " HEAD":
			return strings.TrimRight(fixture.mergeBaseOutput, "\n"), fixture.mergeBaseErr
		case "diff --no-renames --name-only basehash":
			return fixture.diffOutput, fixture.diffErr
		case "diff --no-renames --name-status basehash", "ls-files --others --exclude-standard":
			return fixture.untrackedOutput, nil
		default:
			t.Fatalf("unexpected git command: %v", args)
			return "", nil
		}
	})
}

func TestFiles(t *testing.T) {
	t.Run("local modified and untracked", func(t *testing.T) {
		var repoSeen string
		var diffSeen bool
		runner := stubLocalGit(t, localGitFixture{
			headExists:      true,
			diffOutput:      "internal/foo/foo.go\n",
			untrackedOutput: "internal/new.go\n",
			recordRepo:      &repoSeen,
			recordDiff:      &diffSeen,
		})
		got, err := Files(context.Background(), runner, Options{Repo: "/repo", Mode: Local})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "internal/foo/foo.go", "internal/new.go")
		if repoSeen != "/repo" {
			t.Fatalf("repo = %q, want /repo", repoSeen)
		}
		if !diffSeen {
			t.Fatal("diff command was not run")
		}
	})

	t.Run("status prefixes modified deleted and untracked", func(t *testing.T) {
		var diffArgs []string
		runner := stubLocalGit(t, localGitFixture{
			headExists:      true,
			diffOutput:      "M\tinternal/foo/foo.go\nD\tdocs/guide.md\n",
			untrackedOutput: "internal/new.go\n",
			recordDiffArgs:  &diffArgs,
		})
		got, err := Files(context.Background(), runner, Options{Repo: "/repo", Mode: Local, WithStatus: true})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got,
			"M\tinternal/foo/foo.go",
			"D\tdocs/guide.md",
			"??\tinternal/new.go",
		)
		want := []string{"diff", "--no-renames", "--name-status", "HEAD"}
		if diff := cmp.Diff(want, diffArgs); diff != "" {
			t.Fatalf("diff args = %v, want %v (-want +got):\n%s", diffArgs, want, diff)
		}
	})

	t.Run("branch uses merge base", func(t *testing.T) {
		runner := stubBranchGit(t, branchGitFixture{
			mergeBaseOutput: "basehash\n",
			diffOutput:      "internal/extra.go\ninternal/foo/foo.go\n",
		})
		got, err := Files(context.Background(), runner, Options{Repo: "/repo", Base: "main", Mode: Branch})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "internal/extra.go", "internal/foo/foo.go")
	})

	t.Run("branch merge base error is ErrUnresolvableBase", func(t *testing.T) {
		runner := stubBranchGit(t, branchGitFixture{
			base:            "no-such-ref",
			mergeBaseOutput: "nonempty despite error",
			mergeBaseErr:    errors.New("boomerang"),
		})
		_, err := Files(context.Background(), runner, Options{Repo: "/repo", Base: "no-such-ref", Mode: Branch})
		if !errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want ErrUnresolvableBase", err)
		}
	})

	t.Run("branch empty merge base is ErrUnresolvableBase", func(t *testing.T) {
		runner := stubBranchGit(t, branchGitFixture{})
		_, err := Files(context.Background(), runner, Options{Repo: "/repo", Base: "main", Mode: Branch})
		if !errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want ErrUnresolvableBase", err)
		}
	})

	t.Run("branch diff failure is returned", func(t *testing.T) {
		diffErr := errors.New("diff failed")
		runner := stubBranchGit(t, branchGitFixture{
			mergeBaseOutput: "basehash\n",
			diffErr:         diffErr,
		})
		_, err := Files(context.Background(), runner, Options{Repo: "/repo", Base: "main", Mode: Branch})
		if !errors.Is(err, diffErr) {
			t.Fatalf("err = %v, want diff failure", err)
		}
		if errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want the git failure rather than ErrUnresolvableBase", err)
		}
	})

	t.Run("branch cancellation is a context error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		runner := stubGit(t, func(_ string, args ...string) (string, error) {
			if gitKey(args) != "merge-base main HEAD" {
				t.Fatalf("unexpected git command: %v", args)
			}
			cancel()
			return "", context.Canceled
		})
		_, err := Files(ctx, runner, Options{Repo: "/repo", Base: "main", Mode: Branch})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want context.Canceled rather than ErrUnresolvableBase", err)
		}
	})

	t.Run("local diff failure is returned", func(t *testing.T) {
		diffErr := errors.New("diff failed")
		runner := stubLocalGit(t, localGitFixture{headExists: true, diffErr: diffErr})
		if _, err := Files(
			context.Background(),
			runner,
			Options{Repo: "/repo", Mode: Local},
		); !errors.Is(
			err,
			diffErr,
		) {
			t.Fatalf("err = %v, want diff failure", err)
		}
	})

	t.Run("unborn local head lists untracked", func(t *testing.T) {
		runner := stubLocalGit(t, localGitFixture{
			headExists:      false,
			untrackedOutput: "new.go\n",
		})
		got, err := Files(context.Background(), runner, Options{Repo: "/repo", Mode: Local})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "new.go")
	})

	t.Run("untracked listing failure is returned", func(t *testing.T) {
		lsErr := errors.New("ls-files failed")
		runner := stubLocalGit(t, localGitFixture{headExists: false, untrackedErr: lsErr})
		if _, err := Files(context.Background(), runner, Options{Repo: "/repo", Mode: Local}); !errors.Is(err, lsErr) {
			t.Fatalf("err = %v, want ls-files failure", err)
		}
	})

	t.Run("empty output is nil", func(t *testing.T) {
		runner := stubLocalGit(t, localGitFixture{headExists: true})
		got, err := Files(context.Background(), runner, Options{Repo: "/repo", Mode: Local})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		if got != nil {
			t.Fatalf("Files = %#v, want nil", got)
		}
	})

	t.Run("unknown mode is rejected", func(t *testing.T) {
		runner := stubGit(t, func(_ string, args ...string) (string, error) {
			t.Fatalf("unexpected git command: %v", args)
			return "", nil
		})
		_, err := Files(context.Background(), runner, Options{Repo: "/repo", Mode: Mode("bogus")})
		if err == nil || !strings.Contains(err.Error(), "unknown mode: bogus") {
			t.Fatalf("err = %v, want unknown mode", err)
		}
	})
}

func TestMapTargets(t *testing.T) {
	all := []string{"validate-fmt", "lint", "lint-changed", "test", "compile-all", "fallback-only"}
	goTargets := []string{"compile-changed", "lint-changed", "test-changed", "validate-fmt"}
	moduleTargets := []string{"compile-all", "lint", "test", "validate-fmt"}
	fullImageTargets := []string{
		"compile-all",
		"lint",
		"shell-portability",
		"shellcheck",
		"test",
		"validate-fmt",
	}
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{name: "no files returns nil", files: nil, want: nil},
		{
			name:  "go file under internal",
			files: []string{"internal/foo/foo.go"},
			want:  []string{"compile-changed", "docs-linkcheck", "lint-changed", "test-changed", "validate-fmt"},
		},
		{
			name:  "go file outside cmd and internal",
			files: []string{"pkg/foo.go"},
			want:  goTargets,
		},
		{
			name:  "cmd go file unions docs",
			files: []string{"cmd/app/main.go"},
			want:  []string{"compile-changed", "docs-linkcheck", "lint-changed", "test-changed", "validate-fmt"},
		},
		{
			name:  "module input drops scoped lint",
			files: []string{"go.mod", "internal/foo/foo.go"},
			want:  []string{"compile-all", "docs-linkcheck", "lint", "test", "validate-fmt"},
		},
		{name: "go.sum selects module targets", files: []string{"go.sum"}, want: moduleTargets},
		{name: "golangci config selects module targets", files: []string{".golangci.yml"}, want: moduleTargets},
		{name: "root markdown selects docs", files: []string{"README.md"}, want: []string{"docs-linkcheck"}},
		{name: "nested markdown selects nothing", files: []string{".github/PULL_REQUEST_TEMPLATE.md"}, want: nil},
		{name: "docs file selects docs", files: []string{"docs/guide.md"}, want: []string{"docs-linkcheck"}},
		{name: "docs non-markdown selects docs", files: []string{"docs/guide.txt"}, want: []string{"docs-linkcheck"}},
		{
			name:  "changelog fragment selects changelog",
			files: []string{"changelog.d/999.changed.md"},
			want:  []string{"changelog-check"},
		},
		{
			name:  "changelog non-markdown selects changelog",
			files: []string{"changelog.d/999.changed.txt"},
			want:  []string{"changelog-check"},
		},
		{
			name:  "operator brain markdown selects brain check",
			files: []string{".operator-shared/specs/x.md"},
			want:  []string{"brain-check"},
		},
		{
			name:  "operator brain non-markdown selects brain check",
			files: []string{".operator-shared/guide.txt"},
			want:  []string{"brain-check"},
		},
		{
			name:  "unknown path selects all targets",
			files: []string{"Makefile"},
			want:  []string{"compile-all", "fallback-only", "lint", "test", "validate-fmt"},
		},
		{name: "empty path is skipped", files: []string{"", "README.md"}, want: []string{"docs-linkcheck"}},
		{name: "only empty path selects nothing", files: []string{""}, want: nil},
		{
			name:  "workflow selects actionlint and ci guards",
			files: []string{".github/workflows/ci.yml"},
			want:  []string{"actionlint", "ci-guards-check", "scheduled-failure-test"},
		},
		{
			name:  "deadcode check selects its test",
			files: []string{"internal/devtool/deadcodecheck/report.txt"},
			want:  []string{"deadcode-test"},
		},
		{
			name:  "deadcodecheck implementation selects deadcode-test",
			files: []string{"internal/devtool/deadcodecheck/command.go"},
			want: []string{
				"compile-changed",
				"deadcode-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "check-deadcode command selects deadcode-test",
			files: []string{"cmd/devtool/check_deadcode.go"},
			want: []string{
				"compile-changed",
				"deadcode-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "coveragepatch implementation selects coverage-patch-test",
			files: []string{"internal/devtool/coveragepatch/command.go"},
			want: []string{
				"compile-changed",
				"coverage-patch-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "coverage-patch command selects coverage-patch-test",
			files: []string{"cmd/devtool/coverage_patch.go"},
			want: []string{
				"compile-changed",
				"coverage-patch-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "basemerge implementation selects check-base-merge-test",
			files: []string{"internal/devtool/basemerge/basemerge.go"},
			want: []string{
				"check-base-merge-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "check-base-merge command selects check-base-merge-test",
			files: []string{"cmd/devtool/check_base_merge.go"},
			want: []string{
				"check-base-merge-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "basefetch package selects fetch-base and event-base tests",
			files: []string{"internal/devtool/basefetch/basefetch.go"},
			want: []string{
				"compile-changed",
				"docs-linkcheck",
				"event-base-test",
				"fetch-base-test",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "image data shell script selects the full check set",
			files: []string{"internal/sandbox/image/data/agents-sandbox-path.sh"},
			want:  fullImageTargets,
		},
		{
			name:  "image data shell script with literal star in path matches",
			files: []string{"internal/sandbox/image/data/*shim.sh"},
			want:  fullImageTargets,
		},
		{
			name:  "shell script selects shell targets",
			files: []string{"scripts/foo.sh"},
			want:  []string{"shell-portability", "shellcheck"},
		},
		{
			name:  "devtool CLI selects changed harness tests",
			files: []string{"cmd/devtool/main.go"},
			want: []string{
				"backport-audit-test",
				"changed-files-test",
				"changed-packages-test",
				"changed-targets-test",
				"check-base-merge-test",
				"compile-changed",
				"coverage-patch-test",
				"deadcode-test",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"enqueue-pr-test",
				"fetch-base-test",
				"lint-changed",
				"open-backport-pr-test",
				"pr-review-gate-test",
				"pr-review-state-test",
				"request-coderabbit-test",
				"test-changed",
				"validate-fmt",
				"wait-for-checks-test",
				"wait-for-greptile-test",
				"wait-for-review-test",
			},
		},
		{
			name:  "devtool docs-examples command selects docs targets and devtool tests",
			files: []string{"cmd/devtool/docs_examples.go"},
			want: []string{
				"backport-audit-test",
				"changed-files-test",
				"changed-packages-test",
				"changed-targets-test",
				"check-base-merge-test",
				"compile-changed",
				"coverage-patch-test",
				"deadcode-test",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"enqueue-pr-test",
				"fetch-base-test",
				"lint-changed",
				"open-backport-pr-test",
				"pr-review-gate-test",
				"pr-review-state-test",
				"request-coderabbit-test",
				"test-changed",
				"validate-fmt",
				"wait-for-checks-test",
				"wait-for-greptile-test",
				"wait-for-review-test",
			},
		},
		{
			name:  "devtool changed package selects changed harness tests",
			files: []string{"internal/devtool/changed/changed.go"},
			want: []string{
				"backport-audit-test",
				"changed-files-test",
				"changed-packages-test",
				"changed-targets-test",
				"check-base-merge-test",
				"compile-changed",
				"coverage-patch-test",
				"deadcode-test",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"enqueue-pr-test",
				"fetch-base-test",
				"lint-changed",
				"open-backport-pr-test",
				"pr-review-gate-test",
				"pr-review-state-test",
				"request-coderabbit-test",
				"test-changed",
				"validate-fmt",
				"wait-for-checks-test",
				"wait-for-greptile-test",
				"wait-for-review-test",
			},
		},
		{
			name:  "devtool pr-review source selects pr-review-state-test",
			files: []string{"internal/devtool/prreview/state.go"},
			want: []string{
				"backport-audit-test",
				"changed-files-test",
				"changed-packages-test",
				"changed-targets-test",
				"check-base-merge-test",
				"compile-changed",
				"coverage-patch-test",
				"deadcode-test",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"enqueue-pr-test",
				"fetch-base-test",
				"lint-changed",
				"open-backport-pr-test",
				"pr-review-gate-test",
				"pr-review-state-test",
				"request-coderabbit-test",
				"test-changed",
				"validate-fmt",
				"wait-for-checks-test",
				"wait-for-greptile-test",
				"wait-for-review-test",
			},
		},
		{
			name:  "journeys source selects journeys-summary-test",
			files: []string{"internal/devtool/journeys/render.go"},
			want: []string{
				"compile-changed",
				"docs-linkcheck",
				"journeys-summary-test",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "journeys command selects journeys-summary-test",
			files: []string{"cmd/devtool/journeys_summary.go"},
			want: []string{
				"compile-changed",
				"docs-linkcheck",
				"journeys-summary-test",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "journeys command test selects journeys-summary-test",
			files: []string{"cmd/devtool/journeys_summary_test.go"},
			want: []string{
				"compile-changed",
				"docs-linkcheck",
				"journeys-summary-test",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "docsexamples package selects docs-linkcheck and its fixtures",
			files: []string{"internal/docsexamples/validate.go"},
			want: []string{
				"compile-changed",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "docs-examples fixture test selects docs targets",
			files: []string{"test/scripts/docs_examples_test.go"},
			want: []string{
				"compile-changed",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"lint-changed",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "pr-review-state flow test selects pr-review-state-test",
			files: []string{"test/scripts/pr_review_state_flow_test.go"},
			want: []string{
				"compile-changed",
				"lint-changed",
				"pr-review-state-test",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "pr-review-state fixtures test selects pr-review-state-test",
			files: []string{"test/scripts/pr_review_state_fixtures_test.go"},
			want: []string{
				"compile-changed",
				"lint-changed",
				"pr-review-state-test",
				"test-changed",
				"validate-fmt",
			},
		},
		{
			name:  "test go file selects go targets",
			files: []string{"test/foo_test.go"},
			want:  goTargets,
		},
		{name: "ignored agents sandbox config", files: []string{".agents-sandbox/Dockerfile"}, want: nil},
		{name: "ignored agents config", files: []string{".agents/tool.txt"}, want: nil},
		{name: "ignored opencode config", files: []string{"opencode.jsonc"}, want: nil},
		{
			name:  "codecov config selects coverage-patch-test",
			files: []string{".codecov.yml"},
			want:  []string{"coverage-patch-test"},
		},
		{name: "ignored coderabbit config", files: []string{".coderabbit.yaml"}, want: nil},
		{name: "ignored formula", files: []string{"Formula/agents-sandbox.rb"}, want: nil},
		{name: "ignored issue template", files: []string{".github/ISSUE_TEMPLATE/bug_report.yml"}, want: nil},
		{name: "ignored idea config", files: []string{".idea/agents-sandbox.iml"}, want: nil},
		{name: "ignored gitignore", files: []string{".gitignore"}, want: nil},
		{
			name:  "devtool launcher selects its harness test",
			files: []string{"scripts/devtool.sh"},
			want:  []string{"devtool-test", "shell-portability", "shellcheck"},
		},
		{
			name:  "devtool launcher test selects its harness test",
			files: []string{"test/scripts/devtool_test.go"},
			want:  []string{"compile-changed", "devtool-test", "lint-changed", "test-changed", "validate-fmt"},
		},
		{
			name:  "run lock script selects its harness test",
			files: []string{"scripts/with-run-lock.sh"},
			want:  []string{"shell-portability", "shellcheck", "with-run-lock-test"},
		},
		{
			name:  "run lock harness test selects its harness test",
			files: []string{"test/scripts/with_run_lock_test.go"},
			want:  []string{"compile-changed", "lint-changed", "test-changed", "validate-fmt", "with-run-lock-test"},
		},
		{
			name:  "run lock targets test selects its harness test",
			files: []string{"test/scripts/run_lock_targets_test.go"},
			want:  []string{"compile-changed", "lint-changed", "test-changed", "validate-fmt", "with-run-lock-test"},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := MapTargets(tt.files, all)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Fatalf("MapTargets = %v, want %v (-want +got):\n%s", got, tt.want, diff)
			}
		})
	}

	t.Run("empty files returns nil slice", func(t *testing.T) {
		if got := MapTargets(nil, all); got != nil {
			t.Fatalf("MapTargets(nil) = %#v, want nil", got)
		}
	})

	t.Run("multiple files union targets", func(t *testing.T) {
		got := MapTargets([]string{"README.md", "scripts/foo.sh"}, all)
		want := []string{"docs-linkcheck", "shell-portability", "shellcheck"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("MapTargets = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})

	t.Run("unknown path after known path selects all", func(t *testing.T) {
		got := MapTargets([]string{"README.md", "Makefile"}, all)
		want := []string{"compile-all", "fallback-only", "lint", "test", "validate-fmt"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("MapTargets = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})
}

func TestExactTargetGroups(t *testing.T) {
	paths := slices.Sorted(maps.Keys(exactTargetGroups))
	if len(paths) == 0 {
		t.Fatal("no exact target groups")
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			want := slices.Clone(exactTargetGroups[path])
			if strings.HasSuffix(path, ".go") {
				want = append(want, "compile-changed", "lint-changed", "test-changed", "validate-fmt")
			}
			if strings.HasSuffix(path, ".sh") {
				want = append(want, "shell-portability", "shellcheck")
			}
			slices.Sort(want)
			want = slices.Compact(want)
			got := MapTargets([]string{path}, []string{"fallback-only"})
			if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Fatalf("MapTargets(%q) = %v, want %v (-want +got):\n%s", path, got, want, diff)
			}
		})
	}
}

func TestAddNamedTargets(t *testing.T) {
	var added []string
	add := func(targets ...string) { added = append(added, targets...) }
	tests := []struct {
		path string
		want bool
	}{
		{path: "internal/devtool/docscheck/check.go", want: true},
		{path: "cmd/devtool/main.go", want: true},
		{path: "cmd/devtool/brain_check.go", want: true},
		{path: "cmd/devtool/brain_check_test.go", want: true},
		{path: "internal/devtool/braincheck/braincheck.go", want: true},
		{path: "internal/devtool/braincheck/budget.go", want: true},
		{path: "cmd/devtool/upstream_drift.go", want: true},
		{path: "cmd/devtool/upstream_drift_test.go", want: true},
		{path: "internal/devtool/changed/changed.go", want: true},
		{path: "internal/devtool/changelog/fragment.go", want: true},
		{path: "internal/devtool/changelog/check.go", want: true},
		{path: "cmd/devtool/check_changelog.go", want: true},
		{path: "cmd/devtool/check_changelog_test.go", want: true},
		{path: "cmd/devtool/new_changelog_fragment.go", want: true},
		{path: "cmd/devtool/new_changelog_fragment_test.go", want: true},
		{path: "internal/devtool/drift/drift.go", want: true},
		{path: ".github/workflows/ci.yml", want: true},
		{path: "internal/devtool/deadcodecheck/report.txt", want: true},
		{path: "cmd/devtool/check_deadcode.go", want: true},
		{path: "internal/devtool/coveragepatch/command.go", want: true},
		{path: "cmd/devtool/coverage_patch.go", want: true},
		{path: "cmd/devtool/coverage_patch_test.go", want: true},
		{path: "internal/devtool/rebase/rebase.go", want: true},
		{path: "cmd/devtool/rebase_status.go", want: true},
		{path: "cmd/devtool/rebase_status_test.go", want: true},
		{path: "internal/devtool/classify/rules.go", want: true},
		{path: "cmd/devtool/classify_changes.go", want: true},
		{path: "cmd/devtool/classify_changes_test.go", want: true},
		{path: "internal/devtool/basefetch/basefetch.go", want: true},
		{path: "internal/devtool/eventbase/eventbase.go", want: true},
		{path: "cmd/devtool/event_base.go", want: true},
		{path: "cmd/devtool/event_base_test.go", want: true},
		{path: "internal/devtool/cleanup/eligibility.go", want: true},
		{path: "cmd/devtool/cleanup_merged_branches.go", want: true},
		{path: "cmd/devtool/cleanup_merged_branches_test.go", want: true},
		{path: "unknown.txt", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			added = nil
			got := addNamedTargets(tt.path, add)
			if got != tt.want {
				t.Fatalf("addNamedTargets(%q) = %v, want %v", tt.path, got, tt.want)
			}
			if tt.want && len(added) == 0 {
				t.Fatalf("addNamedTargets(%q) added no targets", tt.path)
			}
			if !tt.want && len(added) != 0 {
				t.Fatalf("addNamedTargets(%q) added %v, want none", tt.path, added)
			}
		})
	}
}

func TestCIGuardsTargets(t *testing.T) {
	for _, path := range []string{
		"internal/devtool/ciguards/ciguards.go",
		"internal/devtool/ciguards/check_flow_test.go",
		"cmd/devtool/ci_guards.go",
		"cmd/devtool/ci_guards_test.go",
	} {
		var added []string
		if !addNamedTargets(path, func(targets ...string) { added = append(added, targets...) }) {
			t.Fatalf("addNamedTargets(%q) = false, want true", path)
		}
		slices.Sort(added)
		want := []string{"ci-guards-check", "ci-guards-check-test"}
		if diff := cmp.Diff(want, added); diff != "" {
			t.Fatalf("addNamedTargets(%q) = %v, want %v (-want +got):\n%s", path, added, want, diff)
		}
	}
}

func TestChangelogTargets(t *testing.T) {
	tests := []struct {
		path string
		want []string
	}{
		{
			path: "internal/devtool/changelog/check.go",
			want: []string{"changelog-check", "changelog-check-test", "changelog-checker-test", "ci-guards-check"},
		},
		{
			path: "internal/devtool/changelog/check_test.go",
			want: []string{"changelog-check", "changelog-check-test", "changelog-checker-test", "ci-guards-check"},
		},
		{
			path: "cmd/devtool/check_changelog.go",
			want: []string{"changelog-check", "changelog-check-test"},
		},
		{
			path: "cmd/devtool/check_changelog_test.go",
			want: []string{"changelog-check", "changelog-check-test"},
		},
		{
			path: "internal/devtool/changelog/fragment.go",
			want: []string{
				"changelog-check",
				"changelog-check-test",
				"changelog-checker-test",
				"new-changelog-fragment-test",
			},
		},
		{
			path: "internal/devtool/changelog/notes.md",
			want: []string{
				"changelog-check",
				"changelog-check-test",
				"changelog-checker-test",
				"new-changelog-fragment-test",
			},
		},
		{
			path: "cmd/devtool/new_changelog_fragment.go",
			want: []string{"new-changelog-fragment-test"},
		},
		{
			path: "cmd/devtool/new_changelog_fragment_test.go",
			want: []string{"new-changelog-fragment-test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			var added []string
			if !addNamedTargets(tt.path, func(targets ...string) { added = append(added, targets...) }) {
				t.Fatalf("addNamedTargets(%q) = false, want true", tt.path)
			}
			slices.Sort(added)
			slices.Sort(tt.want)
			if diff := cmp.Diff(tt.want, added); diff != "" {
				t.Fatalf("addNamedTargets(%q) = %v, want %v (-want +got):\n%s", tt.path, added, tt.want, diff)
			}
		})
	}
}

func TestBrainCheckTargets(t *testing.T) {
	for _, path := range []string{
		"cmd/devtool/brain_check.go",
		"cmd/devtool/brain_check_test.go",
		"internal/devtool/braincheck/braincheck.go",
	} {
		var added []string
		if !addNamedTargets(path, func(targets ...string) { added = append(added, targets...) }) {
			t.Fatalf("addNamedTargets(%q) = false, want true", path)
		}
		slices.Sort(added)
		want := []string{"brain-check", "brain-check-test"}
		if diff := cmp.Diff(want, added); diff != "" {
			t.Fatalf("addNamedTargets(%q) = %v, want %v (-want +got):\n%s", path, added, want, diff)
		}
	}
}

func TestAddScriptTargets(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "internal/sandbox/image/data/agents-sandbox-path.sh", want: true},
		{path: "scripts/foo.sh", want: true},
		{path: "scripts/foo.jq", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			var added []string
			got := addScriptTargets(tt.path, func(targets ...string) { added = append(added, targets...) })
			if got != tt.want {
				t.Fatalf("addScriptTargets(%q) = %v, want %v", tt.path, got, tt.want)
			}
			if !tt.want && len(added) != 0 {
				t.Fatalf("addScriptTargets(%q) added %v, want none", tt.path, added)
			}
		})
	}
}

func TestIsIgnoredPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: ".agents-sandbox/Dockerfile", want: true},
		{path: ".agents/tool.txt", want: true},
		{path: "opencode.jsonc", want: true},
		{path: ".codecov.yml", want: false},
		{path: ".coderabbit.yaml", want: true},
		{path: "Formula/agents-sandbox.rb", want: true},
		{path: ".github/ISSUE_TEMPLATE/bug_report.yml", want: true},
		{path: ".idea/agents-sandbox.iml", want: true},
		{path: ".gitignore", want: true},
		{path: "Makefile", want: false},
		{path: "README.md", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := isIgnoredPath(tt.path); got != tt.want {
				t.Fatalf("isIgnoredPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestEveryRepositoryShellScriptHasExactMapping(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	var scripts []string
	for _, dir := range []string{"ci", "scripts"} {
		entries, err := os.ReadDir(filepath.Join(repoRoot, dir))
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sh") {
				continue
			}
			scripts = append(scripts, dir+"/"+entry.Name())
		}
	}
	slices.Sort(scripts)
	for _, script := range scripts {
		if _, ok := exactTargetGroups[script]; !ok {
			t.Errorf("%s has no exactTargetGroups mapping; add its harness target", script)
		}
	}
}

func TestMappedTargetsExistInMakefile(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	makefile, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	content := "\n" + string(makefile)
	for path, targets := range exactTargetGroups {
		for _, target := range targets {
			if !strings.Contains(content, "\n"+target+":\n") {
				t.Errorf("%s maps to target %q, which has no Makefile rule", path, target)
			}
		}
	}
}

func stubPackagesGit(t *testing.T, paths ...string) devtoolgit.Runner {
	t.Helper()
	output := ""
	if len(paths) > 0 {
		output = strings.Join(paths, "\n") + "\n"
	}
	return stubGit(t, func(repo string, args ...string) (string, error) {
		switch gitKey(args) {
		case "rev-parse --verify --quiet HEAD":
			return "abc\n", nil
		case "diff --no-renames --name-only HEAD":
			return output, nil
		case "ls-files --others --exclude-standard":
			return "", nil
		default:
			t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
			return "", nil
		}
	})
}

func TestPackages(t *testing.T) {
	t.Run("modified Go selects its directory", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "internal/foo/foo.go", "package foo\n")
		write(t, repo, "internal/foo/extra.go", "package foo\n")
		runner := stubPackagesGit(t, "internal/foo/foo.go", "internal/foo/extra.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if diff := cmp.Diff([]string{"./internal/foo"}, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want ./internal/foo (-want +got):\n%s", got, diff)
		}
	})

	t.Run("multiple packages are sorted", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "internal/z/z.go", "package z\n")
		write(t, repo, "internal/a/a.go", "package a\n")
		write(t, repo, "cmd/app/main.go", "package main\n")
		runner := stubPackagesGit(t, "internal/z/z.go", "cmd/app/main.go", "internal/a/a.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		want := []string{"./cmd/app", "./internal/a", "./internal/z"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("Packages = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})

	t.Run("non-Go change selects nothing", func(t *testing.T) {
		repo := t.TempDir()
		runner := stubPackagesGit(t, "README.md", "docs/guide.md")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if got != nil {
			t.Fatalf("Packages = %#v, want nil", got)
		}
	})

	t.Run("deleted package directory is skipped", func(t *testing.T) {
		repo := t.TempDir()
		runner := stubPackagesGit(t, "internal/gone/x.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("Packages = %v, want none", got)
		}
	})

	t.Run("non-directory parent is skipped", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "blocked", "not a directory\n")
		runner := stubPackagesGit(t, "blocked/x.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("Packages = %v, want none", got)
		}
	})

	t.Run("directory with no Go files is skipped", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "internal/empty/README.md", "# t\n")
		runner := stubPackagesGit(t, "internal/empty/foo.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("Packages = %v, want none", got)
		}
	})

	t.Run("directory with only dotfile Go is skipped", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "internal/dot/.hidden.go", "package dot\n")
		runner := stubPackagesGit(t, "internal/dot/foo.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("Packages = %v, want none", got)
		}
	})

	t.Run("dangling Go symlink is skipped", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, "internal", "link"), 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink("missing", filepath.Join(repo, "internal", "link", "broken.go")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		runner := stubPackagesGit(t, "internal/link/broken.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("Packages = %v, want none", got)
		}
	})

	t.Run("nested module and root package", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "nested/module/go.mod", "module example.com/nested\n")
		write(t, repo, "nested/module/main.go", "package main\n")
		write(t, repo, "nested/module/sub/x.go", "package sub\n")
		write(t, repo, "nested/top.go", "package nested\n")
		runner := stubPackagesGit(t, "nested/module/main.go", "nested/module/sub/x.go", "nested/top.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if diff := cmp.Diff([]string{"./nested"}, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want ./nested (-want +got):\n%s", got, diff)
		}
	})

	t.Run("non-Go before Go continues to Go", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "internal/foo/foo.go", "package foo\n")
		runner := stubPackagesGit(t, "README.md", "internal/foo/foo.go")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if diff := cmp.Diff([]string{"./internal/foo"}, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want ./internal/foo (-want +got):\n%s", got, diff)
		}
	})

	t.Run("non-Go file beside Go file selects nothing", func(t *testing.T) {
		repo := t.TempDir()
		write(t, repo, "internal/foo/foo.go", "package foo\n")
		runner := stubPackagesGit(t, "internal/foo/README.md")
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("Packages = %v, want none", got)
		}
	})
}

func TestPackagesWithTags(t *testing.T) {
	newRepo := func(t *testing.T) (string, devtoolgit.Runner) {
		t.Helper()
		repo := t.TempDir()
		write(t, repo, "internal/unit/unit.go", "package unit\n")
		write(t, repo, "internal/integration/only.go", "//go:build integration\n\npackage integration\n")
		write(t, repo, "internal/msb/only.go", "//go:build integration && msb\n\npackage msb\n")
		write(t, repo, "internal/tagonly/only.go", "//go:build microsandbox_ffi_path\n\npackage tagonly\n")
		write(t, repo, "internal/testonly/only_test.go", "//go:build integration\n\npackage testonly\n")
		write(t, repo, "internal/mixed/mixed.go", "package mixed\n")
		write(t, repo, "internal/mixed/extra.go", "//go:build integration\n\npackage mixed\n")
		runner := stubPackagesGit(t,
			"internal/unit/unit.go",
			"internal/integration/only.go",
			"internal/msb/only.go",
			"internal/tagonly/only.go",
			"internal/testonly/only_test.go",
			"internal/mixed/mixed.go",
			"internal/mixed/extra.go",
		)
		return repo, runner
	}

	t.Run("unit tags exclude integration and msb only packages", func(t *testing.T) {
		repo, runner := newRepo(t)
		got, err := Packages(context.Background(), runner, repo, "", Local, "microsandbox_ffi_path")
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		want := []string{"./internal/mixed", "./internal/tagonly", "./internal/unit"}
		if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})

	t.Run("full tags keep integration msb and test-only packages", func(t *testing.T) {
		repo, runner := newRepo(t)
		got, err := Packages(
			context.Background(),
			runner,
			repo,
			"",
			Local,
			"integration",
			"msb",
			"microsandbox_ffi_path",
		)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		want := []string{
			"./internal/integration",
			"./internal/mixed",
			"./internal/msb",
			"./internal/tagonly",
			"./internal/testonly",
			"./internal/unit",
		}
		if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})

	t.Run("multiple tags are conjunctive", func(t *testing.T) {
		repo, runner := newRepo(t)
		got, err := Packages(context.Background(), runner, repo, "", Local, "msb")
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		want := []string{"./internal/mixed", "./internal/unit"}
		if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})

	t.Run("no tags keeps any Go file directory", func(t *testing.T) {
		repo, runner := newRepo(t)
		got, err := Packages(context.Background(), runner, repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		want := []string{
			"./internal/integration",
			"./internal/mixed",
			"./internal/msb",
			"./internal/tagonly",
			"./internal/testonly",
			"./internal/unit",
		}
		if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	})

	t.Run("cgo-only package is kept when CGO_ENABLED is 0", func(t *testing.T) {
		previous := build.Default
		build.Default.CgoEnabled = false
		t.Cleanup(func() { build.Default = previous })
		t.Setenv("CGO_ENABLED", "0")
		repo := t.TempDir()
		write(t, repo, "internal/cgoonly/only.go", "//go:build cgo\n\npackage cgoonly\n")
		runner := stubPackagesGit(t, "internal/cgoonly/only.go")
		got, err := Packages(context.Background(), runner, repo, "", Local, "microsandbox_ffi_path")
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if diff := cmp.Diff([]string{"./internal/cgoonly"}, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want ./internal/cgoonly (-want +got):\n%s", got, diff)
		}
	})
}

func TestPackagesModuleInputs(t *testing.T) {
	for _, input := range []string{"go.mod", "go.sum", ".golangci.yml"} {
		t.Run("module input "+input+" selects the whole module", func(t *testing.T) {
			runner := stubPackagesGit(t, input)
			got, err := Packages(context.Background(), runner, t.TempDir(), "", Local)
			if err != nil {
				t.Fatalf("Packages: %v", err)
			}
			if diff := cmp.Diff([]string{"./..."}, got, cmpopts.EquateEmpty()); diff != "" {
				t.Fatalf("Packages = %v, want ./... (-want +got):\n%s", got, diff)
			}
		})
	}
}

func TestPackagesErrors(t *testing.T) {
	t.Run("unresolvable base selects the whole module", func(t *testing.T) {
		runner := stubGit(t, func(_ string, args ...string) (string, error) {
			if gitKey(args) == "merge-base no-such-ref HEAD" {
				return "", errors.New("unknown ref")
			}
			t.Fatalf("unexpected git command: %v", args)
			return "", nil
		})
		got, err := Packages(context.Background(), runner, t.TempDir(), "no-such-ref", Branch)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		if diff := cmp.Diff([]string{"./..."}, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("Packages = %v, want ./... (-want +got):\n%s", got, diff)
		}
	})

	t.Run("git failure propagates", func(t *testing.T) {
		lsErr := errors.New("ls-files failed")
		runner := stubGit(t, func(_ string, args ...string) (string, error) {
			switch gitKey(args) {
			case "rev-parse --verify --quiet HEAD":
				return "", errors.New("unborn")
			case "ls-files --others --exclude-standard":
				return "", lsErr
			default:
				t.Fatalf("unexpected git command: %v", args)
				return "", nil
			}
		})
		if _, err := Packages(context.Background(), runner, t.TempDir(), "", Local); !errors.Is(err, lsErr) {
			t.Fatalf("err = %v, want ls-files failure", err)
		}
	})
}

func TestInNestedModule(t *testing.T) {
	repo := t.TempDir()
	write(t, repo, "nested/module/go.mod", "module example.com/nested\n")
	cases := []struct {
		relative string
		want     bool
	}{
		{relative: ".", want: false},
		{relative: "nested", want: false},
		{relative: "nested/module", want: true},
		{relative: "nested/module/sub", want: true},
	}
	for _, tt := range cases {
		if got := inNestedModule(repo, tt.relative); got != tt.want {
			t.Errorf("inNestedModule(%q) = %v, want %v", tt.relative, got, tt.want)
		}
	}
}

func TestHasGoFile(t *testing.T) {
	t.Run("missing directory", func(t *testing.T) {
		if hasGoFile(filepath.Join(t.TempDir(), "missing"), nil) {
			t.Fatal("hasGoFile reported a Go file in a missing directory")
		}
	})

	t.Run("no Go files", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "README.md", "# t\n")
		if hasGoFile(dir, nil) {
			t.Fatal("hasGoFile reported a Go file in a non-Go directory")
		}
	})

	t.Run("dotfile is skipped", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, ".hidden.go", "package hidden\n")
		if hasGoFile(dir, nil) {
			t.Fatal("hasGoFile counted a dotfile Go source")
		}
	})

	t.Run("dangling symlink is skipped", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink("missing", filepath.Join(dir, "broken.go")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if hasGoFile(dir, nil) {
			t.Fatal("hasGoFile counted a dangling symlink")
		}
	})

	t.Run("dangling symlink before Go file does not stop the scan", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink("missing", filepath.Join(dir, "a-broken.go")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		write(t, dir, "z.go", "package z\n")
		if !hasGoFile(dir, nil) {
			t.Fatal("hasGoFile stopped at a dangling symlink before the Go file")
		}
	})

	t.Run("Go file beside non-Go files", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "README.md", "# t\n")
		write(t, dir, "foo.go", "package foo\n")
		if !hasGoFile(dir, nil) {
			t.Fatal("hasGoFile missed the Go file")
		}
	})

	t.Run("build tags filter Go files", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "only.go", "//go:build integration\n\npackage only\n")
		if hasGoFile(dir, []string{"microsandbox_ffi_path"}) {
			t.Fatal("hasGoFile counted a Go file disabled by the build tags")
		}
		if !hasGoFile(dir, []string{"integration"}) {
			t.Fatal("hasGoFile missed a Go file enabled by the build tags")
		}
	})

	t.Run("unreadable Go file keeps package selected", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "bad.go", "package bad\n\x00")
		if !hasGoFile(dir, []string{"integration"}) {
			t.Fatal("hasGoFile skipped a package whose Go file MatchFile failed to read")
		}
	})

	t.Run("malformed build constraint keeps package selected", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "bad.go", "//go:build (\n\npackage bad\n")
		if !hasGoFile(dir, []string{"integration"}) {
			t.Fatal("hasGoFile skipped a package whose Go file has a malformed build constraint")
		}
	})
}

func TestFullTargets(t *testing.T) {
	t.Run("reads targets with MAKEFLAGS cleared", func(t *testing.T) {
		t.Setenv("MAKEFLAGS", "-j2")
		t.Setenv("DEVTOOL_TEST_KEEP", "keep")
		var gotName string
		var gotArgs, gotEnv []string
		runner := stubMake(func(_ context.Context, name string, args, env []string) (string, error) {
			gotName = name
			gotArgs = slices.Clone(args)
			gotEnv = slices.Clone(env)
			return "lint test lint-changed\n", nil
		})
		got, err := FullTargets(context.Background(), runner, "/repo", "")
		if err != nil {
			t.Fatalf("FullTargets: %v", err)
		}
		want := []string{"lint", "test", "lint-changed"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("FullTargets = %v, want %v (-want +got):\n%s", got, want, diff)
		}
		if gotName != "make" {
			t.Fatalf("make command = %q, want make", gotName)
		}
		wantArgs := []string{"-s", "--no-print-directory", "-C", "/repo", "print-check-targets"}
		if diff := cmp.Diff(wantArgs, gotArgs); diff != "" {
			t.Fatalf("make args = %v, want %v (-want +got):\n%s", gotArgs, wantArgs, diff)
		}
		if len(gotEnv) == 0 || gotEnv[len(gotEnv)-1] != "MAKEFLAGS=" {
			t.Fatalf("make env tail = %v, want MAKEFLAGS= last", gotEnv)
		}
		makeflagsEntries := 0
		kept := false
		for _, entry := range gotEnv {
			if strings.HasPrefix(entry, "MAKEFLAGS=") {
				makeflagsEntries++
				if entry != "MAKEFLAGS=" {
					t.Fatalf("unexpected MAKEFLAGS entry %q", entry)
				}
			}
			if entry == "DEVTOOL_TEST_KEEP=keep" {
				kept = true
			}
		}
		if makeflagsEntries != 1 {
			t.Fatalf("MAKEFLAGS entries = %d, want 1", makeflagsEntries)
		}
		if !kept {
			t.Fatal("FullTargets dropped an unrelated environment variable")
		}
	})

	t.Run("custom make command", func(t *testing.T) {
		runner := stubMake(func(_ context.Context, name string, _ []string, _ []string) (string, error) {
			if name != "gmake" {
				t.Fatalf("make command = %q, want gmake", name)
			}
			return "lint\n", nil
		})
		if _, err := FullTargets(context.Background(), runner, "/repo", "gmake"); err != nil {
			t.Fatalf("FullTargets: %v", err)
		}
	})

	t.Run("make failure is reported", func(t *testing.T) {
		makeErr := errors.New("no rule")
		runner := stubMake(func(context.Context, string, []string, []string) (string, error) {
			return "lint test", makeErr
		})
		got, err := FullTargets(context.Background(), runner, "/repo", "")
		if !errors.Is(err, makeErr) {
			t.Fatalf("err = %v, want make failure", err)
		}
		if got != nil {
			t.Fatalf("FullTargets = %v, want nil", got)
		}
	})

	t.Run("empty target list is rejected", func(t *testing.T) {
		runner := stubMake(func(context.Context, string, []string, []string) (string, error) {
			return " \n\t ", nil
		})
		_, err := FullTargets(context.Background(), runner, "/repo", "")
		if err == nil || err.Error() != "empty target list" {
			t.Fatalf("err = %v, want empty target list", err)
		}
	})

	t.Run("caller context cancellation propagates", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runner := stubMake(func(callCtx context.Context, _ string, _ []string, _ []string) (string, error) {
			if callCtx != ctx {
				t.Errorf("runner context = %v, want caller context %v", callCtx, ctx)
			}
			cancel()
			if !errors.Is(callCtx.Err(), context.Canceled) {
				t.Errorf("forwarded context did not observe cancellation: %v", callCtx.Err())
			}
			return "lint test", callCtx.Err()
		})
		got, err := FullTargets(ctx, runner, "/repo", "")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got != nil {
			t.Fatalf("FullTargets = %v, want nil", got)
		}
	})
}

func TestShellMatch(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"*.go", "internal/foo/foo.go", true},
		{"cmd/*.go", "cmd/app/main.go", true},
		{"cmd/*.go", "cmd/nested/app/main.go", true},
		{"*/*.md", ".github/PULL_REQUEST_TEMPLATE.md", true},
		{"*/*.md", "README.md", false},
		{"internal/*.go", "docs/readme.md", false},
		{"docs/*", "docs/", true},
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{"a?c", "abcd", false},
		{"*", "anything", true},
		{"*", "", true},
		{"**", "", true},
		{"a**b", "ab", true},
		{"*a*b", "axxb", true},
		{"ab*bc", "abc", false},
		{"a*c", "abc", true},
		{"a*c", "ac", true},
		{"a*c", "ab", false},
		{"abc", "abc", true},
		{"abc", "abbc", false},
		{"abc", "xabc", false},
		{"abc", "abd", false},
		{"internal/sandbox/image/data/*.sh", "internal/sandbox/image/data/*shim.sh", true},
		{"*.go", "*.go", true},
	}
	for _, tc := range cases {
		if got := shellMatch(tc.pattern, tc.name); got != tc.want {
			t.Errorf("shellMatch(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func TestSplitLines(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   []string
	}{
		{name: "empty", output: "", want: nil},
		{name: "newline only", output: "\n\n", want: nil},
		{name: "single line", output: "a", want: []string{"a"}},
		{name: "trailing newline trimmed", output: "a\n", want: []string{"a"}},
		{name: "multiple lines", output: "a\nb\n", want: []string{"a", "b"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := splitLines(tt.output)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Fatalf("splitLines(%q) (-want +got):\n%s", tt.output, diff)
			}
		})
	}
}

func TestSelectAll(t *testing.T) {
	got := SelectAll([]string{"validate-fmt", "lint", "lint-changed", "test"})
	want := []string{"lint", "test", "validate-fmt"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("SelectAll = %v, want %v (-want +got):\n%s", got, want, diff)
	}
	if got := SelectAll(nil); got != nil {
		t.Fatalf("SelectAll(nil) = %#v, want nil", got)
	}
}

func TestSortedUnique(t *testing.T) {
	if got := sortedUnique(map[string]struct{}{}); got != nil {
		t.Fatalf("sortedUnique(empty) = %#v, want nil", got)
	}
	got := sortedUnique(
		map[string]struct{}{
			"test":            {},
			"test-changed":    {},
			"lint":            {},
			"lint-changed":    {},
			"compile-all":     {},
			"compile-changed": {},
			"validate-fmt":    {},
		},
	)
	want := []string{"compile-all", "lint", "test", "validate-fmt"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("sortedUnique = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

func assertLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	sortedGot := slices.Clone(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedGot)
	slices.Sort(sortedWant)
	if diff := cmp.Diff(sortedWant, sortedGot, cmpopts.EquateEmpty()); diff != "" {
		t.Fatalf("lines = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}
