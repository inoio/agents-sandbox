package learn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// recordOrphanedSession records a session for k as a launcher that crashed
// after its baseline leaves it: no owner holds it.
func recordOrphanedSession(t *testing.T, k state.Key, record state.LearnSession) {
	t.Helper()
	if err := RecordSession(k, record); err != nil {
		t.Fatalf("RecordSession: %v", err)
	}
}

// TestFindUnfinishedSessionReportsWhatIsLeft pins what is left of a recorded session: whether
// its observation was lost and how many home files changed since its baseline,
// or -1 when the home cannot be read; one whose home volume is unresolved is
// reported as such.
func TestFindUnfinishedSessionReportsWhatIsLeft(t *testing.T) {
	startedAt := time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)
	baseline := []state.LearnManifestEntry{
		{Key: ".claude/settings.json", Hash: "h0"},
		{Key: ".claude.json", Hash: "k0"},
	}
	current := readback.Manifest{Entries: []readback.ManifestEntry{
		{Key: ".claude/settings.json", Hash: "h1"},
		{Key: ".claude.json", Hash: "k0"},
	}}
	k := state.Key{Slug: "proj", Agent: "claude-code"}

	t.Run("no session", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if _, found, err := findUnfinishedSession(context.Background(), k); err != nil || found {
			t.Errorf("findUnfinishedSession = found %v, %v; want none", found, err)
		}
	})
	t.Run("state without a session", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedHomeVolume(t, k, "vol-1")
		if _, found, err := findUnfinishedSession(context.Background(), k); err != nil || found {
			t.Errorf("findUnfinishedSession = found %v, %v; want none", found, err)
		}
	})
	t.Run("corrupt state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		corruptHomeState(t, k)
		_, found, err := findUnfinishedSession(context.Background(), k)
		if found || !errors.Is(err, state.ErrStateUnparsable) {
			t.Errorf("findUnfinishedSession = found %v, %v; want no session and ErrStateUnparsable", found, err)
		}
	})
	t.Run("orphaned", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedHomeVolume(t, k, "vol-1")
		stubLearnReadback(t, "/home/vol", current)
		recordOrphanedSession(t, k, state.LearnSession{StartedAt: startedAt, HomeVolume: "vol-1", Baseline: baseline})

		unfinished, found, err := findUnfinishedSession(context.Background(), k)

		if err != nil || !found {
			t.Fatalf("findUnfinishedSession = found %v, %v; want the orphaned session", found, err)
		}
		if !unfinished.Record.StartedAt.Equal(startedAt) || !unfinished.ObservationLost() || unfinished.HomeUnresolved {
			t.Errorf("unfinished = %+v, want the record, a lost observation, and the same home", unfinished)
		}
		if unfinished.ChangedFiles != 1 {
			t.Errorf("ChangedFiles = %d, want 1", unfinished.ChangedFiles)
		}
	})
	t.Run("home volume unresolved", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedHomeVolume(t, k, "vol-2")
		recordOrphanedSession(t, k, state.LearnSession{StartedAt: startedAt, HomeVolume: "vol-1", Baseline: baseline})

		unfinished, found, err := findUnfinishedSession(context.Background(), k)

		if err != nil || !found || !unfinished.HomeUnresolved || unfinished.ChangedFiles != -1 {
			t.Errorf(
				"findUnfinishedSession = %+v, found %v, %v; want it reported as unresolved",
				unfinished,
				found,
				err,
			)
		}
	})
	t.Run("home unreadable", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedHomeVolume(t, k, "vol-1")
		origHome := homeVolumePath
		homeVolumePath = func(context.Context, state.Key) (string, error) { return "", errors.New("no runtime") }
		t.Cleanup(func() { homeVolumePath = origHome })
		recordOrphanedSession(t, k, state.LearnSession{StartedAt: startedAt, HomeVolume: "vol-1", Baseline: baseline})

		unfinished, found, err := findUnfinishedSession(context.Background(), k)

		if err != nil || !found || unfinished.ChangedFiles != -1 {
			t.Errorf("findUnfinishedSession = %+v, found %v, %v; want ChangedFiles -1", unfinished, found, err)
		}
	})
}

