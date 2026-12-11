package learn

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// UnfinishedSession is a recorded learning session whose owning launcher ended
// before the after-run, for a run to offer continuing.
type UnfinishedSession struct {
	Record state.LearnSession
	// HomeRecreated reports that the key's home volume was recreated since the
	// session's baseline, which then describes a home that no longer exists.
	HomeRecreated bool
	// ChangedFiles counts the read-back files in the agent's home that changed
	// since the session's baseline; -1 when the home could not be read.
	ChangedFiles int
}

// ObservationLost reports that the session's network observation was never
// saved: it lived only in the launcher that ended.
func (u UnfinishedSession) ObservationLost() bool { return u.Record.ArtefactPath == "" }

// findUnfinishedSession returns the key's recorded learning session. The
// caller holds the key's owner lock, which proves the launcher that recorded it
// is gone.
func findUnfinishedSession(ctx context.Context, k state.Key) (UnfinishedSession, bool, error) {
	homeState, err := state.ReadState(k)
	if errors.Is(err, state.ErrStateNotFound) {
		return UnfinishedSession{}, false, nil
	}
	if err != nil {
		return UnfinishedSession{}, false, fmt.Errorf("read state for %s/%s: %w", k.Slug, k.Agent, err)
	}
	if homeState.Learn == nil {
		return UnfinishedSession{}, false, nil
	}
	record := *homeState.Learn
	unfinished := UnfinishedSession{
		Record:        record,
		HomeRecreated: record.HomeVolume != homeState.HomeVolume,
		ChangedFiles:  -1,
	}
	if !unfinished.HomeRecreated {
		unfinished.ChangedFiles = changedSinceBaseline(ctx, k, record.Baseline)
	}
	return unfinished, true, nil
}

// changedSinceBaseline counts the read-back files in the key's home that
// changed since baseline, or -1 when the home cannot be read.
func changedSinceBaseline(ctx context.Context, k state.Key, baseline []state.LearnManifestEntry) int {
	home, err := homeVolumePath(ctx, k)
	if err != nil {
		return -1
	}
	current, err := takeManifest(home, k.Agent)
	if err != nil {
		return -1
	}
	return len(current.Changed(ManifestFromState(baseline)))
}

// DiscardSession clears the key's recorded session and deletes its saved
// capture, if any: deleting an absent capture, or none, succeeds.
func DiscardSession(k state.Key, record state.LearnSession) error {
	if err := ClearSession(k); err != nil {
		return err
	}
	return channel.Delete(record.ArtefactPath)
}

// ReviewCommand is the host command that reviews agentName's recorded learning
// session. It selects the agent through the environment, which config learn
// reads, so it works for an agent other than the configured one.
func ReviewCommand(agentName string) string {
	return "AGENTS_SANDBOX_AGENT=" + agentName + " " + naming.Prefix + " config learn"
}

// RelearnCommand is the host command that starts a learning run for agentName,
// which continues an unfinished session.
func RelearnCommand(agentName string) string {
	return naming.Prefix + " --agent " + agentName + " --learn"
}

// ManifestFromState rebuilds a read-back manifest from a recorded baseline, the
// inverse of manifestToState.
func ManifestFromState(entries []state.LearnManifestEntry) readback.Manifest {
	var manifest readback.Manifest
	for _, entry := range entries {
		manifest.Entries = append(manifest.Entries, readback.ManifestEntry{
			Key:     entry.Key,
			Size:    entry.Size,
			ModTime: entry.ModTime,
			Hash:    entry.Hash,
		})
	}
	return manifest
}

// The answers to the start-of-run question about an unfinished session.
const (
	UnfinishedContinue = "continue"
	UnfinishedLater    = "later"
	UnfinishedDiscard  = "discard"
)

// OfferUnfinished handles the key's unfinished learning session before a run
// starts and reports whether the run should learn to continue it. A session
// whose observation was lost is continued by a learning run and otherwise
// offered (or, without a terminal, named in a notice). A session saved for
// review is left to config learn; a learning run that replaces it warns when it
// does. One against a recreated home volume is discarded. It reads and discards
// the session under its owner lock but asks without it, and offers nothing
// while another launcher holds it. A failure to inspect the session is a
// warning: it never blocks the run.
func OfferUnfinished(ctx context.Context, ui termio.UI, k state.Key, learning bool) bool {
	unfinished, found, err := inspectUnfinished(ctx, k)
	if err != nil {
		ui.Warnf("checking for an unfinished learning session failed: %v", err)
		return false
	}
	if !found {
		return false
	}
	started := StartedLabel(unfinished.Record.StartedAt)
	if unfinished.HomeRecreated {
		ui.Infof(
			"The %s learning session from %s ran against a home volume since recreated; discarding it.",
			k.Agent,
			started,
		)
		discardUnfinished(ui, k, unfinished.Record)
		return false
	}
	if !unfinished.ObservationLost() {
		return false
	}
	if learning {
		return true
	}
	description := describeUnfinished(k.Agent, unfinished)
	if !ui.IsInteractive() {
		ui.Warnf("%s\n%s", description, pickUpHint(k.Agent))
		return false
	}
	return askAboutUnfinished(ui, k, unfinished, description)
}

