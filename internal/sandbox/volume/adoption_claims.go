package volume

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// AdoptionClaim is one adoption record in the launcher-global root state: the
// legacy project identity ("<slug>/<agent>") whose lost-state home volume was
// adopted, plus the checkout and volume that own it.
//
// Malformed marks a registry key that carries no "<slug>/<agent>" separator. A
// consumer cannot attribute such a claim to any identity, so it fails closed
// instead of treating the claim as absent: its volume is never owned by any
// purge and it is never enumerated as a volume owner or candidate.
type AdoptionClaim struct {
	Slug         string
	Agent        string
	CheckoutSlug string
	Volume       string
	Malformed    bool
}

// adoptionClaimKey keys an adoption claim by the legacy project identity;
// neither a slug nor an agent name contains "/", so the join is unambiguous.
func adoptionClaimKey(slug, agent string) string { return slug + "/" + agent }

// Key returns the registry key the claim is stored under. It does not recover a
// malformed claim: a malformed claim has no reconstructable legacy identity.
func (c AdoptionClaim) Key() string { return adoptionClaimKey(c.Slug, c.Agent) }

// AdoptedHomeVolume returns the adoption claim for a legacy project identity.
func AdoptedHomeVolume(root *state.RootState, slug, agent string) (state.AdoptedHomeVolume, bool) {
	claim, ok := root.AdoptedHomeVolumes[adoptionClaimKey(slug, agent)]
	return claim, ok
}

// AdoptionClaims enumerates the registry with each claim's legacy identity,
// sorted by slug then agent for deterministic reports. A key without the
// "<slug>/<agent>" separator is reported last with Malformed set, so a consumer
// can fail closed rather than mistake a corrupt claim for an absent one.
func AdoptionClaims(root *state.RootState) []AdoptionClaim {
	claims := make([]AdoptionClaim, 0, len(root.AdoptedHomeVolumes))
	for key, claim := range root.AdoptedHomeVolumes {
		slug, agent, ok := strings.Cut(key, "/")
		if !ok {
			claims = append(claims, AdoptionClaim{
				Slug:         "",
				Agent:        "",
				CheckoutSlug: claim.CheckoutSlug,
				Volume:       claim.Volume,
				Malformed:    true,
			})
			continue
		}
		claims = append(claims, AdoptionClaim{
			Slug:         slug,
			Agent:        agent,
			CheckoutSlug: claim.CheckoutSlug,
			Volume:       claim.Volume,
			Malformed:    false,
		})
	}
	slices.SortFunc(claims, compareAdoptionClaims)
	return claims
}

// compareAdoptionClaims totally orders claims: well-formed claims by slug then
// agent, then malformed claims (which name no identity) by checkout then volume,
// so the report is deterministic even with several malformed claims.
func compareAdoptionClaims(a, b AdoptionClaim) int {
	if a.Malformed != b.Malformed {
		if a.Malformed {
			return 1
		}
		return -1
	}
	if c := strings.Compare(a.Slug, b.Slug); c != 0 {
		return c
	}
	if c := strings.Compare(a.Agent, b.Agent); c != 0 {
		return c
	}
	if c := strings.Compare(a.CheckoutSlug, b.CheckoutSlug); c != 0 {
		return c
	}
	return strings.Compare(a.Volume, b.Volume)
}

// RemoveAdoptionClaim deletes the claim its legacy identity names and reports
// whether it was present.
func RemoveAdoptionClaim(root *state.RootState, claim AdoptionClaim) bool {
	key := claim.Key()
	if _, ok := root.AdoptedHomeVolumes[key]; !ok {
		return false
	}
	delete(root.AdoptedHomeVolumes, key)
	return true
}

// ClaimAdoptedHomeVolume records checkoutSlug as the owner of the home volume a
// legacy project identity's VM mounted, initializing the registry if nil.
func ClaimAdoptedHomeVolume(root *state.RootState, slug, agent, checkoutSlug, volume string) {
	if root.AdoptedHomeVolumes == nil {
		root.AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{}
	}
	root.AdoptedHomeVolumes[adoptionClaimKey(slug, agent)] = state.AdoptedHomeVolume{
		CheckoutSlug: checkoutSlug,
		Volume:       volume,
	}
}

// forgetAdoptedHomeVolume removes every claim a checkout holds for the given
// volume, once the volume has been recovered into the checkout's own state.
func forgetAdoptedHomeVolume(root *state.RootState, checkoutSlug, volume string) {
	for key, claim := range root.AdoptedHomeVolumes {
		if claim.CheckoutSlug == checkoutSlug && claim.Volume == volume {
			delete(root.AdoptedHomeVolumes, key)
		}
	}
}
