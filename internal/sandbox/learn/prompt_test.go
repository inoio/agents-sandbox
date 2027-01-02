package learn

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	gocmp "github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// stubReadBack swaps the read-back seam so a prompt test drives the exit
// analysis without a real home volume.
func stubReadBack(t *testing.T) {
	t.Helper()
	orig := readBack
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{}, nil
	}
	t.Cleanup(func() { readBack = orig })
}

// choosingUI returns an interactive UI whose Select answers choice.
func choosingUI(choice string) *termiotest.Mock {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		return choice, nil
	}
	return ui
}

func TestExitPromptReviewAppliesPerFinding(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubReadBack(t)

	var acceptAll *bool
	orig := applyFindings
	applyFindings = func(_ []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
		accepted := opts.AcceptAll
		acceptAll = &accepted
		return nil
	}
	t.Cleanup(func() { applyFindings = orig })

	_, _, err := runExitPrompt(context.Background(), Analysis{}, choosingUI(exitReview), options.ModeRun, nil, false)
	if err != nil {
		t.Fatalf("runExitPrompt: %v", err)
	}
	if acceptAll == nil {
		t.Fatal("Review and save did not run the applier")
	}
	if *acceptAll {
		t.Error("Review and save must apply per finding, so AcceptAll must be false")
	}
}

func TestExitPromptSaveAllAppliesWithoutAsking(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubReadBack(t)

	var acceptAll *bool
	orig := applyFindings
	applyFindings = func(_ []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
		accepted := opts.AcceptAll
		acceptAll = &accepted
		return nil
	}
	t.Cleanup(func() { applyFindings = orig })

	_, _, err := runExitPrompt(context.Background(), Analysis{}, choosingUI(exitSaveAll), options.ModeRun, nil, false)
	if err != nil {
		t.Fatalf("runExitPrompt: %v", err)
	}
	if acceptAll == nil {
		t.Fatal("Save all did not run the applier")
	}
	if !*acceptAll {
		t.Error("Save all must apply every finding, so AcceptAll must be true")
	}
}

func TestExitPromptLaterWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	applied := false
	orig := applyFindings
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		applied = true
		return nil
	}
	t.Cleanup(func() { applyFindings = orig })

	if _, _, err := runExitPrompt(
		context.Background(),
		Analysis{},
		choosingUI(exitLater),
		options.ModeRun,
		nil,
		true,
	); err != nil {
		t.Fatalf("runExitPrompt: %v", err)
	}
	if applied {
		t.Error("Later must not run the applier")
	}
}

func TestExitPromptNonInteractivePrintsOneLine(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubReadBack(t)
	ui := &termiotest.Mock{} // non-interactive

	if _, _, err := runExitPrompt(context.Background(), Analysis{}, ui, options.ModeRun, nil, false); err != nil {
		t.Fatalf("runExitPrompt: %v", err)
	}
	if len(ui.AcknowledgeCalls) != 1 {
		t.Fatalf("AcknowledgeCalls = %v, want the one-line notice", ui.AcknowledgeCalls)
	}
	if !strings.Contains(ui.AcknowledgeCalls[0], "run --learn") {
		t.Errorf("notice %q, want it to name `run --learn`", ui.AcknowledgeCalls[0])
	}
}

// TestFinishRecordsTheArtefactPath pins that a saved capture's path reaches the
// session record, so config learn can load it when the analysis did not finish.
// The analysis is forced to fail, which is exactly the window where the record
// (and its path) must survive.
func TestFinishRecordsTheArtefactPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	origRead := readBack
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{}, errors.New("read-back boom")
	}
	t.Cleanup(func() { readBack = origRead })

	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	finishErr := run.Finish(context.Background(), FinishInput{
		Key:   k,
		Slug:  "proj",
		Agent: "opencode",
		Paths: configpaths.Get(),
		Home:  "/home/vol",
		UI:    &termiotest.Mock{},
		Mode:  options.ModeRun,
	})
	if finishErr == nil {
		t.Fatal("Finish = nil error, want the forced analysis failure")
	}

	record, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadLearnSession = ok=%v err=%v, want the surviving record", ok, err)
	}
	if record.ArtefactPath == "" {
		t.Error("ArtefactPath was not recorded; config learn could not load the capture")
	}
}

func runWithRecordedBaseline(t *testing.T, key state.Key, observation channel.Observation) *Run {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	seedHomeVolume(t, key, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	originalStartObservation := startObservation
	startObservation = func(string, network.Policy, time.Time) (channel.Observer, error) {
		return fixedObserver{observation: observation}, nil
	}
	t.Cleanup(func() { startObservation = originalStartObservation })

	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := run.CaptureBaseline(context.Background(), key, key.Agent); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	return run
}

func TestPreserveForReplaySavesObservationAndKeepsSessionRecord(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "opencode"}
	wantObservation := channel.Observation{
		ProxyLog:      "/state/learn/proxy-logs/1-session.log",
		ProxyWarnings: 1,
	}
	run := runWithRecordedBaseline(t, k, wantObservation)

	ui := &termiotest.Mock{}
	if err := run.PreserveForReplay(ui); err != nil {
		t.Fatalf("PreserveForReplay: %v", err)
	}
	require.NotContains(t, ui.WarnCalls, sessionDiscarded, "a kept capture is not reported as discarded")

	record, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadLearnSession = ok=%v err=%v, want the replay record", ok, err)
	}
	if record.ArtefactPath == "" {
		t.Fatal("ArtefactPath is empty, so config learn cannot replay the observation")
	}
	gotObservation, err := channel.Load(record.ArtefactPath)
	if err != nil {
		t.Fatalf("Load preserved observation: %v", err)
	}
	if gotObservation.ProxyLog != wantObservation.ProxyLog ||
		gotObservation.ProxyWarnings != wantObservation.ProxyWarnings {
		t.Errorf(
			"preserved observation = %+v, want proxy log %q and one warning",
			gotObservation,
			wantObservation.ProxyLog,
		)
	}
	if !warnContains(ui, wantObservation.ProxyLog) {
		t.Errorf("WarnCalls = %v, want the proxy log path", ui.WarnCalls)
	}
}

func TestPreserveForReplayDoesNotResurrectARetiredReview(t *testing.T) {
	for _, replacement := range []string{"committed", "pending", "review replaced"} {
		t.Run(replacement, func(t *testing.T) {
			key := state.Key{Slug: "proj", Agent: "opencode"}
			run := runWithRecordedBaseline(t, key, channel.Observation{})
			t.Cleanup(run.Close)
			originalSave := saveArtefact
			t.Cleanup(func() { saveArtefact = originalSave })
			var path string
			var expected state.HomeState
			saveArtefact = func(slug string, startedUnix int64, observation channel.Observation) (string, error) {
				require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
					switch replacement {
					case "committed":
						cur.HomeVolume, cur.Learn = "vol-2", nil
					case "pending":
						cur.RecoveredHomeVolume = "vol-2"
					case "review replaced":
						cur.Learn.StartedAt = cur.Learn.StartedAt.Add(time.Second)
					}
					expected = *cur
					return true, nil
				}))
				var err error
				path, err = originalSave(slug, startedUnix, observation)
				return path, err
			}

			ui := &termiotest.Mock{}
			require.NoError(t, run.PreserveForReplay(ui))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "discarded")
			saved, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, &expected, saved)
			require.NotEmpty(t, path)
			require.NoFileExists(t, path)
		})
	}
}

func TestPreserveForReplayKeepsTheReviewWhenItsHomeStateIsLost(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	require.NoError(t, state.RemoveHomeStateIf(key, func(*state.HomeState) bool { return true }))

	require.NoError(t, run.PreserveForReplay(nil))
	saved, err := state.ReadState(key)
	require.NoError(t, err)
	require.Empty(t, saved.HomeVolume, "home resolution is left to the next run")
	require.NotNil(t, saved.Learn)
	require.Equal(t, "vol-1", saved.Learn.HomeVolume)
	require.FileExists(t, saved.Learn.ArtefactPath)
}

