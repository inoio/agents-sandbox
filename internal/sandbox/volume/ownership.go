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
)

// Owner is one recorded pointer to a home volume.
type Owner struct {
	Kind  OwnerKind
	Key   state.Key // state key, or the claim's checkout key
	Claim AdoptionClaim
}

// Label renders the owner for warnings and refusal messages: a state key or
// claim checkout identity as "slug/agent" (or "slug" for a legacy state key),
// and a malformed marker for un-attributable claims.
func (o Owner) Label() string {
	switch o.Kind {
	case OwnerState:
		return formatOwnerKey(o.Key)
	case OwnerAdoptionClaim:
		return formatOwnerKey(o.Key)
	case OwnerMalformedClaim:
		return "malformed adoption claim"
	default:
		return "malformed adoption claim"
	}
}

func formatOwnerKey(k state.Key) string {
	if k.Agent == "" {
		return k.Slug
	}
	return fmt.Sprintf("%s/%s", k.Slug, k.Agent)
}

// VolumeOwnership is a snapshot of every recorded pointer to a home volume:
// project state references, well-formed adoption claims, and malformed claims.
type VolumeOwnership struct {
	owners map[string][]Owner
}

// LoadVolumeOwnership reads project state references and root state and fails
// closed on an unreadable or corrupt document.
func LoadVolumeOwnership() (*VolumeOwnership, error) {
	references, err := state.HomeVolumeReferences()
	if err != nil {
		return nil, fmt.Errorf("scan project state references: %w", err)
	}
	root, err := state.ReadRootState()
	if err != nil {
		return nil, fmt.Errorf("read root state: %w", err)
	}
	return NewVolumeOwnership(references, root), nil
}

// NewVolumeOwnership builds the snapshot from already-read inputs, for callers
// that re-derive ownership while holding the root lock.
func NewVolumeOwnership(references map[string][]state.Key, root *state.RootState) *VolumeOwnership {
	ownership := &VolumeOwnership{owners: make(map[string][]Owner)}
	var noClaim AdoptionClaim
	var noKey state.Key
	for name, keys := range references {
		if name == "" {
			continue
		}
		for _, key := range keys {
			ownership.owners[name] = append(ownership.owners[name], Owner{
				Kind:  OwnerState,
				Key:   key,
				Claim: noClaim,
			})
		}
	}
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
// claims, malformed claims), deterministically ordered.
func (o *VolumeOwnership) OwnersOf(volume string) []Owner {
	return slices.Clone(o.owners[volume])
}

// AttributionKeys returns the project keys a volume is attributed to for
// candidate reporting: state keys that reference it plus each well-formed
// claim's checkout key. Malformed claims contribute no key.
func (o *VolumeOwnership) AttributionKeys(volume string) []state.Key {
	var keys []state.Key
	for _, owner := range o.owners[volume] {
		if owner.Kind == OwnerMalformedClaim {
			continue
		}
		if !slices.Contains(keys, owner.Key) {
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
		case OwnerState:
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
