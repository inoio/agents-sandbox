package termio

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/term"
)

// ErrConfirmationRequired is returned by Confirm when a destructive action
// needs authorization in a non-interactive context without --yes.
var ErrConfirmationRequired = errors.New("confirmation required: pass --yes to proceed non-interactively")

// ErrCancelled is returned by ConfirmAction when the user declines a prompt.
var ErrCancelled = errors.New("cancelled")

// Level selects the minimum severity shown on the console. Levels are
// monotonic: showing a level also shows every more severe level, so a higher
// level is never hidden while a lower one is shown.
type Level int

const (
	LevelError Level = iota
	LevelWarning
	LevelInfo
	LevelVerbose
)

const (
	verboseString = "verbose"
	infoString    = "info"
	warningString = "warning"
	errorString   = "error"
)

// ConfirmAction prompts for a destructive action and maps the answer to an
// error: nil on yes, ErrConfirmationRequired when non-interactive without
// assume-yes (from ui.Confirm), and ErrCancelled when declined.
func ConfirmAction(ui Confirmer, prompt string) error {
	ok, err := ui.Confirm(prompt, false)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCancelled
	}
	return nil
}

// String returns the canonical lower-case name of the level.
func (l Level) String() string {
	switch l {
	case LevelError:
		return errorString
	case LevelWarning:
		return warningString
	case LevelVerbose:
		return verboseString
	case LevelInfo:
		return infoString
	default:
		return infoString
	}
}

// ParseLevel maps a case-insensitive level name to a Level.
func ParseLevel(s string) (Level, error) {
	switch strings.ToLower(s) {
	case errorString:
		return LevelError, nil
	case warningString:
		return LevelWarning, nil
	case infoString:
		return LevelInfo, nil
	case verboseString:
		return LevelVerbose, nil
	default:
		return LevelInfo, fmt.Errorf("invalid log level %q (want error, warning, info or verbose)", s)
	}
}

type Choice struct {
	Label       string
	Key         string
	Description string
}

type Spinner interface {
	Stop()
	StopError(err error)
}

// Logger emits leveled diagnostics. Its methods are the severity-ordered log
// surface: Info, Warning, Error and Verbose gates apply.
type Logger interface {
	Info(msg string)
	Infof(format string, args ...any)
	Warn(msg string)
	Warnf(format string, args ...any)
	Error(msg string, err error)
	Errorf(format string, args ...any)
	Verbose(msg string)
	Verbosef(format string, args ...any)
}

// Output writes user-facing data: plain lines, table headers, tables. Quiet
// gating applies to all but Print.
type Output interface {
	Out(msg string)
	Outf(format string, args ...any)
	Print(msg string)
	Header(msg string)
	NewTable(headers ...string) *Table
}

// Confirmer gates a destructive action behind a yes/no question.
type Confirmer interface {
	Confirm(prompt string, defaultYes bool) (bool, error)
}

// Prompter drives interactive questions.
type Prompter interface {
	Confirmer
	// HasTerminal reports whether stdin is a terminal. A step that needs a real
	// operator terminal rather than a promptable one asks this, because --yes
	// clears IsInteractive but not the terminal.
	HasTerminal() bool
	IsInteractive() bool
	Select(prompt string, choices []Choice, defaultKey string) (string, error)
	Input(prompt, defaultValue string) (string, error)
	// Acknowledge prints a one-time notice unconditionally — never gated by the
	// level or --quiet; when interactive it waits for Enter, and when
	// non-interactive it prints and returns immediately. The caller decides
	// whether to record the acknowledgment.
	Acknowledge(message string) error
	// DiscardTypeAhead drops input typed before the next prompt that no reader
	// has consumed, so keys meant for a program that already quit cannot
	// answer it. It does nothing when stdin is not a terminal.
	DiscardTypeAhead()
}

// SpinnerFactory constructs progress spinners.
type SpinnerFactory interface {
	Spinner(msg string) Spinner
	Spinnerf(format string, args ...any) Spinner
}

// TerminalState carries the console's output-mode switches.
type TerminalState interface {
	SetLevel(level Level)
	SetAssumeYes(assumeYes bool)
	SetQuiet(quiet bool)
	Quiet() bool
}

// Streams exposes the underlying output streams.
type Streams interface {
	StdOut() io.Writer
	StdErr() io.Writer
}

// Reporter is the write-only surface a background maintenance task may use. A
// task never receives the full UI, so it cannot prompt, spin, or write to the
// terminal it cannot see.
type Reporter interface {
	Out(msg string)
	Outf(format string, args ...any)
	Warn(msg string)
	Warnf(format string, args ...any)
	Verbose(msg string)
	Verbosef(format string, args ...any)
}

// UI is the composition of every role interface. It is the type the
// composition root holds; consumers should depend on the narrowest role they
// use.
type UI interface {
	Logger
	Output
	Prompter
	SpinnerFactory
	TerminalState
	Streams
}

var (
	_ Reporter       = (*printer)(nil)
	_ Logger         = (*printer)(nil)
	_ Output         = (*printer)(nil)
	_ Confirmer      = (*printer)(nil)
	_ Prompter       = (*printer)(nil)
	_ SpinnerFactory = (*printer)(nil)
	_ TerminalState  = (*printer)(nil)
	_ Streams        = (*printer)(nil)
	_ UI             = (*printer)(nil)
)

// New creates a production ui backed by the given streams.
func New(stdin io.Reader, stdout, stderr io.Writer, color bool, level Level, quiet bool, assumeYes bool) UI {
	return &printer{
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderr,
		color:      color,
		level:      level,
		quiet:      quiet,
		assumeYes:  assumeYes,
		isTerminal: term.IsTerminal,
	}
}
