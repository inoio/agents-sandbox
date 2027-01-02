package scripts

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// goDocs is the target set a changed Go file selects.
var goDocs = []string{"compile-changed", "docs-linkcheck", "lint-changed", "test-changed", "validate-fmt-changed"}

// testScriptsGoTargets is the Go target set for a test/scripts test edit.
var testScriptsGoTargets = []string{"compile-changed", "lint-changed", "test-changed", "validate-fmt-changed"}

// devtoolTargets is the target set a devtool source edit selects.
var devtoolTargets = []string{
	"compile-changed",
	"coverage-patch-test",
	"devtool-harness-test",
	"docs-linkcheck",
	"lint-changed",
	"test-changed",
	"validate-fmt-changed",
}

// TestChangedTargets ports every case of the bash harness scripts/test-changed-targets.sh.
func TestChangedTargets(t *testing.T) {
	t.Parallel()
	t.Run("no changes selects nothing", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		assertSorted(t, "no changes", runMap(t, repo.Dir(), "local", "", nil).Stdout)
	})

	localCases := []struct {
		name    string
		path    string
		content string
		want    []string
	}{
		{"modified Go under internal", "internal/foo/foo.go", "package foo // x", goDocs},
		{"modified Go under cmd unions docs", "cmd/app/main.go", "package main // x", goDocs},
		{"modified docs page", "docs/guide.md", "# d2", []string{"docs-linkcheck"}},
		{"modified root markdown", "README.md", "# t2", []string{"docs-linkcheck"}},
		{"added changelog fragment", "changelog.d/999.changed.md", "note", []string{"changelog-check"}},
		{
			"modified docscheck package",
			"internal/devtool/docscheck/docscheck.go",
			"package docscheck // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"docs-linkcheck-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified docs-linkcheck command",
			"cmd/devtool/docs_linkcheck.go",
			"package main // x",
			[]string{
				"compile-changed",
				"coverage-patch-test",
				"devtool-harness-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified docs-linkcheck Go harness",
			"test/scripts/check_docs_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified changelog checker package",
			"internal/devtool/changelog/check.go",
			"package changelog // x",
			[]string{
				"changelog-check",
				"changelog-checker-test",
				"changelog-check-test",
				"ci-guards-check",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified check-changelog command",
			"cmd/devtool/check_changelog.go",
			"package main // x",
			[]string{
				"changelog-check",
				"changelog-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified changelog Go harness",
			"test/scripts/changelog_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified changelog presence harness",
			"test/scripts/changelog_presence_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified deadcodecheck package",
			"internal/devtool/deadcodecheck/command.go",
			"# x",
			[]string{
				"compile-changed",
				"deadcode-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified check-deadcode command",
			"cmd/devtool/check_deadcode.go",
			"package main // x",
			[]string{
				"compile-changed",
				"deadcode-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified deadcode Go harness",
			"test/scripts/deadcode_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified brain-check Go harness",
			"test/scripts/brain_check_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified changed-files test",
			"test/scripts/changed_files_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified changed-packages Go harness",
			"test/scripts/changed_packages_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified devtool CLI",
			"cmd/devtool/main.go",
			"package main // x",
			devtoolTargets,
		},
		{
			"modified devtool changed package",
			"internal/devtool/changed/changed.go",
			"package changed // x",
			devtoolTargets,
		},
		{
			"modified devtool pr-review source",
			"internal/devtool/prreview/state.go",
			"package prreview // x",
			devtoolTargets,
		},
		{
			"modified brain-check Go source",
			"internal/devtool/braincheck/braincheck.go",
			"package braincheck // x",
			[]string{
				"brain-check",
				"brain-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified brain-check command",
			"cmd/devtool/brain_check.go",
			"package main // x",
			[]string{
				"brain-check",
				"brain-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified brain-check command test",
			"cmd/devtool/brain_check_test.go",
			"package main // x",
			[]string{
				"brain-check",
				"brain-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified journeys-summary Go source",
			"internal/devtool/journeys/stream.go",
			"package journeys // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"journeys-summary-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified journeys-summary command",
			"cmd/devtool/journeys_summary.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"journeys-summary-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified journeys-summary command test",
			"cmd/devtool/journeys_summary_test.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"journeys-summary-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified journeys-summary Go harness",
			"test/scripts/journeys_summary_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified rebase-status Go source",
			"internal/devtool/rebase/rebase.go",
			"package rebase // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"rebase-status-test",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified rebase-status command",
			"cmd/devtool/rebase_status.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"rebase-status-test",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified rebase-status command test",
			"cmd/devtool/rebase_status_test.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"rebase-status-test",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{"modified check runner", "scripts/check.sh", "# x", []string{"check-test", "shell-portability", "shellcheck"}},
		{
			"modified check Go harness",
			"test/scripts/check_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified upstream-drift Go source",
			"internal/devtool/drift/drift.go",
			"package drift // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"upstream-drift-test",
				"validate-fmt-changed",
			},
		},
		{
			"modified upstream-drift command",
			"cmd/devtool/upstream_drift.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"upstream-drift-test",
				"validate-fmt-changed",
			},
		},
		{
			"modified upstream-drift command test",
			"cmd/devtool/upstream_drift_test.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"upstream-drift-test",
				"validate-fmt-changed",
			},
		},
		{
			"modified upstream-drift Go harness",
			"test/scripts/upstream_drift_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified rebase-status Go harness",
			"test/scripts/rebase_status_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified devtool launcher script",
			"scripts/devtool.sh",
			"# x",
			[]string{"devtool-test", "shell-portability", "shellcheck"},
		},
		{
			"modified devtool launcher Go harness",
			"test/scripts/devtool_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified with-run-lock script",
			"scripts/with-run-lock.sh",
			"# x",
			[]string{"shell-portability", "shellcheck", "with-run-lock-test"},
		},
		{
			"modified with-run-lock Go harness",
			"test/scripts/with_run_lock_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified run-lock-targets Go harness",
			"test/scripts/run_lock_targets_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified pr-review-state flow Go harness",
			"test/scripts/pr_review_state_flow_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified pr-review-state fixtures Go harness",
			"test/scripts/pr_review_state_fixtures_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified pr-review-resolve Go harness",
			"test/scripts/pr_review_resolve_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified pr-review-record Go harness",
			"test/scripts/pr_review_record_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified enqueue-pr Go harness",
			"test/scripts/enqueue_pr_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified pr-review-gate Go harness",
			"test/scripts/pr_review_gate_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified request-coderabbit-review Go harness",
			"test/scripts/request_coderabbit_review_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified wait-for-review Go harness",
			"test/scripts/wait_for_review_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified request-coderabbit Go harness",
			"test/scripts/request_coderabbit_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified coderabbit-allowance Go harness",
			"test/scripts/coderabbit_allowance_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified wait-for-greptile Go harness",
			"test/scripts/wait_for_greptile_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified wait-for-checks Go harness",
			"test/scripts/wait_for_checks_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified coverage-patch Go harness",
			"test/scripts/coverage_patch_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified coverage-patch command",
			"cmd/devtool/coverage_patch.go",
			"package main // x",
			[]string{
				"compile-changed",
				"coverage-patch-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified basefetch package",
			"internal/devtool/basefetch/basefetch.go",
			"package basefetch // x",
			[]string{
				"compile-changed",
				"coverage-patch-test",
				"docs-linkcheck",
				"event-base-test",
				"fetch-base-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified fetch-base command",
			"cmd/devtool/fetch_base.go",
			"package main // x",
			devtoolTargets,
		},
		{
			"modified fetch-base Go harness",
			"test/scripts/fetch_base_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified coveragepatch package",
			"internal/devtool/coveragepatch/coveragepatch.go",
			"# x",
			[]string{
				"compile-changed",
				"coverage-patch-test",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified check-base-merge Go harness",
			"test/scripts/check_base_merge_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified basemerge package",
			"internal/devtool/basemerge/basemerge.go",
			"# x",
			[]string{
				"check-base-merge-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified check-base-merge command",
			"cmd/devtool/check_base_merge.go",
			"package main // x",
			[]string{
				"check-base-merge-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified backport-audit Go harness",
			"test/scripts/backport_audit_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified open-backport-pr Go harness",
			"test/scripts/open_backport_pr_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified new-changelog-fragment Go source",
			"internal/devtool/changelog/fragment.go",
			"package changelog // x",
			[]string{
				"changelog-check",
				"changelog-checker-test",
				"changelog-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"new-changelog-fragment-test",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified new-changelog-fragment command",
			"cmd/devtool/new_changelog_fragment.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"new-changelog-fragment-test",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified new-changelog-fragment command test",
			"cmd/devtool/new_changelog_fragment_test.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"new-changelog-fragment-test",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified new-changelog-fragment Go harness",
			"test/scripts/new_changelog_fragment_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified envelope driver",
			"scripts/hermetic-envelope.sh",
			"# x",
			[]string{"envelope-test", "shell-portability", "shellcheck"},
		},
		{
			"modified envelope Go harness",
			"test/scripts/envelope_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified cleanup Go source",
			"internal/devtool/cleanup/eligibility.go",
			"package cleanup // x",
			[]string{
				"cleanup-branches-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified cleanup command",
			"cmd/devtool/cleanup_merged_branches.go",
			"package main // x",
			[]string{
				"cleanup-branches-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified cleanup command test",
			"cmd/devtool/cleanup_merged_branches_test.go",
			"package main // x",
			[]string{
				"cleanup-branches-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified cleanup Go harness",
			"test/scripts/cleanup_merged_branches_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified shell-portability checker",
			"ci/check-shell-portability.sh",
			"# x",
			[]string{"shell-portability", "shell-portability-test", "shellcheck"},
		},
		{
			"modified shell-portability Go harness",
			"test/scripts/check_shell_portability_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified ci-guards Go checker",
			"internal/devtool/ciguards/pipes.go",
			"package ciguards // x",
			[]string{
				"ci-guards-check",
				"ci-guards-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified ci-guards command",
			"cmd/devtool/ci_guards.go",
			"package main // x",
			[]string{
				"ci-guards-check",
				"ci-guards-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified ci-guards command test",
			"cmd/devtool/ci_guards_test.go",
			"package main // x",
			[]string{
				"ci-guards-check",
				"ci-guards-check-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified ci-guards Go harness",
			"test/scripts/ci_guards_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified classify-changes Go source",
			"internal/devtool/classify/rules.go",
			"package classify // x",
			[]string{
				"changelog-check",
				"changelog-checker-test",
				"changelog-check-test",
				"ci-guards-check",
				"classify-changes-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified classify-changes command",
			"cmd/devtool/classify_changes.go",
			"package main // x",
			[]string{
				"classify-changes-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified classify-changes command test",
			"cmd/devtool/classify_changes_test.go",
			"package main // x",
			[]string{
				"classify-changes-test",
				"compile-changed",
				"docs-linkcheck",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified classify-changes Go harness",
			"test/scripts/classify_changes_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified base-SHA resolver package",
			"internal/devtool/eventbase/eventbase.go",
			"package eventbase // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"event-base-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified event-base command",
			"cmd/devtool/event_base.go",
			"package main // x",
			[]string{
				"compile-changed",
				"docs-linkcheck",
				"event-base-test",
				"lint-changed",
				"test-changed",
				"validate-fmt-changed",
			},
		},
		{
			"modified event-base Go harness",
			"test/scripts/event_base_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified workflow",
			".github/workflows/ci.yml",
			"# x",
			[]string{"actionlint", "ci-guards-check", "scheduled-failure-test"},
		},
		{
			"modified scheduled-failure reporter",
			"ci/report-scheduled-failure.sh",
			"# x",
			[]string{"scheduled-failure-test", "shell-portability", "shellcheck"},
		},
		{
			"modified surface-sweep script",
			"scripts/surface-sweep.sh",
			"# x",
			[]string{"shell-portability", "shellcheck", "surface-sweep-test"},
		},
		{
			"modified quiet-run script",
			"scripts/quiet-run.sh",
			"# x",
			[]string{"quiet-run-test", "shell-portability", "shellcheck"},
		},
		{
			"modified quiet-run Go harness",
			"test/scripts/quiet_run_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified surface-sweep Go harness",
			"test/scripts/surface_sweep_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified changed-targets Go harness",
			"test/scripts/changed_targets_test.go",
			"# x",
			testScriptsGoTargets,
		},
		{
			"modified dev-VM auth script",
			".agents-sandbox/github-auth.sh",
			"# x",
			[]string{"shell-portability", "shellcheck"},
		},
		{
			"modified image-data shim",
			"internal/sandbox/image/data/agents-sandbox-path.sh",
			"# x",
			[]string{"compile-all", "lint", "shell-portability", "shellcheck", "test", "validate-fmt"},
		},
		{
			"modified image-data shim with literal asterisk in name",
			"internal/sandbox/image/data/*shim.sh",
			"# x",
			[]string{"compile-all", "lint", "shell-portability", "shellcheck", "test", "validate-fmt"},
		},
		{"modified codecov config", ".codecov.yml", "# x", []string{"coverage-patch-test"}},
		{"nested markdown selects nothing", ".github/PULL_REQUEST_TEMPLATE.md", "# x", nil},
		{"dev-VM dockerfile selects nothing", ".agents-sandbox/Dockerfile", "FROM x", nil},
		{"opencode config selects nothing", "opencode.jsonc", "{}", nil},
		{"coderabbit config selects nothing", ".coderabbit.yaml", "language: en-US\n", nil},
		{"operator brain selects the brain check", ".operator-shared/specs/x.md", "# b2", []string{"brain-check"}},
	}
	for _, tt := range localCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := newMapRepo(t)
			repo.Write(tt.path, tt.content)
			assertSorted(t, tt.name, runMap(t, repo.Dir(), "local", "", nil).Stdout, tt.want...)
		})
	}

	t.Run("unrecognized Makefile selects all", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		repo.Write("Makefile", "all:\n")
		assertSorted(t, "Makefile selects all", runMap(t, repo.Dir(), "local", "", nil).Stdout, fullCheckTargets(t)...)
	})

	t.Run("deleted tracked Go", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		repo.Remove("internal/foo/foo.go")
		assertSorted(t, "deleted tracked Go", runMap(t, repo.Dir(), "local", "", nil).Stdout, goDocs...)
	})

	t.Run("untracked new Go", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		repo.Write("internal/new/new.go", "package new\n")
		assertSorted(t, "untracked new Go", runMap(t, repo.Dir(), "local", "", nil).Stdout, goDocs...)
	})

	t.Run("module input drops scoped lint", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		repo.Write("go.mod", "module example.com/x\n\ngo 1.27\n")
		repo.Write("internal/foo/foo.go", "package foo // x\n")
		assertSorted(
			t,
			"go.mod plus Go",
			runMap(t, repo.Dir(), "local", "", nil).Stdout,
			"compile-all",
			"docs-linkcheck",
			"lint",
			"test",
			"validate-fmt",
		)
	})

	t.Run("failing ls-files is an error", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		shimDir := writeFailingLSFilesGitShim(t)
		result := runMap(t, repo.Dir(), "local", "", map[string]string{
			"PATH": shimDir + string(os.PathListSeparator) + envOption("PATH"),
		})
		if result.Status == 0 {
			t.Errorf("a failing git ls-files exited 0, want non-zero")
		}
		if !strings.Contains(result.Stderr, "simulated ls-files failure") {
			t.Errorf("stderr = %q, want the git failure forwarded", result.Stderr)
		}
	})

	t.Run("rename selects both classes", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		repo.Rename("docs/guide.md", ".operator-shared/guide.md")
		assertSorted(
			t,
			"rename selects both classes",
			runMap(t, repo.Dir(), "local", "", nil).Stdout,
			"brain-check",
			"docs-linkcheck",
		)
	})

	t.Run("branch uses the merge base", func(t *testing.T) {
		t.Parallel()
		repo := newMapDivergedRepo(t)
		assertSorted(t, "branch merge base", runMap(t, repo.Dir(), "branch", "main", nil).Stdout, "docs-linkcheck")
	})

	t.Run("branch with missing base selects all", func(t *testing.T) {
		t.Parallel()
		repo := newMapDivergedRepo(t)
		assertSorted(
			t,
			"branch missing base",
			runMap(t, repo.Dir(), "branch", "no-such-ref", nil).Stdout,
			fullCheckTargets(t)...)
	})

	t.Run("usage", func(t *testing.T) {
		t.Parallel()
		repo := newMapRepo(t)
		if result := runMap(t, repo.Dir(), "", "", nil); result.Status != 2 {
			t.Errorf("no mode exit status = %d, want 2", result.Status)
		}
		if result := runMap(t, repo.Dir(), "bogus", "", nil); result.Status != 2 {
			t.Errorf("unknown mode exit status = %d, want 2", result.Status)
		}
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		result := RunDevtool(
			t,
			t.TempDir(),
			nil,
			"changed-targets",
			"--repo",
			missing,
			"local",
		)
		if result.Status != 2 {
			t.Errorf("non-repository exit status = %d, want 2", result.Status)
		}
		if result := RunDevtool(
			t,
			t.TempDir(),
			nil,
			"changed-targets",
			"--help",
		); result.Status != 0 {
			t.Errorf("--help exit status = %d, want 0", result.Status)
		}
	})
}

// TestChangedTargetsRequiresTrustedMakeRootFromNonRepositoryCwd pins that the
// Makefile root is never derived from the inspected --repo or the working
// directory: a direct invocation without DEVTOOL_REPO_ROOT fails with an
// actionable usage error instead of evaluating an untrusted Makefile.
func TestChangedTargetsRequiresTrustedMakeRootFromNonRepositoryCwd(t *testing.T) {
	t.Parallel()
	repo := New(t)
	repo.Write("Makefile", "print-check-targets:\n\t@echo \"docs-linkcheck test\"\n")
	repo.Write("docs/guide.md", "# d\n")
	repo.Commit("base")
	repo.Write("docs/guide.md", "# d2\n")

	result := RunDevtool(
		t,
		t.TempDir(),
		map[string]string{"DEVTOOL_REPO_ROOT": ""},
		"changed-targets",
		"--repo",
		repo.Dir(),
		"local",
	)
	if result.Status != 2 {
		t.Fatalf("status = %d, want 2; stderr: %s", result.Status, result.Stderr)
	}
	if !strings.Contains(result.Stderr, "--make-root") || !strings.Contains(result.Stderr, "DEVTOOL_REPO_ROOT") {
		t.Fatalf("stderr = %q, want actionable make-root hint", result.Stderr)
	}
}

// TestChangedTargetsMakeRootAuthority pins that only an explicit --make-root
// or DEVTOOL_REPO_ROOT supplies the target list, while the inspected --repo's
// Makefile and the caller's working directory are never evaluated.
func TestChangedTargetsMakeRootAuthority(t *testing.T) {
	t.Parallel()
	trusted := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(trusted, "Makefile"),
		[]byte("print-check-targets:\n\t@echo \"trusted-only\"\n"),
		0o600,
	); err != nil {
		t.Fatalf("write trusted Makefile: %v", err)
	}
	inspected := New(t)
	inspected.Write("Makefile", "print-check-targets:\n\t@echo \"untrusted-only\"\n")
	inspected.Write("unknown.txt", "x\n")
	inspected.Commit("base")
	inspected.Write("unknown.txt", "y\n")

	t.Run("explicit make root wins over env", func(t *testing.T) {
		t.Parallel()
		result := RunDevtool(
			t,
			t.TempDir(),
			map[string]string{"DEVTOOL_REPO_ROOT": inspected.Dir()},
			"changed-targets",
			"--repo",
			inspected.Dir(),
			"--make-root",
			trusted,
			"local",
		)
		assertStatus(t, result, 0)
		if result.Stdout != "trusted-only\n" {
			t.Fatalf("stdout = %q, want trusted-only", result.Stdout)
		}
	})

	t.Run("working directory is not a make root", func(t *testing.T) {
		t.Parallel()
		caller := New(t)
		caller.Write("Makefile", "print-check-targets:\n\t@echo \"trusted-only\"\n")
		caller.Commit("base")
		result := RunDevtool(
			t,
			caller.Dir(),
			map[string]string{"DEVTOOL_REPO_ROOT": ""},
			"changed-targets",
			"--repo",
			inspected.Dir(),
			"local",
		)
		assertStatus(t, result, 2)
		if result.Stdout != "" {
			t.Fatalf("stdout = %q, want empty", result.Stdout)
		}
	})
}

// TestMakefileDevtoolHandoff pins that Make runs the checked-in devtool
// launcher from a checkout path containing spaces and that the launcher
// resolves an explicit DEVTOOL path as one shell word, both for a path
// containing spaces and for a bare filename that would otherwise resolve
// through PATH.
func TestMakefileDevtoolHandoff(t *testing.T) {
	t.Parallel()
	targets := []string{
		"lint-changed", "test-changed", "compile-changed",
		"check-local-changes", "check-branch-changes",
	}
	for _, mode := range []struct {
		name  string
		space bool
	}{
		{"path with spaces", true},
		{"bare filename", false},
	} {
		for _, target := range targets {
			t.Run(mode.name+" "+target, func(t *testing.T) {
				t.Parallel()
				base := t.TempDir()
				dir := filepath.Join(base, "checkout with space")
				if err := os.MkdirAll(dir, 0o750); err != nil {
					t.Fatalf("create fixture dir: %v", err)
				}
				makefile, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile"))
				if err != nil {
					t.Fatalf("read Makefile: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "Makefile"), makefile, 0o600); err != nil {
					t.Fatalf("copy Makefile: %v", err)
				}
				launcher, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"))
				if err != nil {
					t.Fatalf("read devtool launcher: %v", err)
				}
				if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o750); err != nil {
					t.Fatalf("create scripts dir: %v", err)
				}
				testutil.WriteExecutable(t, filepath.Join(dir, "scripts", "devtool.sh"), launcher)
				devtoolPath := filepath.Join(dir, "devtool")
				if mode.space {
					spaceDir := filepath.Join(dir, "with space")
					if err := os.MkdirAll(spaceDir, 0o750); err != nil {
						t.Fatalf("create space dir: %v", err)
					}
					devtoolPath = filepath.Join(spaceDir, "devtool")
				}
				testutil.WriteExecutable(t, devtoolPath, []byte("#!/bin/sh\nexit 0\n"))
				devtool := devtoolPath
				if !mode.space {
					devtool = "devtool"
				}
				result := runRepositoryMake(t, dir, map[string]string{"DEVTOOL": devtool}, target)
				assertStatus(t, result, 0)
			})
		}
	}
}

// TestChangedLoopBuildsDevtoolOnce pins that the fast loops build cmd/devtool
// once into a temp directory and export DEVTOOL to their children, instead of
// rebuilding the launcher for every devtool-consuming target.
func TestChangedLoopBuildsDevtoolOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"local", []string{"check-local-changes"}},
		{"branch", []string{"check-branch-changes", "PR=123"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := New(t)
			launcher, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"))
			if err != nil {
				t.Fatalf("read devtool launcher: %v", err)
			}
			makefile, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile"))
			if err != nil {
				t.Fatalf("read Makefile: %v", err)
			}
			repo.Write("Makefile", string(makefile))
			repo.Write("scripts/devtool.sh", string(launcher))
			if err := os.Chmod(filepath.Join(repo.Dir(), "scripts", "devtool.sh"), 0o755); err != nil {
				t.Fatalf("chmod scripts/devtool.sh: %v", err)
			}
			repo.Commit("base")

			binDir := t.TempDir()
			goLog := filepath.Join(t.TempDir(), "go.log")
			devtoolLog := filepath.Join(t.TempDir(), "devtool.log")
			goStub := "#!/bin/sh\n" +
				"set -eu\n" +
				"printf '%s\\n' \"$*\" >> \"$FAKE_GO_LOG\"\n" +
				"out=\n" +
				"while [ \"$#\" -gt 0 ]; do\n" +
				"  if [ \"$1\" = -o ]; then out=\"$2\"; shift 2; else shift; fi\n" +
				"done\n" +
				"if [ -n \"$out\" ]; then\n" +
				"  mkdir -p \"$(dirname \"$out\")\"\n" +
				"  printf '%s\\n' '#!/bin/sh' 'printf \"%s\\n\" \"$0\" >> \"$FAKE_DEVTOOL_LOG\"' 'exit 0' > \"$out\"\n" +
				"  chmod 755 \"$out\"\n" +
				"fi\n"
			testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(goStub))

			result := runMakeTarget(t, repo.Dir(), map[string]string{
				"DEVTOOL":          "",
				"FAKE_GO_LOG":      goLog,
				"FAKE_DEVTOOL_LOG": devtoolLog,
				"PATH":             binDir + string(os.PathListSeparator) + envOption("PATH"),
			}, tc.args...)
			assertStatus(t, result, 0)

			var builds []string
			for line := range strings.SplitSeq(readText(t, goLog), "\n") {
				if strings.Contains(line, "build -tags microsandbox_ffi_path") &&
					strings.Contains(line, "./cmd/devtool") {
					builds = append(builds, line)
				}
			}
			if len(builds) != 1 {
				t.Fatalf("devtool builds = %d, want 1:\n%s", len(builds), readText(t, goLog))
			}
			devtoolLines := strings.Split(strings.TrimSpace(readText(t, devtoolLog)), "\n")
			if len(devtoolLines) < 2 {
				t.Fatalf("devtool executions = %d, want at least 2:\n%s", len(devtoolLines), readText(t, devtoolLog))
			}
			builtDir := filepath.Dir(devtoolLines[0])
			if _, err := os.Stat(builtDir); !os.IsNotExist(err) {
				t.Fatalf("devtool temp dir %s still exists after loop: err=%v", builtDir, err)
			}
		})
	}
}

// TestChangedLoopCleansDevtoolTempOnSignal pins that an interrupted fast-loop
// recipe removes its temporary devtool build directory.
func TestChangedLoopCleansDevtoolTempOnSignal(t *testing.T) {
	t.Parallel()
	repo := New(t)
	makefile, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	repo.Write("Makefile", string(makefile))
	repo.Commit("base")

	binDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "started")
	goStub := "#!/bin/sh\n" +
		"printf started > \"$FAKE_GO_MARKER\"\n" +
		"sleep 30\n"
	testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(goStub))
	tempParent := t.TempDir()

	environ := overlayEnvironment(
		testutil.GitIsolationEnvironment(
			os.Environ(),
		), //testenv:allow the fixture make needs the caller's PATH and toolchain selection
		map[string]string{
			"DEVTOOL":        "",
			"TMPDIR":         tempParent,
			"FAKE_GO_MARKER": marker,
			"PATH":           binDir + string(os.PathListSeparator) + envOption("PATH"),
		},
	)
	filtered := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "MAKEFLAGS=") {
			filtered = append(filtered, entry)
		}
	}
	filtered = append(filtered, "MAKEFLAGS=")

	cmd := exec.Command(
		"make", "-s", "-C", repo.Dir(), "-f", filepath.Join(repositoryRoot(t), "Makefile"),
		"MEMORY_GIB=8", "check-local-changes",
	)
	cmd.Env = filtered
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start make: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //testenv:allow the test reaps the process group it started
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the recipe to start the devtool build")
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow the test polls the fake build marker
	}
	if err := syscall.Kill(
		-cmd.Process.Pid,
		syscall.SIGTERM,
	); err != nil { //testenv:allow the test interrupts the process group it started
		t.Fatalf("signal process group: %v", err)
	}
	waitErr := cmd.Wait()
	if waitErr == nil {
		t.Fatal("make exited 0 after SIGTERM")
	}
	entries, err := os.ReadDir(tempParent)
	if err != nil {
		t.Fatalf("read temp parent: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp parent left %d entries after SIGTERM: %v", len(entries), entries)
	}
}

// TestChangedLoopsPropagateChangelogPresenceFailure pins that an empty target
// selection fails when the changelog-presence child fails, instead of printing
// "no changed files" and exiting zero.
func TestChangedLoopsPropagateChangelogPresenceFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		target string
		args   []string
	}{
		{"local", "check-local-changes", nil},
		{"branch", "check-branch-changes", []string{"BASE=HEAD"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			repo := New(t)
			makefile, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile"))
			if err != nil {
				t.Fatalf("read Makefile: %v", err)
			}
			repo.Write("Makefile", string(makefile))
			launcher, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"))
			if err != nil {
				t.Fatalf("read devtool launcher: %v", err)
			}
			repo.Write("scripts/devtool.sh", string(launcher))
			repo.Write("changelog.d/bad.feature.md", "x\n")
			if err := os.Chmod(filepath.Join(repo.Dir(), "scripts", "devtool.sh"), 0o755); err != nil {
				t.Fatalf("chmod scripts/devtool.sh: %v", err)
			}
			repo.Commit("base")

			args := append([]string{}, test.args...)
			args = append(args, test.target)
			result := runRepositoryMake(t, repo.Dir(), nil, args...)
			if result.Status == 0 {
				t.Fatalf("%s exited 0 despite changelog-presence failing:\n%s%s",
					test.target, result.Stdout, result.Stderr)
			}
			if strings.Contains(result.Stdout, "no changed files") {
				t.Fatalf("%s reported no changed files after the child failed:\n%s",
					test.target, result.Stdout)
			}
		})
	}
}

