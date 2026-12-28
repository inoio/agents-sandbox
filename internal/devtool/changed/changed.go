package changed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

// ErrUnresolvableBase means branch mode could not resolve the base ref.
var ErrUnresolvableBase = errors.New("cannot resolve base ref")

// Mode selects the diff scope.
type Mode string

const (
	Local  Mode = "local"
	Branch Mode = "branch"
)

// Options controls changed-file discovery.
type Options struct {
	Repo       string
	Base       string
	Mode       Mode
	WithStatus bool
}

// Files returns the paths a diff touched, optionally status-prefixed.
func Files(opts Options) ([]string, error) {
	diffFlag := "--name-only"
	if opts.WithStatus {
		diffFlag = "--name-status"
	}

	var diffOutput string
	switch opts.Mode {
	case Branch:
		// Run returns an empty string on any git error, so an empty merge base
		// covers both a failing git invocation and an empty result.
		mergeBase, _ := git.MergeBase(opts.Repo, opts.Base)
		if mergeBase == "" {
			return nil, ErrUnresolvableBase
		}
		output, err := git.Run(opts.Repo, "diff", "--no-renames", diffFlag, mergeBase)
		if err != nil {
			return nil, err
		}
		diffOutput = output
	case Local:
		if git.HeadExists(opts.Repo) {
			output, err := git.Run(opts.Repo, "diff", "--no-renames", diffFlag, "HEAD")
			if err != nil {
				return nil, err
			}
			diffOutput = output
		}
	default:
		return nil, fmt.Errorf("unknown mode: %s", opts.Mode)
	}

	untrackedOutput, err := git.Run(opts.Repo, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	files := splitLines(diffOutput)
	for _, path := range splitLines(untrackedOutput) {
		if opts.WithStatus {
			path = "??\t" + path
		}
		files = append(files, path)
	}
	return files, nil
}

// Packages returns the Go package directories a diff touched.
func Packages(repo, base string, mode Mode) ([]string, error) {
	files, err := Files(Options{Repo: repo, Base: base, Mode: mode, WithStatus: false})
	if errors.Is(err, ErrUnresolvableBase) {
		return []string{"./..."}, nil
	}
	if err != nil {
		return nil, err
	}
	packages := map[string]struct{}{}
	for _, path := range files {
		switch path {
		case "go.mod", "go.sum", ".golangci.yml":
			return []string{"./..."}, nil
		}
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		directory := filepath.Dir(path)
		if inNestedModule(repo, directory) || !hasGoFile(filepath.Join(repo, directory)) {
			continue
		}
		packages["./"+directory] = struct{}{}
	}
	return slices.Sorted(maps.Keys(packages)), nil
}

func inNestedModule(repo, relative string) bool {
	for relative != "." {
		if _, err := os.Stat(filepath.Join(repo, relative, "go.mod")); err == nil {
			return true
		}
		relative = filepath.Dir(relative)
	}
	return false
}

func hasGoFile(directory string) bool {
	entries, err := os.ReadDir(directory)
	if err != nil { // gomutants:disable BRANCH_IF reason="os.ReadDir returns no entries with the error, so falling through the empty loop returns the same false"
		return false
	}
	for _, entry := range entries {
		// Match a shell `*.go` glob, which skips dotfiles.
		if strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		if _, err := os.Stat(filepath.Join(directory, entry.Name())); err == nil {
			return true
		}
	}
	return false
}

type processCommand interface {
	Output() ([]byte, error)
}

var (
	runMakeCommand     = defaultRunMake
	newMakeExecCommand = defaultNewMakeExecCommand
)

func defaultNewMakeExecCommand(name string, args, env []string) processCommand {
	command := exec.CommandContext(context.Background(), name, args...)
	command.Env = env
	return command
}

func defaultRunMake(name string, args, env []string) (string, error) {
	output, err := newMakeExecCommand(name, args, env).Output()
	if err != nil {
		return "", err
	}
	return string(output), nil
}

// FullTargets reads the full `make check` target set from the Makefile.
func FullTargets(repoRoot, makeCommand string) ([]string, error) {
	if makeCommand == "" {
		makeCommand = "make"
	}
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "MAKEFLAGS=")
	})
	env = append(env, "MAKEFLAGS=")
	args := []string{"-s", "--no-print-directory", "-C", repoRoot, "print-check-targets"}
	output, err := runMakeCommand(makeCommand, args, env)
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(output)
	if line == "" {
		return nil, errors.New("empty target list")
	}
	return strings.Fields(line), nil
}