func askAboutUnfinished(ui termio.UI, k state.Key, unfinished UnfinishedSession, description string) bool {
	answer, err := ui.Select(description+" Continue learning in this run?", []termio.Choice{
		{
			Label:       "Continue learning",
			Key:         UnfinishedContinue,
			Description: "this run learns, and its after-run also covers the earlier home changes",
		},
		{Label: "Not now", Key: UnfinishedLater, Description: "start normally and ask again next time"},
		{Label: "Discard it", Key: UnfinishedDiscard, Description: "forget the unfinished session"},
	}, UnfinishedContinue)
	if err != nil {
		ui.Warnf("asking about the unfinished learning session failed: %v", err)
		return false
	}
	switch answer {
	case UnfinishedContinue:
		return true
	case UnfinishedDiscard:
		if discardUnfinished(ui, k, unfinished.Record) {
			ui.Infof("Discarded the unfinished %s learning session.", k.Agent)
		}
	default:
		ui.Infof("Kept the unfinished %s learning session.\n%s", k.Agent, pickUpHint(k.Agent))
	}
	return false
}

// inspectUnfinished reads the key's unfinished session under its owner lock,
// and releases the lock before returning, so a question about the session does
// not hold off a learning run. A session another launcher owns is not
// unfinished.
func inspectUnfinished(ctx context.Context, k state.Key) (UnfinishedSession, bool, error) {
	release, err := ClaimSession(k)
	if errors.Is(err, ErrSessionOwned) {
		return UnfinishedSession{}, false, nil
	}
	if err != nil {
		return UnfinishedSession{}, false, err
	}
	defer release()
	return findUnfinishedSession(ctx, k)
}

// discardUnfinished discards the key's session under its owner lock, but only
// when it is still the one inspected: a launcher may have taken it over or
// replaced it while the question waited. It reports whether it discarded it.
func discardUnfinished(ui termio.UI, k state.Key, record state.LearnSession) bool {
	release, err := ClaimSession(k)
	if errors.Is(err, ErrSessionOwned) {
		ui.Infof("Another launcher took the unfinished %s learning session over; leaving it.", k.Agent)
		return false
	}
	if err != nil {
		ui.Warnf("discarding the unfinished learning session failed: %v", err)
		return false
	}
	defer release()
	current, found, err := ReadSession(k)
	if err != nil {
		ui.Warnf("discarding the unfinished learning session failed: %v", err)
		return false
	}
	if !found || !current.StartedAt.Equal(record.StartedAt) || current.ArtefactPath != record.ArtefactPath {
		return false
	}
	if err := DiscardSession(k, record); err != nil {
		ui.Warnf("discarding the unfinished learning session failed: %v", err)
		return false
	}
	return true
}

// describeUnfinished states what is left of an unfinished session whose
// observation was lost.
func describeUnfinished(agentName string, unfinished UnfinishedSession) string {
	description := fmt.Sprintf("The %s learning session from %s did not finish: its network observation was lost",
		agentName, StartedLabel(unfinished.Record.StartedAt))
	switch unfinished.ChangedFiles {
	case -1:
	case 1:
		description += ", and 1 file in the agent's home changed since it started"
	default:
		description += fmt.Sprintf(
			", and %d files in the agent's home changed since it started",
			unfinished.ChangedFiles,
		)
	}
	return description + "."
}

// pickUpHint names the commands that pick an unfinished session up, each on a
// line of its own so it copies cleanly.
func pickUpHint(agentName string) string {
	return fmt.Sprintf("To continue learning, run:\n  %s\nTo review only the home changes, run:\n  %s",
		RelearnCommand(agentName), ReviewCommand(agentName))
}

// StartedLabel renders a session's start in local time, to the minute.
func StartedLabel(startedAt time.Time) string {
	return startedAt.Local().Format("2006-01-02 15:04")
}
