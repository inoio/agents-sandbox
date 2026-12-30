package changelog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Options configures changelog fragment creation.
type Options struct {
	Type        string
	Description string
	Number      string
	Repo        string
}

var (
	makeDirectory   = os.MkdirAll
	createTemporary = os.CreateTemp
	chmodFile       = os.Chmod
	linkFile        = os.Link
)

var (
	positiveIntegerPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
	apiNumberPattern       = regexp.MustCompile(`^[0-9]+$`)
	referencePattern       = regexp.MustCompile(`\(#[0-9]+\)$`)
	validTypes             = map[string]struct{}{
		"added":      {},
		"changed":    {},
		"deprecated": {},
		"docs":       {},
		"fixed":      {},
	}
)

// Run creates a changelog fragment for options and returns the process exit
// status. It refuses to overwrite an existing destination, publishing the
// completed file with a hard link rather than renaming over it.
func Run(
	ctx context.Context,
	gitRunner git.Runner,
	ghRunner gh.Runner,
	options Options,
	stdout, stderr io.Writer,
) int {
	if _, ok := validTypes[options.Type]; !ok {
		writeUsage(stderr)
		return 2
	}
	number := options.Number
	if number != "" {
		if !positiveIntegerPattern.MatchString(number) {
			fmt.Fprintf(stderr, "new-changelog-fragment: number must be a positive integer: %s\n", number)
			return 2
		}
	} else {
		next, status, ok := nextNumber(ctx, ghRunner, stderr)
		if !ok {
			return status
		}
		number = next
	}

	text := formatText(options.Description, number)
	root, err := gitRunner.Run(ctx, options.Repo, "rev-parse", "--show-toplevel")
	if err != nil {
		if stderrText := proc.Stderr(err); stderrText != "" {
			fmt.Fprint(stderr, stderrText)
		}
		return proc.ExitStatus(err)
	}
	destination := filepath.Join(root, "changelog.d", number+"."+options.Type+".md")

	if _, lstatErr := os.Lstat(destination); lstatErr == nil {
		writeAlreadyExists(stderr, destination)
		return 1
	} else if !errors.Is(lstatErr, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "new-changelog-fragment: %v\n", lstatErr)
		return 1
	}

	directory := filepath.Dir(destination)
	if mkdirErr := makeDirectory(directory, 0o755); mkdirErr != nil {
		fmt.Fprintf(stderr, "new-changelog-fragment: %v\n", mkdirErr)
		return 1
	}
	temporary, err := createTemporary(directory, ".new-changelog-fragment.*")
	if err != nil {
		fmt.Fprintf(stderr, "new-changelog-fragment: %v\n", err)
		return 1
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()

	err = writeFragment(temporary, text)
	if err != nil {
		fmt.Fprintf(stderr, "new-changelog-fragment: %v\n", err)
		return 1
	}
	err = chmodFile(temporaryPath, 0o644)
	if err != nil {
		fmt.Fprintf(stderr, "new-changelog-fragment: %v\n", err)
		return 1
	}
	err = linkFile(temporaryPath, destination)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			writeAlreadyExists(stderr, destination)
			return 1
		}
		fmt.Fprintf(stderr, "new-changelog-fragment: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, destination)
	return 0
}

func nextNumber(ctx context.Context, runner gh.Runner, stderr io.Writer) (string, int, bool) {
	output, err := runner.Run(
		ctx,
		"api",
		"repos/{owner}/{repo}/issues?state=all&sort=created&direction=desc&per_page=1",
		"--jq",
		"if length == 0 then 0 else .[0].number end",
	)
	if err != nil {
		if text := proc.Stderr(err); text != "" {
			fmt.Fprint(stderr, text)
		}
		return "", proc.ExitStatus(err), false
	}
	if !apiNumberPattern.MatchString(output) {
		fmt.Fprintf(stderr, "new-changelog-fragment: unusable API response: %q\n", output)
		return "", 1, false
	}
	latest, err := strconv.Atoi(output)
	if err != nil || latest == math.MaxInt {
		fmt.Fprintf(stderr, "new-changelog-fragment: unusable API response: %q\n", output)
		return "", 1, false
	}
	return strconv.Itoa(latest + 1), 0, true
}

func formatText(description, number string) string {
	if referencePattern.MatchString(description) {
		return description
	}
	return description + " (#" + number + ")"
}

func writeFragment(file io.WriteCloser, text string) error {
	if _, err := io.WriteString(file, text+"\n"); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func writeUsage(stderr io.Writer) {
	fmt.Fprint(
		stderr,
		"usage: new-changelog-fragment <type> <description> [<number>]\n"+
			"  type: added, changed, deprecated, docs, fixed\n",
	)
}

func writeAlreadyExists(stderr io.Writer, destination string) {
	fmt.Fprintf(stderr, "new-changelog-fragment: already exists: %s\n", destination)
}