func TestPreserveForReplayKeepsTheReviewWhenItsHomeWasRecoveredBeforeTeardown(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	require.NoError(t, state.RemoveHomeStateIf(key, func(*state.HomeState) bool { return true }))
	seedHomeVolume(t, key, "vol-1")

	require.NoError(t, run.PreserveForReplay(nil))
	saved, err := state.ReadState(key)
	require.NoError(t, err)
	require.Equal(t, "vol-1", saved.HomeVolume)
	require.NotNil(t, saved.Learn)
	require.Equal(t, saved.HomeVolume, saved.Learn.HomeVolume)
	require.FileExists(t, saved.Learn.ArtefactPath)
}

func TestFinishDoesNotReviewAMatchingPendingHome(t *testing.T) {
	for _, existingReview := range []bool{false, true} {
		name := "no review"
		if existingReview {
			name = "recorded review"
		}
		t.Run(name, func(t *testing.T) {
			key := state.Key{Slug: "proj", Agent: "opencode"}
			run := runWithRecordedBaseline(t, key, channel.Observation{})
			t.Cleanup(run.Close)
			require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
				cur.RecoveredHomeVolume = cur.HomeVolume
				cur.HomeVolume = ""
				if !existingReview {
					cur.Learn = nil
				}
				return true, nil
			}))

			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("a pending adoption marker does not resolve the review's home")
				return exitSaveAll, nil
			}
			require.NoError(t, run.Finish(context.Background(), FinishInput{
				Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(),
				Home: "/home/vol", UI: ui, Mode: options.ModeRun,
			}))
			require.Len(t, ui.WarnCalls, 1)
			said := "discarded"
			if existingReview {
				said = "not reviewing"
			}
			require.Contains(t, ui.WarnCalls[0], said)
			saved, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, "vol-1", saved.RecoveredHomeVolume)
			require.Empty(t, saved.HomeVolume)
			if existingReview {
				require.NotNil(t, saved.Learn)
				require.FileExists(t, saved.Learn.ArtefactPath)
			} else {
				require.Nil(t, saved.Learn)
			}
		})
	}
}

func TestPreserveForReplaySkipsPassiveAndAlreadySavedCaptures(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	saved := false
	originalSave := saveArtefact
	saveArtefact = func(string, int64, channel.Observation) (string, error) {
		saved = true
		return "/state/capture.json", nil
	}
	t.Cleanup(func() { saveArtefact = originalSave })

	if err := Passive(network.Policy{}).PreserveForReplay(nil); err != nil {
		t.Fatalf("PreserveForReplay on a passive run: %v", err)
	}
	alreadySaved := &Run{
		observer:        fixedObserver{},
		sessionRecorded: true,
		record:          state.LearnSession{ArtefactPath: "/state/capture.json"},
	}
	if err := alreadySaved.PreserveForReplay(nil); err != nil {
		t.Fatalf("PreserveForReplay on an already saved run: %v", err)
	}
	if saved {
		t.Error("PreserveForReplay rewrote an unavailable or already saved capture")
	}
}

func TestPreserveForReplayPropagatesSaveFailure(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	originalSave := saveArtefact
	saveArtefact = func(string, int64, channel.Observation) (string, error) {
		return "", errors.New("save boom")
	}
	t.Cleanup(func() { saveArtefact = originalSave })

	err := run.PreserveForReplay(&termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "save the learn capture for replay") {
		t.Fatalf("PreserveForReplay error = %v, want the wrapped save failure", err)
	}
}

func TestPreserveForReplayPropagatesRecordFailure(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	corruptCaptureState(t, key)

	err := run.PreserveForReplay(&termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "record the learn capture path for replay") {
		t.Fatalf("PreserveForReplay error = %v, want the wrapped record failure", err)
	}
}

func corruptCaptureState(t *testing.T, key state.Key) {
	t.Helper()
	stateDir := filepath.Join(configpaths.Get().UserStateDir(), key.Slug, key.Agent)
	testutil.WriteFile(t, stateDir, "state.yaml", "[")
}

// TestExitChoicesOrderAndExplanations pins the four exit choices, that each is
// explained, and that Later names the command that reviews the session.
func TestExitChoicesOrderAndExplanations(t *testing.T) {
	choices := exitChoices("opencode2", true)
	var keys, labels []string
	for _, choice := range choices {
		keys = append(keys, choice.Key)
		labels = append(labels, choice.Label)
		require.NotEmpty(t, choice.Description, choice.Label)
	}
	require.Equal(t, []string{exitReview, exitSaveAll, exitLater, exitDiscard}, keys)
	require.Equal(t, []string{"Review and save", "Save all", "Later", "Discard"}, labels)
	require.Contains(t, choices[2].Description, "agents-sandbox config learn --agent opencode2")
}

func TestExitChoicesOmitLaterWithoutRecordedSession(t *testing.T) {
	choices := exitChoices("opencode2", false)
	var keys []string
	for _, choice := range choices {
		keys = append(keys, choice.Key)
	}

	require.Equal(t, []string{exitReview, exitSaveAll, exitDiscard}, keys)
}

func TestChosenExitDefaultsToReview(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var defaultKey string
	ui.SelectFn = func(_ string, _ []termio.Choice, fallback string) (string, error) {
		defaultKey = fallback
		return fallback, nil
	}

	_, err := chosenExit(ui, "opencode", false)

	require.NoError(t, err)
	require.Equal(t, exitReview, defaultKey)
}

func TestChosenExitTakesEndOfInputAsLater(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", io.EOF }

	choice, err := chosenExit(ui, "opencode", true)

	require.NoError(t, err)
	require.Equal(t, exitLater, choice)
}

func TestChosenExitUsesReviewForEndOfInputWithoutRecordedSession(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", io.EOF }

	choice, err := chosenExit(ui, "opencode", false)

	require.NoError(t, err)
	require.Equal(t, exitReview, choice)
}

// A nil or non-interactive UI asks nothing: the applier then prints its notice
// and accepts nothing.
func TestChosenExitWithoutATerminalIsAReview(t *testing.T) {
	choice, err := chosenExit(nil, "opencode", false)

	require.NoError(t, err)
	require.Equal(t, exitReview, choice)
}

// TestRunExitPromptSelectError pins that a prompt failure is wrapped and does not
// fall through to the analysis.
func TestRunExitPromptSelectError(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	failure := errors.New("select boom")
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "", failure
	}

	_, _, err := runExitPrompt(context.Background(), Analysis{}, ui, options.ModeRun, nil, false)
	if err == nil || !strings.Contains(err.Error(), "ask how to save the learned config") {
		t.Fatalf("runExitPrompt error = %v, want the wrapped prompt failure", err)
	}
	require.ErrorIs(t, err, failure)
}

// TestRunExitPromptCancelledContext pins that a cancelled context after the
// choice aborts before the analysis runs.
func TestRunExitPromptCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := runExitPrompt(ctx, Analysis{}, choosingUI(exitReview), options.ModeRun, nil, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runExitPrompt error = %v, want context.Canceled", err)
	}
}

// TestExitPromptInteractiveLaterSummarizesObservation pins that an interactive
// Later writes nothing but still summarizes the observation, with no results.
func TestExitPromptInteractiveLaterSummarizesObservation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	applied := false
	orig := applyFindings
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		applied = true
		return nil
	}
	t.Cleanup(func() { applyFindings = orig })

	summary, _, err := runExitPrompt(
		context.Background(),
		Analysis{Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example.com", Success: true},
		}}},
		choosingUI(exitLater),
		options.ModeRun,
		nil,
		true,
	)
	if err != nil {
		t.Fatalf("runExitPrompt: %v", err)
	}
	if applied {
		t.Error("Later must not run the applier")
	}
	if summary.ServicesReached != 1 {
		t.Errorf("ServicesReached = %d, want 1 from the observation", summary.ServicesReached)
	}
	if summary.Results != nil {
		t.Errorf("Results = %+v, want nil for Later", summary.Results)
	}
}

