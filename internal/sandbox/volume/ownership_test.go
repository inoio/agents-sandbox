package volume

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

func TestScopeOwnership(t *testing.T) {
	scope := Scope{Slugs: map[string]struct{}{"checkout": {}}, Agent: "opencode"}
	if !scope.OwnsSlug("checkout") || scope.OwnsSlug("other") {
		t.Error("OwnsSlug mismatch")
	}
	if !scope.OwnsKey(state.Key{Slug: "checkout", Agent: "opencode"}) ||
		scope.OwnsKey(state.Key{Slug: "checkout", Agent: "pi"}) ||
		scope.OwnsKey(state.Key{Slug: "other", Agent: "opencode"}) {
		t.Error("OwnsKey mismatch")
	}
	if !scope.OwnsClaim(AdoptionClaim{Slug: "legacy", Agent: "opencode", CheckoutSlug: "checkout"}) {
		t.Error("OwnsClaim must match the checkout slug, not the legacy slug")
	}
	if scope.OwnsClaim(AdoptionClaim{Slug: "checkout", Agent: "opencode", CheckoutSlug: "other"}) {
		t.Error("OwnsClaim matched the legacy slug instead of the checkout slug")
	}
	if scope.OwnsClaim(AdoptionClaim{Slug: "legacy", Agent: "pi", CheckoutSlug: "checkout"}) {
		t.Error("OwnsClaim must not match another agent's claim")
	}
	if scope.OwnsClaim(AdoptionClaim{
		Slug:         "legacy",
		Agent:        "opencode",
		CheckoutSlug: "checkout",
		Malformed:    true,
	}) {
		t.Error("OwnsClaim must never own a malformed claim")
	}
	allAgents := Scope{Slugs: map[string]struct{}{"checkout": {}}}
	if !allAgents.OwnsKey(state.Key{Slug: "checkout"}) ||
		!allAgents.OwnsKey(state.Key{Slug: "checkout", Agent: "opencode"}) ||
		!allAgents.OwnsClaim(AdoptionClaim{Slug: "legacy", Agent: "pi", CheckoutSlug: "checkout"}) {
		t.Error("empty Agent must match every agent")
	}
	emptySlugScope := Scope{Slugs: map[string]struct{}{"": {}}}
	if emptySlugScope.OwnsClaim(AdoptionClaim{Agent: "opencode"}) {
		t.Error("OwnsClaim must never own a checkout-less claim")
	}
}

