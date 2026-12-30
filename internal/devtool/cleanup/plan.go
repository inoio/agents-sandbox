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
}

// Plan groups a cleanup run's worktree, local-branch, and origin-branch entries.
type Plan struct {
	Worktrees []Entry
	Local     []Entry
	Remote    []Entry
}
