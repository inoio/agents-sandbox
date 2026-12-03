package volume

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// AdoptionClaim is one adoption record in the launcher-global root state: the
// legacy project identity ("<slug>/<agent>") whose lost-state home volume was
// adopted, plus the checkout and volume that own it.
type AdoptionClaim struct {
	Slug         string
	Agent        string
	CheckoutSlug string
	Volume       string
}

// adoptionClaimKey keys an adoption claim by the legacy project identity;
// neither a slug nor an agent name contains "/", so the join is unambiguous.
func adoptionClaimKey(slug, agent string) string { return slug + "/" + agent }

// AdoptedHomeVolume returns the adoption claim for a legacy project identity.
func AdoptedHomeVolume(root *state.RootState, slug, agent string) (state.AdoptedHomeVolume, bool) {
	claim, ok := root.AdoptedHomeVolumes[adoptionClaimKey(slug, agent)]
	return claim, ok
}

// AdoptionClaims enumerates the registry with each claim's legacy identity,
// sorted by slug then agent for deterministic reports. A key without the
// "<slug>/<agent>" separator is malformed and skipped.
func AdoptionClaims(root *state.RootState) []AdoptionClaim {
	claims := make([]AdoptionClaim, 0, len(root.AdoptedHomeVolumes))
	for key, claim := range root.AdoptedHomeVolumes {
		slug, agent, ok := strings.Cut(key, "/")
		if !ok {
			continue
		}
		claims = append(claims, AdoptionClaim{
			Slug:         slug,
			Agent:        agent,
			CheckoutSlug: claim.CheckoutSlug,
			Volume:       claim.Volume,
		})
	}
	slices.SortFunc(claims, func(a, b AdoptionClaim) int {
		if c := strings.Compare(a.Slug, b.Slug); c != 0 {
			return c
		}
		return strings.Compare(a.Agent, b.Agent)
	})
	return claims
}

// RemoveAdoptionClaim deletes the claim its legacy identity names and reports
// whether it was present.
func RemoveAdoptionClaim(root *state.RootState, claim AdoptionClaim) bool {
	key := adoptionClaimKey(claim.Slug, claim.Agent)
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

// ForgetAdoptedHomeVolume removes every claim a checkout holds for the given
// volume, once the volume has been recovered into the checkout's own state.
func ForgetAdoptedHomeVolume(root *state.RootState, checkoutSlug, volume string) {
	for key, claim := range root.AdoptedHomeVolumes {
		if claim.CheckoutSlug == checkoutSlug && claim.Volume == volume {
			delete(root.AdoptedHomeVolumes, key)
		}
	}
}