// TestPrintSummaryReportsDeniedDestinations pins the summary line, the line
// naming where the settings live, and the separate denied note.
func TestPrintSummaryReportsDeniedDestinations(t *testing.T) {
	settingsDir := t.TempDir()
	ui := &termiotest.Mock{}
	printSummary(ui, Summary{
		ServicesReached: 2,
		KeysUsed:        1,
		Denied:          []string{"blocked.example", "denied.example"},
	}, settingsDir)

	if len(ui.InfoCalls) != 3 {
		t.Fatalf("InfoCalls = %v, want the summary, the settings line, and the denied note", ui.InfoCalls)
	}
	if !strings.Contains(ui.InfoCalls[0], "2 services reached, 1 key used") {
		t.Errorf("summary line = %q, want the counts", ui.InfoCalls[0])
	}
	if ui.InfoCalls[1] != "Settings are stored in "+settingsDir {
		t.Errorf("settings line = %q, want the per-slug config dir", ui.InfoCalls[1])
	}
	if !strings.Contains(ui.InfoCalls[2], "Denied destinations") ||
		!strings.Contains(ui.InfoCalls[2], "blocked.example, denied.example") {
		t.Errorf("denied note = %q, want the comma-joined denied hosts", ui.InfoCalls[2])
	}
}

// TestPrintSummaryUsesSingularCountsForOne pins the summary's nouns: a count
// of one names the singular noun.
func TestPrintSummaryUsesSingularCountsForOne(t *testing.T) {
	ui := &termiotest.Mock{}
	printSummary(ui, Summary{ServicesReached: 1, KeysUsed: 1}, t.TempDir())

	if !strings.Contains(ui.InfoCalls[0], "1 service reached, 1 key used") {
		t.Errorf("summary line = %q, want the singular counts", ui.InfoCalls[0])
	}
}

// TestPrintProxyDiagnosticsReportsFailuresAndLogState pins the warning shown
// before analysis, including ambiguous attribution and incomplete-log status.
func TestPrintProxyDiagnosticsReportsFailuresAndLogState(t *testing.T) {
	ui := &termiotest.Mock{}
	PrintProxyDiagnostics(ui, channel.Observation{
		Destinations: []channel.Destination{
			{Host: "pinned.example", Protocol: channel.ConnectProtocol, Success: true, Count: 1, Failed: 1},
			{Host: "healthy.example", Protocol: channel.ConnectProtocol, Success: true, Count: 1},
			{Host: "", Protocol: channel.ConnectProtocol, Success: true, Count: 1, Failed: 1},
		},
		ProxyLog:               "/state/learn/proxy-logs/1-unique.log",
		ProxyWarnings:          3,
		UnattributedHandshakes: 1,
		ProxyLogTruncated:      true,
		ProxyLogWriteFailed:    true,
	})

	warnings := strings.Join(ui.WarnCalls, "\n")
	if strings.Contains(warnings, "healthy.example") || strings.Contains(warnings, "TLS interception failed for ,") {
		t.Errorf("WarnCalls = %v, want only named all-failed destinations", ui.WarnCalls)
	}
	for _, want := range []string{
		"pinned.example", "successful use was not verified", "Possible causes",
		"1 TLS handshake failure(s)", "could not be tied to a destination", "3",
		"/state/learn/proxy-logs/1-unique.log",
		"truncated", "incomplete",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("WarnCalls = %v, want %q", ui.WarnCalls, want)
		}
	}

	openFailed := &termiotest.Mock{}
	PrintProxyDiagnostics(openFailed, channel.Observation{ProxyWarnings: 1, ProxyLogWriteFailed: true})
	if len(openFailed.WarnCalls) != 1 || !strings.Contains(openFailed.WarnCalls[0], "could not be created") {
		t.Errorf("WarnCalls = %v, want the open failure", openFailed.WarnCalls)
	}

	clean := &termiotest.Mock{}
	PrintProxyDiagnostics(clean, channel.Observation{})
	if len(clean.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want nothing for a clean session", clean.WarnCalls)
	}
	PrintProxyDiagnostics(nil, channel.Observation{ProxyWarnings: 1})

	for _, tc := range []struct {
		name        string
		observation channel.Observation
		want        string
	}{
		{
			name: "write failure",
			observation: channel.Observation{
				ProxyLog: "/state/learn/proxy-logs/2-session.log", ProxyWarnings: 1, ProxyLogWriteFailed: true,
			},
			want: "log may be incomplete",
		},
		{
			name: "truncation",
			observation: channel.Observation{
				ProxyLog: "/state/learn/proxy-logs/3-session.log", ProxyWarnings: 1, ProxyLogTruncated: true,
			},
			want: "log was truncated",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			PrintProxyDiagnostics(ui, tc.observation)
			if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], tc.want) {
				t.Errorf("WarnCalls = %v, want %q", ui.WarnCalls, tc.want)
			}
		})
	}
}

// TestFinishPropagatesSaveFailure pins that a failed capture save aborts the
// after-run rather than analysing an unsaved session, while the proxy
// diagnostic is printed before the save can fail.
type fixedObserver struct{ observation channel.Observation }

func (fixedObserver) Overlay() network.Policy { return network.Policy{} }

func (fixedObserver) SetCredentials([]channel.CredentialIdentity)     {}
func (fixedObserver) SetHomeKeys(func() []channel.CredentialIdentity) {}

func (o fixedObserver) Stop() channel.Observation { return o.observation }

func TestFinishPropagatesSaveFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	orig := saveArtefact
	saveArtefact = func(string, int64, channel.Observation) (string, error) {
		return "", errors.New("save boom")
	}
	t.Cleanup(func() { saveArtefact = orig })

	ui := &termiotest.Mock{}
	run := &Run{observer: fixedObserver{observation: channel.Observation{
		ProxyLog:      "/state/learn/proxy-logs/1-session.log",
		ProxyWarnings: 2,
	}}}

	finishErr := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), UI: ui,
	})
	if finishErr == nil || !strings.Contains(finishErr.Error(), "save the learn capture") {
		t.Fatalf("Finish error = %v, want the wrapped save failure", finishErr)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "/state/learn/proxy-logs/1-session.log") {
		t.Errorf("WarnCalls = %v, want the proxy log path despite the capture save failure", ui.WarnCalls)
	}
}

// TestFinishPropagatesRecordFailure pins that a failure to record the capture
// path aborts the after-run, so config learn is not left with a record it cannot
// trust.
func TestFinishPropagatesRecordFailure(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, k, channel.Observation{})
	t.Cleanup(run.Close)
	corruptCaptureState(t, k)

	finishErr := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), UI: &termiotest.Mock{},
	})
	if finishErr == nil || !strings.Contains(finishErr.Error(), "record the learn capture path") {
		t.Fatalf("Finish error = %v, want the wrapped record failure", finishErr)
	}
}

// stubFinishAnalysis swaps the read-back and applier seams so a successful
// Finish's analysis is inert.
func stubFinishAnalysis(t *testing.T) {
	t.Helper()
	stubReadBack(t)
	orig := applyFindings
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult { return nil }
	t.Cleanup(func() { applyFindings = orig })
}

