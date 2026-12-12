package state

// LearnBaselineState records how the run-start managed config was captured.
// The zero value means no baseline was recorded — a record written before this
// field existed (a legacy or partially upgraded state), or one that carries an
// explicit "capture never ran" marker — so it never reads as a verified empty
// baseline. A crash inside capture leaves no record at all.
type LearnBaselineState string

const (
	LearnBaselineMissing      LearnBaselineState = ""             // zero value
	LearnBaselineEmpty        LearnBaselineState = "empty"        // verified no launcher content
	LearnBaselinePresent      LearnBaselineState = "present"      // a sanitized snapshot is recorded
	LearnBaselineUnrecordable LearnBaselineState = "unrecordable" // capture refused to persist a credential
)
