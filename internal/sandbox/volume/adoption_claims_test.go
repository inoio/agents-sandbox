package volume

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// TestRootStateAdoptedHomeVolumeRoundTrip pins that a claim survives the root
// state write under its legacy "<slug>/<agent>" identity and does not leak to
// another agent.
func TestRootStateAdoptedHomeVolumeRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		ClaimAdoptedHomeVolume(txn.State(), "widget-aaa", "opencode", "widget-bbb", "home-1")
		return txn.Commit()
	}); err != nil {
		t.Fatalf("seed claim: %v", err)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	claim, ok := AdoptedHomeVolume(root, "widget-aaa", "opencode")
	if !ok || claim.CheckoutSlug != "widget-bbb" || claim.Volume != "home-1" {
		t.Fatalf("claim = %+v (ok %v)", claim, ok)
	}
	if _, ok := AdoptedHomeVolume(root, "widget-aaa", "pi"); ok {
		t.Error("claim leaked across agents")
	}
}

// TestRootStateForgetAdoptedHomeVolumeMatchesCheckoutAndVolume pins that
// forgetting removes only the claims naming both the checkout and the volume.
func TestRootStateForgetAdoptedHomeVolumeMatchesCheckoutAndVolume(t *testing.T) {
	var root state.RootState
	ClaimAdoptedHomeVolume(&root, "r", "opencode", "checkout-a", "vol-a")
	ClaimAdoptedHomeVolume(&root, "r", "pi", "checkout-a", "vol-b")
	ClaimAdoptedHomeVolume(&root, "r2", "opencode", "checkout-b", "vol-a")

	ForgetAdoptedHomeVolume(&root, "checkout-a", "vol-a")

	if _, ok := AdoptedHomeVolume(&root, "r", "opencode"); ok {
		t.Error("matching claim not removed")
	}
	if _, ok := AdoptedHomeVolume(&root, "r", "pi"); !ok {
		t.Error("another agent's claim of the same checkout removed")
	}
	if _, ok := AdoptedHomeVolume(&root, "r2", "opencode"); !ok {
		t.Error("the same volume under another checkout removed")
	}
}

// TestClaimAdoptedHomeVolumeIsIdempotentPerLegacyIdentity pins that a legacy
// identity holds one claim: a second claim replaces the first rather than
// adding a second entry.
func TestClaimAdoptedHomeVolumeIsIdempotentPerLegacyIdentity(t *testing.T) {
	var root state.RootState
	ClaimAdoptedHomeVolume(&root, "legacy", "opencode", "checkout-a", "vol-a")
	ClaimAdoptedHomeVolume(&root, "legacy", "opencode", "checkout-b", "vol-b")

	if len(root.AdoptedHomeVolumes) != 1 {
		t.Fatalf("AdoptedHomeVolumes = %+v, want exactly one claim", root.AdoptedHomeVolumes)
	}
	claim, ok := AdoptedHomeVolume(&root, "legacy", "opencode")
	if !ok || claim.CheckoutSlug != "checkout-b" || claim.Volume != "vol-b" {
		t.Fatalf("claim = %+v (ok %v), want the second claim's values", claim, ok)
	}
}

// TestClaimAdoptedHomeVolumeRunsInsideAnOpenRootTransaction pins that the claim
// is a pure document function. Adoption calls it inside an open
// state.WithRootState closure, where a second flock of the root lock would
// deadlock.
func TestClaimAdoptedHomeVolumeRunsInsideAnOpenRootTransaction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		ClaimAdoptedHomeVolume(txn.State(), "legacy", "opencode", "checkout-a", "vol-a")
		return txn.Commit()
	}); err != nil {
		t.Fatalf("claim inside an open root transaction: %v", err)
	}

	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	claim, ok := AdoptedHomeVolume(root, "legacy", "opencode")
	if !ok || claim.CheckoutSlug != "checkout-a" || claim.Volume != "vol-a" {
		t.Fatalf("claim = %+v (ok %v)", claim, ok)
	}
}
