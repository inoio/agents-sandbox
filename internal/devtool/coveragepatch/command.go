package coveragepatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Options controls a patch-coverage run.
type Options struct {
	Repo        string
	Profile     string
	Base        string
	CheckClean  bool
	ResolveBase bool
	SkipFetch   bool
}

// Run executes the patch-coverage workflow against options and returns its
// process exit status.
func Run(
	ctx context.Context,
	runner basefetch.Runner,
	invocationDir string,
	options Options,
	stdout, stderr io.Writer,
) int {
	repoRoot, ok := checkRepository(ctx, runner, invocationDir, options.Repo, stderr)
	if !ok {
		return 2
	}
	if !probeCleanTree(ctx, runner, repoRoot, stderr) {
		return 2
	}
	if options.CheckClean {
		return 0
	}
	profileData, ok := loadProfile(invocationDir, options, stderr)
	if !ok {
		return 2
	}
	resolved, status, ok := resolveBase(ctx, runner, repoRoot, options, stderr)
	if !ok {
		return status
	}
	if options.ResolveBase {
		fmt.Fprintln(stdout, resolved.Tip)
		return 0
	}
	diff, status, ok := collectDiff(ctx, runner, repoRoot, resolved, stderr)
	if !ok {
		return status
	}
	return evaluateRepository(repoRoot, diff, profileData, stdout, stderr)
}

func checkRepository(
	ctx context.Context,
	runner basefetch.Runner,
	invocationDir, requestedRepo string,
	stderr io.Writer,
) (string, bool) {
	repo, err := resolveDirectory(invocationDir, requestedRepo)
	if err != nil {
		fmt.Fprintf(stderr, "coverage-patch: directory not found: %s\n", requestedRepo)
		return "", false
	}
	if _, gitDirErr := runner.Run(ctx, repo, nil, "rev-parse", "--git-dir"); gitDirErr != nil {
		fmt.Fprintf(stderr, "coverage-patch: not a git repository: %s\n", repo)
		return "", false
	}
	topLevelOutput, topLevelErr := runner.Run(ctx, repo, nil, "rev-parse", "--show-toplevel")
	if topLevelErr != nil {
		fmt.Fprintf(stderr, "coverage-patch: not a worktree: %s\n", repo)
		return "", false
	}
	return strings.TrimSpace(topLevelOutput.Stdout), true
}