// fullCheckTargets reads the full `make check` target set the map falls back to,
// independently of the map: the fail-safe selection must equal what make
// actually runs, so it cannot be validated against the map's own output.
func fullCheckTargets(t *testing.T) []string {
	t.Helper()
	root := repositoryRoot(t)
	// Read the Makefile so a change to it busts the test cache.
	if _, err := os.ReadFile(filepath.Join(root, "Makefile")); err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	out, err := makePrintCheckTargets(root)
	if err != nil {
		t.Fatalf("make print-check-targets: %v", err)
	}
	targets := strings.Fields(out)
	slices.Sort(targets)
	return targets
}

// makePrintCheckTargets runs the Makefile's print-check-targets with MAKEFLAGS
// cleared, the way devtool changed-targets does, so a parent make cannot leak
// a jobserver or nested-make flag into the read.
func makePrintCheckTargets(root string) (string, error) {
	//testenv:allow the helper forwards the parent environment to make, minus MAKEFLAGS
	environ := os.Environ()
	env := make([]string, 0, len(environ))
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "MAKEFLAGS=") {
			env = append(env, entry)
		}
	}
	command := exec.Command("make", "-s", "--no-print-directory", "-C", root, "print-check-targets")
	env = append(env, "MAKEFLAGS=")
	command.Env = env
	out, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return string(out), nil
}

