package pruning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// lockProjectVM takes a project-VM lock for the destroy phase, waiting under
// force and refusing contention without it — with the --force hint, which the
// purge's force always honors. It is a variable so a test can intercept the
// acquire.
var lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
	return state.LockProjectVMForDestroy(key, name, wait, true)
}

// RemovalPlan is the ordered, deduped set of artifacts a targeted purge removes
// for one project: the slugs, the project/agent keys, and the sandboxes, home
// volumes, runner images, state files, claims and root-state adoption claims
// that belong to them. It is a plan, not a promise: Execute re-resolves the
// live sandboxes, so a resource that disappears between planning and execution
// is a no-op rather than an error.
//
// The slices are sorted for stable output. Claims are keyed "slug/token" and
// adoption claims are keyed "slug/agent" (the root-state claim key), so both
// stay unambiguous when a plan spans more than one slug.
//
//exhaustruct:ignore
type RemovalPlan struct {
	Slugs          []string
	Keys           []state.Key
	Sandboxes      []string
	Volumes        []string
	Images         []string
	StateFiles     []string
	Claims         []string
	AdoptionClaims []string

	// adoptionClaims is the typed form of AdoptionClaims: Execute retires them
	// by legacy identity, which the report strings do not carry apart.
	adoptionClaims []volume.AdoptionClaim

	// scope is the slug/agent selection the plan targets. Execute re-derives
	// home-volume ownership from it under the root lock, so a volume another
	// checkout adopts while the confirmation prompt is open is refused.
	scope purgeScope

	// hasRunningSandbox records whether any planned sandbox was active at plan
	// time. HasRunningSandbox reports it so a caller can fail fast before
	// prompting; Execute re-checks the live status before deleting anything.
	hasRunningSandbox bool

	// sandboxIDs records each planned sandbox's ID at plan time, so Execute can
	// refuse a sandbox that was replaced under its name while the confirmation
	// prompt was open: Execute resolves the names only after the prompt, so its
	// handles bind to whatever the name refers to then, and only the recorded
	// plan-time ID tells the replacement from the planned VM.
	sandboxIDs map[string]string

	// sandboxIdentities records each planned sandbox's plan-time identity —
	// slug, agent and task flag. Execute classifies the sandboxes it destroys
	// by what the plan decided, not by labels a runtime re-read may fail to
	// fetch: a config-read failure must not drop a planned project VM onto the
	// unlocked task path or derive a key the startup path never locked.
	sandboxIdentities map[string]naming.ArtifactInfo
}

// purgeScope is the slug/agent selection one purge targets: the project slugs
// to remove and an optional agent narrowing each to a single key.
type purgeScope struct {
	slugs map[string]struct{}
	agent string
}

// volumeScope is the ownership-scope view of the purge target.
func (s purgeScope) volumeScope() volume.Scope {
	return volume.Scope{Slugs: s.slugs, Agent: s.agent}
}

// ownsKey reports whether a project/agent key falls inside the purge: its slug
// is targeted and, when an agent is given, its agent matches (an empty agent
// matches every agent, including the legacy agent-less key).
func (s purgeScope) ownsKey(k state.Key) bool {
	return s.volumeScope().OwnsKey(k)
}

// PlanRemoval enumerates everything one project owns. slugs are the on-disk
// project slugs to purge; agent selects a single key ("", all keys of every
// slug). Enumeration is the artifact union — state directories, home volumes,
// runner images, launcher-owned sandboxes and root-state adoption claims — so a
// slug whose state directory was deleted by hand or whose state was lost is
// still planned from its leftover volume, image or claim. Foreign artifacts are
// never planned: volumes, images and sandboxes are filtered through the naming
// ownership predicates. The result is deduped and sorted for stable output.
//
// Home-volume ownership is not the name's alone: a state adopted by 0.6–0.8
// still points at a volume named for the legacy slug, and a root-state adoption
// claim records the checkout that owns a lost-state volume.
// A volume is therefore planned when its name parses into the scope, when a
// state key in scope references it, or when an in-scope checkout's adoption
// claim references it, and it is refused (with a warning through ui) when a state
// key or checkout outside the scope still owns it, so a purge can never drop
// another project's saved home.
func PlanRemoval(ctx context.Context, slugs []string, agent string, ui termio.Logger) (*RemovalPlan, error) {
	scope := purgeScope{slugs: slugSetOf(slugs), agent: agent}
	keys := make(map[state.Key]struct{})
	addKey := plannedKeyAdder(keys, agent)

	if err := planStateKeys(scope.slugs, addKey); err != nil {
		return nil, err
	}

	root, err := state.ReadRootState()
	if err != nil {
		return nil, err
	}

	client := msb.Get()
	volumes, err := planVolumes(ctx, client, scope, root, addKey, ui)
	if err != nil {
		return nil, err
	}
	images, err := planImages(ctx, client, scope.slugs, agent, addKey)
	if err != nil {
		return nil, err
	}
	sandboxes, hasRunning, sandboxIDs, sandboxIdentities, err := planSandboxes(ctx, client, scope.slugs, agent, addKey)
	if err != nil {
		return nil, err
	}
	adoptionClaims := planAdoptionClaims(scope, root, addKey)
	stateFiles, err := planStateFiles(keys)
	if err != nil {
		return nil, err
	}
	claims, err := planClaims(scope.slugs)
	if err != nil {
		return nil, err
	}

	return &RemovalPlan{
		Slugs:             sortedStrings(scope.slugs),
		Keys:              sortedKeys(keys),
		Sandboxes:         sortedStrings(sandboxes),
		Volumes:           sortedStrings(volumes),
		Images:            sortedStrings(images),
		StateFiles:        sortedStrings(stateFiles),
		Claims:            sortedStrings(claims),
		AdoptionClaims:    sortedStrings(adoptionClaimLabels(adoptionClaims)),
		adoptionClaims:    adoptionClaims,
		scope:             scope,
		hasRunningSandbox: hasRunning,
		sandboxIDs:        sandboxIDs,
		sandboxIdentities: sandboxIdentities,
	}, nil
}