// TestFinishScopesASecretByTheSessionsAttribution pins that the values handed to
// SetCredentials reach the analysis, which trusts an attribution only with them.
func TestFinishScopesASecretByTheSessionsAttribution(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubFinishAnalysis(t)
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, EnvVar: "TOKEN", Hosts: []string{"configured.example"}, Value: "real",
		}}}, nil
	}
	var applied []analyser.Finding
	applyFindings = func(findings []analyser.Finding, _ learnapply.ApplyOptions) []learnapply.ApplyResult {
		applied = findings
		return nil
	}

	run := &Run{observer: fixedObserver{observation: channel.Observation{Attribution: []channel.Attribution{
		{Host: "observed.example", Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true},
	}}}}
	run.SetCredentials([]msb.SecretEntry{{EnvVar: "TOKEN", Value: "real", Allow: []string{"observed.example"}}})
	if err := run.Finish(context.Background(), FinishInput{
		Key: state.Key{Slug: "proj", Agent: "opencode"}, Slug: "proj", Agent: "opencode",
		Paths: configpaths.Get(), UI: choosingUI(exitSaveAll),
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	if len(applied) != 1 || gocmp.Diff([]string{"observed.example"}, applied[0].Writes[0].Secret().Hosts) != "" {
		t.Fatalf(
			"findings = %+v, want TOKEN scoped to observed.example (-want +got):\n%s",
			applied,
			gocmp.Diff([]string{"observed.example"}, applied[0].Writes[0].Secret().Hosts),
		)
	}
}

// TestFinishScopesAHomeKeyByTheValueTheChannelResolved pins that the home key
// values the channel's lookup returned reach the analysis, which scopes a home
// key only with them.
func TestFinishScopesAHomeKeyByTheValueTheChannelResolved(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubFinishAnalysis(t)
	homeKey := readback.ExposedKey{
		Source: ".pi/agent/auth.json", Provider: "openrouter", EnvVar: "OPENROUTER_API_KEY", Value: "home-key",
	}
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{Exposed: []readback.ExposedKey{homeKey}}, nil
	}
	var applied []analyser.Finding
	applyFindings = func(findings []analyser.Finding, _ learnapply.ApplyOptions) []learnapply.ApplyResult {
		applied = findings
		return nil
	}
	observer := &credentialObserver{}
	run := &Run{observer: observer}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".pi", "agent", "auth.json"),
		[]byte(`{"openrouter":{"type":"api_key","key":"home-key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run.watchHomeKeys(home, "pi")
	observer.homeKeys()
	run.observer = fixedObserver{observation: channel.Observation{Attribution: []channel.Attribution{
		{
			Host:        "openrouter.ai",
			Credential:  "OPENROUTER_API_KEY",
			HeaderNames: []string{"authorization"},
			SawReal:     true,
		},
	}}}

	if err := run.Finish(context.Background(), FinishInput{
		Key: state.Key{Slug: "proj", Agent: "pi"}, Slug: "proj", Agent: "pi",
		Paths: configpaths.Get(), UI: choosingUI(exitSaveAll),
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	for _, finding := range applied {
		for _, write := range finding.Writes {
			if write.Secret() != nil && slices.Equal(write.Secret().Hosts, []string{"openrouter.ai"}) {
				return
			}
		}
	}
	t.Fatalf("findings = %+v, want OPENROUTER_API_KEY scoped to openrouter.ai", applied)
}

// TestFinishSuccessSavesDeletesAndPrints pins a successful active after-run: the
// saved capture is deleted, the session record is cleared, and the summary is
// printed.
func TestFinishSuccessSavesDeletesAndPrints(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	stubFinishAnalysis(t)
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		//exhaustruct:ignore // only the outcome matters
		return []learnapply.ApplyResult{{Outcome: learnapply.OutcomeApplied}, {Outcome: learnapply.OutcomeSkipped}}
	}

	savedPath := ""
	origSave := saveArtefact
	saveArtefact = func(slug string, unix int64, obs channel.Observation) (string, error) {
		path, err := channel.Save(slug, unix, obs)
		savedPath = path
		return path, err
	}
	t.Cleanup(func() { saveArtefact = origSave })

	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	ui := &termiotest.Mock{}

	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	record, ok, err := ReadSession(k)
	if err != nil {
		t.Fatalf("ReadLearnSession: %v", err)
	}
	if ok {
		t.Errorf("session record = %+v, want it cleared", record)
	}
	if savedPath == "" {
		t.Fatal("the capture was not saved")
	}
	if _, err := os.Stat(savedPath); !os.IsNotExist(err) {
		t.Errorf("capture still present after a successful Finish (err = %v)", err)
	}
	if len(ui.InfoCalls) == 0 || !strings.Contains(ui.InfoCalls[0], "learned:") {
		t.Errorf("InfoCalls = %v, want the printed summary", ui.InfoCalls)
	}
}

// TestFinishKeepsTheSessionWhenAFindingFailed pins that a finding whose write
// failed leaves the record and its capture for config learn to retry, as the
// replay does.
func TestFinishKeepsTheSessionWhenAFindingFailed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	stubFinishAnalysis(t)
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		//exhaustruct:ignore // only the failed outcome matters
		return []learnapply.ApplyResult{{Outcome: learnapply.OutcomeFailed, Err: "lock failed"}}
	}
	savedPath := ""
	origSave := saveArtefact
	saveArtefact = func(slug string, unix int64, obs channel.Observation) (string, error) {
		path, err := channel.Save(slug, unix, obs)
		savedPath = path
		return path, err
	}
	t.Cleanup(func() { saveArtefact = origSave })
	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	ui := &termiotest.Mock{}

	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	if _, ok, err := ReadSession(k); err != nil || !ok {
		t.Errorf("ReadSession: ok=%v err=%v, want the session kept", ok, err)
	}
	if _, err := os.Stat(savedPath); err != nil {
		t.Errorf("the capture was deleted: %v", err)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
		return strings.Contains(warning, "config learn` can retry")
	}) {
		t.Errorf("warnings = %v, want the retry named", ui.WarnCalls)
	}
	if len(ui.InfoCalls) == 0 || !strings.Contains(ui.InfoCalls[0], "learned:") {
		t.Errorf("InfoCalls = %v, want the summary printed", ui.InfoCalls)
	}
}

// TestFinishKeepsTheSessionWhenAnUntrustedSecretHostIsNotConfirmed pins that a
// review storing nothing because the untrusted host question was answered No,
// ended, could not be asked, or ran in preview keeps the session record and its
// capture, so config learn can review it later.
func TestFinishKeepsTheSessionWhenAnUntrustedSecretHostIsNotConfirmed(t *testing.T) {
	for name, test := range map[string]struct {
		mode        options.Mode
		interactive bool
		confirmErr  error
	}{
		"No":              {mode: options.ModeRun, interactive: true},
		"end of input":    {mode: options.ModeRun, interactive: true, confirmErr: io.EOF},
		"non-interactive": {mode: options.ModeRun, interactive: false},
		"preview":         {mode: options.ModePreview, interactive: true},
	} {
		t.Run(name, func(t *testing.T) {
			key := state.Key{Slug: "proj", Agent: "opencode"}
			run := runWithRecordedBaseline(t, key, channel.Observation{})
			t.Cleanup(run.Close)
			stubReadBack(t)
			originalApply := applyFindings
			t.Cleanup(func() { applyFindings = originalApply })
			applyFindings = func(_ []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
				finding := analyser.Finding{
					Evidence: analyser.Evidence{Summary: "the session used OPENAI_API_KEY"},
					Writes: []analyser.Write{{
						Scope: analyser.ScopePerSlugUser,
						Action: &analyser.SecretWrite{
							Value: "sk-learned", EnvVar: "OPENAI_API_KEY",
							Hosts: []string{"gateway.example"}, UntrustedHosts: []string{"gateway.example"},
						},
					}},
				}
				return learnapply.Apply([]analyser.Finding{finding}, opts)
			}
			ui := choosingUI(exitReview)
			ui.IsInteractiveResult = test.interactive
			ui.ConfirmErr = test.confirmErr
			if test.confirmErr == nil {
				ui.ConfirmFn = func(string) bool { return false }
			}

			require.NoError(t, run.Finish(context.Background(), FinishInput{
				Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), Home: "/home/vol",
				UI: ui, Mode: test.mode,
			}))

			requireKeptSession(t, key, ui)
			warnings := strings.Join(ui.WarnCalls, "\n")
			require.Contains(t, warnings, "OPENAI_API_KEY")
			require.Contains(t, warnings, "gateway.example")
			require.Contains(t, warnings, "env.secret.yaml")
		})
	}
}

// TestFinishKeepsNoCaptureNoRecordPointsTo pins that a failed finding keeps
// the capture only for a session record config learn can replay it from.
func TestFinishKeepsNoCaptureNoRecordPointsTo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	stubFinishAnalysis(t)
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		//exhaustruct:ignore // only the failed outcome matters
		return []learnapply.ApplyResult{{Outcome: learnapply.OutcomeFailed, Err: "lock failed"}}
	}
	savedPath := ""
	origSave := saveArtefact
	saveArtefact = func(slug string, unix int64, obs channel.Observation) (string, error) {
		path, err := channel.Save(slug, unix, obs)
		savedPath = path
		return path, err
	}
	t.Cleanup(func() { saveArtefact = origSave })
	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	ui := &termiotest.Mock{}

	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	if _, err := os.Stat(savedPath); !os.IsNotExist(err) {
		t.Errorf("an unreferenced capture was kept (err = %v)", err)
	}
	if slices.ContainsFunc(ui.WarnCalls, func(warning string) bool { return strings.Contains(warning, "retry") }) {
		t.Errorf("warnings = %v, want no retry offered", ui.WarnCalls)
	}
}

