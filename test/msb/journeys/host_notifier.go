package journeys

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// hostNotifyCommand is the command the launcher's desktop notifier runs on
// goos (osascript on macOS, notify-send elsewhere); the fake notifier takes
// its place on PATH, so a journey never shows a real notification.
func hostNotifyCommand(goos string) string {
	if goos == "darwin" {
		return "osascript"
	}
	return "notify-send"
}

// DesktopNotification is one notification the launcher asked the host to show.
type DesktopNotification struct {
	Title string
	Body  string
}

// HostNotifier is a fake host desktop notifier: an executable named like the
// launcher's notifier command, first on the journey launcher's PATH, that
// records each notification instead of showing it.
type HostNotifier struct {
	dir  string
	log  string
	goos string
	// taken is how many recorded notifications a step has already taken.
	taken int
}

// newHostNotifier writes the fake notifier for goos into dir. It records one
// line per notification: on Linux the title and body notify-send gets after
// "--", tab-separated; on macOS the AppleScript osascript gets with -e. A title or
// body with a newline (or a tab, on Linux) would not read back; journey titles
// have none.
func newHostNotifier(dir, goos string) (*HostNotifier, error) {
	notifier := &HostNotifier{dir: dir, log: filepath.Join(dir, "shown.log"), goos: goos}
	record := `printf '%s\t%s\n' "$2" "$3"`
	if goos == "darwin" {
		record = `printf '%s\n' "$2"`
	}
	script := "#!/bin/sh\n" + record + " >> " + shellQuote(notifier.log) + "\n"
	command := filepath.Join(dir, hostNotifyCommand(goos))
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the exact mode is not a contract; the owner only needs to execute the fake"
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		return nil, fmt.Errorf("write the fake desktop notifier: %w", err)
	}
	return notifier, nil
}

// FirstOnPath returns env with the fake notifier's dir first on PATH.
func (n *HostNotifier) FirstOnPath(env []string) []string {
	return firstOnPath(env, n.dir)
}

// Shown returns every notification the notifier was asked to show, in order.
func (n *HostNotifier) Shown() ([]DesktopNotification, error) {
	file, err := os.Open(n.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var shown []DesktopNotification
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		notification, err := parseDesktopNotification(n.goos, scanner.Text())
		if err != nil {
			return nil, err
		}
		shown = append(shown, notification)
	}
	return shown, scanner.Err()
}

// take returns the notifications shown since the last take.
func (n *HostNotifier) take() ([]DesktopNotification, error) {
	shown, err := n.Shown()
	if err != nil {
		return nil, err
	}
	fresh := shown[min(n.taken, len(shown)):]
	n.taken = len(shown)
	return fresh, nil
}

// appleNotification matches the AppleScript the launcher hands osascript.
var appleNotification = regexp.MustCompile(`^display notification "((?:[^"\\]|\\.)*)" with title "((?:[^"\\]|\\.)*)"$`)

// parseDesktopNotification reads one record of the fake notifier on goos.
func parseDesktopNotification(goos, record string) (DesktopNotification, error) {
	if goos == "darwin" {
		match := appleNotification.FindStringSubmatch(record)
		if match == nil {
			return DesktopNotification{}, fmt.Errorf(
				"the notifier recorded %q, not a display notification script",
				record,
			)
		}
		return DesktopNotification{Title: appleUnquote(match[2]), Body: appleUnquote(match[1])}, nil
	}
	title, body, ok := strings.Cut(record, "\t")
	if !ok {
		return DesktopNotification{}, fmt.Errorf("the notifier recorded %q, not a title and a body", record)
	}
	return DesktopNotification{Title: title, Body: body}, nil
}

// appleUnquote reverses the launcher's escaping inside an AppleScript string.
func appleUnquote(quoted string) string {
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(quoted)
}

// firstOnPath returns env with dir first on its PATH, adding a PATH when env
// has none.
func firstOnPath(env []string, dir string) []string {
	out := slices.Clone(env)
	for index, entry := range out {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			out[index] = "PATH=" + dir + string(os.PathListSeparator) + value
			return out
		}
	}
	return append(out, "PATH="+dir)
}