// HasRunningSandbox reports whether any planned sandbox was active when the
// plan was built. A caller uses it to fail fast before prompting; Execute
// re-checks the live status and refuses to delete anything until --force.
func (p *RemovalPlan) HasRunningSandbox() bool {
	return p.hasRunningSandbox
}

// Execute performs the purge. The order is binding because it must never orphan
// a home volume or drop the last pointer to one:
//
//  1. every planned key's project-VM lock and home lock — project-VM before
//     home per key, keys in their stable order — and under them each VM looked
//     up again — a refusal here deletes nothing;
//  2. stale state, unheld claims and stale client leases for the keys — an
//     unreadable or corrupt state aborts here, before anything is deleted;
//  3. the project VMs, each destroyed under its key's project-VM lock — a
//     failed destroy aborts the later phases, since a surviving VM still uses
//     its runner image and its home volume;
//  4. the slug's runner images;
//  5. the remaining sandboxes (task workers), a running one stopped first
//     (which requires force);
//  6. the home volumes and the adoption claims of the ones removed, under the
//     root lock, re-deriving ownership so a volume another checkout adopted
//     since planning is refused and a surviving volume keeps its claim;
//  7. the remaining state, except a key whose state still records a volume that
//     was not removed (a failed removal, or one the plan never enumerated);
//  8. the slug's now-empty state directories.
//
// The project-VM locks and home locks of steps 1-3 are all released before
// step 6 takes the root lock, so the fixed lock order root → per-key
// (specs/state/state-model.md) holds on every path through the purge.
//
// dryRun performs no deletion and returns nil (the caller renders the plan). A
// running sandbox without force fails fast and deletes nothing. A failed volume
// removal warns, keeps the key's state file (the pointer survives), joins the
// error, and lets the other keys continue.
func (p *RemovalPlan) Execute(ctx context.Context, force, dryRun bool, ui termio.Logger) error {
	if p == nil {
		return nil
	}
	if dryRun {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	client := msb.Get()

	// Resolve the planned sandboxes up front so both guards — the running-VM
	// refusal and the fail-closed state read — run before any deletion.
	handles, err := p.resolveSandboxes(ctx, client)
	if err != nil {
		return err
	}
	if !force {
		err = refuseRunningSandbox(handles)
		if err != nil {
			return err
		}
	}

	// Steps 1-3, inside the locked destroy region: the locks and the status
	// re-reads refuse before step 2 deletes anything; step 2 runs under the
	// locks and step 3 destroys under them.
	remaining, err := p.beginProjectVMDestroy(ctx, client, handles, force, ui)
	if err != nil {
		return err
	}

	// Steps 4-8, joining a per-artifact failure so the rest still complete.
	var errs []error
	errs = append(errs, p.removeImages(ctx, client, ui)...)
	errs = append(errs, removeSandboxes(ctx, remaining, ui)...)

	removedVolumes, volumeErrs := p.removeVolumes(ctx, client, ui)
	errs = append(errs, volumeErrs...)
	errs = append(errs, p.removeState(ctx, removedVolumes, ui)...)

	errs = append(errs, p.removeEmptyDirs(ui)...)

	return errors.Join(errs...)
}

// slugSetOf dedupes the requested slugs, dropping the empty string.
func slugSetOf(slugs []string) map[string]struct{} {
	set := make(map[string]struct{}, len(slugs))
	for _, slug := range slugs {
		if slug != "" {
			set[slug] = struct{}{}
		}
	}
	return set
}

// plannedKeyAdder returns an add-to-set function that skips the keys of agents
// other than agent; an empty agent keeps every key.
func plannedKeyAdder(keys map[state.Key]struct{}, agent string) func(state.Key) {
	return func(k state.Key) {
		if agent != "" && k.Agent != agent {
			return
		}
		keys[k] = struct{}{}
	}
}

// planStateKeys adds the keys found under each slug's state directory: its
// per-agent key directories and the legacy agent-less file.
func planStateKeys(slugSet map[string]struct{}, addKey func(state.Key)) error {
	for slug := range slugSet {
		agents, err := statefulAgentNames(slug)
		if err != nil {
			return err
		}
		for _, name := range agents {
			addKey(state.Key{Slug: slug, Agent: name})
		}
		legacyExists, err := stateFileExists(state.Key{Slug: slug, Agent: ""})
		if err != nil {
			return err
		}
		if legacyExists {
			addKey(state.Key{Slug: slug, Agent: ""})
		}
	}
	return nil
}

// planVolumes returns the home volumes the purge owns. A volume is owned when
// its name parses into the scope, when a state key in the scope references it,
// or when an in-scope checkout holds the adoption claim for it. A volume an
// out-of-scope state key or checkout still owns is refused with a warning, so
// purging a legacy slug can never delete another checkout's saved home and
// purging a checkout reclaims the legacy-named volume its state points at.
// agent scopes the deletion set exactly as it scopes the keys.
func planVolumes(
	ctx context.Context,
	client msb.Client,
	scope purgeScope,
	root *state.RootState,
	addKey func(state.Key),
	ui termio.Logger,
) (map[string]struct{}, error) {
	handles, err := client.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	references, retained, err := state.VolumeReferenceScans()
	if err != nil {
		return nil, err
	}
	ownership := volume.NewVolumeOwnership(references, retained, root)
	scopeView := scope.volumeScope()
	volumes := make(map[string]struct{})
	for _, handle := range handles {
		name := handle.Name()
		artifact := naming.ParseHomeVolumeName(name)
		nameOwned := artifact.Slug != "" && scopeView.OwnsKey(state.Key{Slug: artifact.Slug, Agent: artifact.Agent})
		ownedInScope, ownedElsewhere := ownership.SplitByScope(name, scopeView)
		if !nameOwned && len(ownedInScope) == 0 {
			continue
		}
		if len(ownedElsewhere) > 0 {
			ui.Warnf("keeping home volume %s: still owned by another project", name)
			continue
		}
		if nameOwned {
			addKey(state.Key{Slug: artifact.Slug, Agent: artifact.Agent})
		}
		for _, owner := range ownedInScope {
			addKey(owner.Key)
		}
		volumes[name] = struct{}{}
	}
	return volumes, nil
}

// ownsClaim reports whether the scope owns an adoption claim: the claim holds
// the target checkout and, when an agent is given, the claim's legacy agent
// matches. The legacy slug the claim is keyed under does not scope ownership —
// a checkout's claim belongs to that checkout.
func (s purgeScope) ownsClaim(claim volume.AdoptionClaim) bool {
	return s.volumeScope().OwnsClaim(claim)
}

// planImages returns the slug set's runner-image references; a reference that is
// not a launcher runner image is ignored. As with planVolumes, agent scopes the
// deletion set so a single-key purge never deletes another agent's image.
func planImages(
	ctx context.Context,
	client msb.Client,
	slugSet map[string]struct{},
	agent string,
	addKey func(state.Key),
) (map[string]struct{}, error) {
	handles, err := client.ImageList(ctx)
	if err != nil {
		return nil, err
	}
	images := make(map[string]struct{})
	for _, handle := range handles {
		ref := handle.Reference()
		if !naming.IsRunnerImageRef(ref) {
			continue
		}
		artifact := naming.ParseImageTag(ref)
		if _, owned := slugSet[artifact.Slug]; artifact.Slug == "" || !owned {
			continue
		}
		if agent != "" && artifact.Agent != agent {
			continue
		}
		addKey(state.Key{Slug: artifact.Slug, Agent: artifact.Agent})
		images[ref] = struct{}{}
	}
	return images, nil
}

// planSandboxes returns the slug set's launcher-owned sandboxes with each
// one's plan-time identity, and whether any is active. A foreign sandbox whose
// name carries no launcher slug hash is ignored; a task sandbox of the selected
// agent is included. A sandbox whose config cannot be read and whose name is
// ambiguous between the legacy and prefix-free schemes refuses the whole plan:
// the name fallback could classify it as the wrong key or kind, and the plan
// records what it reads as the classification the destroy trusts.
func planSandboxes(
	ctx context.Context,
	client msb.Client,
	slugSet map[string]struct{},
	agent string,
	addKey func(state.Key),
) (map[string]struct{}, bool, map[string]string, map[string]naming.ArtifactInfo, error) {
	handles, err := client.ListSandboxes(ctx, nil)
	if err != nil {
		return nil, false, nil, nil, err
	}
	sandboxes := make(map[string]struct{})
	sandboxIDs := make(map[string]string)
	sandboxIdentities := make(map[string]naming.ArtifactInfo)
	hasRunning := false
	for _, handle := range handles {
		labels, labelErr := sandboxLabels(handle)
		if labelErr != nil && naming.LegacyNameParseIsAmbiguous(handle.Name()) {
			return nil, false, nil, nil, unreadableLabels(handle.Name())
		}
		if !naming.IsLauncherSandbox(handle.Name(), labels) {
			continue
		}
		identity := naming.SandboxIdentity(handle.Name(), labels)
		if _, owned := slugSet[identity.Slug]; identity.Slug == "" || !owned {
			continue
		}
		if agent != "" && identity.Agent != agent {
			continue
		}
		addKey(state.Key{Slug: identity.Slug, Agent: identity.Agent})
		sandboxes[handle.Name()] = struct{}{}
		sandboxIDs[handle.Name()] = handle.ID()
		sandboxIdentities[handle.Name()] = identity
		if msb.IsSandboxActive(handle.Status()) {
			hasRunning = true
		}
	}
	return sandboxes, hasRunning, sandboxIDs, sandboxIdentities, nil
}

// planAdoptionClaims returns the root-state adoption claims the purge owns. A
// claim is keyed by the legacy identity but owned by the checkout that adopted
// the volume, so it is planned when the purge owns that checkout (and, under an
// agent scope, that agent's claim). A malformed claim names no identity, so it
// is never planned. This is what keeps purging a legacy slug from deleting a
// live checkout's recovery marker, and what lets purging a checkout retire its
// own claims.
func planAdoptionClaims(
	scope purgeScope,
	root *state.RootState,
	addKey func(state.Key),
) []volume.AdoptionClaim {
	claims := make([]volume.AdoptionClaim, 0)
	for _, claim := range volume.AdoptionClaims(root) {
		if claim.Malformed {
			continue
		}
		if !scope.ownsClaim(claim) {
			continue
		}
		key := state.Key{Slug: claim.Slug, Agent: claim.Agent}
		if scope.ownsKey(key) {
			addKey(key)
		}
		claims = append(claims, claim)
	}
	return claims
}

// adoptionClaimLabels renders claims as their legacy "slug/agent" identities,
// the plan's stable report form.
func adoptionClaimLabels(claims []volume.AdoptionClaim) map[string]struct{} {
	labels := make(map[string]struct{}, len(claims))
	for _, claim := range claims {
		labels[claim.Key()] = struct{}{}
	}
	return labels
}

// planStateFiles returns the paths of the keys' state files that exist on disk.
func planStateFiles(keys map[state.Key]struct{}) (map[string]struct{}, error) {
	files := make(map[string]struct{})
	for key := range keys {
		exists, err := stateFileExists(key)
		if err != nil {
			return nil, err
		}
		if exists {
			files[stateFilePath(key)] = struct{}{}
		}
	}
	return files, nil
}

// planClaims returns the slug set's claim tokens, keyed "slug/token".
func planClaims(slugSet map[string]struct{}) (map[string]struct{}, error) {
	claims := make(map[string]struct{})
	for slug := range slugSet {
		tokens, err := state.ClaimTokens(slug)
		if err != nil {
			return nil, err
		}
		for _, token := range tokens {
			claims[slug+"/"+token] = struct{}{}
		}
	}
	return claims, nil
}

// resolveSandboxes resolves the planned sandbox names to live handles,
// skipping one that no longer exists and refusing one replaced since the plan.
func (p *RemovalPlan) resolveSandboxes(ctx context.Context, client msb.Client) ([]msb.SandboxHandle, error) {
	handles := make([]msb.SandboxHandle, 0, len(p.Sandboxes))
	for _, name := range p.Sandboxes {
		handle, err := client.GetSandbox(ctx, name)
		if err != nil {
			if msb.IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("resolve sandbox %s: %w", name, err)
		}
		if id := p.sandboxIDs[name]; id != "" && handle.ID() != id {
			return nil, replacedDuringPurge(name)
		}
		handles = append(handles, handle)
	}
	return handles, nil
}

// refuseRunningSandbox returns an error naming --force when any handle is
// active, so the purge deletes nothing.
func refuseRunningSandbox(handles []msb.SandboxHandle) error {
	for _, handle := range handles {
		if msb.IsSandboxActive(handle.Status()) {
			return fmt.Errorf(
				"sandbox %q is running; stop it first or pass --force to purge it",
				handle.Name(),
			)
		}
	}
	return nil
}

// beginProjectVMDestroy takes the destroy locks, re-reads the VMs under them,
// sweeps the safe-tier stale state and destroys the VMs — all inside one locked
// region — and reports the handles still to remove: the task sandboxes.
//
// Every planned key is locked, not only those with a listed sandbox: a creation
// loads the key's runner image and home volume before its VM exists, and a
// recreation removes the old VM before it creates the new one. The locks go in
// the state package's fixed order, project-VM before home, over the keys in
// their stable (slug, agent) order, so the purge cannot deadlock against a live
// modify that holds the project-VM lock while it persists state under the home
// lock.
//
// Every lock is taken before anything is re-read or deleted, so a refusal
// deletes nothing. Without force the project-VM locks are taken without
// waiting, and contention fails the whole purge with the VM named: a purge that
// reports completion must be complete. With force the purge waits for each lock
// — a flock auto-releases when its holder exits. Under the locks each planned
// VM is looked up again, since the plan's snapshot predates the confirmation
// prompt: one already removed is skipped, one that started by then is refused
// unless force, and one the plan never saw — a different ID under a planned
// name, or a project VM of a planned key under another name — is refused
// whatever the force. The destroy goes through the resolved identity-bound
// handle where the plan resolved one.
func (p *RemovalPlan) beginProjectVMDestroy(
	ctx context.Context,
	client msb.Client,
	handles []msb.SandboxHandle,
	force bool,
	ui termio.Logger,
) ([]msb.SandboxHandle, error) {
	byName := resolvedByName(handles)
	refs := plannedProjectVMs(p, byName)

	keys := slices.Clone(p.Keys)
	vmNames := make(map[state.Key]string, len(refs))
	for _, ref := range refs {
		keys = append(keys, ref.key)
		vmNames[ref.key] = ref.name
	}

	var remaining []msb.SandboxHandle
	err := state.WithDestroyKeyLocks(keys, func(key state.Key) (func(), error) {
		name, listed := vmNames[key]
		if !listed {
			name = key.Slug + "-" + key.Agent
		}
		if force {
			ui.Verbosef("waiting for the project-VM lock on %s", name)
		}
		return lockProjectVM(key, name, force)
	}, func(region *state.DestroyRegion) error {
		if err := p.refuseUnplannedProjectVMs(ctx, client); err != nil {
			return err
		}
		destroy, err := reReadProjectVMs(ctx, client, refs, byName, force, ui)
		if err != nil {
			return err
		}
		if err := p.sweepStaleState(region); err != nil {
			return err
		}
		remaining = remainingSandboxes(handles, refs)
		return destroyResolvedVMs(ctx, destroy, ui)
	})
	return remaining, err
}

// refuseUnplannedProjectVMs refuses a project VM in the purge's scope that the
// plan does not list: one created since, or recreated under another name. Its
// runner image and home volume are about to be removed.
func (p *RemovalPlan) refuseUnplannedProjectVMs(ctx context.Context, client msb.Client) error {
	handles, err := client.ListSandboxes(ctx, nil)
	if err != nil {
		return err
	}
	for _, handle := range handles {
		name := handle.Name()
		if slices.Contains(p.Sandboxes, name) {
			continue
		}
		labels, labelErr := sandboxLabels(handle)
		if labelErr != nil && naming.LegacyNameParseIsAmbiguous(name) {
			return unreadableLabels(name)
		}
		identity := naming.SandboxIdentity(name, labels)
		if identity.Task || !naming.IsLauncherSandbox(name, labels) ||
			!p.scope.ownsKey(state.Key{Slug: identity.Slug, Agent: identity.Agent}) {
			continue
		}
		return fmt.Errorf(
			"sandbox %s appeared while the purge was being confirmed; it was left in place, retry the purge",
			name,
		)
	}
	return nil
}

// unreadableLabels is the refusal for a sandbox whose project key neither its
// labels nor its name pin down.
func unreadableLabels(name string) error {
	return fmt.Errorf(
		"cannot read sandbox %s's labels and its name does not pin down its project key; retry the purge, or remove it through the msb CLI",
		name,
	)
}

// replacedDuringPurge is the refusal for a name that now refers to a sandbox
// the purge never planned.
func replacedDuringPurge(name string) error {
	return fmt.Errorf(
		"sandbox %s was replaced by a different sandbox while the purge was being confirmed; it was left in place",
		name,
	)
}

// destroyEntry is one project VM the destroy phase removes, with the status it
// had when it was re-read under the lock.
type destroyEntry struct {
	handle msb.SandboxHandle
	active bool
}

// vmRef is one planned project VM: its lock key, its name and the ID the plan
// recorded for it. A ref whose sandbox is gone at execution time — a
// recreation removed it and holds the project-VM lock while it prepares the
// replacement — still yields its key's locks, so the purge serializes against
// the recreation instead of racing it.
type vmRef struct {
	key  state.Key
	name string
	id   string
}

// plannedProjectVMs builds the destroy phase's refs from the planned sandbox
// names. The plan's own identities decide the classification and the lock
// keys: a config read that fails at execution time must not drop a planned
// project VM onto the unlocked task path or derive a key the startup path
// never locked. A plan built outside PlanRemoval carries no identities; those
// names classify through their resolved handle's labels, falling back to the
// name parse for a sandbox without labels. Task sandboxes and names that
// resolve to no slug yield none. The refs are sorted by key then name, the
// stable order the locks are taken in.
func plannedProjectVMs(p *RemovalPlan, byName map[string]msb.SandboxHandle) []vmRef {
	refs := make([]vmRef, 0, len(p.Sandboxes))
	for _, name := range p.Sandboxes {
		identity, planned := p.sandboxIdentities[name]
		if !planned {
			var fallbackLabels map[string]string
			if byName[name] != nil {
				fallbackLabels, _ = sandboxLabels(byName[name])
			}
			identity = naming.SandboxIdentity(name, fallbackLabels)
		}
		if identity.Task || identity.Slug == "" {
			continue
		}
		refs = append(refs, vmRef{
			key:  state.Key{Slug: identity.Slug, Agent: identity.Agent},
			name: name,
			id:   p.sandboxIDs[name],
		})
	}
	slices.SortFunc(refs, func(a, b vmRef) int {
		return cmp.Or(compareStateKey(a.key, b.key), strings.Compare(a.name, b.name))
	})
	return refs
}

// remainingSandboxes splits the resolved handles into the ones the destroy
// phase does not take — the sandboxes the plan classified as tasks, which the
// later phase removes without any project-VM lock. Every sandbox the plan
// recorded as a project VM stays on the locked path even when its runtime
// labels cannot be re-read.
func remainingSandboxes(handles []msb.SandboxHandle, refs []vmRef) []msb.SandboxHandle {
	planned := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		planned[ref.name] = struct{}{}
	}
	remaining := make([]msb.SandboxHandle, 0, len(handles))
	for _, handle := range handles {
		if _, isVM := planned[handle.Name()]; isVM {
			continue
		}
		remaining = append(remaining, handle)
	}
	return remaining
}

