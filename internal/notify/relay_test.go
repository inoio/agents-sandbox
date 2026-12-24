package notify

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestRelayDeliversWhatTheGuestSent(t *testing.T) {
	cases := map[string]struct {
		goos, content, title, body string
	}{
		"plain":   {"linux", `{"title":"Claude","body":"done"}`, "agents-sandbox: Claude", "done"},
		"no body": {"linux", `{"title":"T"}`, "agents-sandbox: T", ""},
		"markup is shown literally on Linux": {
			"linux", `{"title":"a<b","body":"<a href=x>&</a>"}`,
			"agents-sandbox: a<b", "&lt;a href=x&gt;&amp;&lt;/a&gt;",
		},
		"macOS reads no markup": {"darwin", `{"title":"T","body":"<b>"}`, "agents-sandbox: T", "<b>"},
		"control characters are dropped": {
			"linux", `{"title":"a\u001b[2J\nb","body":"c\u0007\nd\u202e"}`,
			"agents-sandbox: a[2J b", "c\nd",
		},
		"over-long text is cut": {
			"linux", `{"title":"` + strings.Repeat("t", 300) + `","body":"` + strings.Repeat("ö", 2000) + `"}`,
			"agents-sandbox: " + strings.Repeat("t", 200), strings.Repeat("ö", 1000),
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			backend := &recordingBackend{}

			err := relay(testCase.goos, []Backend{backend}, testCase.content)

			want := []Notification{{Title: testCase.title, Body: testCase.body, Trigger: TriggerDone}}
			if err != nil || !reflect.DeepEqual(backend.got, want) {
				t.Errorf("err %v, got %#v, want %#v", err, backend.got, want)
			}
		})
	}
}

func TestRelayRefusesWhatIsNoNotification(t *testing.T) {
	for _, content := range []string{"", "text", `{}`, `{"title":"\u0007"}`, `{"title":"T","body":5}`} {
		backend := &recordingBackend{}
		if err := relay("linux", []Backend{backend}, content); err == nil || len(backend.got) != 0 {
			t.Errorf("relay(%q): err %v, delivered %v", content, err, backend.got)
		}
	}
}

func TestNewRelayUsesTheConfiguredChannelsWhateverTheTriggersSay(t *testing.T) {
	original := execCommand
	defer func() { execCommand = original }()
	var calls [][]string
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		return exec.Command("/bin/true") //testenv:allow a harmless no-op stands in for the real notifier
	}

	err := NewRelay(Config{Desktop: true, Audio: AudioOff})(`{"title":"T"}`)

	if err != nil || len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "agents-sandbox: T") {
		t.Errorf("err %v, calls %q", err, calls)
	}
}
