package backport

import "github.com/inoio/agents-sandbox/internal/devtool/gh"

// ghRunner is the gh invocation seam shared by the backport commands; tests
// replace it through stubGH.
var ghRunner gh.Runner = gh.Default()