// resolvedByName indexes the resolved handles by name.
func resolvedByName(handles []msb.SandboxHandle) map[string]msb.SandboxHandle {
	byName := make(map[string]msb.SandboxHandle, len(handles))
	for _, handle := range handles {
		byName[handle.Name()] = handle
	}
	return byName
}

// reReadProjectVMs looks every planned project VM up again under the locks:
// one already removed is skipped, one that started since the plan is refused
// unless force, and one whose ID differs from the plan's is a replacement the
// purge never planned — refused, so the destroy still goes through a handle
// bound to the sandbox the user confirmed. A planned VM with no resolved
// handle — its name resolved to nothing before the locks were taken — is
// looked up under them, so a recreation that finished in between is caught by
// the ID check instead of silently adopted.
func reReadProjectVMs(
	ctx context.Context,
	client msb.Client,
	refs []vmRef,
	byName map[string]msb.SandboxHandle,
	force bool,
	ui termio.Logger,
) ([]destroyEntry, error) {
	var destroy []destroyEntry
	for _, ref := range refs {
		current, err := client.GetSandbox(ctx, ref.name)
		if msb.IsNotFound(err) {
			ui.Verbosef("sandbox %s was already removed", ref.name)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("re-read sandbox %s: %w", ref.name, err)
		}
		if ref.id != "" && current.ID() != ref.id {
			return nil, replacedDuringPurge(ref.name)
		}
		if !force && msb.IsSandboxActive(current.Status()) {
			return nil, fmt.Errorf(
				"sandbox %q started while the purge was being confirmed; stop it first or pass --force to purge it",
				ref.name,
			)
		}
		handle := byName[ref.name]
		if handle == nil {
			handle = current
		}
		destroy = append(destroy, destroyEntry{handle: handle, active: msb.IsSandboxActive(current.Status())})
	}
	return destroy, nil
}

