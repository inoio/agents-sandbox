package volume

import (
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// putAdoptionClaim seeds one claim directly in the root document. The writer
// that production adoption used was removed with identity adoption; the
// read-side registry stays for claims already recorded by 0.6–0.8.
func putAdoptionClaim(root *state.RootState, slug, agent, checkoutSlug, volume string) {
	if root.AdoptedHomeVolumes == nil {
		root.AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{}
	}
	root.AdoptedHomeVolumes[slug+"/"+agent] = state.AdoptedHomeVolume{
		CheckoutSlug: checkoutSlug,
		Volume:       volume,
	}
}

// TestRootStateAdoptedHomeVolumeRoundTrip pins that a claim survives the root
// state write under its legacy "<slug>/<agent>" identity and does not leak to
// another agent.
func TestRootStateAdoptedHomeVolumeRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		putAdoptionClaim(txn.State(), "widget-aaa", "opencode", "widget-bbb", "home-1")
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
	putAdoptionClaim(&root, "r", "opencode", "checkout-a", "vol-a")
	putAdoptionClaim(&root, "r", "pi", "checkout-a", "vol-b")
	putAdoptionClaim(&root, "r2", "opencode", "checkout-b", "vol-a")

	forgetAdoptedHomeVolume(&root, "checkout-a", "vol-a")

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

// TestAdoptionClaimIsIdempotentPerLegacyIdentity pins that a legacy
// identity holds one claim: a second claim replaces the first rather than
// adding a second entry.
func TestAdoptionClaimIsIdempotentPerLegacyIdentity(t *testing.T) {
	var root state.RootState
	putAdoptionClaim(&root, "legacy", "opencode", "checkout-a", "vol-a")
	putAdoptionClaim(&root, "legacy", "opencode", "checkout-b", "vol-b")

	if len(root.AdoptedHomeVolumes) != 1 {
		t.Fatalf("AdoptedHomeVolumes = %+v, want exactly one claim", root.AdoptedHomeVolumes)
	}
	claim, ok := AdoptedHomeVolume(&root, "legacy", "opencode")
	if !ok || claim.CheckoutSlug != "checkout-b" || claim.Volume != "vol-b" {
		t.Fatalf("claim = %+v (ok %v), want the second claim's values", claim, ok)
	}
}

// TestAdoptionClaimsAreSortedAndCarryTheLegacyKey pins that enumeration returns
// the legacy identity (the map key) alongside the claim in a deterministic
// order, independent of insertion order.
func TestAdoptionClaimsAreSortedAndCarryTheLegacyKey(t *testing.T) {
	var root state.RootState
	putAdoptionClaim(&root, "b", "pi", "checkout-b", "vol-b")
	putAdoptionClaim(&root, "a", "opencode", "checkout-a", "vol-a")
	putAdoptionClaim(&root, "a", "pi", "checkout-a", "vol-a-pi")

	claims := AdoptionClaims(&root)
	want := []AdoptionClaim{
		{Slug: "a", Agent: "opencode", CheckoutSlug: "checkout-a", Volume: "vol-a"},
		{Slug: "a", Agent: "pi", CheckoutSlug: "checkout-a", Volume: "vol-a-pi"},
		{Slug: "b", Agent: "pi", CheckoutSlug: "checkout-b", Volume: "vol-b"},
	}
	if len(claims) != len(want) {
		t.Fatalf("AdoptionClaims = %+v, want %+v", claims, want)
	}
	for i := range want {
		if claims[i] != want[i] {
			t.Errorf("AdoptionClaims[%d] = %+v, want %+v", i, claims[i], want[i])
		}
	}
}

// TestCompareAdoptionClaimsIsATotalOrder pins the comparator directly in both
// directions: a malformed claim sorts after a well-formed one, the slug/agent
// tie-breaks order well-formed claims, and two malformed claims order by checkout
// then volume so the unstable sort is still deterministic.
func TestCompareAdoptionClaimsIsATotalOrder(t *testing.T) {
	wellFormed := AdoptionClaim{Slug: "a", Agent: "pi"}
	malformed := AdoptionClaim{CheckoutSlug: "checkout", Volume: "volume", Malformed: true}
	if got := compareAdoptionClaims(wellFormed, malformed); got >= 0 {
		t.Errorf("well-formed vs malformed = %d, want < 0", got)
	}
	if got := compareAdoptionClaims(malformed, wellFormed); got <= 0 {
		t.Errorf("malformed vs well-formed = %d, want > 0", got)
	}
	if got := compareAdoptionClaims(
		AdoptionClaim{Slug: "a", Agent: "opencode"},
		AdoptionClaim{Slug: "a", Agent: "pi"},
	); got >= 0 {
		t.Errorf("opencode vs pi = %d, want < 0", got)
	}
	if got := compareAdoptionClaims(AdoptionClaim{Slug: "a"}, AdoptionClaim{Slug: "b"}); got >= 0 {
		t.Errorf("a vs b = %d, want < 0", got)
	}

	malformedByCheckout := AdoptionClaim{CheckoutSlug: "a", Volume: "vol-z", Malformed: true}
	malformedByVolume := AdoptionClaim{CheckoutSlug: "b", Volume: "vol-a", Malformed: true}
	if got := compareAdoptionClaims(malformedByCheckout, malformedByVolume); got >= 0 {
		t.Errorf("malformed checkout a vs b = %d, want < 0", got)
	}
	if got := compareAdoptionClaims(malformedByVolume, malformedByCheckout); got <= 0 {
		t.Errorf("malformed checkout b vs a = %d, want > 0", got)
	}
	if got := compareAdoptionClaims(
		AdoptionClaim{CheckoutSlug: "a", Volume: "vol-a", Malformed: true},
		AdoptionClaim{CheckoutSlug: "a", Volume: "vol-b", Malformed: true},
	); got >= 0 {
		t.Errorf("malformed volume vol-a vs vol-b = %d, want < 0", got)
	}
}

// TestAdoptionClaimsTotalOrder pins that several malformed claims, which name no
// identity, still come out in one fixed order across repeated enumerations of an
// unordered map.
func TestAdoptionClaimsTotalOrder(t *testing.T) {
	root := state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"no-separator-c": {CheckoutSlug: "checkout-c", Volume: "vol-c"},
			"no-separator-b": {CheckoutSlug: "checkout-b", Volume: "vol-b"},
			"no-separator-a": {CheckoutSlug: "checkout-a", Volume: "vol-a"},
		},
	}
	want := []AdoptionClaim{
		{CheckoutSlug: "checkout-a", Volume: "vol-a", Malformed: true},
		{CheckoutSlug: "checkout-b", Volume: "vol-b", Malformed: true},
		{CheckoutSlug: "checkout-c", Volume: "vol-c", Malformed: true},
	}
	for range 20 {
		if claims := AdoptionClaims(&root); !slices.Equal(claims, want) {
			t.Fatalf("AdoptionClaims = %+v, want %+v", claims, want)
		}
	}
}

