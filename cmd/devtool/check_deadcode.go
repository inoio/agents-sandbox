package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/deadcodecheck"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const checkDeadcodeHelp = `devtool check-deadcode - fail when production code is unreachable from any main package.

Analyses the requested build-tag configurations with the pinned x/tools deadcode
and fails on functions that no main package can reach and that carry no
reason-bearing //deadcode:ignore marker, and on markers that excuse nothing.
deadcode always exits 0, so this command makes the decision. The gate analyses
the host's own GOOS and exports CGO_ENABLED=1 because the microsandbox SDK needs
cgo, and every configuration carries the SDK's microsandbox_ffi_path tag.

Usage:
  devtool check-deadcode [options]

Options:
  -h, --help   Show this help.

Environment:
  DEADCODE_VERSION  Required; the pinned golang.org/x/tools release to run,
                    for example DEADCODE_VERSION=v0.54.0.
  PKG               Package pattern to analyse (default: ./...). deadcode needs
                    at least one main package in the pattern. A narrower pattern
                    is an inspection aid: it cannot judge markers elsewhere in
                    the module, so the stale-marker pass is skipped and reported
                    as skipped.
  TAGS              One build-tag configuration instead of the four-configuration
                    matrix. Set but empty selects the untagged configuration
                    (no-tags).

Exit status: 0 when clean; 1 on an unmarked finding, a marker that excuses
nothing, or a marker that cannot be read; 2 when the analysis could not be
trusted or the input is invalid.
`

var (
	checkDeadcode                           = deadcodecheck.Run
	checkDeadcodeRunner    proc.Runner      = proc.Default()
	checkDeadcodeGitRunner basefetch.Runner = basefetch.DefaultRunner()
)

func resolveCheckDeadcodeRoot(
	ctx context.Context,
	runner basefetch.Runner,
	directory string,
) (string, error) {
	output, err := runner.Run(ctx, directory, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(output.Stdout)
	if root == "" {
		return "", errors.New("git rev-parse --show-toplevel returned no path")
	}
	return root, nil
}

func runCheckDeadcode(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	lookupEnv func(string) (string, bool),
	getwd func() (string, error),
) int {
	if len(args) > 0 {
		argument := args[0]
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, checkDeadcodeHelp)
			return 0
		}
		fmt.Fprintf(stderr, "check-deadcode: unknown argument: %s\n", argument)
		return 2
	}
	version, _ := lookupEnv("DEADCODE_VERSION")
	if version == "" {
		fmt.Fprintln(stderr, "check-deadcode: DEADCODE_VERSION must be set, e.g. DEADCODE_VERSION=v0.53.0")
		return 2
	}
	packagePattern, _ := lookupEnv("PKG")
	if packagePattern == "" {
		packagePattern = "./..."
	}
	var tags *string
	if value, ok := lookupEnv("TAGS"); ok {
		tags = &value
	}
	invocationDir, err := getwd()
	if err != nil {
		fmt.Fprintf(stderr, "check-deadcode: cannot determine working directory: %v\n", err)
		return 2
	}
	repository, err := resolveCheckDeadcodeRoot(ctx, checkDeadcodeGitRunner, invocationDir)
	if err != nil {
		fmt.Fprintf(stderr, "check-deadcode: cannot determine repository root: %v\n", err)
		return 2
	}
	options := deadcodecheck.Options{
		Repo:    repository,
		Version: version,
		Package: packagePattern,
		Tags:    tags,
	}
	return checkDeadcode(ctx, checkDeadcodeRunner, options, stdout, stderr)
}
