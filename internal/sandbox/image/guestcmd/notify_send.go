package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	notifySendName     = "notify-send"
	notifySpoolDefault = "/home/dev/.local/state/agents-sandbox/notify"
	notifyTitleRunes   = 200
	notifyBodyRunes    = 1000
	notifyPendingLife  = time.Minute
)

// notifySendValueOptions are the notify-send options whose value is the next
// argument. Every option is accepted and ignored: the host picks how a
// notification looks.
var notifySendValueOptions = []string{
	"-u", "--urgency", "-t", "--expire-time", "-a", "--app-name", "-i", "--icon",
	"-c", "--category", "-h", "--hint", "-r", "--replace-id", "-A", "--action",
	"-n", "--app-icon", "--id-fd", "--selected-action-fd", "--activation-token-fd",
}

// runNotifySend hands a notification to the launcher on the host through the
// home-volume spool directory. It does not wait for an answer and succeeds
// when nobody picks the notification up, so a hook never stalls or fails on it.
func runNotifySend(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		switch args[0] {
		case "-v", "--version":
			_, _ = fmt.Fprintf(stdout, "%s (agents-sandbox host notification shim)\n", notifySendName)
			return openExitOK
		case "-?", "--help":
			_, _ = fmt.Fprintf(stdout, "usage: %s [OPTION...] SUMMARY [BODY]\n", notifySendName)
			return openExitOK
		}
	}
	texts := notifySendTexts(args)
	if len(texts) == 0 {
		_, _ = fmt.Fprintf(stderr, "usage: %s [OPTION...] SUMMARY [BODY]\n", notifySendName)
		return openExitUsage
	}
	body := ""
	if len(texts) > 1 {
		body = texts[1]
	}
	spoolNotification(map[string]any{
		"title": firstRunes(texts[0], notifyTitleRunes),
		"body":  firstRunes(body, notifyBodyRunes),
	})
	return openExitOK
}

// spoolNotification leaves content for the launcher. A failure is ignored: the
// sender does not wait and must not fail.
func spoolNotification(content map[string]any) {
	spool := notifySpoolPath()
	// A spool that cannot be created fails the write below, which is ignored.
	//nolint:gosec // G301: the host watcher traverses the spool through the volume path
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the mode is not a contract; the host owner only needs to traverse the spool"
	_ = os.MkdirAll(spool, 0o755)
	dropStaleNotifications(spool)
	// Marshalling strings and ints cannot fail.
	encoded, _ := json.Marshal(content)
	identifier := newOpenIdentifier()
	_ = writeOpenRequest(
		filepath.Join(spool, "."+identifier+".tmp"),
		filepath.Join(spool, identifier+".request"),
		string(encoded),
	)
}

func notifySendTexts(args []string) []string {
	var texts []string
	for index := 0; index < len(args); index++ {
		switch argument := args[index]; {
		case argument == "--":
			return append(texts, args[index+1:]...)
		case slices.Contains(notifySendValueOptions, argument):
			index++
		case len(argument) > 1 && strings.HasPrefix(argument, "-"):
		default:
			texts = append(texts, argument)
		}
	}
	return texts
}

func notifySpoolPath() string {
	if spool := os.Getenv("AGENTS_SANDBOX_NOTIFY_SPOOL"); spool != "" {
		return spool
	}
	return notifySpoolDefault
}

// dropStaleNotifications removes what no launcher picked up, so requests do not
// pile up in the home volume while no notification channel is on.
func dropStaleNotifications(spool string) {
	// The pattern is well formed, the only reason Glob fails.
	pending, _ := filepath.Glob(filepath.Join(spool, "*.request"))
	for _, path := range pending {
		// gomutants:disable-next-line EXPRESSION_REMOVE,INVERT_LOGICAL,CONDITIONALS_BOUNDARY reason="a file Glob just listed cannot fail Lstat in a test, and no test can hit the exact age"
		if info, err := os.Lstat(path); err == nil && time.Since(info.ModTime()) > notifyPendingLife {
			_ = os.Remove(path)
		}
	}
}

func firstRunes(text string, limit int) string {
	runes := []rune(text)
	return string(runes[:min(len(runes), limit)])
}
