package learnapply

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// recordLearnDecline remembers that the user declined the finding whose
// evidence hashes to evidenceHash for the given repo slug. It is idempotent:
// recording an already-recorded hash keeps the original entry (and its
// timestamp) and writes nothing.
func recordLearnDecline(slug, evidenceHash string) error {
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		if learnDeclinedFor(txn.State(), slug, evidenceHash) {
			return nil
		}
		addLearnDecline(txn.State(), slug, state.LearnDecline{EvidenceHash: evidenceHash, At: time.Now().UTC()})
		return txn.Commit()
	})
	return err
}

// learnDeclined reports whether the finding whose evidence hashes to
// evidenceHash was already declined for the given repo slug. A missing
// document, slug, or hash reports false: an unrecorded finding is proposed.
func learnDeclined(slug, evidenceHash string) (bool, error) {
	var declined bool
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		declined = learnDeclinedFor(txn.State(), slug, evidenceHash)
		return nil
	})
	if err != nil {
		return false, err
	}
	return declined, nil
}

// learnDeclinedFor reports whether slug already holds a decline for
// evidenceHash in root.
func learnDeclinedFor(root *state.RootState, slug, evidenceHash string) bool {
	for _, decline := range root.LearnDeclines[slug] {
		if decline.EvidenceHash == evidenceHash {
			return true
		}
	}
	return false
}

// addLearnDecline appends a decline to the slug's record in root, initializing
// the registry if nil.
func addLearnDecline(root *state.RootState, slug string, decline state.LearnDecline) {
	if root.LearnDeclines == nil {
		root.LearnDeclines = map[string][]state.LearnDecline{}
	}
	root.LearnDeclines[slug] = append(root.LearnDeclines[slug], decline)
}