// A passive run has no capture to save, yet a failed write must stay retryable.
func TestFinishKeepsAPassiveSessionWhenAFindingFailed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	stubFinishAnalysis(t)
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		//exhaustruct:ignore // only the failed outcome matters
		return []learnapply.ApplyResult{{Outcome: learnapply.OutcomeFailed, Err: "lock failed"}}
	}
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	ui := &termiotest.Mock{}

	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	record, ok, err := ReadSession(k)
	require.NoError(t, err)
	require.True(t, ok, "the session record")
	require.FileExists(t, record.ArtefactPath)
	require.True(t, warnContains(ui, "config learn` can retry"), "warnings = %q", ui.WarnCalls)
}

// TestFinishReportsTheSavedCaptureBeforeThePrompt pins when BeforePrompt runs:
// the capture can be replayed by then, and the question has not been asked.
func TestFinishReportsTheSavedCaptureBeforeThePrompt(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, k, channel.Observation{})
	t.Cleanup(run.Close)
	require.NoError(t, state.RemoveHomeStateIf(k, func(*state.HomeState) bool { return true }))
	seedHomeVolume(t, k, "vol-1")
	var events []string
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		events = append(events, "prompt")
		return exitLater, nil
	}

	err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
		BeforePrompt: func() {
			events = append(events, "before")
			record, ok, readErr := ReadSession(k)
			if readErr != nil || !ok || record.ArtefactPath == "" {
				t.Errorf("session record = %+v, %v, %v; want the saved capture", record, ok, readErr)
			}
		},
	})
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if diff := gocmp.Diff([]string{"before", "prompt"}, events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", events, []string{"before", "prompt"}, diff)
	}
}

// TestFinishDiscardDoesNotReportSuccessWhenDeletingTheCaptureFails pins that
// clearing the record does not claim a capture was discarded when deletion fails.
func TestFinishDiscardDoesNotReportSuccessWhenDeletingTheCaptureFails(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, k, channel.Observation{})
	t.Cleanup(run.Close)

	captureDir := filepath.Join(t.TempDir(), "capture.json")
	if err := os.MkdirAll(captureDir, 0o700); err != nil {
		t.Fatalf("mkdir capture: %v", err)
	}
	testutil.WritePath(t, filepath.Join(captureDir, "keep"), "x")

	orig := saveArtefact
	saveArtefact = func(string, int64, channel.Observation) (string, error) { return captureDir, nil }
	t.Cleanup(func() { saveArtefact = orig })

	ui := choosingUI(exitDiscard)

	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: k.Slug, Agent: k.Agent, Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if !warnContains(ui, "deleting the capture failed") {
		t.Errorf("WarnCalls = %v, want the delete-failure warning", ui.WarnCalls)
	}
	_, ok, err := ReadSession(k)
	require.NoError(t, err)
	require.False(t, ok, "the session record should be cleared")
	require.FileExists(t, filepath.Join(captureDir, "keep"))
	require.NotContains(t, strings.Join(ui.InfoCalls, "\n"), "Discarded this learning session.")
}

// TestFinishWarnsWhenClearingTheSessionFails pins that a failed clear is a
// warning, not a failed after-run.
func TestFinishWarnsWhenClearingTheSessionFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	stubFinishAnalysis(t)
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	run := Passive(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), k, k.Agent)
	require.NoError(t, err)
	t.Cleanup(state.OverrideStateWriteForTest(func(string, []byte) error { return errors.New("write failed") }))
	ui := &termiotest.Mock{}

	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if !warnContains(ui, "clearing the session record failed") {
		t.Errorf("WarnCalls = %v, want the clear-failure warning", ui.WarnCalls)
	}
}

// A Discard that leaves the record behind has discarded nothing: the capture it
// names stays and no success is reported.
func TestFinishDiscardKeepsTheCaptureWhenClearingTheSessionFails(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Cleanup(state.OverrideStateWriteForTest(func(string, []byte) error { return errors.New("write failed") }))
		return exitDiscard, nil
	}

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}))

	record, ok, err := ReadSession(key)
	require.NoError(t, err)
	require.True(t, ok, "the session record")
	require.FileExists(t, record.ArtefactPath)
	require.True(t, warnContains(ui, "clearing the session record failed"), "warnings = %q", ui.WarnCalls)
	require.NotContains(t, strings.Join(ui.InfoCalls, "\n"), "Discarded")
}

// warnContains reports whether any warning contains want.
func warnContains(ui *termiotest.Mock, want string) bool {
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, want) {
			return true
		}
	}
	return false
}

// TestChosenExitDiscardsTypeAheadBeforeAsking pins that input typed for the
// agent's session and not consumed (a second Ctrl-D that quit it) cannot
// answer the exit prompt: the prompt drops it before asking.
func TestChosenExitDiscardsTypeAheadBeforeAsking(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	discardedBeforeAsking := false
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		discardedBeforeAsking = ui.DiscardTypeAheadCalls == 1
		return exitSaveAll, nil
	}

	choice, err := chosenExit(ui, "opencode", false)

	if err != nil || choice != exitSaveAll {
		t.Fatalf("chosenExit = %q, %v; want Save all", choice, err)
	}
	if !discardedBeforeAsking {
		t.Error("the exit prompt asked before dropping the type-ahead")
	}
}

// TestPrintSummaryWarnsWithAReportedFinding pins that a report-only finding,
// which the applier never asks about, shows its evidence and guidance as a
// warning after the summary line, while an applied finding stays quiet.
func TestPrintSummaryWarnsWithAReportedFinding(t *testing.T) {
	ui := &termiotest.Mock{}
	//exhaustruct:ignore // only the outcome and the rendered text matter
	reported := learnapply.ApplyResult{
		Outcome: learnapply.OutcomeNotApplicable,
		Finding: analyser.Finding{
			Evidence: analyser.Evidence{Summary: "An API key is stored in plain text."},
			Writes:   []analyser.Write{{Text: "Declare it as an env secret."}, {Text: ""}},
		},
	}
	//exhaustruct:ignore // only the outcome matters
	applied := learnapply.ApplyResult{
		Outcome: learnapply.OutcomeApplied,
		Finding: analyser.Finding{Evidence: analyser.Evidence{Summary: "applied"}},
	}

	printSummary(ui, Summary{Results: []learnapply.ApplyResult{applied, reported}}, t.TempDir())

	if len(ui.InfoCalls) != 2 {
		t.Fatalf("InfoCalls = %v, want the summary and the settings line", ui.InfoCalls)
	}
	want := []string{"An API key is stored in plain text. Declare it as an env secret."}
	if strings.Join(ui.WarnCalls, "|") != strings.Join(want, "|") {
		t.Errorf("WarnCalls = %q, want %q", ui.WarnCalls, want)
	}
}

func TestPrintSummaryWarnsWithTheUndeterminedSources(t *testing.T) {
	ui := &termiotest.Mock{}
	//exhaustruct:ignore // only the undetermined sources matter
	printSummary(
		ui,
		Summary{Undetermined: []string{".kimi-code/credentials/*.json", "opencode2:opencode2-sqlite"}},
		"/settings/dir",
	)

	want := "Learn mode could not fully read ~/.kimi-code/credentials/*.json, ~/.local/share/opencode/opencode.db in " +
		"the sandbox home (an unreadable store, or a directory too large to list), so it may have missed what the " +
		"session changed there."
	if !slices.Contains(ui.WarnCalls, want) {
		t.Errorf("WarnCalls = %q, want %q", ui.WarnCalls, want)
	}
}

func TestPrintSummaryIsSilentWithoutUndeterminedSources(t *testing.T) {
	ui := &termiotest.Mock{}
	//exhaustruct:ignore // an empty summary
	printSummary(ui, Summary{}, "/settings/dir")
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %q, want none", ui.WarnCalls)
	}
}

