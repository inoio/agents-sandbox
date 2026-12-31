package volume

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// Scope selects project artifacts by slug set and optional agent. An empty
// Agent matches every agent, including a legacy agent-less key and claim.
type Scope struct {
	Slugs map[string]struct{}
	Agent string
}

// OwnsSlug reports whether slug is in the scope.
func (s Scope) OwnsSlug(slug string) bool {
	_, ok := s.Slugs[slug]
	return ok
}

// OwnsKey reports whether a project/agent key falls in the scope.
func (s Scope) OwnsKey(k state.Key) bool {
	return s.OwnsSlug(k.Slug) && (s.Agent == "" || s.Agent == k.Agent)
}

// OwnsClaim reports whether an adoption claim belongs to the scope. A claim is
// owned by its checkout slug, never by the legacy slug it is keyed under; a
// malformed or checkout-less claim belongs to no scope.
func (s Scope) OwnsClaim(c AdoptionClaim) bool {
	if c.Malformed || c.CheckoutSlug == "" {
		return false
	}
	return s.OwnsSlug(c.CheckoutSlug) && (s.Agent == "" || s.Agent == c.Agent)
}

// OwnerKind classifies one recorded pointer to a home volume.
type OwnerKind int

const (
	// OwnerState is a project state file naming the volume, settled or pending recovery.
	OwnerState OwnerKind = iota
	// OwnerAdoptionClaim is a well-formed root-state adoption claim naming the volume.
	OwnerAdoptionClaim
	// OwnerMalformedClaim is an adoption claim that names no attributable owner
	// (malformed registry key or empty checkout slug); it fails closed.
	OwnerMalformedClaim
	// OwnerRetainedReplacement is a state record naming a kept edit replacement
	// the project retains until release: volume prune and the ownership guards
	// see it, but it is not the project's home volume, and `volume remove` is
	// how the record is released.
	OwnerRetainedReplacement
)

// Owner is one recorded pointer to a home volume.
type Owner struct {
	Kind  OwnerKind
	Key   state.Key // state key, or the claim's checkout key
	Claim AdoptionClaim
}

// Label renders the owner for warnings and refusal messages: a state key or
// claim checkout identity as "slug/agent" (or "slug" for a legacy state key),
// a retained-replacement record marked as such, a malformed marker for
// un-attributable claims, and an unknown marker for a kind neither this
// snapshot nor this binary knows.
func (o Owner) Label() string {
	switch o.Kind {
	case OwnerState, OwnerAdoptionClaim:
		return formatOwnerKey(o.Key)
	case OwnerRetainedReplacement:
		return formatOwnerKey(o.Key) + " (retained replacement)"
	case OwnerMalformedClaim:
		return "malformed adoption claim"
	default:
		return "unknown owner kind"
	}
}

func formatOwnerKey(k state.Key) string {
	if k.Agent == "" {
		return k.Slug
	}
	return fmt.Sprintf("%s/%s", k.Slug, k.Agent)
}

// VolumeOwnership is a snapshot of every recorded pointer to a home volume:
// project state references, well-formed adoption claims, malformed claims, and
// retained replacement records.
type VolumeOwnership struct {
	owners map[string][]Owner
}

// LoadVolumeOwnership reads project state references, retained replacement
// records, and root state and fails closed on an unreadable or corrupt
// document.
func LoadVolumeOwnership() (*VolumeOwnership, error) {
	home, retained, err := state.VolumeReferenceScans()
	if err != nil {
		return nil, fmt.Errorf("scan project state references: %w", err)
	}
	root, err := state.ReadRootState()
	if err != nil {
		return nil, fmt.Errorf("read root state: %w", err)
	}
	return NewVolumeOwnership(home, retained, root), nil
}

