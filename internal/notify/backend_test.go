package notify

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestNewBackendActiveConfigs(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want []Backend
	}{
		{
			"desktop+system",
			Config{Desktop: true, Audio: AudioSystem},
			[]Backend{&DesktopNotifier{}, &SystemAudioNotifier{}},
		},
		{"desktop+off", Config{Desktop: true, Audio: AudioOff}, []Backend{&DesktopNotifier{}}},
		{"bell only", Config{Desktop: false, Audio: AudioBell}, []Backend{&BellNotifier{}}},
		{"system only", Config{Desktop: false, Audio: AudioSystem}, []Backend{&SystemAudioNotifier{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBackend(tc.cfg, nil)
			if b == nil {
				t.Fatal("active config should produce a backend")
			}
			cb, ok := b.(*compositeBackend)
			if !ok {
				t.Fatalf("expected compositeBackend, got %T", b)
			}
			if len(cb.parts) != len(tc.want) {
				t.Fatalf("expected %d parts, got %d", len(tc.want), len(cb.parts))
			}
			for i := range tc.want {
				if _, ok := cb.parts[i].(*DesktopNotifier); ok {
					if _, want := tc.want[i].(*DesktopNotifier); !want {
						t.Errorf("part %d: unexpected DesktopNotifier", i)
					}
				}
				if _, ok := cb.parts[i].(*SystemAudioNotifier); ok {
					if _, want := tc.want[i].(*SystemAudioNotifier); !want {
						t.Errorf("part %d: unexpected SystemAudioNotifier", i)
					}
				}
				if _, ok := cb.parts[i].(*BellNotifier); ok {
					if _, want := tc.want[i].(*BellNotifier); !want {
						t.Errorf("part %d: unexpected BellNotifier", i)
					}
				}
			}
		})
	}
}

func TestNewBackendInactive(t *testing.T) {
	if NewBackend(Config{}, nil) != nil {
		t.Error("inactive config should produce nil backend")
	}
}

