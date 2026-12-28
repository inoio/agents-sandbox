package backport

import (
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

// ghRunner is the gh invocation seam shared by the backport commands; tests
// replace it through stubGH.
var ghRunner gh.Runner = gh.Default()

// gitRunner is the context-aware git invocation seam shared by the backport
// commands; tests replace it through stubGit.
var gitRunner git.Runner = git.DefaultRunner()