// NewVolumeOwnership builds the snapshot from already-read inputs, for callers
// that re-derive ownership while holding the root lock.
func NewVolumeOwnership(
	references, retained map[string][]state.Key, root *state.RootState,
) *VolumeOwnership {
	ownership := &VolumeOwnership{owners: make(map[string][]Owner)}
	var noClaim AdoptionClaim
	var noKey state.Key
	ownership.owners = appendStateOwners(ownership.owners, references, noClaim, OwnerState)
	ownership.owners = appendStateOwners(ownership.owners, retained, noClaim, OwnerRetainedReplacement)
	if root != nil {
		for _, claim := range AdoptionClaims(root) {
			if claim.Volume == "" {
				continue
			}
			if claim.Malformed || claim.CheckoutSlug == "" {
				ownership.owners[claim.Volume] = append(ownership.owners[claim.Volume], Owner{
					Kind:  OwnerMalformedClaim,
					Key:   noKey,
					Claim: claim,
				})
				continue
			}
			ownership.owners[claim.Volume] = append(ownership.owners[claim.Volume], Owner{
				Kind:  OwnerAdoptionClaim,
				Key:   state.Key{Slug: claim.CheckoutSlug, Agent: claim.Agent},
				Claim: claim,
			})
		}
	}
	for name, owners := range ownership.owners {
		slices.SortFunc(owners, compareOwners)
		ownership.owners[name] = slices.Compact(owners)
	}
	return ownership
}

// appendStateOwners adds one state-derived owner per key for every volume name
// in the reference scan (state references, or the retained-replacement records
// with their own kind). An empty volume name contributes nothing.
func appendStateOwners(
	owners map[string][]Owner,
	references map[string][]state.Key,
	sharedClaim AdoptionClaim,
	kind OwnerKind,
) map[string][]Owner {
	for name, keys := range references {
		if name == "" {
			continue
		}
		for _, key := range keys {
			owners[name] = append(owners[name], Owner{Kind: kind, Key: key, Claim: sharedClaim})
		}
	}
	return owners
}

func compareOwners(a, b Owner) int {
	if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
		return c
	}
	if c := cmp.Or(
		cmp.Compare(a.Key.Slug, b.Key.Slug),
		cmp.Compare(a.Key.Agent, b.Key.Agent),
	); c != 0 {
		return c
	}
	return cmp.Or(
		cmp.Compare(a.Claim.Slug, b.Claim.Slug),
		cmp.Compare(a.Claim.Agent, b.Claim.Agent),
		cmp.Compare(a.Claim.CheckoutSlug, b.Claim.CheckoutSlug),
		cmp.Compare(a.Claim.Volume, b.Claim.Volume),
	)
}

// OwnersOf returns every recorded owner of volume (state references, well-formed
// claims, malformed claims, retained replacement records), deterministically ordered.
func (o *VolumeOwnership) OwnersOf(volume string) []Owner {
	return slices.Clone(o.owners[volume])
}

// AttributionKeys returns the project keys a volume is attributed to for
// candidate reporting: state keys that reference it, each well-formed claim's
// checkout key, and every retained record's key. Malformed claims contribute no key.
func (o *VolumeOwnership) AttributionKeys(volume string) []state.Key {
	var keys []state.Key
	for _, owner := range o.owners[volume] {
		if owner.Kind != OwnerMalformedClaim && !slices.Contains(keys, owner.Key) {
			keys = append(keys, owner.Key)
		}
	}
	slices.SortFunc(keys, func(a, b state.Key) int {
		return cmp.Or(cmp.Compare(a.Slug, b.Slug), cmp.Compare(a.Agent, b.Agent))
	})
	return keys
}

// SplitByScope partitions the owners of volume into those the scope owns and
// those it does not; malformed and checkout-less claims are always elsewhere.
func (o *VolumeOwnership) SplitByScope(volume string, scope Scope) ([]Owner, []Owner) {
	var owned, elsewhere []Owner
	for _, owner := range o.owners[volume] {
		switch owner.Kind {
		case OwnerState, OwnerRetainedReplacement:
			if scope.OwnsKey(owner.Key) {
				owned = append(owned, owner)
			} else {
				elsewhere = append(elsewhere, owner)
			}
		case OwnerAdoptionClaim:
			if scope.OwnsClaim(owner.Claim) {
				owned = append(owned, owner)
			} else {
				elsewhere = append(elsewhere, owner)
			}
		case OwnerMalformedClaim:
			elsewhere = append(elsewhere, owner)
		}
	}
	return owned, elsewhere
}