// newMapRepo builds the baseline repo layout the map's cases modify.
func newMapRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := New(tb)
	repo.Write("internal/foo/foo.go", "package foo\n")
	repo.Write("cmd/app/main.go", "package main\n")
	repo.Write("README.md", "# t\n")
	repo.Write("docs/guide.md", "# d\n")
	repo.Write("Makefile", "")
	repo.Write(".operator-shared/specs/x.md", "# b\n")
	repo.Commit("base")
	return repo
}

// newMapDivergedRepo builds a repo where feature changes a docs page and main
// advances after the divergence, so only the merge base is correct.
func newMapDivergedRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := newMapRepo(tb)
	base, err := repo.Head()
	if err != nil {
		tb.Fatalf("read HEAD: %v", err)
	}

	repo.SetBranch("feature", base)
	repo.Checkout("feature")
	repo.Write("docs/guide.md", "# d3\n")
	repo.Commit("feature docs")

	repo.Checkout("main")
	repo.Write("Makefile", "all:\n")
	repo.Commit("main unreconciled")

	repo.Checkout("feature")
	return repo
}

// writeFailingLSFilesGitShim writes a `git` that fails on ls-files and delegates
// everything else to the real git, returning the shim directory.
func writeFailingLSFilesGitShim(tb testing.TB) string {
	tb.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		tb.Fatalf("locate git: %v", err)
	}
	shimDir := tb.TempDir()
	shim := "#!/usr/bin/env bash\n" +
		"for arg in \"$@\"; do\n" +
		"  if [[ \"$arg\" == \"ls-files\" ]]; then\n" +
		"    printf 'simulated ls-files failure\\n' >&2\n" +
		"    exit 1\n" +
		"  fi\n" +
		"done\n" +
		"exec " + realGit + " \"$@\"\n"
	testutil.WriteExecutable(tb, filepath.Join(shimDir, "git"), []byte(shim))
	return shimDir
}

