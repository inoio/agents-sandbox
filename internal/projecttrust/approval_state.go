package projecttrust

import "github.com/inoio/agents-sandbox/internal/sandbox/state"

// approvedProjectLayer returns the approval recorded for a checkout. It reads
// the given root document directly: a caller may pass either a snapshot from
// state.ReadRootState or the document of an open root transaction, and the
// function never opens a transaction of its own (flock is not reentrant).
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

// approvedGroupLayer returns the approval recorded for a project group's config
// dir. The caller passes the canonical dir; the approval map is keyed by it.
func approvedGroupLayer(root *state.RootState, groupDir string) (state.ApprovedProjectLayer, bool) {
	approval, ok := root.GroupTrust[groupDir]
	return approval, ok
}

// approveGroupLayer records a project group's approval in the given root
// document, replacing any earlier one. The caller commits through its root
// transaction.
func approveGroupLayer(root *state.RootState, groupDir string, approval state.ApprovedProjectLayer) {
	if root.GroupTrust == nil {
		root.GroupTrust = map[string]state.ApprovedProjectLayer{}
	}
	root.GroupTrust[groupDir] = approval
}
