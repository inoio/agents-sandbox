package changed

import (
	"context"
	"errors"
	"fmt"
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
		mergeBase, err := git.MergeBase(opts.Repo, opts.Base)
		if err != nil || mergeBase == "" {
			return nil, ErrUnresolvableBase
		}
		diffOutput, err = git.Run(opts.Repo, "diff", "--no-renames", diffFlag, mergeBase)
		if err != nil {
			return nil, err
		}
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
		info, err := os.Stat(filepath.Join(repo, directory))
		if err != nil || !info.IsDir() || inNestedModule(repo, directory) ||
			!hasGoFile(filepath.Join(repo, directory)) {
			continue
		}
		packages["./"+directory] = struct{}{}
	}
	if len(packages) == 0 {
		return nil, nil
	}
	result := make([]string, 0, len(packages))
	for directory := range packages {
		result = append(result, directory)
	}
	slices.Sort(result)
	return result, nil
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
	if err != nil {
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

// FullTargets reads the full `make check` target set from the Makefile.
func FullTargets(repoRoot, makeCommand string) ([]string, error) {
	if makeCommand == "" {
		makeCommand = "make"
	}
	cmd := exec.CommandContext(
		context.Background(),
		makeCommand, "-s", "--no-print-directory", "-C", repoRoot, "print-check-targets",
	)
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "MAKEFLAGS=") {
			env = append(env, entry)
		}
	}
	env = append(env, "MAKEFLAGS=")
	cmd.Env = env
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(string(output))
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
	ciGuardsCheck     = "ci-guards-check"
	prReviewStateTest = "pr-review-state-test"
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
	"ci/check-deadcode.sh":                         {"deadcode-test"},
	"test/scripts/deadcode_test.go":                {"deadcode-test"},
	"test/scripts/changed_files_test.go":           {"changed-files-test"},
	"test/scripts/changed_packages_test.go":        {"changed-packages-test"},
	"test/scripts/changed_targets_test.go":         {"changed-targets-test"},
	"scripts/check.sh":                             {"check-test"},
	"test/scripts/check_test.go":                   {"check-test"},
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
	"scripts/pr-review-gate.sh":                    {"pr-review-gate-test"},
	"test/scripts/pr_review_gate_test.go":          {"pr-review-gate-test"},
	"scripts/coderabbit-summary.jq": {
		"pr-review-gate-test",
		prReviewStateTest,
		"request-coderabbit-review-test",
		"wait-for-review-test",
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
	"scripts/request-coderabbit-review.sh":           {"request-coderabbit-review-test"},
	"test/scripts/request_coderabbit_review_test.go": {"request-coderabbit-review-test"},
	"scripts/wait-for-review.sh":                     {"wait-for-review-test"},
	"test/scripts/wait_for_review_test.go":           {"wait-for-review-test"},
	"scripts/wait-for-greptile.sh":                   {"wait-for-greptile-test"},
	"test/scripts/wait_for_greptile_test.go":         {"wait-for-greptile-test"},
	"scripts/wait-for-checks.sh":                     {"wait-for-checks-test"},
	"test/scripts/wait_for_checks_test.go":           {"wait-for-checks-test"},
	"scripts/brain-check.sh":                         {"brain-check", "brain-check-test"},
	"test/scripts/brain_check_test.go":               {"brain-check", "brain-check-test"},
	"scripts/backport-audit.sh":                      {"backport-audit-test"},
	"test/scripts/backport_audit_test.go":            {"backport-audit-test"},
	"scripts/open-backport-pr.sh":                    {"open-backport-pr-test"},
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
		add("changed-files-test", "changed-packages-test", "changed-targets-test")
		return true
	case shellMatch(".github/workflows/*", path):
		add("actionlint", ciGuardsCheck)
		return true
	case shellMatch("ci/deadcodecheck/*", path):
		add("deadcode-test")
		return true
	default:
		return false
	}
}

func addScriptTargets(path string, add func(...string)) bool {
	known := false
	if shellMatch("internal/sandbox/image/data/*.sh", path) {
		add("validate-fmt", "lint", "test", "compile-all", "shellcheck", "shell-portability")
		known = true
	}
	if shellMatch("*.sh", path) {
		add("shellcheck", "shell-portability")
		known = true
	}
	return known
}

func isIgnoredConfig(path string) bool {
	return shellMatch(".agents-sandbox/*", path) ||
		shellMatch(".agents/*", path) ||
		path == "opencode.jsonc" ||
		path == ".codecov.yml" ||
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
		known = true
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
	starIndex, starNameIndex := -1, 0
	for nameIndex < len(name) {
		switch {
		case patternIndex < len(pattern) &&
			(pattern[patternIndex] == '?' || pattern[patternIndex] == name[nameIndex]):
			patternIndex++
			nameIndex++
		case patternIndex < len(pattern) && pattern[patternIndex] == '*':
			starIndex = patternIndex
			starNameIndex = nameIndex
			patternIndex++
		case starIndex != -1:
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