// TestDiscardSession pins that discarding an unfinished session clears its
// record and deletes its saved capture.
func TestDiscardSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	capture := filepath.Join(t.TempDir(), "capture.json")
	if err := os.WriteFile(capture, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	//exhaustruct:ignore // only the capture path matters here
	record := state.LearnSession{ArtefactPath: capture}
	recordOrphanedSession(t, k, record)

	if discarded, err := discardSession(k, record); !discarded || err != nil {
		t.Fatalf("discardSession: discarded=%v, err=%v", discarded, err)
	}

	if _, found, _ := ReadSession(k); found {
		t.Error("the record survived the discard")
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Errorf("the capture survived the discard: %v", err)
	}
}

// TestReviewCommandsNameTheAgent pins the commands the learn hints print: they
// select the agent explicitly, so they work for an agent other than the default.
func TestReviewCommandsNameTheAgent(t *testing.T) {
	if got, want := ReviewCommand("codex"), "agents-sandbox config learn --agent codex"; got != want {
		t.Errorf("ReviewCommand = %q, want %q", got, want)
	}
	if got, want := RelearnCommand("codex"), "agents-sandbox --agent codex --learn"; got != want {
		t.Errorf("RelearnCommand = %q, want %q", got, want)
	}
}

// offerFixture records an orphaned session for k, its observation lost unless
// saved, against the current home volume, with one changed home file.
func offerFixture(t *testing.T, k state.Key, saved bool) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{Entries: []readback.ManifestEntry{{Key: "f", Hash: "new"}}})
	//exhaustruct:ignore // the artefact path is set only for a saved observation
	record := state.LearnSession{
		StartedAt:  time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC),
		HomeVolume: "vol-1",
		Baseline:   []state.LearnManifestEntry{{Key: "f", Hash: "old"}},
	}
	if saved {
		record.ArtefactPath = filepath.Join(t.TempDir(), "capture.json")
		if err := os.WriteFile(record.ArtefactPath, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	recordOrphanedSession(t, k, record)
}

// TestOfferUnfinishedAsks pins the start-of-run question for a session whose
// observation was lost: it names the agent, the start, what was lost and what
// changed, and is asked without holding the session; continuing turns the
// run into a learning run, discarding clears the record, and "not now" keeps it
// and names both commands.
func TestOfferUnfinishedAsks(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	for _, tc := range []struct {
		answer       string
		wantContinue bool
		wantRecord   bool
		wantInfo     []string
	}{
		{UnfinishedContinue, true, true, nil},
		{UnfinishedLater, false, true, []string{RelearnCommand("claude-code"), ReviewCommand("claude-code")}},
		{UnfinishedDiscard, false, false, []string{"Discarded"}},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			offerFixture(t, k, false)
			var prompt string
			var keys []string
			ui := termiotest.Mock{IsInteractiveResult: true}
			ownedWhileAsking := false
			ui.SelectFn = func(p string, choices []termio.Choice, defaultKey string) (string, error) {
				release, claimErr := ClaimSession(k)
				ownedWhileAsking = claimErr != nil
				if release != nil {
					release()
				}
				prompt = p
				for _, choice := range choices {
					keys = append(keys, choice.Key)
				}
				if defaultKey != UnfinishedContinue {
					t.Errorf("default = %q, want %q", defaultKey, UnfinishedContinue)
				}
				return tc.answer, nil
			}

			continueLearning := OfferUnfinished(context.Background(), &ui, k, false)

			if ownedWhileAsking {
				t.Error("the run held the session while asking, which would refuse a learning run started meanwhile")
			}
			if continueLearning != tc.wantContinue {
				t.Errorf("continue = %v, want %v", continueLearning, tc.wantContinue)
			}
			for _, want := range []string{"claude-code", time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC).Local().Format("2006-01-02 15:04"), "network observation was lost", "1 file"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("prompt = %q, want it to contain %q", prompt, want)
				}
			}
			if diff := cmp.Diff([]string{UnfinishedContinue, UnfinishedLater, UnfinishedDiscard}, keys); diff != "" {
				t.Errorf("choices (-want +got):\n%s", diff)
			}
			if _, found, _ := ReadSession(k); found != tc.wantRecord {
				t.Errorf("record kept = %v, want %v", found, tc.wantRecord)
			}
			info := strings.Join(ui.InfoCalls, "\n")
			for _, want := range tc.wantInfo {
				if !strings.Contains(info, want) {
					t.Errorf("info = %q, want it to contain %q", info, want)
				}
			}
		})
	}
}

