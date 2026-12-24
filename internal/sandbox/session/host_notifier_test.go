package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func stubHostNotifications(t *testing.T, report opener.Report, watchErr error) *[]string {
	t.Helper()
	stubHostOpener(t, "/host/volumes/home-vol", opener.Report{}, nil)
	var watched []string
	original := watchHostNotifications
	watchHostNotifications = func(
		ctx context.Context, path string, ignore func(string) bool, deliver opener.Handler,
	) (opener.Report, error) {
		if !ignore(`{"event":"input"}`) {
			t.Error("an event of a trigger that is off is not ignored")
		}
		watched = append(watched, path)
		if err := deliver(ctx, "not json"); err == nil {
			t.Error("a request that is no notification was accepted")
		}
		<-ctx.Done()
		return report, watchErr
	}
	t.Cleanup(func() { watchHostNotifications = original })
	return &watched
}

func TestStartHostNotifierWatchesTheHomeVolumeWhileAChannelIsOn(t *testing.T) {
	report := opener.Report{Refusals: []opener.Refusal{{Target: "x", Reason: "y"}}, Omitted: 2}
	watched := stubHostNotifications(t, report, errors.New("boom"))
	ui := &termiotest.Mock{}
	ses := &prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"}

	startHostNotifier(context.Background(), ses, notify.Config{Audio: notify.AudioBell}, ui)()

	if len(*watched) != 1 || (*watched)[0] != "/host/volumes/home-vol" {
		t.Fatalf("watched %v", *watched)
	}
	logged := strings.Join(ui.VerboseCalls, "\n")
	if !strings.Contains(logged, "boom") || !strings.Contains(logged, "dropped 3 requests") || len(ui.InfoCalls) != 0 {
		t.Errorf("verbose %v, info %v", ui.VerboseCalls, ui.InfoCalls)
	}
}

func TestStartHostNotifierStaysOffWithoutChannelOrVolume(t *testing.T) {
	on := notify.Config{Desktop: true}
	vm := &msbtest.MockSandbox{}
	for name, testCase := range map[string]struct {
		cfg    notify.Config
		ses    *prepare.Session
		logged string
	}{
		"no channel":     {notify.DefaultConfig(), &prepare.Session{Sandbox: vm, HomeVolume: "home-vol"}, "active false"},
		"no sandbox":     {on, &prepare.Session{HomeVolume: "home-vol"}, "sandbox nil true"},
		"no home volume": {on, &prepare.Session{Sandbox: vm}, "sandbox nil false"},
	} {
		t.Run(name, func(t *testing.T) {
			watched := stubHostNotifications(t, opener.Report{}, nil)
			ui := &termiotest.Mock{}

			startHostNotifier(context.Background(), testCase.ses, testCase.cfg, ui)()

			if len(*watched) != 0 {
				t.Errorf("watcher started: %v", *watched)
			}
			if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), testCase.logged) {
				t.Errorf("verbose calls = %v, want %q", ui.VerboseCalls, testCase.logged)
			}
		})
	}
}

func TestStartHostNotifierStaysOffWhenTheVolumePathIsUnavailable(t *testing.T) {
	for name, lookup := range map[string]struct {
		path string
		err  error
	}{"lookup fails": {"/host/x", errors.New("no")}, "no path": {"", nil}} {
		t.Run(name, func(t *testing.T) {
			watched := stubHostNotifications(t, opener.Report{}, nil)
			resolveHomeVolumePath = func(context.Context, string) (string, error) { return lookup.path, lookup.err }
			ses := &prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"}

			ui := &termiotest.Mock{}

			startHostNotifier(context.Background(), ses, notify.Config{Desktop: true}, ui)()

			if len(*watched) != 0 {
				t.Errorf("watcher started: %v", *watched)
			}
			if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "home volume path unavailable") {
				t.Errorf("verbose calls = %v", ui.VerboseCalls)
			}
		})
	}
}

// The production watcher serves the notification spool without answering.
func TestWatchHostNotificationsDeliversFromTheNotificationSpool(t *testing.T) {
	homeVolume := t.TempDir()
	directory := filepath.Join(homeVolume, opener.NotificationSpoolRelativePath)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "a.request"), []byte("payload\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var delivered []string

	_, err := watchHostNotifications(
		ctx,
		homeVolume,
		func(string) bool { return false },
		func(_ context.Context, content string) error {
			delivered = append(delivered, content)
			return nil
		},
	)

	left, readErr := os.ReadDir(directory)
	if err != nil || readErr != nil || len(left) != 0 || len(delivered) != 1 || delivered[0] != "payload" {
		t.Errorf("err %v %v, left %v, delivered %q", err, readErr, left, delivered)
	}
}

func TestStartHostNotifierReportsNoDropsAfterAQuietSession(t *testing.T) {
	stubHostNotifications(t, opener.Report{}, nil)
	ui := &termiotest.Mock{}
	ses := &prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"}

	startHostNotifier(context.Background(), ses, notify.Config{Desktop: true}, ui)()

	if logged := strings.Join(ui.VerboseCalls, "\n"); strings.Contains(logged, "dropped") {
		t.Errorf("verbose calls = %q", logged)
	}
}

func TestStartHostNotifierReportsASingleDrop(t *testing.T) {
	stubHostNotifications(t, opener.Report{Refusals: []opener.Refusal{{Target: "x", Reason: "y"}}}, nil)
	ui := &termiotest.Mock{}
	ses := &prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"}

	startHostNotifier(context.Background(), ses, notify.Config{Desktop: true}, ui)()

	if logged := strings.Join(ui.VerboseCalls, "\n"); !strings.Contains(logged, "dropped 1 requests") {
		t.Errorf("verbose calls = %q", logged)
	}
}