// MapTargets maps changed paths to the targets a full check set selects.
func MapTargets(files, allTargets []string) []string {
	selected := map[string]struct{}{}
	add := func(targets ...string) {
		for _, target := range targets {
			selected[target] = struct{}{}
		}
	}
	for _, path := range files {
		if path == "" {
			continue
		}
		if !addFilePathTargets(path, add) {
			return SelectAll(allTargets)
		}
	}
	return sortedUnique(selected)
}

const (
	ciGuardsCheck               = "ci-guards-check"
	prReviewGateTest            = "pr-review-gate-test"
	prReviewStateTest           = "pr-review-state-test"
	requestCoderabbitReviewTest = "request-coderabbit-review-test"
	waitForReviewTest           = "wait-for-review-test"
	coveragePatchTest           = "coverage-patch-test"
)

var exactTargetGroups = map[string][]string{
	"ci/check-docs.sh":                             {"docs-linkcheck", "docs-linkcheck-test"},
	"test/scripts/check_docs_test.go":              {"docs-linkcheck", "docs-linkcheck-test"},
	"ci/check-changelog.sh":                        {"changelog-check", "changelog-check-test", ciGuardsCheck},
	"test/scripts/changelog_test.go":               {"changelog-check", "changelog-check-test", ciGuardsCheck},
	"ci/check-ci-guards.sh":                        {ciGuardsCheck, "ci-guards-check-test"},
	"test/scripts/ci_guards_test.go":               {ciGuardsCheck, "ci-guards-check-test"},
	"ci/check-shell-portability.sh":                {"shell-portability", "shell-portability-test"},
	"test/scripts/check_shell_portability_test.go": {"shell-portability", "shell-portability-test"},
	"ci/event-base.sh":                             {"event-base-test", ciGuardsCheck},
	"test/scripts/event_base_test.go":              {"event-base-test", ciGuardsCheck},
	"ci/classify-changes.sh":                       {"classify-changes-test", ciGuardsCheck},
	"test/scripts/classify_changes_test.go":        {"classify-changes-test", ciGuardsCheck},
	"ci/report-scheduled-failure.sh":               {"scheduled-failure-test"},
	"test/scripts/scheduled_failure_test.go":       {"scheduled-failure-test"},
	"ci/check-deadcode.sh":                         {"deadcode-test"},
	"test/scripts/deadcode_test.go":                {"deadcode-test"},
	"test/scripts/changed_files_test.go":           {"changed-files-test"},
	"test/scripts/changed_packages_test.go":        {"changed-packages-test"},
	"test/scripts/changed_targets_test.go":         {"changed-targets-test"},
	"scripts/check.sh":                             {"check-test"},
	"test/scripts/check_test.go":                   {"check-test"},
	"scripts/quiet-run.sh":                         {"quiet-run-test"},
	"test/scripts/quiet_run_test.go":               {"quiet-run-test"},
	"scripts/cleanup-merged-branches.sh":           {"cleanup-branches-test"},
	"test/scripts/cleanup_merged_branches_test.go": {"cleanup-branches-test"},
	"scripts/surface-sweep.sh":                     {"surface-sweep-test"},
	"test/scripts/surface_sweep_test.go":           {"surface-sweep-test"},
	"scripts/journeys-summary.sh":                  {"journeys-summary-test"},
	"test/scripts/journeys_summary_test.go":        {"journeys-summary-test"},
	"scripts/hermetic-envelope.sh":                 {"envelope-test"},
	"test/scripts/envelope_test.go":                {"envelope-test"},
	"scripts/upstream-drift.sh":                    {"upstream-drift-test"},
	"test/scripts/upstream_drift_test.go":          {"upstream-drift-test"},
	"scripts/rebase-status.sh":                     {"rebase-status-test"},
	"test/scripts/rebase_status_test.go":           {"rebase-status-test"},
	"scripts/enqueue-pr.sh":                        {"enqueue-pr-test"},
	"test/scripts/enqueue_pr_test.go":              {"enqueue-pr-test"},
	"scripts/pr-review-gate.sh":                    {prReviewGateTest},
	"test/scripts/pr_review_gate_test.go":          {"pr-review-gate-test"},
	"scripts/coderabbit-summary.jq": {
		prReviewGateTest,
		prReviewStateTest,
		requestCoderabbitReviewTest,
		waitForReviewTest,
	},
	"scripts/pr-review-state.sh":                     {prReviewStateTest},
	"scripts/pr-review-state.jq":                     {prReviewStateTest},
	"scripts/pr-review-resolve.sh":                   {prReviewStateTest},
	"scripts/pr-review-record.sh":                    {prReviewStateTest},
	"scripts/coderabbit-allowance.sh":                {prReviewStateTest},
	"test/scripts/pr_review_state_test.go":           {prReviewStateTest},
	"test/scripts/pr_review_resolve_test.go":         {prReviewStateTest},
	"test/scripts/pr_review_record_test.go":          {prReviewStateTest},
	"test/scripts/coderabbit_allowance_test.go":      {prReviewStateTest},
	"scripts/request-coderabbit.sh":                  {"request-coderabbit-test"},
	"test/scripts/request_coderabbit_test.go":        {"request-coderabbit-test"},
	"scripts/request-coderabbit-review.sh":           {requestCoderabbitReviewTest},
	"test/scripts/request_coderabbit_review_test.go": {requestCoderabbitReviewTest},
	"scripts/wait-for-review.sh":                     {waitForReviewTest},
	"test/scripts/wait_for_review_test.go":           {waitForReviewTest},
	"scripts/wait-for-greptile.sh":                   {"wait-for-greptile-test"},
	"test/scripts/wait_for_greptile_test.go":         {"wait-for-greptile-test"},
	"scripts/wait-for-checks.sh":                     {"wait-for-checks-test"},
	"test/scripts/wait_for_checks_test.go":           {"wait-for-checks-test"},
	"scripts/coverage-patch.sh":                      {coveragePatchTest},
	"test/scripts/coverage_patch_test.go":            {coveragePatchTest},
	".codecov.yml":                                   {coveragePatchTest},
	"scripts/check-base-merge.sh":                    {"check-base-merge-test"},
	"test/scripts/check_base_merge_test.go":          {"check-base-merge-test"},
	"scripts/fetch-base.sh":                          {"fetch-base-test"},
	"test/scripts/fetch_base_test.go":                {"fetch-base-test"},
	"scripts/brain-check.sh":                         {"brain-check", "brain-check-test"},
	"test/scripts/brain_check_test.go":               {"brain-check", "brain-check-test"},
	"test/scripts/backport_audit_test.go":            {"backport-audit-test"},
	"test/scripts/open_backport_pr_test.go":          {"open-backport-pr-test"},
	"scripts/new-changelog-fragment.sh":              {"new-changelog-fragment-test"},
	"test/scripts/new_changelog_fragment_test.go":    {"new-changelog-fragment-test"},
}