// TestOfferUnfinishedWithoutAQuestion pins the paths that do not ask: a
// session another launcher owns is left alone; a non-interactive run prints a
// notice naming both commands; a learning run continues a lost session and
// warns before replacing a saved one; a run that does not learn leaves a saved
// session to config learn; a session against a recreated home is discarded.
func TestOfferUnfinishedWithoutAQuestion(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	t.Run("owned by another launcher", func(t *testing.T) {
		offerFixture(t, k, false)
		release, err := ClaimSession(k)
		if err != nil {
			t.Fatalf("ClaimSession: %v", err)
		}
		t.Cleanup(release)
		ui := termiotest.Mock{IsInteractiveResult: true}
		if OfferUnfinished(context.Background(), &ui, k, false) || len(ui.WarnCalls)+len(ui.InfoCalls) != 0 {
			t.Errorf("a session another launcher owns drew output: info %v warn %v", ui.InfoCalls, ui.WarnCalls)
		}
	})
	t.Run("non-interactive", func(t *testing.T) {
		offerFixture(t, k, false)
		ui := termiotest.Mock{}
		if OfferUnfinished(context.Background(), &ui, k, false) {
			t.Error("a non-interactive run continued without being asked")
		}
		warning := strings.Join(ui.WarnCalls, "\n")
		for _, want := range []string{RelearnCommand("claude-code"), ReviewCommand("claude-code")} {
			if !strings.Contains(warning, want) {
				t.Errorf("warning = %q, want it to contain %q", warning, want)
			}
		}
	})
	t.Run("learning run continues a lost session", func(t *testing.T) {
		offerFixture(t, k, false)
		ui := termiotest.Mock{IsInteractiveResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Error("a learning run asked about the session it continues")
			return UnfinishedLater, nil
		}
		if !OfferUnfinished(context.Background(), &ui, k, true) {
			t.Error("a learning run did not continue the lost session")
		}
		if len(ui.InfoCalls)+len(ui.WarnCalls) != 0 {
			t.Errorf("output = %v %v, want none: the run reports the continuation once it takes it over",
				ui.InfoCalls, ui.WarnCalls)
		}
	})
	t.Run("learning run leaves a saved session to its baseline", func(t *testing.T) {
		offerFixture(t, k, true)
		ui := termiotest.Mock{IsInteractiveResult: true}
		if OfferUnfinished(context.Background(), &ui, k, true) || len(ui.WarnCalls)+len(ui.InfoCalls) != 0 {
			t.Errorf("output = %v %v, want none: the run warns when its baseline replaces the session",
				ui.InfoCalls, ui.WarnCalls)
		}
	})
	t.Run("plain run leaves a saved session", func(t *testing.T) {
		offerFixture(t, k, true)
		ui := termiotest.Mock{IsInteractiveResult: true}
		if OfferUnfinished(context.Background(), &ui, k, false) || len(ui.WarnCalls)+len(ui.InfoCalls) != 0 {
			t.Errorf("a saved session drew output: info %v warn %v", ui.InfoCalls, ui.WarnCalls)
		}
	})
	t.Run("unresolved home", func(t *testing.T) {
		offerFixture(t, k, false)
		seedHomeVolume(t, k, "vol-2")
		ui := termiotest.Mock{IsInteractiveResult: true}
		if OfferUnfinished(context.Background(), &ui, k, false) {
			t.Error("a session against an unresolved home was continued")
		}
		if _, found, _ := ReadSession(k); !found {
			t.Error("the session against an unresolved home was discarded")
		}
	})
}

// TestOfferUnfinishedDiscardsOnlyTheInspectedSession pins that "discard"
// acts only on the session it asked about: not on one another run cleared,
// replaced, or continued and saved while the question waited.
func TestOfferUnfinishedDiscardsOnlyTheInspectedSession(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	startedAt := time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(t *testing.T)
		kept   bool
	}{
		{"cleared", func(t *testing.T) {
			if err := ClearSession(k); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"continued and saved", func(t *testing.T) {
			//exhaustruct:ignore // a continuation keeps the start and adds a capture
			if err := RecordSession(k, state.LearnSession{StartedAt: startedAt, HomeVolume: "vol-1", ArtefactPath: "/saved"}); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offerFixture(t, k, false)
			ui := termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				tc.change(t)
				return UnfinishedDiscard, nil
			}

			OfferUnfinished(context.Background(), &ui, k, false)

			if _, found, _ := ReadSession(k); found != tc.kept {
				t.Errorf("record kept = %v, want %v", found, tc.kept)
			}
			if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "Discarded") {
				t.Errorf("InfoCalls = %v, want no discard reported", ui.InfoCalls)
			}
		})
	}
}

