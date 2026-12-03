package volume

import "github.com/inoio/agents-sandbox/internal/sandbox/state"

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