// TestFinishNamesTheUndeterminedSourcesAndFinishes pins the after-run of a
// session whose read-back was incomplete: it warns with the sources and still
// clears the record, while an interactive Later, which reads nothing back,
// warns with nothing and keeps it.
func TestFinishNamesTheUndeterminedSourcesAndFinishes(t *testing.T) {
	for _, choice := range []string{exitSaveAll, exitLater} {
		t.Run(choice, func(t *testing.T) {
			k := state.Key{Slug: "proj", Agent: "opencode"}
			run := runWithRecordedBaseline(t, k, channel.Observation{})
			t.Cleanup(run.Close)
			stubFinishAnalysis(t)
			//exhaustruct:ignore // only the undetermined sources matter
			readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
				return readback.ReadBack{Unreadable: []string{".config/opencode/*"}}, nil
			}
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return choice, nil }

			if err := run.Finish(context.Background(), FinishInput{
				Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
			}); err != nil {
				t.Fatalf("Finish: %v", err)
			}

			warned := slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
				return strings.Contains(warning, "could not fully read ~/.config/opencode/*")
			})
			if want := choice == exitSaveAll; warned != want {
				t.Errorf("warned = %v, want %v; WarnCalls = %q", warned, want, ui.WarnCalls)
			}
		})
	}
}

// TestPrintReportedNamesWhatAnAppliedOrSkippedFindingLeftOut: a note on an
// applied or skipped result reaches the user; an earlier decline stays quiet.
func TestPrintReportedNamesWhatAnAppliedOrSkippedFindingLeftOut(t *testing.T) {
	finding := analyser.Finding{Evidence: analyser.Evidence{Summary: "lock egress"}}
	ui := &termiotest.Mock{}

	PrintReported(ui, []learnapply.ApplyResult{
		{Finding: finding, Outcome: learnapply.OutcomeApplied, Note: "login.example is not added"},
		{Finding: finding, Outcome: learnapply.OutcomeSkipped, Note: "the policy cannot be read"},
		{Finding: finding, Outcome: learnapply.OutcomeSkipped, Note: "declined for this evidence"},
		{Finding: finding, Outcome: learnapply.OutcomeSkipped, Note: "no interactive terminal"},
		{Finding: finding, Outcome: learnapply.OutcomeSkipped, Note: "preview: the run makes no changes"},
		{Finding: finding, Outcome: learnapply.OutcomeApplied},
		{Finding: finding, Outcome: learnapply.OutcomeFailed, Err: "disk full"},
		{
			Finding: finding,
			Outcome: learnapply.OutcomeFailed,
			Err:     "disk full",
			Note:    "The login host login.example is not added.",
		},
		{Finding: finding, Outcome: learnapply.OutcomeFailed, Err: "unreadable", Note: "unreadable"},
		{Finding: finding, Outcome: learnapply.OutcomeFailed, Note: "only a note"},
	})

	want := []string{
		"lock egress: login.example is not added",
		"lock egress: not applied, the policy cannot be read",
		"lock egress: failed, disk full",
		"lock egress: failed, disk full. The login host login.example is not added.",
		"lock egress: failed, unreadable",
		"lock egress: failed, only a note",
	}
	if diff := gocmp.Diff(want, ui.WarnCalls); diff != "" {
		t.Fatalf("warnings = %q, want %q (-want +got):\n%s", ui.WarnCalls, want, diff)
	}
}

func TestCanReviewReportsAStateItCannotRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := &Run{sessionRecorded: true}

	review, err := run.canReview(key)
	require.NoError(t, err, "a missing state file only defers the review")
	require.False(t, review)

	require.NoError(t, os.MkdirAll(
		filepath.Join(configpaths.Get().UserStateDir(), key.Slug, key.Agent, "state.yaml"), 0o700))
	review, err = run.canReview(key)
	require.False(t, review, "an unreadable state must not allow a review")
	require.ErrorContains(t, err, "check the learning session's home before review")
	require.ErrorIs(t, err, syscall.EISDIR)
}

func TestRecordOwnCaptureDropsACaptureNoRecordCanTake(t *testing.T) {
	session := state.LearnSession{StartedAt: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), HomeVolume: "home"}
	replacing := session
	replacing.StartedAt = replacing.StartedAt.Add(time.Second)
	for name, home := range map[string]state.HomeState{
		"another home":   {HomeVolume: "replacement", Learn: &session},
		"another review": {HomeVolume: "home", Learn: &replacing},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "opencode"}
			require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
				*cur = home
				return true, nil
			}))
			capture := filepath.Join(t.TempDir(), "capture.json")
			require.NoError(t, os.WriteFile(capture, []byte("{}"), 0o600))
			run := &Run{record: session, sessionRecorded: true}

			kept, err := run.recordOwnCapture(key, capture)

			require.NoError(t, err)
			require.False(t, kept)
			require.NoFileExists(t, capture)
		})
	}
}

// An installed record names the capture even though the write then failed, so
// the capture must survive with the record pointing at it.
func TestRecordOwnCaptureKeepsACaptureAnInstalledRecordNames(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	session := state.LearnSession{StartedAt: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), HomeVolume: "home"}
	require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume, cur.Learn = "home", &session
		return true, nil
	}))
	original := withSessionState
	t.Cleanup(func() { withSessionState = original })
	withSessionState = func(k state.Key, update func(*state.HomeState, bool) (bool, error)) error {
		if err := original(k, update); err != nil {
			return err
		}
		return fmt.Errorf("sync state dir: %w", atomicwrite.ErrInstalled)
	}
	capture := filepath.Join(t.TempDir(), "capture.json")
	require.NoError(t, os.WriteFile(capture, []byte("{}"), 0o600))
	run := &Run{record: session, sessionRecorded: true}

	kept, err := run.recordOwnCapture(key, capture)

	require.ErrorIs(t, err, atomicwrite.ErrInstalled)
	require.True(t, kept)
	require.FileExists(t, capture)
	require.Equal(t, capture, run.record.ArtefactPath)
}

// A passive run saves no capture, so the check before its review is the first
// thing to read the state, and its failure must reach the caller.
func TestFinishReportsAStateItCannotReadBeforeReviewing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutClaimPatience(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, key, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), key, key.Agent)
	require.NoError(t, err)
	corruptCaptureState(t, key)

	err = run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), UI: &termiotest.Mock{},
	})

	require.ErrorContains(t, err, "check the learning session's home before review")
}

// A capture that could not be written into the state is the session's only
// copy, so it stays, and the error says where.
func TestRecordOwnCaptureKeepsACaptureWhenTheStateCannotBeWritten(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	failed := errors.New("write state: disk full")
	original := withSessionState
	t.Cleanup(func() { withSessionState = original })
	withSessionState = func(state.Key, func(*state.HomeState, bool) (bool, error)) error { return failed }
	capture := filepath.Join(t.TempDir(), "capture.json")
	require.NoError(t, os.WriteFile(capture, []byte("{}"), 0o600))
	run := &Run{sessionRecorded: true}

	kept, err := run.recordOwnCapture(key, capture)

	require.ErrorIs(t, err, failed)
	require.ErrorContains(t, err, capture)
	require.False(t, kept)
	require.FileExists(t, capture)
}

// With no record left there is nothing a later run or config learn could
// resolve, so the after-run does not send the user there.
func TestFinishSaysAPassiveSessionIsGoneWhenItsRecordWasRetired(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	run.sessionRecorded = true
	ui := &termiotest.Mock{}

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), UI: ui,
	}))

	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "discarded")
}

func TestExplainSkippedReviewReportsAStateItCannotRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, key, "vol-1")
	corruptCaptureState(t, key)
	ui := &termiotest.Mock{}

	err := (&Run{}).explainSkippedReview(FinishInput{Key: key, Agent: key.Agent, UI: ui})

	require.Error(t, err)
	require.Empty(t, ui.WarnCalls)
}

