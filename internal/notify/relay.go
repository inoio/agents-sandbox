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

// NewRelay returns the delivery of a notification a process in the VM sent, as
// the JSON object {"title", "body"}, through the channels cfg turns on. The
// triggers do not apply: they describe the agent events the launcher watches.
// The text is untrusted, so it is stripped of control characters, bounded, and
// the title says that it comes from the sandbox.
func NewRelay(cfg Config) func(content string) error {
	channels := channelParts(cfg)
	return func(content string) error {
		return relay(runtime.GOOS, channels, content)
	}
}

func relay(goos string, channels []Backend, content string) error {
	var sent struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := json.Unmarshal([]byte(content), &sent); err != nil {
		return errNotANotification
	}
	title := printable(strings.ReplaceAll(sent.Title, "\n", " "), relayedTitleRunes)
	if title == "" {
		return errNotANotification
	}
	body := printable(sent.Body, relayedBodyRunes)
	if goos != "darwin" {
		body = markupEscaper.Replace(body)
	}
	notification := Notification{
		SessionID: "", Trigger: TriggerDone, EventID: "", DoneReasons: nil,
		Title: messagePrefix + title, Body: body,
	}
	// No channel reads the trigger; it only matters to the trigger filter,
	// which a relayed notification does not pass through.
	for _, channel := range channels {
		channel.Notify(notification)
	}
	return nil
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
