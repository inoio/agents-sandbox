package journeys

import (
	"strings"
	"testing"
)

func TestServeOnlyJourneyPublishesProbesAndStops(t *testing.T) {
	if serveOnlyJourney.Name != "serve-only" {
		t.Fatalf("journey name = %q", serveOnlyJourney.Name)
	}
	var ownProject, serves, url, probe, stop bool
	for _, step := range serveOnlyJourney.Steps {
		switch {
		case strings.Contains(step.Name, "project of its own"):
			ownProject = true
		case strings.Contains(step.Name, "--serve-only"):
			serves = true
		case strings.Contains(step.Name, "publishes a serve-only URL"):
			url = true
		case strings.Contains(step.Name, "answers on the host"):
			probe = true
		case strings.Contains(step.Name, "stops serving"):
			stop = true
		}
	}
	if !ownProject || !serves || !url || !probe || !stop {
		t.Fatalf("steps: own project %v, serves %v, url %v, probe %v, stop %v; want all five",
			ownProject, serves, url, probe, stop)
	}
	if len(serveOnlyJourney.Harnesses) != 1 || serveOnlyJourney.Harnesses[0] != opencode2AgentName {
		t.Fatalf("harnesses = %v, want opencode2 only", serveOnlyJourney.Harnesses)
	}
}

func TestServeURLRequiresTheDaemonsAuthHint(t *testing.T) {
	const url = "http://127.0.0.1:4096"
	const hint = `The server requires basic auth: connect as user "opencode" with password "x".`
	message := serveOnlyURLPrefix + url + "\n\n" + hint + "\nPress Ctrl-D to stop serving.\n"
	if got, err := serveOnlyURL(message, hint); err != nil || got != url {
		t.Fatalf("url = %q (%v), want %q", got, err, url)
	}
	if _, err := serveOnlyURL(message, ""); err != nil {
		t.Fatalf("no hint declared: %v", err)
	}
	// The hint is matched through driver.MarkerText, so a message whose spaces
	// are painted by cursor moves still counts.
	if _, err := serveOnlyURL(serveOnlyURLPrefix+url+"\n", hint); err == nil {
		t.Error("a message without the hint: got nil error")
	}
	if _, err := serveOnlyURL(hint+"\n"+url+"\n", hint); err == nil {
		t.Error("a hint without the connect line: got nil error")
	}
}

func TestServeURLExtraction(t *testing.T) {
	const want = "http://127.0.0.1:4096"
	for name, output := range map[string]string{
		"alone":       "Checking project VM ✓\n" + serveOnlyURLPrefix + want + "\n\nPress Ctrl-D to stop serving.\n",
		"with repair": "\x1b[2K" + serveOnlyURLPrefix + want + "\n",
		"https":       serveOnlyURLPrefix + "https://127.0.0.1:4096\n",
	} {
		wantURL := want
		if name == "https" {
			wantURL = "https://127.0.0.1:4096"
		}
		if got, err := serveURLIn(output); err != nil || got != wantURL {
			t.Errorf("%s: url = %q (%v), want %q", name, got, err, wantURL)
		}
	}
	for name, tc := range map[string]struct {
		output   string
		wantText string
	}{
		"no line":  {output: "Checking project VM ✓\n", wantText: "no serve-only connect line"},
		"no url":   {output: serveOnlyURLPrefix + "not-a-url\n", wantText: "holds no URL"},
		"empty":    {output: "", wantText: "no serve-only connect line"},
		"deferred": {output: "The agent server is not reachable from the host: the running VM has no serve binding to keep.\n", wantText: "no serve-only connect line"},
	} {
		got, err := serveURLIn(tc.output)
		if err == nil || !strings.Contains(err.Error(), tc.wantText) {
			t.Errorf("%s: url = %q, error = %v; want an error naming %q", name, got, err, tc.wantText)
		}
	}
}