// Another review took the record while this run was learning: its own capture
// is gone, although a record is still there to review.
func TestFinishSaysItsCaptureIsDiscardedWhenAnotherReviewTookTheRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.Learn.StartedAt = cur.Learn.StartedAt.Add(time.Second)
		return true, nil
	}))
	ui := &termiotest.Mock{}

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}))

	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "discarded")
}

// finishWithChoice runs the after-run of a recorded session, answering the exit
// question with choice and every finding with results.
func finishWithChoice(
	t *testing.T, run *Run, key state.Key, choice string, results ...learnapply.ApplyResult,
) (*termiotest.Mock, string) {
	t.Helper()
	stubFinishAnalysis(t)
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult { return results }
	savedPath := ""
	originalSave := saveArtefact
	saveArtefact = func(slug string, unix int64, obs channel.Observation) (string, error) {
		path, err := channel.Save(slug, unix, obs)
		savedPath = path
		return path, err
	}
	t.Cleanup(func() { saveArtefact = originalSave })
	ui := choosingUI(choice)

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}))
	return ui, savedPath
}

func requireKeptSession(t *testing.T, key state.Key, ui *termiotest.Mock) {
	t.Helper()
	record, ok, err := ReadSession(key)
	require.NoError(t, err)
	require.True(t, ok, "the session record")
	require.NotEmpty(t, record.ArtefactPath)
	require.FileExists(t, record.ArtefactPath)
	require.True(t, slices.ContainsFunc(ui.InfoCalls, func(info string) bool {
		return strings.Contains(info, ReviewCommand(key.Agent))
	}), "info = %q, want the review command named", ui.InfoCalls)
}

func requireClearedSession(t *testing.T, key state.Key, capture string) {
	t.Helper()
	_, ok, err := ReadSession(key)
	require.NoError(t, err)
	require.False(t, ok, "the session record")
	require.NoFileExists(t, capture)
}

func outcomes(all ...learnapply.Outcome) []learnapply.ApplyResult {
	results := make([]learnapply.ApplyResult, 0, len(all))
	for _, outcome := range all {
		//exhaustruct:ignore // only the outcome matters
		results = append(results, learnapply.ApplyResult{Outcome: outcome})
	}
	return results
}

func TestFinishKeepsOrClearsTheSessionByChoiceAndOutcome(t *testing.T) {
	declinedEarlier := learnapply.ApplyResult{ //exhaustruct:ignore
		Outcome: learnapply.OutcomeSkipped, Note: "declined for this evidence",
	}
	for name, test := range map[string]struct {
		choice  string
		results []learnapply.ApplyResult
		kept    bool
		message string
	}{
		"later":   {choice: exitLater, kept: true, message: "Kept this learning session."},
		"discard": {choice: exitDiscard, message: "Discarded this learning session."},
		"all declined": {
			choice: exitReview, results: outcomes(learnapply.OutcomeDeclined), kept: true,
			message: "Nothing was saved, so this learning session is kept.",
		},
		"all skipped": {
			choice: exitSaveAll, results: outcomes(learnapply.OutcomeSkipped), kept: true,
			message: "Nothing was saved",
		},
		"one accepted":    {choice: exitReview, results: outcomes(learnapply.OutcomeDeclined, learnapply.OutcomeApplied)},
		"nothing to ask":  {choice: exitReview},
		"only reported":   {choice: exitReview, results: outcomes(learnapply.OutcomeNotApplicable)},
		"declined before": {choice: exitReview, results: []learnapply.ApplyResult{declinedEarlier}},
	} {
		t.Run(name, func(t *testing.T) {
			key := state.Key{Slug: "proj", Agent: "opencode"}
			run := runWithRecordedBaseline(t, key, channel.Observation{})
			t.Cleanup(run.Close)

			ui, capture := finishWithChoice(t, run, key, test.choice, test.results...)

			infos := strings.Join(ui.InfoCalls, "\n")
			require.Contains(t, infos, "learned:", "the summary")
			require.Contains(t,
				infos, "Settings are stored in "+configpaths.Get().UserSlugConfigDir(key.Slug),
				"the line naming where the settings live")
			require.Contains(t, infos, test.message)
			require.Equal(t, test.choice == exitDiscard, strings.Contains(infos, "Discarded"))
			if test.kept {
				requireKeptSession(t, key, ui)
				return
			}
			requireClearedSession(t, key, capture)
		})
	}
}

// A passive run has no capture to save, yet a session kept without one would be
// offered at the next run as one that did not finish.
func TestFinishLaterGivesAPassiveSessionACapture(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, key, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), key, key.Agent)
	require.NoError(t, err)

	ui, _ := finishWithChoice(t, run, key, exitLater)

	requireKeptSession(t, key, ui)
}

func TestFinishLaterDoesNotResurrectAPassiveSessionClearedDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, key, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	stubFinishAnalysis(t)
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), key, key.Agent)
	require.NoError(t, err)
	var savedCapture string
	originalSave := saveArtefact
	saveArtefact = func(slug string, startedUnix int64, observation channel.Observation) (string, error) {
		path, saveErr := channel.Save(slug, startedUnix, observation)
		savedCapture = path
		return path, saveErr
	}
	t.Cleanup(func() { saveArtefact = originalSave })
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		require.NoError(t, ClearSession(key))
		return exitLater, nil
	}

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), Home: "/home/vol", UI: ui,
	}))

	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.NotContains(t, strings.Join(ui.InfoCalls, "\n"), "Kept this learning session.")
	require.Empty(t, savedCapture)
	_, ok, err := ReadSession(key)
	require.NoError(t, err)
	require.False(t, ok, "the retired session record")
}

func TestFinishLaterDoesNotClaimARetiredSessionWasKept(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	var capture string
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		record, ok, err := ReadSession(key)
		require.NoError(t, err)
		require.True(t, ok, "the session record")
		capture = record.ArtefactPath
		require.NoError(t, ClearSession(key), "simulate volume reset while the exit prompt is open")
		return exitLater, nil
	}

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), UI: ui,
	}))

	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.NotContains(t, strings.Join(ui.InfoCalls, "\n"), "Kept this learning session.")
	require.NoFileExists(t, capture)
}

func TestFinishLaterDeletesItsCaptureWhenAnotherReviewTookTheRecord(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	run := runWithRecordedBaseline(t, key, channel.Observation{})
	t.Cleanup(run.Close)
	var capture, replacementCapture string
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		record, ok, err := ReadSession(key)
		require.NoError(t, err)
		require.True(t, ok, "the session record")
		capture = record.ArtefactPath
		replacement := record
		replacement.StartedAt = replacement.StartedAt.Add(time.Second)
		replacementCapture = filepath.Join(t.TempDir(), "replacement.json")
		require.NoError(t, os.WriteFile(replacementCapture, []byte("{}"), 0o600))
		replacement.ArtefactPath = replacementCapture
		require.NoError(t, RecordSession(key, replacement))
		return exitLater, nil
	}

	require.NoError(t, run.Finish(context.Background(), FinishInput{
		Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), UI: ui,
	}))

	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.NoFileExists(t, capture)
	require.FileExists(t, replacementCapture)
}

func TestKeepForLaterWarnsWhenDeletingTheDiscardedCaptureFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	captureDir := filepath.Join(t.TempDir(), "capture.json")
	require.NoError(t, os.MkdirAll(captureDir, 0o700))
	testutil.WritePath(t, filepath.Join(captureDir, "keep"), "x")
	ui := &termiotest.Mock{}

	err := (&Run{}).keepForLater(FinishInput{Key: key, Agent: key.Agent, UI: ui}, captureDir, nil)

	require.NoError(t, err)
	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.True(t, warnContains(ui, "deleting the capture failed"), "warnings = %q", ui.WarnCalls)
	require.FileExists(t, filepath.Join(captureDir, "keep"))
}

