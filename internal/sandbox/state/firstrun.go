package state

import "time"

// FirstRunChoice is what a first run decided, so it does not nag again for the
// same host config.
type FirstRunChoice string

const (
	// FirstRunLearned records that a learning path was chosen.
	FirstRunLearned FirstRunChoice = "learned"
	// FirstRunManual records that the user chose to configure it themselves.
	FirstRunManual FirstRunChoice = "manual"
	// FirstRunDismissed records that the run deferred the decision.
	FirstRunDismissed FirstRunChoice = "dismissed"
)

// FirstRunRecord is one recorded first-run outcome, keyed on the host config it
// was made against: a changed source hash re-arms the prompt.
//
//exhaustruct:ignore
type FirstRunRecord struct {
	Choice     FirstRunChoice `yaml:"choice"`
	SourceHash string         `yaml:"source_hash"`
	At         time.Time      `yaml:"at"`
}