func TestOwnerLabels(t *testing.T) {
	cases := []struct {
		name  string
		owner Owner
		want  string
	}{
		{
			name:  "state key with agent",
			owner: Owner{Kind: OwnerState, Key: state.Key{Slug: "proj", Agent: "opencode"}},
			want:  "proj/opencode",
		},
		{
			name:  "legacy state key without agent",
			owner: Owner{Kind: OwnerState, Key: state.Key{Slug: "proj"}},
			want:  "proj",
		},
		{
			name:  "adoption claim checkout key",
			owner: Owner{Kind: OwnerAdoptionClaim, Key: state.Key{Slug: "checkout", Agent: "pi"}},
			want:  "checkout/pi",
		},
		{
			name:  "malformed claim",
			owner: Owner{Kind: OwnerMalformedClaim},
			want:  "malformed adoption claim",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.owner.Label(); got != tc.want {
				t.Errorf("Label() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompareOwnersOrdersEveryField(t *testing.T) {
	sign := func(n int) int {
		switch {
		case n < 0:
			return -1
		case n > 0:
			return 1
		default:
			return 0
		}
	}
	key := state.Key{Slug: "same", Agent: "opencode"}
	cases := []struct {
		name string
		a, b Owner
		want int
	}{
		{
			name: "kind differs",
			a:    Owner{Kind: OwnerState, Key: key},
			b:    Owner{Kind: OwnerAdoptionClaim, Key: key},
			want: -1,
		},
		{
			name: "kind differs reverse",
			a:    Owner{Kind: OwnerAdoptionClaim, Key: key},
			b:    Owner{Kind: OwnerState, Key: key},
			want: 1,
		},
		{
			name: "key slug differs",
			a:    Owner{Kind: OwnerState, Key: state.Key{Slug: "a", Agent: "opencode"}},
			b:    Owner{Kind: OwnerState, Key: state.Key{Slug: "b", Agent: "opencode"}},
			want: -1,
		},
		{
			name: "key agent differs",
			a:    Owner{Kind: OwnerState, Key: state.Key{Slug: "same", Agent: "a"}},
			b:    Owner{Kind: OwnerState, Key: state.Key{Slug: "same", Agent: "b"}},
			want: -1,
		},
		{
			name: "claim slug differs",
			a:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Slug: "a"}},
			b:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Slug: "b"}},
			want: -1,
		},
		{
			name: "claim agent differs",
			a:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Agent: "a"}},
			b:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Agent: "b"}},
			want: -1,
		},
		{
			name: "claim checkout differs",
			a:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{CheckoutSlug: "a"}},
			b:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{CheckoutSlug: "b"}},
			want: -1,
		},
		{
			name: "claim volume differs",
			a:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Volume: "a"}},
			b:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Volume: "b"}},
			want: -1,
		},
		{
			name: "identical owners compare equal",
			a:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Volume: "same"}},
			b:    Owner{Kind: OwnerAdoptionClaim, Key: key, Claim: AdoptionClaim{Volume: "same"}},
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sign(compareOwners(tc.a, tc.b)); got != tc.want {
				t.Errorf("compareOwners = %d, want %d", got, tc.want)
			}
			if got := sign(compareOwners(tc.b, tc.a)); got != -tc.want {
				t.Errorf("reverse compareOwners = %d, want %d", got, -tc.want)
			}
		})
	}
}

func TestNewVolumeOwnershipSortsAndCompactsOwners(t *testing.T) {
	references := map[string][]state.Key{
		"vol-unsorted": {
			{Slug: "z", Agent: "opencode"},
			{Slug: "a", Agent: "opencode"},
			{Slug: "a", Agent: "opencode"},
		},
		"vol-second": {
			{Slug: "b"},
			{Slug: "a"},
		},
		"": {{Slug: "ignored", Agent: "opencode"}},
	}
	ownership := NewVolumeOwnership(references, nil, nil)

	if owners := ownership.OwnersOf(""); len(owners) != 0 {
		t.Errorf("empty-volume references own %+v, want nothing", owners)
	}
	wantUnsorted := []state.Key{
		{Slug: "a", Agent: "opencode"},
		{Slug: "z", Agent: "opencode"},
	}
	assertOwnerKeys := func(volume string, want []state.Key) {
		t.Helper()
		owners := ownership.OwnersOf(volume)
		if len(owners) != len(want) {
			t.Fatalf("%s owners = %+v, want %d sorted deduplicated owners", volume, owners, len(want))
		}
		for i, owner := range owners {
			if owner.Key != want[i] {
				t.Errorf("%s owner[%d] = %+v, want key %v", volume, i, owner, want[i])
			}
		}
	}
	assertOwnerKeys("vol-unsorted", wantUnsorted)
	assertOwnerKeys("vol-second", []state.Key{{Slug: "a"}, {Slug: "b"}})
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
	ownership := NewVolumeOwnership(references, nil, &root)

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
		if owners := ownership.OwnersOf(""); len(owners) != 0 {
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

func TestVolumeOwnershipAttributionKeysDeduplicateSharedKey(t *testing.T) {
	sharedKey := state.Key{Slug: "checkout", Agent: "opencode"}
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"checkout/opencode": {CheckoutSlug: "checkout", Volume: "vol-samekey"},
		},
	}
	ownership := NewVolumeOwnership(map[string][]state.Key{
		"vol-samekey": {sharedKey},
	}, nil, root)

	owners := ownership.OwnersOf("vol-samekey")
	if len(owners) != 2 || owners[0].Kind != OwnerState || owners[1].Kind != OwnerAdoptionClaim {
		t.Fatalf("OwnersOf(vol-samekey) = %+v, want state then claim", owners)
	}
	if owners[0].Key != sharedKey || owners[1].Key != sharedKey {
		t.Fatalf("owner keys = [%v %v], want both %v", owners[0].Key, owners[1].Key, sharedKey)
	}
	if got := ownership.AttributionKeys("vol-samekey"); len(got) != 1 || got[0] != sharedKey {
		t.Fatalf("AttributionKeys = %v, want [%v]", got, sharedKey)
	}
}

