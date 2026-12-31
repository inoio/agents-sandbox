package cleanup

import (
	"os"
	"time"

	"golang.org/x/term"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

// Options controls one cleanup run.
type Options struct {
	DryRun     bool
	Force      bool
	AssumeYes  bool
	LocalOnly  bool
	RemoteOnly bool
	NoGH       bool
	NoFetch    bool
	Quiet      bool
	Configure  bool

	OlderThan  time.Duration
	StaleAfter time.Duration
	FreshAfter time.Duration

	Excludes []string

	Color  string
	Format string
}

// Deps bundles the external seams the cleanup command uses.
type Deps struct {
	Git        git.Runner
	GH         gh.Runner
	Clock      poll.Clock
	IsTerminal func() bool

	readBirthTime func(string) (int64, bool)
}

// DefaultDeps returns production seams.
func DefaultDeps() Deps {
	return Deps{
		Git:           git.DefaultRunner(),
		GH:            gh.Default(),
		Clock:         poll.Real{},
		IsTerminal:    defaultIsTerminal,
		readBirthTime: fileBirthTime,
	}
}

func (deps Deps) withDefaults() Deps {
	if deps.Git == nil {
		deps.Git = git.DefaultRunner()
	}
	if deps.GH == nil {
		deps.GH = gh.Default()
	}
	if deps.Clock == nil {
		deps.Clock = poll.Real{}
	}
	if deps.IsTerminal == nil {
		deps.IsTerminal = defaultIsTerminal
	}
	if deps.readBirthTime == nil {
		deps.readBirthTime = fileBirthTime
	}
	return deps
}

func defaultIsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// birthTimeStat is the platform-neutral birth-time result.
type birthTimeStat struct {
	valid   bool
	seconds int64
}

var readBirthTimeStat = platformBirthTimeStat

// fileBirthTime returns path's birth time in Unix seconds when the filesystem
// reports it.
func fileBirthTime(path string) (int64, bool) {
	stat := readBirthTimeStat(path)
	if !stat.valid || stat.seconds <= 0 {
		return 0, false
	}
	return stat.seconds, true
}
