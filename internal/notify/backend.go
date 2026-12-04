package notify

import (
	_ "embed"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/termio"
)

//go:embed assets/notify.wav
var notifyWAV []byte

// Trigger identifies the kind of notification.
type Trigger int

const (
	TriggerInput Trigger = iota
	TriggerDone
	TriggerError
)

// DoneReason is a reason a subtree-aware done is not the end of all work: some
// part of the session tree is still running at the moment the top-level turn
// succeeded. Zero or more accompany a TriggerDone notification.
type DoneReason int

const (
	// DoneSubagentsRunning means a descendant session is live (busy or
	// awaiting input).
	DoneSubagentsRunning DoneReason = iota
	// DoneCommandsRunning means a background shell is still running for the
	// top-level session.
	DoneCommandsRunning
)

// Notification is a single user-facing alert.
type Notification struct {
	SessionID string
	Trigger   Trigger
	Title     string
	Body      string
	// EventID is the source event's envelope id, set for input notifications so
	// dedup keys each distinct request separately. Empty for other triggers.
	EventID string
	// DoneReasons lists the pending work a subtree-aware done carries; empty
	// for a genuinely-quiet done and for every non-done trigger.
	DoneReasons []DoneReason
}

// Backend delivers notifications.
type Backend interface {
	Notify(n Notification)
}

// execCommand is a test seam; production uses exec.Command. Overridden through
// SetExecCommand by the notifytest package.
var execCommand = exec.Command //hostexec:allow desktop notifications and audio playback are host tools

// NewBackend builds the effective backend for cfg, or nil when inactive.
func NewBackend(cfg Config, ui termio.Logger) Backend {
	if !cfg.Active() {
		return nil
	}
	var parts []Backend
	if cfg.Desktop {
		parts = append(parts, &DesktopNotifier{})
	}
	switch cfg.Audio {
	case AudioSystem:
		parts = append(parts, &SystemAudioNotifier{})
	case AudioBell:
		parts = append(parts, &BellNotifier{})
	case AudioOff:
	}
	return &compositeBackend{cfg: cfg, parts: parts, ui: ui}
}

// compositeBackend fans a notification out to each channel, honoring triggers.
type compositeBackend struct {
	cfg   Config
	parts []Backend
	ui    termio.Logger
}

func (c *compositeBackend) Notify(n Notification) {
	if !c.triggerEnabled(n) {
		return
	}
	for _, p := range c.parts {
		p.Notify(n)
	}
}

func (c *compositeBackend) triggerEnabled(n Notification) bool {
	return triggersEnabled(c.cfg, n)
}

// triggersEnabled reports whether cfg delivers n. Input and error follow their
// own toggle; a done follows OnDone when nothing is pending, and otherwise
// follows the toggle of each reason it names — one match is enough. An unknown
// trigger is never enabled. The composite backend and the dedup wrapper share
// it, so a notification the config disables is dropped before it can spend a
// cross-client claim.
func triggersEnabled(cfg Config, n Notification) bool {
	switch n.Trigger {
	case TriggerInput:
		return cfg.OnInput
	case TriggerDone:
		return doneEnabled(cfg, n.DoneReasons)
	case TriggerError:
		return cfg.OnError
	default:
		return false
	}
}

// doneEnabled reports whether a done is delivered: a quiet done (no reasons)
// follows OnDone; a done naming pending work follows the toggle of any reason
// it names.
func doneEnabled(cfg Config, reasons []DoneReason) bool {
	if len(reasons) == 0 {
		return cfg.OnDone
	}
	return slices.ContainsFunc(reasons, func(reason DoneReason) bool { return reasonEnabled(cfg, reason) })
}

func reasonEnabled(cfg Config, reason DoneReason) bool {
	switch reason {
	case DoneSubagentsRunning:
		return cfg.OnDoneSubagentsRunning
	case DoneCommandsRunning:
		return cfg.OnDoneCommandsRunning
	default:
		return false
	}
}

// DesktopNotifier shows a desktop notification.
type DesktopNotifier struct{}

func (d *DesktopNotifier) Notify(n Notification) {
	_ = d.buildCmd(n.Title, n.Body).Run()
}

// buildCmd constructs the platform desktop-notification command.
func (d *DesktopNotifier) buildCmd(title, body string) *exec.Cmd {
	return buildDesktopCommand(runtime.GOOS, title, body)
}

// buildDesktopCommand returns the desktop-notification command for the given
// operating system, kept separate from runtime.GOOS so both branches are testable.
func buildDesktopCommand(goos, title, body string) *exec.Cmd {
	if goos == "darwin" {
		script := "display notification " + appleQuote(body) + " with title " + appleQuote(title)
		//hostexec:allow macOS desktop notifications are delivered by osascript
		return execCommand("osascript", "-e", script)
	}
	//hostexec:allow Linux desktop notifications are delivered by notify-send
	return execCommand("notify-send", title, body)
}

// SystemAudioNotifier plays the bundled WAV via the host audio tool.
type SystemAudioNotifier struct{}

func (a *SystemAudioNotifier) Notify(_ Notification) {
	path, err := writeTempWAV()
	if err != nil {
		return
	}
	defer os.Remove(path)
	var args []string
	switch {
	case commandExists("afplay"):
		args = []string{"afplay", path}
	case commandExists("paplay"):
		args = []string{"paplay", path}
	case commandExists("pw-play"):
		args = []string{"pw-play", path}
	case commandExists("aplay"):
		args = []string{"aplay", path}
	default:
		bell()
		return
	}
	//hostexec:allow audio playback is delegated to the host player chosen above
	_ = execCommand(args[0], args[1:]...).Run()
}

// BellNotifier emits a terminal BEL.
type BellNotifier struct{}

func (b *BellNotifier) Notify(_ Notification) { bell() }

func bell() {
	if f, err := os.Stdout.Stat(); err == nil && f.Mode()&os.ModeCharDevice != 0 {
		_, _ = os.Stdout.Write([]byte("\a"))
	}
}

func writeTempWAV() (string, error) {
	f, err := os.CreateTemp("", "agent-notify-*.wav")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(notifyWAV); err != nil {
		return "", err
	}
	return f.Name(), nil
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name) //hostexec:allow probes the host audio players the seam launches
	return err == nil
}

// appleQuote wraps s in an AppleScript double-quoted string literal, escaping
// embedded backslashes and double quotes.
func appleQuote(s string) string {
	escaped := strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`)
	return `"` + escaped + `"`
}