func TestSplitByScopeOutOfScopeStateAndOwnedClaim(t *testing.T) {
	stateKey := state.Key{Slug: "proj", Agent: "opencode"}
	claimKey := state.Key{Slug: "checkout", Agent: "pi"}
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"legacy/pi": {CheckoutSlug: "checkout", Volume: "vol-shared"},
		},
	}
	ownership := NewVolumeOwnership(map[string][]state.Key{
		"vol-state":  {stateKey},
		"vol-shared": {stateKey},
	}, nil, root)

	owned, elsewhere := ownership.SplitByScope("vol-state", Scope{
		Slugs: map[string]struct{}{"other": {}},
		Agent: "opencode",
	})
	if len(owned) != 0 || len(elsewhere) != 1 {
		t.Fatalf("SplitByScope = (%+v, %+v), want only elsewhere", owned, elsewhere)
	}
	if elsewhere[0].Kind != OwnerState || elsewhere[0].Key != stateKey {
		t.Errorf("elsewhere = %+v, want the outside state owner %v", elsewhere, stateKey)
	}

	owned, elsewhere = ownership.SplitByScope("vol-shared", Scope{
		Slugs: map[string]struct{}{"checkout": {}},
		Agent: "pi",
	})
	if len(owned) != 1 || len(elsewhere) != 1 {
		t.Fatalf("SplitByScope = (%+v, %+v), want claim owned and state elsewhere", owned, elsewhere)
	}
	if owned[0].Kind != OwnerAdoptionClaim || owned[0].Key != claimKey {
		t.Errorf("owned = %+v, want the in-scope claim %v", owned, claimKey)
	}
	if elsewhere[0].Kind != OwnerState || elsewhere[0].Key != stateKey {
		t.Errorf("elsewhere = %+v, want the outside state owner %v", elsewhere, stateKey)
	}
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

// TestVolumeOwnershipClassifiesARetainedReplacement pins the retained-keep
// kind: the state record is its own owner (a distinct label, attributed to its
// key, scoped like a state reference), and it does not merge with a state
// reference of the same name.
func TestVolumeOwnershipClassifiesARetainedReplacement(t *testing.T) {
	retainedKey := state.Key{Slug: "proj", Agent: "opencode"}
	ownership := NewVolumeOwnership(nil, map[string][]state.Key{
		"vol-retained": {retainedKey},
	}, nil)

	owners := ownership.OwnersOf("vol-retained")
	if len(owners) != 1 || owners[0].Kind != OwnerRetainedReplacement || owners[0].Key != retainedKey {
		t.Fatalf("OwnersOf = %+v, want one retained-replacement owner", owners)
	}
	if got := ownership.AttributionKeys("vol-retained"); len(got) != 1 || got[0] != retainedKey {
		t.Fatalf("AttributionKeys = %v, want [%v]", got, retainedKey)
	}
	if want := "proj/opencode (retained replacement)"; owners[0].Label() != want {
		t.Errorf("Label() = %q, want %q", owners[0].Label(), want)
	}
	inScope, elsewhere := ownership.SplitByScope("vol-retained", Scope{
		Slugs: map[string]struct{}{"proj": {}},
		Agent: "opencode",
	})
	if len(inScope) != 1 || len(elsewhere) != 0 {
		t.Fatalf("SplitByScope = (%+v, %+v), want only in-scope", inScope, elsewhere)
	}
	inScope, elsewhere = ownership.SplitByScope("vol-retained", Scope{
		Slugs: map[string]struct{}{"other": {}},
	})
	if len(inScope) != 0 || len(elsewhere) != 1 {
		t.Fatalf("SplitByScope = (%+v, %+v), want only elsewhere for another slug", inScope, elsewhere)
	}
}

