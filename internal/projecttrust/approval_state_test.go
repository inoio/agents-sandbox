package projecttrust

import (
	"reflect"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// TestApprovedProjectLayerRoundTripsPerCheckout pins that an approval is kept
// per checkout and survives the root state write, next to the fields the
// approval does not own.
func TestApprovedProjectLayerRoundTripsPerCheckout(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	approval := state.ApprovedProjectLayer{
		Digest: "abc",
		Inputs: []state.TrustedInput{
			{Path: "/repo/.agents-sandbox/config.yaml", Kind: "launcher config", Entries: []string{`memory: "8G"`}},
		},
	}
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		txn.State().AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{
			"x/opencode": {CheckoutSlug: "c", Volume: "v"},
		}
		approveProjectLayer(txn.State(), "checkout-a", approval)
		return txn.Commit()
	})
	if err != nil {
		t.Fatalf("seed and approve: %v", err)
	}

	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	got, ok := approvedProjectLayer(root, "checkout-a")
	if !ok || !reflect.DeepEqual(got, approval) {
		t.Errorf("approvedProjectLayer(checkout-a) = %+v, %v; want %+v", got, ok, approval)
	}
	if _, ok := approvedProjectLayer(root, "checkout-b"); ok {
		t.Error("another checkout reads an approval it never had")
	}
	if len(root.AdoptedHomeVolumes) != 1 {
		t.Errorf("the approval write dropped another root field: %+v", root.AdoptedHomeVolumes)
	}
}

// TestApproveProjectLayerRunsInsideAnOpenRootTransaction pins that the two
// accessors are pure document functions. projecttrust calls them inside an open
// state.WithRootState closure, where a second flock of the root lock would
// deadlock.
func TestApproveProjectLayerRunsInsideAnOpenRootTransaction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	approval := state.ApprovedProjectLayer{Digest: "abc"}
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		approveProjectLayer(txn.State(), "checkout-a", approval)
		return txn.Commit()
	})
	if err != nil {
		t.Fatalf("approve inside an open root transaction: %v", err)
	}

	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if got, ok := approvedProjectLayer(root, "checkout-a"); !ok || !reflect.DeepEqual(got, approval) {
		t.Errorf("approvedProjectLayer(checkout-a) = %+v, %v; want %+v", got, ok, approval)
	}
}
