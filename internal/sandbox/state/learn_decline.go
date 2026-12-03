package state

import "time"

// LearnDecline is one declined learn-mode finding, remembered so the applier
// does not re-prompt for it. It is keyed on the finding's evidence hash, so the
// finding is proposed again as soon as the evidence changes (more destinations,
// a different count), and it never records the finding's proposed write.
//
//exhaustruct:ignore
type LearnDecline struct {
	EvidenceHash string    `yaml:"evidence_hash"`
	At           time.Time `yaml:"at"`
}