// TestOfferUnfinishedDiscardsOnlyTheReplacedSession pins that "discard"
// leaves a session another run replaced while the question waited.
func TestOfferUnfinishedDiscardsOnlyTheReplacedSession(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	offerFixture(t, k, false)
	replacement := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	ui := termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		//exhaustruct:ignore // only the start identifies the replacement
		if err := RecordSession(k, state.LearnSession{StartedAt: replacement, HomeVolume: "vol-1"}); err != nil {
			t.Fatalf("RecordSession: %v", err)
		}
		return UnfinishedDiscard, nil
	}

	OfferUnfinished(context.Background(), &ui, k, false)

	if current, found, _ := ReadSession(k); !found || !current.StartedAt.Equal(replacement) {
		t.Errorf("record = %+v (found %v), want the replacement kept", current, found)
	}
	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "Discarded") {
		t.Errorf("InfoCalls = %v, want no discard reported", ui.InfoCalls)
	}
}

// corruptHomeState makes the key's state unreadable.
func corruptHomeState(t *testing.T, k state.Key) {
	t.Helper()
	if err := os.MkdirAll(state.KeyDir(k), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(k), "state.yaml"), []byte(":\n\t- ["), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectUnfinishedWhenClaimFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	breakOwnerLockDir(t, k)

	if _, found, err := inspectUnfinished(context.Background(), k); found || err == nil {
		t.Errorf("inspectUnfinished = found %v, %v; want no session and a claim error", found, err)
	}
}

// TestOfferUnfinishedWarnsInsteadOfFailingTheRun pins that a session the run
// cannot inspect, ask about, or discard is a warning, never a continuation.
func TestOfferUnfinishedWarnsInsteadOfFailingTheRun(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	answering := func(answer string, during func()) *termiotest.Mock {
		ui := &termiotest.Mock{IsInteractiveResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			if during != nil {
				during()
			}
			return answer, nil
		}
		return ui
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) *termiotest.Mock
		want  string
	}{
		{"lock unavailable", func(t *testing.T) *termiotest.Mock {
			breakOwnerLockDir(t, k)
			return &termiotest.Mock{IsInteractiveResult: true}
		}, "checking for an unfinished learning session failed"},
		{"state unreadable", func(t *testing.T) *termiotest.Mock {
			corruptHomeState(t, k)
			return &termiotest.Mock{IsInteractiveResult: true}
		}, "checking for an unfinished learning session failed"},
		{"question fails", func(t *testing.T) *termiotest.Mock {
			offerFixture(t, k, false)
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", errors.New("no tty") }
			return ui
		}, "asking about the unfinished learning session failed"},
		{"discard: lock unavailable", func(t *testing.T) *termiotest.Mock {
			offerFixture(t, k, false)
			return answering(UnfinishedDiscard, func() { breakOwnerLockDir(t, k) })
		}, "discarding the unfinished learning session failed"},
		{"discard: state unreadable", func(t *testing.T) *termiotest.Mock {
			offerFixture(t, k, false)
			return answering(UnfinishedDiscard, func() { corruptHomeState(t, k) })
		}, "discarding the unfinished learning session failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := tc.setup(t)

			if OfferUnfinished(context.Background(), ui, k, false) {
				t.Error("the run continued a session it could not handle")
			}
			if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), tc.want) {
				t.Errorf("WarnCalls = %v, want %q", ui.WarnCalls, tc.want)
			}
			if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "Discarded") {
				t.Errorf("InfoCalls = %v, want no discard reported", ui.InfoCalls)
			}
		})
	}
}

