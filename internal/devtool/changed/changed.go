package changed

import (
	"context"
	"errors"
	"fmt"
	"go/build"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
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
func Files(ctx context.Context, runner git.Runner, opts Options) ([]string, error) {
	diffFlag := "--name-only"
	if opts.WithStatus {
		diffFlag = "--name-status"
	}

	var diffOutput string
	switch opts.Mode {
	case Branch:
		mergeBase, err := runner.Run(ctx, opts.Repo, "merge-base", opts.Base, "HEAD")
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil || mergeBase == "" {
			return nil, ErrUnresolvableBase
		}
		output, err := runner.Run(ctx, opts.Repo, "diff", "--no-renames", diffFlag, mergeBase)
		if err != nil {
			return nil, err
		}
		diffOutput = output
	case Local:
		if git.HeadExistsContext(ctx, runner, opts.Repo) {
			output, err := runner.Run(ctx, opts.Repo, "diff", "--no-renames", diffFlag, "HEAD")
			if err != nil {
				return nil, err
			}
			diffOutput = output
		}
	default:
		return nil, fmt.Errorf("unknown mode: %s", opts.Mode)
	}

	untrackedOutput, err := runner.Run(ctx, opts.Repo, "ls-files", "--others", "--exclude-standard")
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

// Packages returns the Go package directories a diff touched. With tags, it
// skips directories whose Go files are all disabled by those build
// constraints, matching how Go expands ./... instead of failing an explicit
// package that has no enabled files.
func Packages(
	ctx context.Context,
	runner git.Runner,
	repo, base string,
	mode Mode,
	tags ...string,
) ([]string, error) {
	files, err := Files(ctx, runner, Options{Repo: repo, Base: base, Mode: mode, WithStatus: false})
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
		if inNestedModule(repo, directory) || !hasGoFile(filepath.Join(repo, directory), tags) {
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

func hasGoFile(directory string, tags []string) bool {
	entries, err := os.ReadDir(directory)
	if err != nil { // gomutants:disable BRANCH_IF reason="os.ReadDir returns no entries with the error, so falling through the empty loop returns the same false"
		return false
	}
	context := build.Default
	context.BuildTags = tags
	context.CgoEnabled = true
	for _, entry := range entries {
		// Match a shell `*.go` glob, which skips dotfiles.
		if strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		if _, err := os.Stat(filepath.Join(directory, entry.Name())); err != nil {
			continue
		}
		if len(tags) > 0 {
			matches, err := context.MatchFile(directory, entry.Name())
			if err != nil {
				return true
			}
			if !matches {
				continue
			}
		}
		return true
	}
	return false
}

// FullTargets reads the full `make check` target set from the Makefile.
func FullTargets(ctx context.Context, runner proc.Runner, repoRoot, makeCommand string) ([]string, error) {
	if makeCommand == "" {
		makeCommand = "make"
	}
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "MAKEFLAGS=")
	})
	env = append(env, "MAKEFLAGS=")
	args := []string{"-s", "--no-print-directory", "-C", repoRoot, "print-check-targets"}
	argv := append([]string{makeCommand}, args...)
	output, err := runner.Run(ctx, argv, proc.Options{Dir: "", Env: env, Stdin: nil, Grace: 0, Interactive: false})
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(output.Stdout)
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
	docsLinkcheck            = "docs-linkcheck"
	docsLinkcheckTest        = "docs-linkcheck-test"
	withRunLockTest          = "with-run-lock-test"
	ciGuardsCheck            = "ci-guards-check"
	coveragePatchTest        = "coverage-patch-test"
	checkBaseMergeTest       = "check-base-merge-test"
	deadcodeTest             = "deadcode-test"
	journeysSummaryTest      = "journeys-summary-test"
	rebaseStatusTest         = "rebase-status-test"
	upstreamDriftTest        = "upstream-drift-test"
	newChangelogFragmentTest = "new-changelog-fragment-test"
	fetchBaseTest            = "fetch-base-test"
)

var exactTargetGroups = map[string][]string{
	"ci/check-shell-portability.sh":  {"shell-portability", "shell-portability-test"},
	"ci/report-scheduled-failure.sh": {"scheduled-failure-test"},
	"scripts/check.sh":               {"check-test"},
	"scripts/quiet-run.sh":           {"quiet-run-test"},
	"scripts/surface-sweep.sh":       {"surface-sweep-test"},
	"scripts/hermetic-envelope.sh":   {"envelope-test"},
	"scripts/coverage-patch.sh":      {coveragePatchTest},
	".codecov.yml":                   {coveragePatchTest},
	"scripts/devtool.sh":             {"devtool-test"},
	"scripts/with-run-lock.sh":       {withRunLockTest},
}

func addAndReport(add func(...string), targets ...string) bool {
	add(targets...)
	return true
}

func addNamedTargets(path string, add func(...string)) bool {
	if targets, ok := exactTargetGroups[path]; ok {
		add(targets...)
		return true
	}
	if addChangelogTargets(path, add) {
		return true
	}
	switch {
	case shellMatch("internal/devtool/braincheck/*", path),
		path == "cmd/devtool/brain_check.go",
		path == "cmd/devtool/brain_check_test.go":
		return addAndReport(add, "brain-check", "brain-check-test")
	case shellMatch("internal/devtool/journeys/*", path),
		path == "cmd/devtool/journeys_summary.go",
		path == "cmd/devtool/journeys_summary_test.go":
		return addAndReport(add, journeysSummaryTest)
	case shellMatch("internal/devtool/rebase/*", path),
		path == "cmd/devtool/rebase_status.go",
		path == "cmd/devtool/rebase_status_test.go":
		return addAndReport(add, rebaseStatusTest)
	case shellMatch("internal/devtool/drift/*", path),
		path == "cmd/devtool/upstream_drift.go",
		path == "cmd/devtool/upstream_drift_test.go":
		return addAndReport(add, upstreamDriftTest)
	case shellMatch("internal/devtool/ciguards/*", path),
		path == "cmd/devtool/ci_guards.go",
		path == "cmd/devtool/ci_guards_test.go":
		return addAndReport(add, ciGuardsCheck, "ci-guards-check-test")
	case shellMatch("internal/devtool/docscheck/*", path):
		return addAndReport(add, docsLinkcheck, docsLinkcheckTest)
	case shellMatch("internal/devtool/classify/*", path):
		return addAndReport(
			add,
			"classify-changes-test",
			ciGuardsCheck,
			"changelog-check",
			"changelog-checker-test",
			"changelog-check-test",
		)
	case path == "cmd/devtool/classify_changes.go",
		path == "cmd/devtool/classify_changes_test.go":
		return addAndReport(add, "classify-changes-test")
	case shellMatch("internal/devtool/cleanup/*", path),
		path == "cmd/devtool/cleanup_merged_branches.go",
		path == "cmd/devtool/cleanup_merged_branches_test.go":
		return addAndReport(add, "cleanup-branches-test")
	case shellMatch("internal/devtool/coveragepatch/*", path),
		path == "cmd/devtool/coverage_patch.go",
		path == "cmd/devtool/coverage_patch_test.go":
		return addAndReport(add, coveragePatchTest)
	case shellMatch("internal/devtool/basemerge/*", path),
		path == "cmd/devtool/check_base_merge.go",
		path == "cmd/devtool/check_base_merge_test.go":
		return addAndReport(add, checkBaseMergeTest)
	case shellMatch("internal/devtool/deadcodecheck/*", path),
		path == "cmd/devtool/check_deadcode.go",
		path == "cmd/devtool/check_deadcode_test.go":
		return addAndReport(add, deadcodeTest)
	case shellMatch("internal/devtool/eventbase/*", path),
		path == "cmd/devtool/event_base.go",
		path == "cmd/devtool/event_base_test.go":
		return addAndReport(add, "event-base-test")
	case shellMatch("internal/devtool/basefetch/*", path):
		return addAndReport(add, fetchBaseTest, coveragePatchTest, "event-base-test")
	case shellMatch("cmd/devtool/*.go", path), shellMatch("internal/devtool/*.go", path):
		add("devtool-harness-test", coveragePatchTest)
		return true
	case shellMatch(".github/workflows/*", path):
		add("actionlint", ciGuardsCheck, "scheduled-failure-test")
		return true
	case shellMatch("internal/docsexamples/*.go", path):
		add(docsLinkcheck, docsLinkcheckTest)
		return true
	default:
		return false
	}
}

func addChangelogTargets(path string, add func(...string)) bool {
	switch {
	case shellMatch("internal/devtool/changelog/check*.go", path):
		return addAndReport(add, "changelog-check", "changelog-checker-test", "changelog-check-test", ciGuardsCheck)
	case path == "cmd/devtool/check_changelog.go",
		path == "cmd/devtool/check_changelog_test.go":
		return addAndReport(add, "changelog-check", "changelog-check-test")
	case shellMatch("internal/devtool/changelog/*", path):
		return addAndReport(
			add,
			newChangelogFragmentTest,
			"changelog-check",
			"changelog-checker-test",
			"changelog-check-test",
		)
	case path == "cmd/devtool/new_changelog_fragment.go",
		path == "cmd/devtool/new_changelog_fragment_test.go":
		return addAndReport(add, newChangelogFragmentTest)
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

func isIgnoredPath(path string) bool {
	return shellMatch(".agents-sandbox/*", path) ||
		shellMatch(".agents/*", path) ||
		shellMatch(".github/ISSUE_TEMPLATE/*", path) ||
		shellMatch(".idea/*", path) ||
		shellMatch("Formula/*", path) ||
		path == "opencode.jsonc" ||
		path == ".coderabbit.yaml" ||
		path == ".gitignore"
}

func addFilePathTargets(path string, add func(...string)) bool {
	known := false
	if shellMatch("*.go", path) {
		add("validate-fmt-changed", "lint-changed", "test-changed", "compile-changed")
		known = true
	}
	if path == "go.mod" || path == "go.sum" || path == ".golangci.yml" {
		add("validate-fmt", "lint", "test", "compile-all")
		known = true
	}
	if shellMatch("cmd/*.go", path) || shellMatch("internal/*.go", path) {
		add(docsLinkcheck)
	}
	if shellMatch("docs/*", path) {
		add(docsLinkcheck)
		known = true
	}
	if !strings.Contains(path, "/") && shellMatch("*.md", path) {
		add(docsLinkcheck)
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
	if isIgnoredPath(path) {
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
	if _, hasTest := selected["test"]; hasTest {
		delete(selected, "test-changed")
	}
	if _, hasCompile := selected["compile-all"]; hasCompile {
		delete(selected, "compile-changed")
	}
	if _, hasValidateFmt := selected["validate-fmt"]; hasValidateFmt {
		delete(selected, "validate-fmt-changed")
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