func probeCleanTree(
	ctx context.Context,
	runner basefetch.Runner,
	repoRoot string,
	stderr io.Writer,
) bool {
	scratch, scratchErr := os.MkdirTemp("", "coverage-patch-*")
	if scratchErr != nil {
		fmt.Fprintln(stderr, "coverage-patch: could not create a temporary directory")
		return false
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	hooksDir := filepath.Join(scratch, "hooks")
	_ = os.Mkdir(hooksDir, 0o700)

	statusOutput, statusErr := runner.Run(
		ctx,
		repoRoot,
		map[string]string{"GIT_OPTIONAL_LOCKS": "0"},
		"-c",
		"core.hooksPath="+hooksDir,
		"-c",
		"core.fsmonitor=false",
		"status",
		"--porcelain",
		"--untracked-files=all",
		"--ignored",
		"--",
		"*.go",
		".codecov.yml",
		"go.mod",
	)
	if statusErr != nil {
		writeProcessStderr(stderr, statusErr)
		fmt.Fprintln(stderr, "coverage-patch: git status failed")
		return false
	}
	if statusOutput.Stdout != "" {
		fmt.Fprintln(
			stderr,
			"coverage-patch: uncommitted changes to Go files, .codecov.yml, or go.mod; commit them before checking patch coverage",
		)
		return false
	}
	return true
}

func loadProfile(invocationDir string, options Options, stderr io.Writer) ([]byte, bool) {
	if options.ResolveBase {
		return nil, true
	}
	profilePath := resolveInvocationPath(invocationDir, options.Profile)
	profileData, readErr := os.ReadFile(profilePath)
	if readErr != nil {
		fmt.Fprintf(stderr, "coverage-patch: cannot read coverage profile: %s\n", profilePath)
		return nil, false
	}
	return profileData, true
}

func collectDiff(
	ctx context.Context,
	runner basefetch.Runner,
	repoRoot string,
	resolved basefetch.Resolved,
	stderr io.Writer,
) (string, int, bool) {
	mergeBaseOutput, mergeBaseErr := runner.Run(
		ctx,
		repoRoot,
		nil,
		"merge-base",
		resolved.Tip,
		"HEAD",
	)
	if mergeBaseErr != nil {
		writeProcessStderr(stderr, mergeBaseErr)
		fmt.Fprintf(stderr, "coverage-patch: no merge-base between %s and HEAD\n", resolved.Base)
		return "", 2, false
	}
	mergeBase := strings.TrimSpace(mergeBaseOutput.Stdout)
	diffOutput, diffErr := runner.Run(
		ctx,
		repoRoot,
		nil,
		"diff-tree",
		"-r",
		"-p",
		"-M",
		"--no-commit-id",
		"--unified=0",
		"--text",
		mergeBase,
		"HEAD",
	)
	if diffErr != nil {
		writeProcessStderr(stderr, diffErr)
		fmt.Fprintf(stderr, "coverage-patch: git diff-tree %s...HEAD failed\n", resolved.Base)
		return "", 2, false
	}
	return diffOutput.Stdout, 0, true
}

func evaluateRepository(
	repoRoot, diff string,
	profileData []byte,
	stdout, stderr io.Writer,
) int {
	codecovConfig, err := readInputFile(filepath.Join(repoRoot, ".codecov.yml"), ".codecov.yml")
	if err != nil {
		return fail(stderr, err)
	}
	goMod, err := readInputFile(filepath.Join(repoRoot, "go.mod"), "go.mod")
	if err != nil {
		return fail(stderr, err)
	}
	modulePath, err := parseModulePath(goMod)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := Evaluate([]byte(diff), profileData, codecovConfig, modulePath)
	if err != nil {
		return fail(stderr, err)
	}
	report(stdout, repoRoot, result)
	if len(result.Uncovered) > 0 {
		return 1
	}
	return 0
}

func resolveDirectory(invocationDir, directory string) (string, error) {
	if directory == "" {
		return "", errors.New("empty directory")
	}
	target := directory
	if !filepath.IsAbs(target) {
		target = filepath.Join(invocationDir, target)
	}
	absolute, absoluteErr := filepath.Abs(target)
	info, statErr := os.Stat(absolute)
	if absoluteErr != nil || statErr != nil || !info.IsDir() {
		return "", errors.New("not a directory")
	}
	return absolute, nil
}

func resolveInvocationPath(invocationDir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(invocationDir, path)
}

func resolveBase(
	ctx context.Context,
	runner basefetch.Runner,
	repo string,
	options Options,
	stderr io.Writer,
) (basefetch.Resolved, int, bool) {
	resolved, err := basefetch.Resolve(ctx, runner, repo, options.Base, options.SkipFetch)
	if err != nil {
		return basefetch.Resolved{}, reportBaseResolveError(stderr, err), false
	}
	return resolved, 0, true
}

func reportBaseResolveError(stderr io.Writer, err error) int {
	if fetchErr, ok := errors.AsType[*basefetch.FetchError](err); ok {
		writeProcessStderr(stderr, fetchErr.Err)
		fmt.Fprintf(
			stderr,
			"coverage-patch: git fetch %s %s failed (set COVERAGE_PATCH_SKIP_FETCH=1 to use local refs)\n",
			fetchErr.Remote,
			fetchErr.Branch,
		)
		return 2
	}
	if resolveErr, ok := errors.AsType[*basefetch.ResolveError](err); ok {
		fmt.Fprintf(stderr, "coverage-patch: cannot resolve base ref: %s\n", resolveErr.Base)
		return 2
	}
	return fail(stderr, err)
}

func writeProcessStderr(stderr io.Writer, err error) {
	fmt.Fprint(stderr, proc.Stderr(err))
}

func readInputFile(path, label string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	return data, nil
}

func parseModulePath(goMod []byte) (string, error) {
	for line := range strings.SplitSeq(string(goMod), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "module" {
			continue
		}
		module := fields[1]
		if strings.HasPrefix(module, `"`) || strings.HasPrefix(module, "`") {
			unquoted, err := strconv.Unquote(module)
			if err != nil {
				return "", fmt.Errorf("invalid module directive: %w", err)
			}
			return unquoted, nil
		}
		return module, nil
	}
	return "", errors.New("go.mod has no module directive")
}

func report(stdout io.Writer, repo string, result Result) {
	for _, location := range result.Uncovered {
		source := sourceLine(repo, location.Path, location.Line)
		if source == "" {
			fmt.Fprintf(stdout, "%s:%d\n", location.Path, location.Line)
			continue
		}
		fmt.Fprintf(stdout, "%s:%d: %s\n", location.Path, location.Line, source)
	}
	if result.Total == 0 {
		fmt.Fprintln(stdout, "coverage-patch: no coverable added lines")
		return
	}
	percent := 100 * float64(result.Covered) / float64(result.Total)
	if len(result.Uncovered) == 0 {
		fmt.Fprintf(
			stdout,
			"coverage-patch: %d/%d coverable added lines covered (%.2f%%)\n",
			result.Covered,
			result.Total,
			percent,
		)
		return
	}
	fmt.Fprintf(
		stdout,
		"coverage-patch: %d/%d coverable added lines covered (%.2f%%); %d uncovered\n",
		result.Covered,
		result.Total,
		percent,
		len(result.Uncovered),
	)
}

func sourceLine(repo, path string, line int) string {
	var lines []string
	if data, err := os.ReadFile(filepath.Join(repo, path)); err == nil {
		lines = strings.Split(string(data), "\n")
	}
	if line < 1 || line > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[line-1])
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "coverage-patch: %v\n", err)
	return 2
}
