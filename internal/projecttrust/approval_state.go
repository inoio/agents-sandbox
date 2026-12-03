package projecttrust

import "github.com/inoio/agents-sandbox/internal/sandbox/state"

// approvedProjectLayer returns the approval recorded for a checkout. It reads
// the given root document directly: every caller holds it under an open
// state.WithRootState closure, whose lock is not reentrant.
func approvedProjectLayer(root *state.RootState, checkoutSlug string) (state.ApprovedProjectLayer, bool) {
	approval, ok := root.ProjectTrust[checkoutSlug]
	return approval, ok
}

// approveProjectLayer records a checkout's approval in the given root document,
// replacing any earlier one. The caller commits through its root transaction.
func approveProjectLayer(root *state.RootState, checkoutSlug string, approval state.ApprovedProjectLayer) {
	if root.ProjectTrust == nil {
		root.ProjectTrust = map[string]state.ApprovedProjectLayer{}
	}
	root.ProjectTrust[checkoutSlug] = approval
}