func TestFinishWithoutRecordedSessionCannotChooseLater(t *testing.T) {
	for _, test := range []struct {
		name         string
		selectAnswer func(string) (string, error)
	}{
		{
			name: "typed Later",
			selectAnswer: func(string) (string, error) {
				return exitLater, nil
			},
		},
		{
			name: "end of input",
			selectAnswer: func(string) (string, error) {
				return "", io.EOF
			},
		},
		{
			name: "default",
			selectAnswer: func(defaultKey string) (string, error) {
				return defaultKey, nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "opencode"}
			run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
			require.NoError(t, err)
			t.Cleanup(run.Close)
			_, baselineErr := run.CaptureBaseline(context.Background(), key, key.Agent)
			require.Error(t, baselineErr)
			require.False(t, run.sessionRecorded)
			stubFinishAnalysis(t)

			analysisRan := false
			originalApplyFindings := applyFindings
			applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
				analysisRan = true
				return nil
			}
			t.Cleanup(func() { applyFindings = originalApplyFindings })

			var savedCapture string
			originalSaveArtefact := saveArtefact
			saveArtefact = func(slug string, startedUnix int64, observation channel.Observation) (string, error) {
				path, err := channel.Save(slug, startedUnix, observation)
				savedCapture = path
				return path, err
			}
			t.Cleanup(func() { saveArtefact = originalSaveArtefact })

			var choices []termio.Choice
			var defaultKey string
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(_ string, offered []termio.Choice, fallback string) (string, error) {
				choices = offered
				defaultKey = fallback
				return test.selectAnswer(fallback)
			}

			require.NoError(t, run.Finish(context.Background(), FinishInput{
				Key: key, Slug: key.Slug, Agent: key.Agent, Paths: configpaths.Get(), UI: ui,
			}))

			var keys []string
			for _, choice := range choices {
				keys = append(keys, choice.Key)
			}
			require.Equal(t, []string{exitReview, exitSaveAll, exitDiscard}, keys)
			require.Equal(t, exitReview, defaultKey)
			require.True(t, analysisRan, "the choice must not become Later and skip the review")
			require.NotContains(t, strings.Join(ui.WarnCalls, "\n"), "nothing to review later")
			require.NotEmpty(t, savedCapture)
			require.NoFileExists(t, savedCapture)
		})
	}
}

// The live review defers its declines, so a kept session's config learn asks
// again.
func TestOnlyTheLiveReviewDefersItsDeclines(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubReadBack(t)
	var deferred []bool
	original := applyFindings
	applyFindings = func(_ []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
		deferred = append(deferred, opts.RememberDeclinesOnlyIfAccepted)
		return nil
	}
	t.Cleanup(func() { applyFindings = original })

	_, _, err := runExitPrompt(context.Background(), Analysis{}, choosingUI(exitReview), options.ModeRun, nil, false)
	require.NoError(t, err)
	_, err = Analyse(context.Background(), Analysis{}, choosingUI(exitReview), options.ModeRun, nil)
	require.NoError(t, err)

	require.Equal(t, []bool{true, false}, deferred)
}

// A passive session is kept only with a capture its record names.
func TestKeepForLaterReportsACaptureItCannotKeep(t *testing.T) {
	for name, test := range map[string]struct {
		saveErr, recordErr error
		wantError          string
		wantWarning        bool
	}{
		"save fails":      {saveErr: errors.New("disk full"), wantError: "save the learn capture"},
		"record fails":    {recordErr: errors.New("state boom"), wantError: "record the learn capture path"},
		"record replaced": {wantWarning: true},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "opencode"}
			require.NoError(t, RecordSession(key, state.LearnSession{}))
			originalSave, originalWith := saveArtefact, withSessionState
			t.Cleanup(func() { saveArtefact, withSessionState = originalSave, originalWith })
			saveArtefact = func(string, int64, channel.Observation) (string, error) {
				return filepath.Join(t.TempDir(), "capture.json"), test.saveErr
			}
			withSessionState = func(state.Key, func(*state.HomeState, bool) (bool, error)) error {
				return test.recordErr
			}
			ui := &termiotest.Mock{}

			err := (&Run{sessionRecorded: true}).keepForLater(FinishInput{Key: key, Agent: key.Agent, UI: ui}, "", nil)

			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				require.ErrorIs(t, err, cmp.Or(test.saveErr, test.recordErr))
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.wantWarning, warnContains(ui, "discarded"))
			require.Empty(t, ui.InfoCalls)
		})
	}
}

func TestKeepForLaterStopsWhenItCannotRecordTheCapture(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	stateDirectory := filepath.Join(configpaths.Get().UserStateDir(), key.Slug, key.Agent)
	require.NoError(t, os.MkdirAll(stateDirectory, 0o700))
	startedAt := time.Now()
	record := state.LearnSession{StartedAt: startedAt}
	require.NoError(t, RecordSession(key, record))
	originalSave, originalWithSessionState := saveArtefact, withSessionState
	t.Cleanup(func() { saveArtefact, withSessionState = originalSave, originalWithSessionState })
	saveArtefact = channel.Save
	withSessionState = func(state.Key, func(*state.HomeState, bool) (bool, error)) error {
		corruptCaptureState(t, key)
		return nil
	}
	ui := &termiotest.Mock{}

	err := (&Run{startedAt: startedAt, record: record}).keepForLater(
		FinishInput{Key: key, Agent: key.Agent, UI: ui}, "", nil,
	)

	require.NoError(t, err)
	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.Empty(t, ui.InfoCalls)
}

func TestKeepForLaterReportsSessionReadFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	stateFile := filepath.Join(configpaths.Get().UserStateDir(), key.Slug, key.Agent, "state.yaml")
	require.NoError(t, os.MkdirAll(stateFile, 0o700))
	ui := &termiotest.Mock{}

	err := (&Run{}).keepForLater(
		FinishInput{Key: key, Agent: key.Agent, UI: ui}, filepath.Join(t.TempDir(), "capture.json"), nil,
	)

	require.ErrorContains(t, err, "check the learning session before keeping it")
	require.ErrorIs(t, err, syscall.EISDIR)
	require.Empty(t, ui.WarnCalls)
	require.Empty(t, ui.InfoCalls)
}

func TestKeepForLaterRejectsAnAbsentSessionWithAZeroRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	ui := &termiotest.Mock{}

	err := (&Run{}).keepForLater(
		FinishInput{Key: key, Agent: key.Agent, UI: ui}, filepath.Join(t.TempDir(), "capture.json"), nil,
	)

	require.NoError(t, err)
	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.Empty(t, ui.InfoCalls)
}

func TestKeepForLaterRejectsAReplacedSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	inspectedSession := state.LearnSession{
		StartedAt:  time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
		HomeVolume: "home",
	}
	replacement := inspectedSession
	replacement.StartedAt = replacement.StartedAt.Add(time.Second)
	require.NoError(t, state.WithHomeState(key, func(current *state.HomeState, _ bool) (bool, error) {
		current.HomeVolume = inspectedSession.HomeVolume
		current.Learn = &replacement
		return true, nil
	}))
	ui := &termiotest.Mock{}

	err := (&Run{record: inspectedSession}).keepForLater(
		FinishInput{Key: key, Agent: key.Agent, UI: ui}, filepath.Join(t.TempDir(), "capture.json"), nil,
	)

	require.NoError(t, err)
	require.True(t, warnContains(ui, "discarded"), "warnings = %q", ui.WarnCalls)
	require.Empty(t, ui.InfoCalls)
}

func TestRunExitPromptReturnsItsChoiceAndReadsNothingBackUnlessReviewing(t *testing.T) {
	for choice, analyses := range map[string]bool{
		exitReview: true, exitSaveAll: true, exitLater: false, exitDiscard: false,
	} {
		t.Run(choice, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			stubFinishAnalysis(t)
			analysed := false
			applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
				analysed = true
				return nil
			}

			_, chosen, err := runExitPrompt(
				context.Background(), Analysis{}, choosingUI(choice), options.ModeRun, nil, choice == exitLater,
			)

			require.NoError(t, err)
			require.Equal(t, choice, chosen)
			require.Equal(t, analyses, analysed)
		})
	}
}

func TestPrintSummaryNamesNoSettingsDirThatDoesNotExist(t *testing.T) {
	t.Parallel()
	ui := &termiotest.Mock{}

	printSummary(ui, Summary{}, filepath.Join(t.TempDir(), "absent"))

	require.NotContains(t, strings.Join(ui.InfoCalls, "\n"), "Settings are stored")
}
