package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func spooledNotifications(t *testing.T, spool string) []map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(spool, "*.request"))
	if err != nil {
		t.Fatal(err)
	}
	var result []map[string]string
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		notification := map[string]string{}
		if err := json.Unmarshal(content, &notification); err != nil {
			t.Fatalf("request %q: %v", content, err)
		}
		result = append(result, notification)
	}
	return result
}

func TestNotifySendSpoolsSummaryAndBody(t *testing.T) {
	cases := map[string]struct {
		args        []string
		title, body string
	}{
		"summary only":     {[]string{"Done"}, "Done", ""},
		"summary and body": {[]string{"Claude", "all done"}, "Claude", "all done"},
		"options with separate values": {
			[]string{
				"-u",
				"critical",
				"--app-name",
				"x",
				"-t",
				"5",
				"-i",
				"icon",
				"-c",
				"c",
				"-h",
				"h",
				"-r",
				"1",
				"-A",
				"a",
				"T",
				"B",
			},
			"T",
			"B",
		},
		"attached values and flags": {[]string{"--urgency=low", "-ulow", "--wait", "-p", "-e", "T"}, "T", ""},
		"long options with values": {
			[]string{
				"--urgency", "low", "--expire-time", "1", "--icon", "i", "--category", "c", "--hint", "h",
				"--replace-id", "2", "--action", "a", "T",
			},
			"T", "",
		},
		"icon and descriptor options": {
			[]string{
				"-n", "dialog-information", "--app-icon", "i", "--id-fd", "3", "--selected-action-fd", "4",
				"--activation-token-fd", "5", "Build", "done",
			},
			"Build", "done",
		},
		"end of options": {[]string{"--", "-u", "-t"}, "-u", "-t"},
		"lone dash":      {[]string{"-"}, "-", ""},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			spool := filepath.Join(t.TempDir(), "notify")
			t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)

			code := runProgram("notify-send", testCase.args, nil, io.Discard, io.Discard)

			got := spooledNotifications(t, spool)
			if code != 0 || len(got) != 1 || got[0]["title"] != testCase.title || got[0]["body"] != testCase.body {
				t.Errorf("code %d, requests %v, want title %q body %q", code, got, testCase.title, testCase.body)
			}
		})
	}
}

func TestNotifySendNeedsASummary(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", t.TempDir())
	var stderr strings.Builder

	code := runProgram("notify-send", []string{"-u", "low"}, nil, io.Discard, &stderr)

	if code != 1 || !strings.Contains(stderr.String(), "usage: notify-send") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

func TestNotifySendBoundsTheTextByCharacters(t *testing.T) {
	spool := t.TempDir()
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)

	runProgram(
		"notify-send",
		[]string{strings.Repeat("ä", 500), strings.Repeat("<", 5000)},
		nil,
		io.Discard,
		io.Discard,
	)

	got := spooledNotifications(t, spool)
	if len(got) != 1 || got[0]["title"] != strings.Repeat("ä", 200) || got[0]["body"] != strings.Repeat("<", 1000) {
		t.Fatalf("requests %v", got)
	}
	paths, _ := filepath.Glob(filepath.Join(spool, "*.request"))
	if info, err := os.Stat(paths[0]); err != nil || info.Size() > 8192 {
		t.Errorf("request size %v, %v: the host reads at most 8192 bytes", info, err)
	}
}

func TestNotifySendDropsWhatNoLauncherPickedUp(t *testing.T) {
	spool := t.TempDir()
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)
	old := filepath.Join(spool, "old.request")
	unrelated := filepath.Join(spool, "old.response")
	for _, path := range []string{old, unrelated} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-2 * time.Minute)
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
	}

	fresh := filepath.Join(spool, "fresh.request")
	if err := os.WriteFile(fresh, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	runProgram("notify-send", []string{"new"}, nil, io.Discard, io.Discard)

	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("a pending request was dropped: %v", err)
	}

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("stale request still there: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("another file was removed: %v", err)
	}
}

// A hook must not fail because a notification could not be handed over.
func TestNotifySendSucceedsWithoutASpool(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", filepath.Join(blocker, "notify"))

	if code := runProgram("notify-send", []string{"T"}, nil, io.Discard, io.Discard); code != 0 {
		t.Errorf("code = %d", code)
	}
}

func TestNotifySpoolDefaultsToTheHomeVolume(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", "")
	if got := notifySpoolPath(); got != "/home/dev/.local/state/agents-sandbox/notify" {
		t.Errorf("spool = %q", got)
	}
}

func TestNotifySendAnswersVersionAndHelp(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", t.TempDir())
	for _, argument := range []string{"-v", "--version", "-?", "--help"} {
		var stdout strings.Builder

		code := runProgram("notify-send", []string{argument}, nil, &stdout, io.Discard)

		if code != 0 || !strings.Contains(stdout.String(), "notify-send") {
			t.Errorf("%s: code %d, stdout %q", argument, code, stdout.String())
		}
	}
}
