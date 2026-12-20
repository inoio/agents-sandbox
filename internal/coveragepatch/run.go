package coveragepatch

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const cliUsage = `Usage: coverage-patch [options]

Options:
  --repo DIR       Repository worktree holding .codecov.yml and go.mod (default: .).
  --profile PATH   Coverage profile to read (default: coverage.out).
  --diff PATH      Unified diff to inspect, or - for stdin (default: -).
  -h, --help       Show this help.

Exit status: 0 when every coverable added line is covered, 1 when any is
uncovered, 2 on a usage or input error.
`

// Run executes the coverage-patch command and returns its process exit status.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	options, status, done := parseFlags(args, stderr)
	if done {
		return status
	}

	diff, err := readDiff(options.diffPath, stdin)
	if err != nil {
		return fail(stderr, err)
	}
	codecovConfig, err := readInputFile(filepath.Join(options.repo, ".codecov.yml"), ".codecov.yml")
	if err != nil {
		return fail(stderr, err)
	}
	goMod, err := readInputFile(filepath.Join(options.repo, "go.mod"), "go.mod")
	if err != nil {
		return fail(stderr, err)
	}
	modulePath, err := parseModulePath(goMod)
	if err != nil {
		return fail(stderr, err)
	}
	profile, err := readInputFile(options.profilePath, "coverage profile")
	if err != nil {
		return fail(stderr, err)
	}

	result, err := Evaluate(diff, profile, codecovConfig, modulePath)
	if err != nil {
		return fail(stderr, err)
	}
	report(stdout, options.repo, result)
	if len(result.Uncovered) > 0 {
		return 1
	}
	return 0
}

type cliOptions struct {
	repo        string
	profilePath string
	diffPath    string
}

func parseFlags(args []string, stderr io.Writer) (cliOptions, int, bool) {
	flags := flag.NewFlagSet("coverage-patch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, cliUsage)
	}
	var options cliOptions
	flags.StringVar(&options.repo, "repo", ".", "repository worktree")
	flags.StringVar(&options.profilePath, "profile", "coverage.out", "coverage profile path")
	flags.StringVar(&options.diffPath, "diff", "-", "unified diff path")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cliOptions{}, 0, true
		}
		return cliOptions{}, 2, true
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "coverage-patch: unexpected argument: %s\n", flags.Arg(0))
		return cliOptions{}, 2, true
	}
	return options, 0, false
}

func readInputFile(path, label string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	return data, nil
}

func readDiff(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, fmt.Errorf("read diff from stdin: %w", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read diff: %w", err)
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
