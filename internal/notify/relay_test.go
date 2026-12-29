package notify

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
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

			err := relay(testCase.goos, Config{}, []Backend{backend}, testCase.content)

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
		if err := relay("linux", Config{}, []Backend{backend}, content); err == nil || len(backend.got) != 0 {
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

func TestRelayShowsHookEventsAsTheTriggersSay(t *testing.T) {
	all := Config{OnInput: true, OnDone: true, OnError: true, OnDoneSubagentsRunning: true}
	cases := map[string]struct {
		cfg         Config
		content     string
		title, body string
	}{
		"done":  {all, `{"event":"done"}`, "agents-sandbox: agent done", "The agent finished."},
		"input": {all, `{"event":"input"}`, "agents-sandbox: input requested", "The agent is waiting for your input."},
		"error": {all, `{"event":"error"}`, "agents-sandbox: session error", "The session reported an error."},
		"done with work left": {
			all, `{"event":"done","subagents":2,"commands":1}`,
			"agents-sandbox: agent done (2 subagents, 1 command running)", "The agent finished.",
		},
		"done off":         {Config{OnInput: true}, `{"event":"done"}`, "", ""},
		"command unwanted": {Config{OnDone: true}, `{"event":"done","commands":1}`, "", ""},
		"the guest's text is not used": {
			all, `{"event":"input","title":"x","body":"y"}`,
			"agents-sandbox: input requested", "The agent is waiting for your input.",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			backend := &recordingBackend{}

			if err := relay("linux", testCase.cfg, []Backend{backend}, testCase.content); err != nil {
				t.Fatal(err)
			}

			var got, want [][2]string
			for _, shown := range backend.got {
				got = append(got, [2]string{shown.Title, shown.Body})
			}
			if testCase.title != "" {
				want = [][2]string{{testCase.title, testCase.body}}
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("shown %q, want %q (-want +got):\n%s", got, want, diff)
			}
		})
	}
}

func TestRelayRefusesAnUnknownEvent(t *testing.T) {
	backend := &recordingBackend{}
	if err := relay("linux", Config{}, []Backend{backend}, `{"event":"other"}`); err == nil || len(backend.got) != 0 {
		t.Errorf("err %v, delivered %v", err, backend.got)
	}
}

func TestUnwantedNamesOnlyEventsTheTriggersDrop(t *testing.T) {
	unwanted := Unwanted(Config{OnDone: true})
	for content, want := range map[string]bool{
		`{"event":"input"}`:                true,
		`{"event":"done","commands":1}`:    true,
		`{"event":"done"}`:                 false,
		`{"event":"other"}`:                false,
		`{"title":"T"}`:                    false,
		`{"event":"input","commands":"x"}`: false,
		"text":                             false,
	} {
		if got := unwanted(content); got != want {
			t.Errorf("unwanted(%q) = %v, want %v", content, got, want)
		}
	}
}

func TestUnwantedKeepsOwnNotificationsWithEveryTriggerOff(t *testing.T) {
	if Unwanted(Config{})(`{"title":"T","body":"b"}`) {
		t.Error("a notification of its own passes no trigger")
	}
}
