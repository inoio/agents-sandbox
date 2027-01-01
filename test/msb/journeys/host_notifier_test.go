package journeys

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// desktopNotifyArgs are the arguments the launcher's desktop notifier passes
// its command on goos (internal/notify's buildDesktopCommand).
func desktopNotifyArgs(goos string, notification DesktopNotification) []string {
	if goos == "darwin" {
		return []string{"-e", "display notification " + appleQuoted(notification.Body) +
			" with title " + appleQuoted(notification.Title)}
	}
	return []string{"--", notification.Title, notification.Body}
}

// appleQuoted is s as an AppleScript string literal; it mirrors the launcher's
// appleQuote in internal/notify/backend.go.
func appleQuoted(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func TestHostNotifyCommandFollowsTheLaunchersDesktopNotifier(t *testing.T) {
	t.Parallel()
	if hostNotifyCommand("darwin") != "osascript" || hostNotifyCommand("linux") != "notify-send" {
		t.Errorf("hostNotifyCommand = %q (darwin), %q (linux); want osascript and notify-send",
			hostNotifyCommand("darwin"), hostNotifyCommand("linux"))
	}
}

func TestHostNotifierRecordsTheNotificationsItIsAskedToShow(t *testing.T) {
	t.Parallel()
	notifier, err := newHostNotifier(t.TempDir(), runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := notifier.Shown(); err != nil || len(shown) != 0 {
		t.Fatalf("before any notification: Shown() = %v, %v; want none", shown, err)
	}
	env := notifier.FirstOnPath([]string{"PATH=/usr/bin:/bin", "HOME=/nowhere"})
	command := hostNotifyCommand(runtime.GOOS)
	resolved, err := lookPathIn(command, env)
	if err != nil || resolved != filepath.Join(notifier.dir, command) {
		t.Fatalf("%s on the journey PATH resolves to %q (%v), want the fake notifier", command, resolved, err)
	}
	notifications := []DesktopNotification{
		{Title: "agents-sandbox: agent done", Body: "in session 'stub-title'"},
		{Title: "agents-sandbox: session error", Body: `The "session" reported an error.`},
	}
	for _, notification := range notifications {
		//testenv:allow running the fake notifier the launcher would run
		out, err := driver.RunCombinedOutput(func() *exec.Cmd {
			return exec.CommandContext(t.Context(), resolved, desktopNotifyArgs(runtime.GOOS, notification)...)
		})
		if err != nil {
			t.Fatalf("%s: %v\n%s", resolved, err, out)
		}
	}
	shown, err := notifier.Shown()
	if err != nil || cmp.Diff(notifications, shown) != "" {
		t.Errorf("Shown() = %v, %v; want %v", shown, err, notifications)
	}
}

func TestParseDesktopNotificationReadsBothPlatformsRecords(t *testing.T) {
	t.Parallel()
	want := DesktopNotification{Title: `agents-sandbox: "done"`, Body: `in session 'a\b'`}
	for goos, record := range map[string]string{
		"linux":  want.Title + "\t" + want.Body,
		"darwin": `display notification "in session 'a\\b'" with title "agents-sandbox: \"done\""`,
	} {
		got, err := parseDesktopNotification(goos, record)
		if err != nil || got != want {
			t.Errorf("%s: parseDesktopNotification(%q) = %+v, %v; want %+v", goos, record, got, err, want)
		}
	}
	for goos, record := range map[string]string{
		"linux":  "a title without a body",
		"darwin": `display dialog "not a notification"`,
	} {
		if got, err := parseDesktopNotification(goos, record); err == nil {
			t.Errorf("%s: parseDesktopNotification(%q) = %+v, want an error", goos, record, got)
		}
	}
}

func TestHostNotifierTakeReturnsOnlyTheNewOnes(t *testing.T) {
	t.Parallel()
	notifier, err := newHostNotifier(t.TempDir(), runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	record := func(title string) {
		t.Helper()
		line := title + "\tbody\n"
		if runtime.GOOS == "darwin" {
			line = `display notification "body" with title "` + title + "\"\n"
		}
		file, err := os.OpenFile(notifier.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if _, err := file.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	record("first")
	if _, err := notifier.take(); err != nil {
		t.Fatal(err)
	}
	record("second")
	record("third")
	fresh, err := notifier.take()
	if err != nil || len(fresh) != 2 || fresh[0].Title != "second" || fresh[1].Title != "third" {
		t.Errorf("take() after the first = %v, %v; want second and third", fresh, err)
	}
	if fresh, err := notifier.take(); err != nil || len(fresh) != 0 {
		t.Errorf("take() with nothing new = %v, %v; want none", fresh, err)
	}
}

func TestNewHostNotifierRecordsEachPlatformsArguments(t *testing.T) {
	t.Parallel()
	notification := DesktopNotification{Title: `agents-sandbox: "done"`, Body: `in session 'a\b'`}
	for _, goos := range []string{"linux", "darwin"} {
		notifier, err := newHostNotifier(t.TempDir(), goos)
		if err != nil {
			t.Fatal(err)
		}
		command := filepath.Join(notifier.dir, hostNotifyCommand(goos))
		//testenv:allow running the fake notifier the launcher would run
		out, err := driver.RunCombinedOutput(func() *exec.Cmd {
			return exec.CommandContext(t.Context(), command, desktopNotifyArgs(goos, notification)...)
		})
		if err != nil {
			t.Fatalf("%s: %v\n%s", command, err, out)
		}
		shown, err := notifier.Shown()
		if err != nil || cmp.Diff([]DesktopNotification{notification}, shown) != "" {
			t.Errorf("%s: Shown() = %+v, %v; want %+v", goos, shown, err, notification)
		}
	}
}

func TestNewHostNotifierFailsWithoutItsDir(t *testing.T) {
	t.Parallel()
	_, err := newHostNotifier(filepath.Join(t.TempDir(), "missing"), runtime.GOOS)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "write the fake desktop notifier") {
		t.Errorf("error = %v, want the failed write named, wrapping its cause", err)
	}
}

// writeLog replaces notifier's log with content, as if the fake had written it.
func writeLog(t *testing.T, notifier *HostNotifier, content string) {
	t.Helper()
	if err := os.WriteFile(notifier.log, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHostNotifierReportsALogItCannotRead(t *testing.T) {
	t.Parallel()
	notifier, err := newHostNotifier(t.TempDir(), runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	writeLog(t, notifier, "not a notification record\n")
	if _, err := notifier.Shown(); err == nil || !strings.Contains(err.Error(), "the notifier recorded") {
		t.Errorf("a malformed record: Shown() error = %v, want the record named", err)
	}
	if _, err := notifier.take(); err == nil {
		t.Error("a malformed record: take() got no error")
	}

	underFile := &HostNotifier{log: filepath.Join(notifier.log, "shown.log"), goos: runtime.GOOS}
	if _, err := underFile.Shown(); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("a log under a regular file: Shown() error = %v, want ENOTDIR from the open", err)
	}

	directory := &HostNotifier{log: t.TempDir(), goos: runtime.GOOS}
	if _, err := directory.Shown(); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("a log that is a directory: Shown() error = %v, want EISDIR from the read", err)
	}
}

func TestFirstOnPathPrependsDirOrAddsAPath(t *testing.T) {
	t.Parallel()
	separator := string(os.PathListSeparator)
	for _, tc := range []struct {
		env  []string
		want []string
	}{
		{env: nil, want: []string{"PATH=/fake"}},
		{env: []string{"HOME=/h"}, want: []string{"HOME=/h", "PATH=/fake"}},
		{env: []string{"HOME=/h", "PATH=/a"}, want: []string{"HOME=/h", "PATH=/fake" + separator + "/a"}},
	} {
		if got := firstOnPath(tc.env, "/fake"); !slices.Equal(got, tc.want) {
			t.Errorf("firstOnPath(%q) = %q, want %q", tc.env, got, tc.want)
		}
	}
}