func addNamedTargets(path string, add func(...string)) bool {
	if targets, ok := exactTargetGroups[path]; ok {
		add(targets...)
		return true
	}
	switch {
	case shellMatch("cmd/devtool/*.go", path), shellMatch("internal/devtool/*.go", path):
		add(
			"backport-audit-test",
			"changed-files-test",
			"changed-packages-test",
			"changed-targets-test",
			"open-backport-pr-test",
		)
		return true
	case shellMatch(".github/workflows/*", path):
		add("actionlint", ciGuardsCheck, "scheduled-failure-test")
		return true
	case shellMatch("ci/deadcodecheck/*", path):
		add("deadcode-test")
		return true
	case shellMatch("internal/coveragepatch/*", path):
		add(coveragePatchTest)
		return true
	default:
		return false
	}
}

func addScriptTargets(path string, add func(...string)) bool {
	if !shellMatch("*.sh", path) {
		return false
	}
	if shellMatch("internal/sandbox/image/data/*.sh", path) {
		add("validate-fmt", "lint", "test", "compile-all", "shellcheck", "shell-portability")
	}
	add("shellcheck", "shell-portability")
	return true
}

func isIgnoredConfig(path string) bool {
	return shellMatch(".agents-sandbox/*", path) ||
		shellMatch(".agents/*", path) ||
		path == "opencode.jsonc" ||
		path == ".coderabbit.yaml"
}