// TestOfferUnfinishedLeavesASessionTakenOverDuringTheQuestion pins that
// "discard" leaves a session another launcher claimed while the question
// waited, and says so.
func TestOfferUnfinishedLeavesASessionTakenOverDuringTheQuestion(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	offerFixture(t, k, false)
	ui := termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		release, err := ClaimSession(k)
		if err != nil {
			t.Fatalf("ClaimSession: %v", err)
		}
		t.Cleanup(release)
		return UnfinishedDiscard, nil
	}

	OfferUnfinished(context.Background(), &ui, k, false)

	if _, found, _ := ReadSession(k); !found {
		t.Error("the discard removed a session another launcher took over")
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "took the unfinished claude-code learning session over") {
		t.Errorf("InfoCalls = %v, want the taken-over line", ui.InfoCalls)
	}
	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "Discarded") {
		t.Errorf("InfoCalls = %v, want no discard reported", ui.InfoCalls)
	}
}

func TestDiscardUnfinishedFailsWhenTheCaptureStays(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	capture := t.TempDir() // a non-empty directory cannot be removed as a capture file
	if err := os.WriteFile(filepath.Join(capture, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	//exhaustruct:ignore // only the capture path matters for this discard
	record := state.LearnSession{ArtefactPath: capture}
	recordOrphanedSession(t, k, record)
	ui := termiotest.Mock{}

	if discardUnfinished(&ui, k, record) {
		t.Error("discardUnfinished reported success despite the failed capture removal")
	}

	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "discarding the unfinished learning session failed") {
		t.Errorf("WarnCalls = %v, want the discard failure", ui.WarnCalls)
	}
}

func TestDiscardUnfinishedDoesNotMatchAMissingSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	//exhaustruct:ignore // a stored session with no start or capture matches the fields of the absent record
	record := state.LearnSession{HomeVolume: "vol-1"}
	recordOrphanedSession(t, k, record)
	if err := ClearSession(k); err != nil {
		t.Fatal(err)
	}
	if discardUnfinished(&termiotest.Mock{}, k, record) {
		t.Error("discardUnfinished reported success for an already cleared session")
	}
}

// TestDiscardSessionFailsOnAnUnwritableState pins that a record that cannot be
// cleared is reported, not ignored.
func TestDiscardSessionFailsOnAnUnwritableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	corruptHomeState(t, k)

	//exhaustruct:ignore // the record is not read when clearing fails
	if _, err := discardSession(k, state.LearnSession{}); err == nil {
		t.Error("DiscardSession succeeded on an unreadable state")
	}
}

// TestChangedSinceBaselineWithoutAReadableHome pins that a manifest failure
// reports the change count as unknown.
func TestChangedSinceBaselineWithoutAReadableHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	takeManifest = func(string, string) (readback.Manifest, error) { return readback.Manifest{}, errors.New("boom") }

	if got := changedSinceBaseline(context.Background(), k, nil); got != -1 {
		t.Errorf("changedSinceBaseline = %d, want -1", got)
	}
}

// TestDescribeUnfinished pins the description's change count: omitted when
// unknown, singular for one file, plural otherwise.
func TestDescribeUnfinished(t *testing.T) {
	//exhaustruct:ignore // only the start matters to the description
	record := state.LearnSession{StartedAt: time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)}
	prefix := "The codex learning session from " + record.StartedAt.Local().Format("2006-01-02 15:04") +
		" did not finish: its network observation was lost"
	for _, tc := range []struct {
		changed int
		want    string
	}{
		{-1, prefix + "."},
		{1, prefix + ", and 1 file in the agent's home changed since it started."},
		{3, prefix + ", and 3 files in the agent's home changed since it started."},
	} {
		if got := describeUnfinished(
			"codex",
			UnfinishedSession{Record: record, ChangedFiles: tc.changed},
		); got != tc.want {
			t.Errorf("describeUnfinished(%d) = %q, want %q", tc.changed, got, tc.want)
		}
	}
}

// TestManifestFromStateOfNoBaseline pins that an empty baseline rebuilds an
// empty manifest.
func TestManifestFromStateOfNoBaseline(t *testing.T) {
	if got := ManifestFromState(nil); len(got.Entries) != 0 {
		t.Errorf("ManifestFromState(nil) = %+v, want empty", got)
	}
}

func TestFindUnfinishedSessionCountsNoChangesForASavedCapture(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "claude-code"}
	seedHomeVolume(t, key, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{Entries: []readback.ManifestEntry{{Key: "now", Hash: "n"}}})
	recordOrphanedSession(t, key, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: "capture.json"})

	unfinished, found, err := findUnfinishedSession(t.Context(), key)

	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, -1, unfinished.ChangedFiles)
}
