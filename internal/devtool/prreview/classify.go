package prreview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// ClassifyChanges runs the repository's single change classifier over paths
// and returns its `code=` result. It requires DEVTOOL_REPO_ROOT (or Deps.RepoRoot)
// to locate the trusted checkout holding ci/classify-changes.sh.
var (
	createClassifierTemp = os.CreateTemp
	closeClassifierTemp  = func(file *os.File) error { return file.Close() }
)

func ClassifyChanges(ctx context.Context, deps Deps, paths []string) (bool, error) {
	if deps.RepoRoot == "" {
		return false, errors.New("DEVTOOL_REPO_ROOT is not set, so ci/classify-changes.sh cannot be located")
	}
	classifier := filepath.Join(deps.RepoRoot, "ci", "classify-changes.sh")
	if _, err := os.Stat(classifier); err != nil {
		return false, fmt.Errorf("cannot read classifier %s: %w", classifier, err)
	}
	file, err := createClassifierTemp("", "devtool-changed-files-*")
	if err != nil {
		return false, fmt.Errorf("could not create a changed-files list: %w", err)
	}
	defer os.Remove(file.Name())
	content := strings.Join(paths, "\n")
	if content != "" {
		content += "\n"
	}
	_, writeErr := file.WriteString(content)
	closeErr := closeClassifierTemp(file)
	if writeErr != nil || closeErr != nil {
		return false, fmt.Errorf("could not write a changed-files list: %w", errors.Join(writeErr, closeErr))
	}
	output, err := proc.Run(ctx, []string{classifier, file.Name()}, proc.Options{
		Dir:   "",
		Env:   nil,
		Stdin: nil,
		// gomutants:disable-next-line INTEGER_DECREMENT reason="Grace -1 and 0 both satisfy grace <= 0 and use the default one-second grace"
		Grace: 0,
	})
	if err != nil {
		detail := strings.TrimSpace(proc.Stderr(err))
		if detail == "" {
			detail = err.Error()
		}
		line, _, _ := strings.Cut(detail, "\n")
		return false, errors.New(line)
	}
	for line := range strings.SplitSeq(output.Stdout, "\n") {
		if value, ok := strings.CutPrefix(line, "code="); ok {
			switch value {
			case "false":
				return false, nil
			case "true":
				return true, nil
			default:
				return false, fmt.Errorf("ci/classify-changes.sh printed an unexpected code= value: %s", value)
			}
		}
	}
	return false, errors.New("ci/classify-changes.sh printed no code= line")
}

// Classifier reports whether a changed-file list contains code. It is the
// injection point for the repository's ci/classify-changes.sh classifier.
type Classifier func(ctx context.Context, paths []string) (bool, error)

// Deps bundles the external seams PR-review commands use.
type Deps struct {
	GH         gh.Runner
	Git        git.Runner
	Clock      poll.Clock
	Sleeper    poll.Sleeper
	RepoRoot   string
	Classifier Classifier
}

// DefaultDeps returns production seams.
func DefaultDeps() Deps {
	return Deps{
		GH:         gh.Default(),
		Git:        git.DefaultRunner(),
		Clock:      poll.Real{},
		Sleeper:    poll.Real{},
		RepoRoot:   os.Getenv("DEVTOOL_REPO_ROOT"),
		Classifier: nil,
	}
}

func (deps Deps) withDefaults() Deps {
	if deps.GH == nil {
		deps.GH = gh.Default()
	}
	if deps.Git == nil {
		deps.Git = git.DefaultRunner()
	}
	if deps.Clock == nil {
		deps.Clock = poll.Real{}
	}
	if deps.Sleeper == nil {
		deps.Sleeper = poll.Real{}
	}
	if deps.RepoRoot == "" {
		deps.RepoRoot = os.Getenv("DEVTOOL_REPO_ROOT")
	}
	return deps
}
