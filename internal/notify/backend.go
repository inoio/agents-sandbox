package notify

import (
	_ "embed"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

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

// commandTimeout bounds a host notifier or audio player: a session waits for
// it when it ends.
var commandTimeout = 10 * time.Second // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a ceiling on a hung host tool, not a contract; tests set their own"

// runBounded runs command and kills it after commandTimeout. A failed
// notification is not reported.
func runBounded(command *exec.Cmd) {
	// gomutants:disable-next-line BRANCH_IF reason="waiting on a command that did not start only returns an error"
	if err := command.Start(); err != nil {
		return
	}
	timer := time.AfterFunc(commandTimeout, func() { _ = command.Process.Kill() })
	defer timer.Stop()
	_ = command.Wait()
}

// NewBackend builds the effective backend for cfg, or nil when inactive.
func NewBackend(cfg Config, ui termio.Logger) Backend {
	if !cfg.Active() {
		return nil
	}
	return &compositeBackend{cfg: cfg, parts: channelParts(cfg), ui: ui}
}

// channelParts builds the backends of the channels cfg turns on.
func channelParts(cfg Config) []Backend {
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
	return parts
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
	runBounded(d.buildCmd(n.Title, n.Body))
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
	// "--" keeps a text that starts with a dash from being read as an option.
	// notify-send expands backslash escapes in the body, which would bring back
	// what was filtered or escaped before; a doubled backslash stays one.
	//hostexec:allow Linux desktop notifications are delivered by notify-send
	return execCommand("notify-send", "--", title, strings.ReplaceAll(body, `\`, `\\`))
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
	player := execCommand(args[0], args[1:]...)
	runBounded(player)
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