// runMap runs `devtool changed-targets` against repoDir.
func runMap(t *testing.T, repoDir, mode, base string, extra map[string]string) ScriptResult {
	t.Helper()
	args := []string{"changed-targets", "--repo", repoDir}
	if base != "" {
		args = append(args, "--base", base)
	}
	args = append(args, mode)
	env := map[string]string{"DEVTOOL_REPO_ROOT": repositoryRoot(t)}
	maps.Copy(env, extra)
	return RunDevtool(t, repoDir, env, args...)
}

// assertSorted compares the newline-separated selected targets, sorted, to want.
func assertSorted(t *testing.T, name, stdout string, want ...string) {
	t.Helper()
	got := splitSortedLines(stdout)
	sorted := slices.Clone(want)
	slices.Sort(sorted)
	if diff := cmp.Diff(sorted, got); diff != "" {
		t.Errorf("%s: selected (-want +got):\n%s", name, diff)
	}
}

// splitSortedLines splits a newline-separated list, dropping empties, sorted.
func splitSortedLines(stdout string) []string {
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	slices.Sort(lines)
	return lines
}

// TestCheckBranchChangesPrintsCoveragePatchReminder pins that the branch loop
// prints the coverage-patch reminder only after a passing selection, and lets
// the selection's failure propagate without the note.
func TestCheckBranchChangesPrintsCoveragePatchReminder(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name       string
		base       string
		runnerExit string
		wantStatus int
		wantNote   string
	}{
		{
			name:       "passing selection reminds",
			base:       "HEAD",
			runnerExit: "0",
			wantStatus: 0,
			wantNote:   "note: run make coverage-patch BASE='HEAD' before pushing",
		},
		{
			name:       "failing selection does not remind",
			base:       "HEAD",
			runnerExit: "1",
			wantStatus: 2,
			wantNote:   "",
		},
		{
			name:       "single quote stays escaped in reminder",
			base:       "refs/heads/topic'quoted",
			runnerExit: "0",
			wantStatus: 0,
			wantNote:   "note: run make coverage-patch BASE='refs/heads/topic'\\''quoted' before pushing",
		},
		{
			name:       "double quote stays quoted in reminder",
			base:       `refs/heads/topic"quoted`,
			runnerExit: "0",
			wantStatus: 0,
			wantNote:   `note: run make coverage-patch BASE='refs/heads/topic"quoted' before pushing`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			makefile, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile"))
			if err != nil {
				t.Fatalf("read Makefile: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "Makefile"), makefile, 0o600); err != nil {
				t.Fatalf("copy Makefile: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o750); err != nil {
				t.Fatalf("create scripts dir: %v", err)
			}
			testutil.WriteExecutable(
				t,
				filepath.Join(dir, "scripts", "devtool.sh"),
				[]byte("#!/usr/bin/env bash\nset -euo pipefail\nprintf 'docs-linkcheck\\n'\n"),
			)
			runner := filepath.Join(dir, "check-runner")
			testutil.WriteExecutable(
				t,
				runner,
				[]byte("#!/usr/bin/env bash\nset -euo pipefail\nexit "+testCase.runnerExit+"\n"),
			)
			devtool := filepath.Join(dir, "devtool")
			testutil.WriteExecutable(t, devtool, []byte("#!/bin/sh\nexit 0\n"))
			result := runMakeTarget(
				t,
				dir,
				map[string]string{"CHECK_RUNNER": runner, "DEVTOOL": devtool},
				"check-branch-changes",
				"BASE="+testCase.base,
			)
			assertStatus(t, result, testCase.wantStatus)
			if testCase.wantNote == "" {
				if strings.Contains(result.Stdout, "note: run make coverage-patch") {
					t.Errorf("stdout = %q, want no reminder", result.Stdout)
				}
				return
			}
			if !strings.Contains(result.Stdout, testCase.wantNote) {
				t.Errorf("stdout = %q, want reminder %q", result.Stdout, testCase.wantNote)
			}
		})
	}
}
