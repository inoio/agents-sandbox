package firstrun

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// firstRunKey keys a first-run record by repo slug and agent name; neither
// contains "/", so the join is unambiguous.
func firstRunKey(slug, agentName string) string { return slug + "/" + agentName }

// firstRun returns the record for the key and whether it is present.
func firstRun(root *state.RootState, slug, agentName string) (state.FirstRunRecord, bool) {
	record, ok := root.FirstRuns[firstRunKey(slug, agentName)]
	return record, ok
}

// setFirstRun records the key's decision, initializing the registry if nil. A
// new record replaces the old one for the same key.
func setFirstRun(root *state.RootState, slug, agentName string, record state.FirstRunRecord) {
	if root.FirstRuns == nil {
		root.FirstRuns = map[string]state.FirstRunRecord{}
	}
	root.FirstRuns[firstRunKey(slug, agentName)] = record
}

// recordFirstRun remembers how the first run for the given repo slug and agent
// resolved. It is idempotent per key: recording again replaces the stored
// record, so the latest decision and its source hash are the ones persisted. A
// zero record.At is stamped from the launcher clock in UTC.
func recordFirstRun(slug, agentName string, record state.FirstRunRecord) error {
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		if record.At.IsZero() {
			record.At = time.Now().UTC()
		}
		setFirstRun(txn.State(), slug, agentName, record)
		return txn.Commit()
	})
	return err
}

// ReadFirstRun returns the recorded first-run outcome for the given repo slug
// and agent. A missing document or key reports (zero, false, nil): the first run
// has not been resolved yet.
func ReadFirstRun(slug, agentName string) (state.FirstRunRecord, bool, error) {
	var (
		record  state.FirstRunRecord
		present bool
	)
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		record, present = firstRun(txn.State(), slug, agentName)
		return nil
	})
	if err != nil {
		return state.FirstRunRecord{}, false, err
	}
	return record, present, nil
}
