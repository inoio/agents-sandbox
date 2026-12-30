package cleanup

import "time"

// Entry is one worktree, local branch, or origin branch in a cleanup plan.
type Entry struct {
	Kind   string
	Path   string
	Ref    string
	Branch string
	Reason string

	Remove bool
	Stale  bool
	Fresh  bool
	Age    time.Duration

	// Force marks a dirty worktree whose removal needs "git worktree remove --force".
	Force bool
	// ShortSHA is the abbreviated commit a planned local-branch deletion reports.
	ShortSHA string
	// SHA is the expected remote tip a planned origin-branch deletion leases.
	SHA string
}

// Plan groups a cleanup run's targets and worktree, local-branch, and
// origin-branch entries.
type Plan struct {
	Targets   []string
	Worktrees []Entry
	Local     []Entry
	Remote    []Entry
}