func addFilePathTargets(path string, add func(...string)) bool {
	known := false
	if shellMatch("*.go", path) {
		add("validate-fmt", "lint-changed", "test", "compile-all")
		known = true
	}
	if path == "go.mod" || path == "go.sum" || path == ".golangci.yml" {
		add("validate-fmt", "lint", "test", "compile-all")
		known = true
	}
	if shellMatch("cmd/*.go", path) || shellMatch("internal/*.go", path) {
		add("docs-linkcheck")
	}
	if shellMatch("docs/*", path) {
		add("docs-linkcheck")
		known = true
	}
	if !strings.Contains(path, "/") && shellMatch("*.md", path) {
		add("docs-linkcheck")
		known = true
	}
	if shellMatch("changelog.d/*", path) {
		add("changelog-check")
		known = true
	}
	if addNamedTargets(path, add) {
		known = true
	}
	if addScriptTargets(path, add) {
		known = true
	}
	if shellMatch("*/*.md", path) {
		known = true
	}
	if shellMatch(".operator-shared/*", path) {
		add("brain-check")
		known = true
	}
	if isIgnoredConfig(path) {
		known = true
	}
	return known
}

// SelectAll returns the normalized full target set.
func SelectAll(allTargets []string) []string {
	selected := map[string]struct{}{}
	for _, target := range allTargets {
		selected[target] = struct{}{}
	}
	return sortedUnique(selected)
}

func sortedUnique(selected map[string]struct{}) []string {
	if len(selected) == 0 {
		return nil
	}
	if _, hasLint := selected["lint"]; hasLint {
		delete(selected, "lint-changed")
	}
	targets := make([]string, 0, len(selected))
	for target := range selected {
		targets = append(targets, target)
	}
	slices.Sort(targets)
	return targets
}

func splitLines(output string) []string {
	output = strings.TrimRight(output, "\n")
	if output == "" {
		return nil
	}
	lines := strings.Split(output, "\n")
	return lines
}

// shellMatch matches a shell case glob, where `*` also matches `/`.
func shellMatch(pattern, name string) bool {
	patternIndex, nameIndex := 0, 0
	starIndex := -1
	var starNameIndex int
	for nameIndex < len(name) {
		switch {
		case patternIndex < len(pattern) && pattern[patternIndex] == '*':
			starIndex = patternIndex
			starNameIndex = nameIndex
			patternIndex++
		case patternIndex < len(pattern) &&
			(pattern[patternIndex] == '?' || pattern[patternIndex] == name[nameIndex]):
			patternIndex++
			nameIndex++
		case starIndex != -1:
			// gomutants:disable-next-line INTEGER_DECREMENT reason="re-processing the star on the next iteration advances past it and re-records the same star position, so skipping it matters only for speed; match and trailing-pattern state are identical"
			patternIndex = starIndex + 1
			starNameIndex++
			nameIndex = starNameIndex
		default:
			return false
		}
	}
	for patternIndex < len(pattern) && pattern[patternIndex] == '*' {
		patternIndex++
	}
	return patternIndex == len(pattern)
}
