package prreview

import (
	"context"
	"os"

	"github.com/inoio/agents-sandbox/internal/devtool/classify"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

// ClassifyChanges runs the repository's single change classifier over paths
// and returns its `code=` result.
func ClassifyChanges(ctx context.Context, deps Deps, paths []string) (bool, error) {
	return classify.Paths(paths).Code, nil
}

// Classifier reports whether a changed-file list contains code. It is the
// injection point for tests that replace the in-process classifier.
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
