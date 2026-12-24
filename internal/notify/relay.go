package notify

import (
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"unicode"
)

const (
	relayedTitleRunes = 200
	relayedBodyRunes  = 1000
)

var errNotANotification = errors.New("not a notification")

// markupEscaper keeps Linux notification servers from reading guest text as
// markup.
var markupEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// NewRelay returns the delivery of what a process in the VM spooled, through
// the channels cfg turns on. It is either a notification of its own, the JSON
// object {"title", "body"}, or an agent event reported by a hook,
// {"event", "subagents", "commands"}, which the triggers gate like a watched
// one. A notification of its own passes no trigger: the sender decided. Its
// text is untrusted, so it is stripped of control characters, bounded, and the
// title says that it comes from the sandbox.
func NewRelay(cfg Config) func(content string) error {
	channels := channelParts(cfg)
	return func(content string) error {
		return relay(runtime.GOOS, cfg, channels, content)
	}
}

type spooled struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	Event     string `json:"event"`
	Subagents int    `json:"subagents"`
	Commands  int    `json:"commands"`
}

// Unwanted reports the spooled agent events the triggers of cfg do not show,
// so they spend none of the rate budget.
func Unwanted(cfg Config) func(content string) bool {
	return func(content string) bool {
		var sent spooled
		if err := json.Unmarshal([]byte(content), &sent); err != nil || sent.Event == "" {
			return false
		}
		notification, err := notificationFor(runtime.GOOS, sent)
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="a refused content has no event, which the triggers do not drop"
		return err == nil && !triggersEnabled(cfg, notification)
	}
}

func relay(goos string, cfg Config, channels []Backend, content string) error {
	var sent spooled
	if err := json.Unmarshal([]byte(content), &sent); err != nil {
		return errNotANotification
	}
	notification, err := notificationFor(goos, sent)
	if err != nil {
		return err
	}
	if sent.Event != "" && !triggersEnabled(cfg, notification) {
		return nil
	}
	for _, channel := range channels {
		channel.Notify(notification)
	}
	return nil
}

func notificationFor(goos string, sent spooled) (Notification, error) {
	notification := Notification{
		SessionID: "", Trigger: TriggerDone, EventID: "", DoneReasons: nil, Title: "", Body: "",
	}
	switch sent.Event {
	case "done":
		notification.Title, notification.DoneReasons = doneTitle(sent.Subagents, sent.Commands)
		notification.Body = doneBody
	case "input":
		notification.Trigger, notification.Title, notification.Body = TriggerInput, inputTitle, inputBody
	case "error":
		notification.Trigger, notification.Title, notification.Body = TriggerError, errorTitle, errorBody
	case "":
		title := printable(strings.ReplaceAll(sent.Title, "\n", " "), relayedTitleRunes)
		if title == "" {
			// gomutants:disable-next-line RETURN_ZERO reason="the caller drops the notification when there is an error"
			return notification, errNotANotification
		}
		body := printable(sent.Body, relayedBodyRunes)
		if goos != "darwin" {
			body = markupEscaper.Replace(body)
		}
		notification.Title, notification.Body = messagePrefix+title, body
	default:
		// gomutants:disable-next-line RETURN_ZERO reason="the caller drops the notification when there is an error"
		return notification, errNotANotification
	}
	return notification, nil
}

// printable keeps the graphic characters and line breaks of text, up to limit.
func printable(text string, limit int) string {
	kept := []rune(strings.Map(func(character rune) rune {
		if character == '\n' || unicode.IsGraphic(character) {
			return character
		}
		// gomutants:disable-next-line INTEGER_INCREMENT reason="strings.Map drops a rune for any negative value"
		return -1
	}, text))
	return string(kept[:min(len(kept), limit)])
}