// TestVolumeOwnershipKeepsAStateReferenceAndARetainedRecordApart pins the
// corrupt-state shape the guards must survive: a document that names the same
// volume as its home and its retained replacement lists both owners, so a
// removal guard still refuses it while prune keeps it.
func TestVolumeOwnershipKeepsAStateReferenceAndARetainedRecordApart(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	ownership := NewVolumeOwnership(
		map[string][]state.Key{"vol-doubled": {key}},
		map[string][]state.Key{"vol-doubled": {key}},
		nil,
	)
	owners := ownership.OwnersOf("vol-doubled")
	if len(owners) != 2 || owners[0].Kind != OwnerState || owners[1].Kind != OwnerRetainedReplacement {
		t.Fatalf("OwnersOf = %+v, want the state owner then the retained owner", owners)
	}
}

// TestLoadVolumeOwnershipReadsRetainedReplacements pins that the loaded
// snapshot surfaces a written retention record and nothing for a state without
// one.
func TestLoadVolumeOwnershipReadsRetainedReplacements(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "retained", Agent: "opencode"}
	if err := state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "recorded-vol"
		cur.RetainedHomeVolumes = []string{"vol-retained"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	ownership, err := LoadVolumeOwnership()
	if err != nil {
		t.Fatalf("LoadVolumeOwnership: %v", err)
	}
	retainedOwners := ownership.OwnersOf("vol-retained")
	if len(retainedOwners) != 1 || retainedOwners[0].Kind != OwnerRetainedReplacement {
		t.Fatalf("OwnersOf(vol-retained) = %+v, want one retained owner", retainedOwners)
	}
	if owners := ownership.OwnersOf("recorded-vol"); len(owners) != 1 || owners[0].Kind != OwnerState {
		t.Fatalf("OwnersOf(recorded-vol) = %+v, want exactly the state owner", owners)
	}
}

// TestOwnerLabelReportsAnUnknownKind pins the fail-closed label of an owner
// kind the current snapshot does not know (exhaustive over the four kinds
// keeps the switch complete at lint time; the default is the net for a kind a
// newer binary introduced), instead of panicking or mis-attributing it.
func TestOwnerLabelReportsAnUnknownKind(t *testing.T) {
	unknown := Owner{Kind: OwnerKind(99), Key: state.Key{Slug: "proj", Agent: "opencode"}}
	if got := unknown.Label(); got != "unknown owner kind" {
		t.Errorf("Label() = %q, want the unknown-owner marker", got)
	}
}

func TestLoadVolumeOwnershipFailsClosedOnUnreadableInputs(t *testing.T) {
	t.Run("corrupt project state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "corrupt", Agent: "opencode"}
		if err := os.MkdirAll(state.KeyDir(key), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(
			filepath.Join(state.KeyDir(key), "state.yaml"),
			[]byte("home_volume: ["),
			0o600,
		); err != nil {
			t.Fatalf("write corrupt state: %v", err)
		}
		_, err := LoadVolumeOwnership()
		if err == nil || !strings.Contains(err.Error(), "scan project state references") {
			t.Fatalf("LoadVolumeOwnership() error = %v, want the reference scan error", err)
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("LoadVolumeOwnership() error = %v, want the scan cause wrapped", err)
		}
	})

	t.Run("corrupt root state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		root := configpaths.Get().UserStateDir()
		if err := os.WriteFile(filepath.Join(root, "state.yaml"), []byte("schema: [not-valid"), 0o600); err != nil {
			t.Fatalf("write corrupt root state: %v", err)
		}
		_, err := LoadVolumeOwnership()
		if err == nil || !strings.Contains(err.Error(), "read root state") {
			t.Fatalf("LoadVolumeOwnership() error = %v, want the root state error", err)
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("LoadVolumeOwnership() error = %v, want the root-state cause wrapped", err)
		}
	})
}