// TestAdoptionClaimsSurfacesAMalformedKey pins that a key without the
// "<slug>/<agent>" separator is reported as malformed, carrying its checkout and
// volume, rather than dropped: a consumer must fail closed instead of treating a
// corrupt claim as absent. Well-formed claims keep their slug-then-agent order.
func TestAdoptionClaimsSurfacesAMalformedKey(t *testing.T) {
	root := state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"no-separator": {CheckoutSlug: "checkout", Volume: "volume"},
			"b/pi":         {CheckoutSlug: "checkout-b", Volume: "vol-b"},
			"a/opencode":   {CheckoutSlug: "checkout-a", Volume: "vol-a"},
		},
	}
	want := []AdoptionClaim{
		{Slug: "a", Agent: "opencode", CheckoutSlug: "checkout-a", Volume: "vol-a"},
		{Slug: "b", Agent: "pi", CheckoutSlug: "checkout-b", Volume: "vol-b"},
		{CheckoutSlug: "checkout", Volume: "volume", Malformed: true},
	}
	if claims := AdoptionClaims(&root); !slices.Equal(claims, want) {
		t.Fatalf("AdoptionClaims = %+v, want %+v", claims, want)
	}
}

// TestRemoveAdoptionClaimRemovesOnlyTheNamedClaim pins that removal targets the
// reconstructed legacy identity and reports whether the claim was present.
func TestRemoveAdoptionClaimRemovesOnlyTheNamedClaim(t *testing.T) {
	var root state.RootState
	putAdoptionClaim(&root, "a", "opencode", "checkout-a", "vol-a")
	putAdoptionClaim(&root, "b", "pi", "checkout-b", "vol-b")

	if !RemoveAdoptionClaim(&root, AdoptionClaim{Slug: "a", Agent: "opencode"}) {
		t.Fatal("RemoveAdoptionClaim = false for a present claim")
	}
	if _, ok := AdoptedHomeVolume(&root, "a", "opencode"); ok {
		t.Error("the named claim was not removed")
	}
	if _, ok := AdoptedHomeVolume(&root, "b", "pi"); !ok {
		t.Error("another claim was removed")
	}
	if RemoveAdoptionClaim(&root, AdoptionClaim{Slug: "absent", Agent: "pi"}) {
		t.Error("RemoveAdoptionClaim = true for an absent claim")
	}
}

// TestAdoptionClaimRunsInsideAnOpenRootTransaction pins that the claim
// is a pure document function. The former adoption called it inside an open
// state.WithRootState closure, where a second flock of the root lock would
// deadlock.
func TestAdoptionClaimRunsInsideAnOpenRootTransaction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		putAdoptionClaim(txn.State(), "legacy", "opencode", "checkout-a", "vol-a")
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