func TestBuildDesktopCommandDarwin(t *testing.T) {
	orig := execCommand
	defer func() { execCommand = orig }()

	var got []string
	execCommand = func(name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.Command("/bin/true") //testenv:allow a harmless no-op stands in for the real notifier
	}

	buildDesktopCommand("darwin", `Ti"tle\`, `Bo"dy\`)

	want := []string{
		"osascript",
		"-e",
		`display notification "Bo\"dy\\" with title "Ti\"tle\\"`,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("osascript args mismatch:\n got: %#v\nwant: %#v (-want +got):\n%s", got, want, diff)
	}
}

func TestBuildDesktopCommandLinux(t *testing.T) {
	orig := execCommand
	defer func() { execCommand = orig }()

	var got []string
	execCommand = func(name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.Command("/bin/true") //testenv:allow a harmless no-op stands in for the real notifier
	}

	buildDesktopCommand("linux", `a"b\c`, "plain body")

	want := []string{"notify-send", "--", `a"b\c`, "plain body"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("notify-send args mismatch:\n got: %#v\nwant: %#v (-want +got):\n%s", got, want, diff)
	}
}

func TestWriteTempWAVCreateError(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent-xyz")
	if _, err := writeTempWAV(); err == nil {
		t.Error("expected error when temp dir is unusable")
	}
}

func TestAppleQuote(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{`plain`, `"plain"`},
		{`He said "hi"`, `"He said \"hi\""`},
		{`C:\path`, `"C:\\path"`},
		{`a"b\`, `"a\"b\\"`},
	}
	for _, tt := range tests {
		if got := appleQuote(tt.in); got != tt.want {
			t.Errorf("appleQuote(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestDesktopNotifierRunsCommand(t *testing.T) {
	orig := execCommand
	defer func() { execCommand = orig }()
	fake := &fakeCmd{}
	execCommand = fake.cmd

	(&DesktopNotifier{}).Notify(Notification{Title: "t", Body: "b"})

	if len(fake.got) == 0 {
		t.Fatal("expected buildCmd/execCommand to be invoked")
	}
	if fake.got[0] != "notify-send" {
		t.Errorf("expected notify-send on linux, got %v", fake.got)
	}
}

func TestSystemAudioNotifierWithToolInPath(t *testing.T) {
	for _, tool := range []string{"afplay", "paplay", "pw-play", "aplay"} {
		t.Run(tool, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tool)
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)

			orig := execCommand
			defer func() { execCommand = orig }()
			fake := &fakeCmd{}
			execCommand = fake.cmd

			var player *exec.Cmd
			execCommand = func(name string, args ...string) *exec.Cmd {
				player = fake.cmd(name, args...)
				return player
			}

			(&SystemAudioNotifier{}).Notify(Notification{Trigger: TriggerDone})

			if player == nil || player.ProcessState == nil {
				t.Errorf("the player of %q did not run", tool)
			}
			if len(fake.got) != 2 || fake.got[0] != tool {
				t.Errorf("expected exec of %q with wav path, got %v", tool, fake.got)
			}
		})
	}
}

func TestSystemAudioNotifierFallsBackToBell(t *testing.T) {
	t.Setenv("PATH", "/nonexistent")
	orig := execCommand
	defer func() { execCommand = orig }()
	called := false
	execCommand = func(_ string, _ ...string) *exec.Cmd {
		called = true
		return exec.Command("/bin/true") //testenv:allow a harmless no-op stands in for the real notifier
	}

	(&SystemAudioNotifier{}).Notify(Notification{Trigger: TriggerDone})

	if called {
		t.Error("expected no audio command when no tool is available")
	}
}

func TestSystemAudioNotifierSurvivesTempWAVError(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent-xyz")
	(&SystemAudioNotifier{}).Notify(Notification{Trigger: TriggerDone})
}

// TestCompositeBackendTriggerEnabled pins that each trigger follows its own
// toggle alone, and that an unknown trigger is never enabled.
func TestCompositeBackendTriggerEnabled(t *testing.T) {
	for _, tc := range []struct {
		trigger Trigger
		only    Config
	}{
		{TriggerInput, Config{OnInput: true}},
		{TriggerDone, Config{OnDone: true}},
		{TriggerError, Config{OnError: true}},
	} {
		on := &compositeBackend{cfg: tc.only}
		if !on.triggerEnabled(Notification{Trigger: tc.trigger}) {
			t.Errorf("trigger %d with only its toggle on = disabled, want enabled", tc.trigger)
		}
		others := Config{OnInput: !tc.only.OnInput, OnDone: !tc.only.OnDone, OnError: !tc.only.OnError}
		if off := (&compositeBackend{cfg: others}); off.triggerEnabled(Notification{Trigger: tc.trigger}) {
			t.Errorf("trigger %d with only its toggle off = enabled, want disabled", tc.trigger)
		}
	}
	all := &compositeBackend{cfg: Config{OnInput: true, OnDone: true, OnError: true}}
	if all.triggerEnabled(Notification{Trigger: Trigger(99)}) {
		t.Error("unknown trigger should be disabled")
	}
}

// TestDoneGatingByReason pins the reasons-aware done gate: a quiet done
// follows OnDone, and a done carrying pending work follows only the toggle of
// each reason it names — any one of them is enough to let it through.
func TestDoneGatingByReason(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     Config
		reasons []DoneReason
		want    bool
	}{
		{"quiet done follows OnDone", Config{OnDone: true}, nil, true},
		{"quiet done and OnDone off", Config{}, nil, false},
		{"subagents reason follows its toggle", Config{OnDoneSubagentsRunning: true}, []DoneReason{DoneSubagentsRunning}, true},
		{"subagents reason and its toggle off", Config{}, []DoneReason{DoneSubagentsRunning}, false},
		{"commands reason follows its toggle", Config{OnDoneCommandsRunning: true}, []DoneReason{DoneCommandsRunning}, true},
		{"commands reason and its toggle off", Config{}, []DoneReason{DoneCommandsRunning}, false},
		{
			"either toggle admits both reasons",
			Config{OnDoneSubagentsRunning: true},
			[]DoneReason{DoneSubagentsRunning, DoneCommandsRunning},
			true,
		},
		{
			"either toggle admits both reasons (commands side)",
			Config{OnDoneCommandsRunning: true},
			[]DoneReason{DoneSubagentsRunning, DoneCommandsRunning},
			true,
		},
		{
			"both reasons with both toggles off",
			Config{OnDone: true},
			[]DoneReason{DoneSubagentsRunning, DoneCommandsRunning},
			false,
		},
		{
			"unknown reason is dropped even with every toggle on",
			Config{OnDone: true, OnDoneSubagentsRunning: true, OnDoneCommandsRunning: true},
			[]DoneReason{DoneReason(99)},
			false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cb := &compositeBackend{cfg: tc.cfg}
			got := cb.triggerEnabled(Notification{Trigger: TriggerDone, DoneReasons: tc.reasons})
			if got != tc.want {
				t.Errorf("triggerEnabled(done %v) with cfg %+v = %v, want %v", tc.reasons, tc.cfg, got, tc.want)
			}
		})
	}
}

func TestBellWritesBELOnCharDevice(t *testing.T) {
	origStdout := os.Stdout
	defer func() { os.Stdout = origStdout }()
	dev, err := os.OpenFile("/dev/null", os.O_WRONLY, 0) //testenv:allow opens the null device to redirect stdout
	if err != nil {
		t.Skipf("cannot open char device: %v", err)
	}
	defer dev.Close()
	os.Stdout = dev

	(&BellNotifier{}).Notify(Notification{Trigger: TriggerDone})
}

func TestCompositeBackendHonorsTriggerToggles(t *testing.T) {
	cfg := Config{Desktop: true, Audio: AudioSystem, OnInput: true, OnDone: false, OnError: true}
	sink := &recordingBackend{}
	cb := &compositeBackend{cfg: cfg, parts: []Backend{sink}, ui: nil}

	cb.Notify(Notification{Trigger: TriggerDone})
	if len(sink.got) != 0 {
		t.Errorf("OnDone=false: quiet Done notification should be filtered, got %+v", sink.got)
	}
	cb.Notify(Notification{Trigger: TriggerInput})
	cb.Notify(Notification{Trigger: TriggerError})
	if len(sink.got) != 2 {
		t.Errorf("expected 2 notifications (input, error), got %+v", sink.got)
	}
}

func TestLinuxBodyKeepsBackslashesFromBeingExpanded(t *testing.T) {
	original := execCommand
	defer func() { execCommand = original }()
	fake := &fakeCmd{}
	execCommand = fake.cmd

	buildDesktopCommand("linux", `\074t`, `\074a\076`)

	want := []string{"notify-send", "--", `\074t`, `\\074a\\076`}
	if diff := cmp.Diff(want, fake.got); diff != "" {
		t.Errorf("args = %q, want %q (-want +got):\n%s", fake.got, want, diff)
	}
}

// A notifier that hangs must not keep the session from ending.
func TestRunBoundedKillsACommandThatDoesNotReturn(t *testing.T) {
	original := commandTimeout
	defer func() { commandTimeout = original }()
	commandTimeout = 50 * time.Millisecond
	command := exec.Command("/bin/sleep", "30") //testenv:allow a harmless sleeper stands in for a stuck notifier

	started := time.Now()
	runBounded(command)

	if command.ProcessState == nil || command.ProcessState.Success() {
		t.Errorf("process state = %v, want the command waited for and killed", command.ProcessState)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("took %v", elapsed)
	}
}

func TestRunBoundedIgnoresACommandThatCannotStart(t *testing.T) {
	runBounded(exec.Command("/nonexistent/notifier")) //testenv:allow a missing program never runs
}