// destroyResolvedVMs stops the active entries and removes them all, warning and
// joining a per-VM failure so the other VMs still complete. A removal whose
// identity was replaced fails closed with the replaced refusal — the name now
// refers to a sandbox this purge never planned — instead of the SDK's raw
// error.
func destroyResolvedVMs(ctx context.Context, destroy []destroyEntry, ui termio.Logger) error {
	var errs []error
	for _, entry := range destroy {
		if entry.active {
			// Bounded: the stop runs under the key's locks.
			stop := msb.LifecycleOptions{Timeout: options.SandboxStopTimeout}
			if err := entry.handle.Stop(ctx, stop); err != nil {
				ui.Warnf("failed to stop sandbox %s: %v", entry.handle.Name(), err)
				errs = append(errs, err)
				continue
			}
		}
		if err := entry.handle.Remove(ctx); err != nil {
			if msb.IsReplaced(err) {
				errs = append(errs, fmt.Errorf(
					"sandbox %s was replaced by a different sandbox while the purge was being confirmed; it was left in place: %w",
					entry.handle.Name(),
					err,
				))
				continue
			}
			ui.Warnf("failed to remove sandbox %s: %v", entry.handle.Name(), err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sweepStaleState reclaims the safe-tier internal state of the planned keys:
// unheld claims for each slug, stale client leases per key, and a state file
// that records no volume. An unreadable or unparsable state is returned as
// an error so the purge fails closed before any deletion.
//
// The home-state removal runs through the destroy region, which proves the
// phase's per-key home and project-VM locks are already held; the self-locking
// RemoveHomeStateIf would deadlock on the non-reentrant home lock. The phase
// holds every planned key's project-VM and home locks for its whole span so the
// per-key project-VM → home order cannot invert.
func (p *RemovalPlan) sweepStaleState(region *state.DestroyRegion) error {
	for _, slug := range p.Slugs {
		tokens, err := state.ClaimTokens(slug)
		if err != nil {
			return err
		}
		for _, token := range tokens {
			if _, err := removeUnheldClaim(slug, token); err != nil {
				return err
			}
		}
	}
	for _, key := range p.Keys {
		state.SweepClientLeases(key)
		if err := removeHomeStateInRegion(region, key, func(cur *state.HomeState) bool {
			return stateHasNoLiveVolume(cur, nil)
		}); err != nil {
			return err
		}
	}
	return nil
}

// removeImages removes the planned runner images, warning and joining a failure.
func (p *RemovalPlan) removeImages(
	ctx context.Context,
	client msb.Client,
	ui termio.Logger,
) []error {
	var errs []error
	for _, ref := range p.Images {
		if err := client.ImageRemove(ctx, ref, true); err != nil {
			ui.Warnf("failed to remove runner image %s: %v", ref, err)
			errs = append(errs, err)
		}
	}
	return errs
}

// removeSandboxes removes the resolved sandboxes, stopping a running one first.
func removeSandboxes(ctx context.Context, handles []msb.SandboxHandle, ui termio.Logger) []error {
	var errs []error
	for _, handle := range handles {
		if msb.IsSandboxActive(handle.Status()) {
			if err := handle.Stop(ctx, msb.LifecycleOptions{}); err != nil {
				ui.Warnf("failed to stop sandbox %s: %v", handle.Name(), err)
				errs = append(errs, err)
				continue
			}
		}
		if err := handle.Remove(ctx); err != nil {
			ui.Warnf("failed to remove sandbox %s: %v", handle.Name(), err)
			errs = append(errs, err)
		}
	}
	return errs
}

// removeVolumes removes the planned home volumes and prunes the adoption claims
// of the ones it removed, returning the names removed successfully. Ownership is
// re-derived under the launcher-global root lock — the lock claim changes
// serialize on — so a volume another checkout claims while the confirmation
// prompt is open is refused instead of deleted, and the lock is held across the
// removals so no claim change can interleave. A failed removal joins the error and
// continues; the name is absent from the returned set, so its key's state file
// and its adoption claim (the surviving home's owner record) are kept.
func (p *RemovalPlan) removeVolumes(
	ctx context.Context,
	client msb.Client,
	ui termio.Logger,
) (map[string]struct{}, []error) {
	removed := make(map[string]struct{})
	var errs []error
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		references, retained, err := state.VolumeReferenceScans()
		if err != nil {
			return err
		}
		ownership := volume.NewVolumeOwnership(references, retained, txn.State())
		scopeView := p.scope.volumeScope()
		removed, errs = p.removeUnblockedVolumes(ctx, client, ownership, scopeView, ui, errs)
		blocked := blockedClaimVolumes(ownership, scopeView, p.adoptionClaims, txn.State())
		if p.pruneSurvivingClaims(txn.State(), removed, blocked) {
			return txn.Commit()
		}
		return nil
	})
	if err != nil {
		ui.Warnf("failed to update home-volume ownership: %v", err)
		errs = append(errs, err)
	}
	return removed, errs
}

// removeUnblockedVolumes removes the planned volumes that no outside owner
// names in the current ownership snapshot. Ownership is checked per volume so a
// claim added while confirming still blocks its volume.
func (p *RemovalPlan) removeUnblockedVolumes(
	ctx context.Context,
	client msb.Client,
	ownership *volume.VolumeOwnership,
	scopeView volume.Scope,
	ui termio.Logger,
	errs []error,
) (map[string]struct{}, []error) {
	removed := make(map[string]struct{})
	for _, name := range p.Volumes {
		if _, ownedElsewhere := ownership.SplitByScope(name, scopeView); len(ownedElsewhere) > 0 {
			ui.Warnf("keeping home volume %s: adopted by another project while confirming", name)
			continue
		}
		if err := volume.RemoveVolume(ctx, client, name, ui); err != nil {
			ui.Warnf("failed to remove home volume %s: %v", name, err)
			errs = append(errs, err)
			continue
		}
		removed[name] = struct{}{}
	}
	return removed, errs
}

// blockedClaimVolumes returns the volumes named by the given planned claims
// that have an owner outside the scope in the current snapshot.
func blockedClaimVolumes(
	ownership *volume.VolumeOwnership,
	scopeView volume.Scope,
	claims []volume.AdoptionClaim,
	root *state.RootState,
) map[string]struct{} {
	blocked := make(map[string]struct{})
	for _, plannedClaim := range claims {
		// A missing or volume-less claim names no volume, and the snapshot
		// records no owner for an empty volume, so it cannot block anything.
		claim, _ := volume.AdoptedHomeVolume(root, plannedClaim.Slug, plannedClaim.Agent)
		if _, elsewhere := ownership.SplitByScope(claim.Volume, scopeView); len(elsewhere) > 0 {
			blocked[claim.Volume] = struct{}{}
		}
	}
	return blocked
}

// pruneSurvivingClaims deletes the planned adoption claims whose volume this run
// removed or whose volume no longer exists, and keeps a claim whose volume
// survived a failed removal or was deliberately left in place because another
// owner (or a malformed claim) still names it. The kept claim is the surviving
// home's owner record when the checkout's state is gone, so dropping it would let
// another checkout claim a home that still exists. It reports whether the
// document changed.
func (p *RemovalPlan) pruneSurvivingClaims(
	root *state.RootState,
	removed map[string]struct{},
	elsewhere map[string]struct{},
) bool {
	planned := make(map[string]struct{}, len(p.Volumes))
	for _, name := range p.Volumes {
		planned[name] = struct{}{}
	}
	changed := false
	for _, plannedClaim := range p.adoptionClaims {
		claim, ok := volume.AdoptedHomeVolume(root, plannedClaim.Slug, plannedClaim.Agent)
		if !ok {
			continue
		}
		if claim.Volume != "" {
			_, wasPlanned := planned[claim.Volume]
			_, wasRemoved := removed[claim.Volume]
			_, keptElsewhere := elsewhere[claim.Volume]
			if !wasRemoved && (keptElsewhere || wasPlanned) {
				// The volume survives the purge: keep its owner record.
				continue
			}
		}
		if volume.RemoveAdoptionClaim(root, plannedClaim) {
			changed = true
		}
	}
	return changed
}

// removeState removes the remaining state files. A state is kept whenever it
// still records a home volume that was not removed in this run — whether the
// removal failed or the volume was never in the plan — so the purge never drops
// the last pointer to a surviving volume. A retained replacement record whose
// volume no longer exists does not keep the state.
func (p *RemovalPlan) removeState(
	ctx context.Context,
	removedVolumes map[string]struct{},
	ui termio.Logger,
) []error {
	var errs []error
	for _, key := range p.Keys {
		var lookupErr error
		if err := removeHomeStateIf(
			key,
			func(cur *state.HomeState) bool {
				goneRetained, err := goneRetainedNamesInRuntime(ctx, cur.RetainedHomeVolumes)
				if err != nil {
					lookupErr = err
					return false
				}
				return stateRemovableAfterVolumes(removedVolumes, goneRetained)(cur)
			},
		); err != nil {
			ui.Warnf("failed to remove state for key (slug %s, agent %s): %v", key.Slug, key.Agent, err)
			errs = append(errs, err)
			continue
		}
		if lookupErr != nil {
			ui.Warnf(
				"failed to check the retained replacement volume for key (slug %s, agent %s): %v",
				key.Slug,
				key.Agent,
				lookupErr,
			)
			errs = append(errs, lookupErr)
		}
	}
	return errs
}

// removeEmptyDirs reclaims the slug's now-empty directory.
func (p *RemovalPlan) removeEmptyDirs(ui termio.Logger) []error {
	var errs []error
	for _, slug := range p.Slugs {
		if err := removeEmptyClaimsDir(slug); err != nil {
			ui.Warnf("failed to remove empty claims dir for %s: %v", slug, err)
			errs = append(errs, err)
		}
		if err := removeSlugDirIfEmpty(slug); err != nil {
			ui.Warnf("failed to remove empty state dir for %s: %v", slug, err)
			errs = append(errs, err)
		}
	}
	return errs
}

// stateRemovableAfterVolumes returns the tear-down predicate for step 5: a state
// is removable only when every home volume it records was removed in this run
// and every retained replacement either was removed or is already gone
// (goneRetained). A state that still names a surviving volume — a failed
// removal, or a volume the plan never enumerated — is kept, so the purge never
// drops the last pointer to a volume that still exists.
func stateRemovableAfterVolumes(
	removedVolumes, goneRetained map[string]struct{},
) func(*state.HomeState) bool {
	return func(cur *state.HomeState) bool {
		for _, name := range []string{cur.HomeVolume, cur.RecoveredHomeVolume} {
			if name == "" {
				continue
			}
			if _, removed := removedVolumes[name]; !removed {
				return false
			}
		}
		for _, name := range cur.RetainedHomeVolumes {
			if name == "" {
				continue
			}
			if _, removed := removedVolumes[name]; removed {
				continue
			}
			if _, gone := goneRetained[name]; !gone {
				return false
			}
		}
		return true
	}
}

// stateFileExists reports whether a key has a state file on disk. A missing file
// is absence, not an error.
func stateFileExists(key state.Key) (bool, error) {
	if _, err := state.StateFileModTime(key); err != nil {
		if errors.Is(err, state.ErrStateNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// stateFilePath is the path of a key's state file, including the legacy
// agent-less <slug>/state.yaml.
func stateFilePath(key state.Key) string {
	return filepath.Join(state.KeyDir(key), "state.yaml")
}

// sortedStrings returns the members of set in lexicographic order.
func sortedStrings(set map[string]struct{}) []string {
	result := make([]string, 0, len(set))
	for value := range set {
		result = append(result, value)
	}
	slices.Sort(result)
	return result
}
