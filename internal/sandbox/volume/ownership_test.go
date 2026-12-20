package volume

import (
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

func TestScopeOwnership(t *testing.T) {
	scope := Scope{Slugs: map[string]struct{}{"checkout": {}}, Agent: "opencode"}
	if !scope.OwnsSlug("checkout") || scope.OwnsSlug("other") {
		t.Error("OwnsSlug mismatch")
	}
	if !scope.OwnsKey(state.Key{Slug: "checkout", Agent: "opencode"}) ||
		scope.OwnsKey(state.Key{Slug: "checkout", Agent: "pi"}) {
		t.Error("OwnsKey mismatch")
	}
	if !scope.OwnsClaim(AdoptionClaim{Slug: "legacy", Agent: "opencode", CheckoutSlug: "checkout"}) {
		t.Error("OwnsClaim must match the checkout slug, not the legacy slug")
	}
	if scope.OwnsClaim(AdoptionClaim{Slug: "checkout", Agent: "opencode", CheckoutSlug: "other"}) {
		t.Error("OwnsClaim matched the legacy slug instead of the checkout slug")
	}
	allAgents := Scope{Slugs: map[string]struct{}{"checkout": {}}}
	if !allAgents.OwnsKey(state.Key{Slug: "checkout"}) ||
		!allAgents.OwnsClaim(AdoptionClaim{Slug: "legacy", Agent: "pi", CheckoutSlug: "checkout"}) {
		t.Error("empty Agent must match every agent")
	}
}

func TestVolumeOwnershipClassifiesOwners(t *testing.T) {
	stateKey := state.Key{Slug: "proj", Agent: "opencode"}
	claimKey := state.Key{Slug: "checkout", Agent: "pi"}
	var root state.RootState
	root.AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{
		"legacy/pi":          {CheckoutSlug: "checkout", Volume: "vol-shared"},
		"no-separator":       {CheckoutSlug: "checkout", Volume: "vol-malformed"},
		"no-checkout/pi":     {CheckoutSlug: "", Volume: "vol-nocheckout"},
		"no-volume/opencode": {CheckoutSlug: "checkout", Volume: ""},
	}
	references := map[string][]state.Key{
		"vol-shared":    {stateKey},
		"vol-stateonly": {stateKey},
	}
	ownership := NewVolumeOwnership(references, &root)

	t.Run("state reference", func(t *testing.T) {
		owners := ownership.OwnersOf("vol-stateonly")
		if len(owners) != 1 || owners[0].Kind != OwnerState || owners[0].Key != stateKey {
			t.Fatalf("OwnersOf = %+v, want one state owner", owners)
		}
		if got := ownership.AttributionKeys("vol-stateonly"); len(got) != 1 || got[0] != stateKey {
			t.Fatalf("AttributionKeys = %v, want [%v]", got, stateKey)
		}
		scope := Scope{Slugs: map[string]struct{}{"proj": {}}, Agent: "opencode"}
		owned, elsewhere := ownership.SplitByScope("vol-stateonly", scope)
		if len(owned) != 1 || len(elsewhere) != 0 {
			t.Fatalf("SplitByScope = (%+v, %+v), want only owned", owned, elsewhere)
		}
	})

	t.Run("well-formed claim", func(t *testing.T) {
		owners := ownership.OwnersOf("vol-claimonly")
		if len(owners) != 0 {
			t.Fatalf("unexpected owners for unregistered volume: %+v", owners)
		}
		owners = ownership.OwnersOf("vol-shared")
		// vol-shared carries both the state reference and the claim.
		if len(owners) != 2 || owners[0].Kind != OwnerState || owners[1].Kind != OwnerAdoptionClaim {
			t.Fatalf("OwnersOf(vol-shared) = %+v, want state then claim", owners)
		}
		if got := ownership.AttributionKeys("vol-shared"); len(got) != 2 ||
			got[0] != claimKey || got[1] != stateKey {
			t.Fatalf("AttributionKeys = %v, want [%v %v]", got, claimKey, stateKey)
		}
		if owners[1].Key != claimKey {
			t.Errorf("claim owner key = %v, want checkout key %v", owners[1].Key, claimKey)
		}
		if !strings.Contains(owners[1].Label(), "checkout/pi") {
			t.Errorf("claim label = %q, want checkout identity", owners[1].Label())
		}
	})

	t.Run("malformed and checkout-less claims fail closed", func(t *testing.T) {
		for _, name := range []string{"vol-malformed", "vol-nocheckout"} {
			owners := ownership.OwnersOf(name)
			if len(owners) != 1 || owners[0].Kind != OwnerMalformedClaim {
				t.Fatalf("%s OwnersOf = %+v, want one malformed owner", name, owners)
			}
			if got := ownership.AttributionKeys(name); len(got) != 0 {
				t.Errorf("%s AttributionKeys = %v, want none", name, got)
			}
			scope := Scope{Slugs: map[string]struct{}{"checkout": {}, "legacy": {}, "no-checkout": {}}}
			owned, elsewhere := ownership.SplitByScope(name, scope)
			if len(owned) != 0 || len(elsewhere) != 1 {
				t.Errorf("%s SplitByScope = (%+v, %+v), want only elsewhere", name, owned, elsewhere)
			}
			if !strings.Contains(owners[0].Label(), "malformed") {
				t.Errorf("%s label = %q, want malformed marker", name, owners[0].Label())
			}
		}
		if owners := ownership.OwnersOf("no-volume"); len(owners) != 0 {
			t.Errorf("empty-volume claim owns %+v, want nothing", owners)
		}
	})

	t.Run("in-scope owner plus outside owner puts volume elsewhere", func(t *testing.T) {
		scope := Scope{Slugs: map[string]struct{}{"proj": {}}, Agent: "opencode"}
		owned, elsewhere := ownership.SplitByScope("vol-shared", scope)
		if len(owned) != 1 || len(elsewhere) != 1 {
			t.Fatalf("SplitByScope = (%+v, %+v), want state owned and claim elsewhere", owned, elsewhere)
		}
		if elsewhere[0].Kind != OwnerAdoptionClaim || elsewhere[0].Key != claimKey {
			t.Errorf("elsewhere = %+v, want the outside claim %v", elsewhere, claimKey)
		}
	})
}

func TestLoadVolumeOwnershipReadsPendingRecoveryAndClaims(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "pending", Agent: "opencode"}
	if err := state.WithHomeState(key, func(cur *state.HomeState, exists bool) (bool, error) {
		cur.RecoveredHomeVolume = "vol-pending"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		txn.State().AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{
			"legacy/opencode": {CheckoutSlug: "checkout", Volume: "vol-pending"},
		}
		return txn.Commit()
	}); err != nil {
		t.Fatalf("seed root state: %v", err)
	}

	ownership, err := LoadVolumeOwnership()
	if err != nil {
		t.Fatalf("LoadVolumeOwnership: %v", err)
	}
	owners := ownership.OwnersOf("vol-pending")
	if len(owners) != 2 || owners[0].Kind != OwnerState || owners[1].Kind != OwnerAdoptionClaim {
		t.Fatalf("OwnersOf = %+v, want pending state ref and claim", owners)
	}
	if owners[0].Key != key {
		t.Errorf("state owner = %v, want %v", owners[0].Key, key)
	}
}
