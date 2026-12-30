package pruning

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// PruneState is a point-in-time view of the project VMs and task sandboxes in
// the private runtime home, plus the keys the current invocation retains: the
// inputs of the liveness rules in specs/vm/lifecycle.md, which this file alone
// implements. ToPrune holds the project/agent keys whose project VM is being
// reclaimed (a stale, stopped VM) with its handle: those keys are retired in this
// pass. ToKeep holds the keys that have a live, kept project VM. A key in neither
// set has no project VM at all and is not yet retired: a build loads its image
// before any VM exists, so its image is kept while used within the age. Its home
// volume ages out independently of VM liveness once it is older than the age, so
// a key in neither set is prunable. RetainKeys holds the keys the current
// invocation is about to use (a `run`/`shell` passes its own project key): their
// runner images and home volumes are never reclaimed regardless of VM liveness or
// age, so a run never destroys the image or volume it is about to use. Tasks
// holds the transient task sandboxes to reclaim; they are deliberately kept out
// of the key maps so a leftover task can never mark its still-active project as
// stale. PendingImages holds the keyed pending-image markers: a live building
// marker retains all runner refs of its key, a live built/loaded marker retains
// its pending ref and any reused cache ref recorded before loading, and any live
// marker defers the native image prune. LiveJobKeys holds the keys whose
// background-job lock is held: any held lock defers the Docker sweep, even when
// the key has a completed marker, and retains its refs. Expired markers are
// ignored for retention and cleared by a mutating prune.
//
// Age is the staleness threshold the snapshot was built with, reused by image
// retention as the window in which a project's cached image variant counts as
// reusable and by pending-image markers as their expiry window. A zero Age
// disables recency retention and treats every pending marker as expired, so
// callers must build the state via buildPruneState rather than constructing a
// PruneState literal.
type PruneState struct {
	Age           time.Duration
	ToPrune       map[state.Key]msb.SandboxHandle
	ToKeep        map[state.Key]msb.SandboxHandle
	RetainKeys    map[state.Key]struct{}
	Tasks         []msb.SandboxHandle
	PendingImages map[state.Key]state.PendingImage
	LiveJobKeys   map[state.Key]struct{}
}

// buildPruneState snapshots the project VMs, task sandboxes, and pending-image
// markers and records the keys the current invocation retains, so every
// liveness input is built here.
func buildPruneState(ctx context.Context, age time.Duration, retain ...state.Key) (PruneState, error) {
	result := PruneState{
		Age:           age,
		ToPrune:       map[state.Key]msb.SandboxHandle{},
		ToKeep:        map[state.Key]msb.SandboxHandle{},
		RetainKeys:    keySet(retain),
		Tasks:         nil,
		PendingImages: nil,
		LiveJobKeys:   nil,
	}
	handles, err := msb.Get().ListSandboxes(ctx, nil)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every caller returns immediately on this error, discarding the PruneState, so its zero versus initialized maps are unobservable"
		return result, err
	}
	pendingImages, err := state.PendingImages()
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every caller returns immediately on this error, discarding the PruneState, so its zero versus initialized maps are unobservable"
		return result, err
	}
	result.PendingImages = pendingImages
	probeKeys, probeErr := pendingImageJobProbeKeys(pendingImages)
	if probeErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every caller returns immediately on this error, discarding the PruneState, so its zero versus initialized maps are unobservable"
		return result, probeErr
	}
	liveJobKeys, liveErr := state.LivePendingImageJobKeys(probeKeys)
	if liveErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every caller returns immediately on this error, discarding the PruneState, so its zero versus initialized maps are unobservable"
		return result, liveErr
	}
	result.LiveJobKeys = liveJobKeys
	for _, h := range handles {
		identity := noteIdentity(h)
		if identity.Slug == "" {
			continue
		}
		if identity.Task {
			// Task sandboxes are transient workers: always reclaimable once
			// stopped, and never representative of a project's liveness.
			if msb.IsSandboxInactive(h.Status()) {
				result.Tasks = append(result.Tasks, h)
			}
			continue
		}
		key := state.Key{Slug: identity.Slug, Agent: identity.Agent}
		if prunable(h, age) {
			result.ToPrune[key] = h
			continue
		}
		result.ToKeep[key] = h
	}
	return result, nil
}

// retires reports whether key's project VM is reclaimed in this pass, which
// retires the key's runner images that nothing else retains. Home volumes are
// not covered: they age out independently (see keepsVolume).
func (pruneState PruneState) retires(key state.Key) bool {
	_, retired := pruneState.ToPrune[key]
	return retired
}

// keptVMRefUnknown reports whether key's kept project VM exposes no image
// reference: its config could not be read, or its rootfs source did not decode.
// The ref it holds is then unknown, so no candidate of that key can be ruled out
// as the one it boots from.
func (pruneState PruneState) keptVMRefUnknown(key state.Key) bool {
	handle, kept := pruneState.ToKeep[key]
	return kept && handle.Image() == ""
}

// keeping returns the state retaining the leftInPlace VMs as well: stale
// project VMs the sandbox phase did not remove. Their keys are retained, which
// covers a survivor under the same name that uses another image than the listed
// VM, and the listed VMs count as kept, which covers a reference that names no
// agent. The sets are copied, so the snapshot this was derived from is unchanged.
func (pruneState PruneState) keeping(leftInPlace map[state.Key]msb.SandboxHandle) PruneState {
	result := pruneState
	result.ToKeep = make(map[state.Key]msb.SandboxHandle)
	maps.Copy(result.ToKeep, pruneState.ToKeep)
	maps.Copy(result.ToKeep, leftInPlace)
	result.RetainKeys = make(map[state.Key]struct{})
	maps.Copy(result.RetainKeys, pruneState.RetainKeys)
	for key := range leftInPlace {
		result.RetainKeys[key] = struct{}{}
	}
	return result
}

// WithoutVMRetirement returns the state in which no key is retired: every
// project VM counts as kept. It is for a pass that removes no VM, where a stale
// VM outlives the pass and keeps referencing its image, so retiring its key
// would reclaim an image the VM still names. RetainKeys is left alone: the
// invocation retains what it is about to use, and this state does not by itself
// defer the native image-data prune. The sets are copied, so the snapshot this
// was derived from is unchanged.
func (pruneState PruneState) WithoutVMRetirement() PruneState {
	result := pruneState
	result.ToKeep = make(map[state.Key]msb.SandboxHandle, len(pruneState.ToKeep)+len(pruneState.ToPrune))
	maps.Copy(result.ToKeep, pruneState.ToKeep)
	maps.Copy(result.ToKeep, pruneState.ToPrune)
	result.ToPrune = nil
	return result
}

// keepsVolume reports whether key's home volume survives this pass: a key with a
// kept project VM, or one the current invocation retains, keeps its volume
// regardless of age. Every other key's volumes age out independently of VM
// liveness, so only these two keep a volume alive.
func (pruneState PruneState) keepsVolume(key state.Key) bool {
	if _, kept := pruneState.ToKeep[key]; kept {
		return true
	}
	_, retained := pruneState.RetainKeys[key]
	return retained
}

// pendingImageLiveForKey reports whether key's marker is live: either created
// within the prune age or backed by a live background job holding its lock.
func (pruneState PruneState) pendingImageLiveForKey(key state.Key, pending state.PendingImage) bool {
	if pending.LiveAt(time.Now(), pruneState.Age) {
		return true
	}
	_, liveJob := pruneState.LiveJobKeys[key]
	return liveJob
}

// hasLivePendingImage reports whether any pending-image marker is within the
// prune age or held by a live background job.
func (pruneState PruneState) hasLivePendingImage() bool {
	if len(pruneState.LiveJobKeys) > 0 {
		return true
	}
	for _, pending := range pruneState.PendingImages {
		if pending.LiveAt(time.Now(), pruneState.Age) {
			return true
		}
	}
	return false
}

// hasLiveBuildingPendingImage reports whether the Docker sweep must stand
// down: any held background-job lock, or any key with a live building marker.
// A background job can hold its lock while its key still carries a completed
// marker (for example when it rebuilds over a changed local base), and a Docker
// build may still be producing or referencing dangling layers, so any held lock
// defers the Docker sweep for the pass.
func (pruneState PruneState) hasLiveBuildingPendingImage() bool {
	if len(pruneState.LiveJobKeys) > 0 {
		return true
	}
	for key, pending := range pruneState.PendingImages {
		if pending.Status == state.PendingImageStatusBuilding &&
			pruneState.pendingImageLiveForKey(key, pending) {
			return true
		}
	}
	return false
}

// pendingImageJobProbeKeys returns every key whose background-job lock must be
// probed: keys with pending-image markers and keys with a job-lock file, so a
// lock acquired at disposition before its task writes a marker still counts as
// live. The result is sorted for deterministic probing.
func pendingImageJobProbeKeys(pending map[state.Key]state.PendingImage) ([]state.Key, error) {
	lockKeys, err := state.PendingImageJobLockKeys()
	if err != nil {
		return nil, err
	}
	seen := make(map[state.Key]struct{}, len(pending)+len(lockKeys))
	keys := make([]state.Key, 0, len(pending)+len(lockKeys))
	for key := range pending {
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for _, key := range lockKeys {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	slices.SortFunc(keys, comparePendingImageKeys)
	return keys, nil
}

// sortedPendingImageKeys returns the pending-image map's keys in stable order so
// retention and cleanup traverse markers deterministically.
func sortedPendingImageKeys(pending map[state.Key]state.PendingImage) []state.Key {
	keys := slices.Collect(maps.Keys(pending))
	slices.SortFunc(keys, comparePendingImageKeys)
	return keys
}

// comparePendingImageKeys orders keys by slug and then agent.
func comparePendingImageKeys(a, b state.Key) int {
	if bySlug := cmp.Compare(a.Slug, b.Slug); bySlug != 0 {
		return bySlug
	}
	return cmp.Compare(a.Agent, b.Agent)
}

// keepsPendingImage reports whether a runner image reference is retained by a
// live pending-image marker: a building marker retains every runner ref of its
// key, while a built or loaded marker retains its pending ref and the cache ref
// recorded for reuse before loading.
func (pruneState PruneState) keepsPendingImage(ref string, key state.Key) bool {
	if _, live := pruneState.LiveJobKeys[key]; live {
		if _, marked := pruneState.PendingImages[key]; !marked {
			return true
		}
	}
	if pending := pruneState.PendingImages[key]; pending.Status == state.PendingImageStatusBuilding &&
		pruneState.pendingImageLiveForKey(key, pending) {
		return true
	}
	for _, key := range sortedPendingImageKeys(pruneState.PendingImages) {
		pending := pruneState.PendingImages[key]
		if !pruneState.pendingImageLiveForKey(key, pending) {
			continue
		}
		if pending.Status != state.PendingImageStatusBuilt &&
			pending.Status != state.PendingImageStatusLoaded {
			continue
		}
		if pending.Ref != "" && pending.Ref == ref {
			return true
		}
		if pending.ReusedRef != "" && pending.ReusedRef == ref {
			return true
		}
	}
	return false
}

// clearExpiredPendingImages removes markers older than the prune age from the
// state root. Only a mutating prune calls it; expired markers are ignored for
// retention even on a dry run. The marker is re-read and re-checked for expiry
// under the state locks while the key's background-job lock is held, so a fresh
// replacement written after the snapshot is preserved and a live job's marker is
// left intact. Markers are prune/adoption state only, so clearing one never
// touches HomeState.
func (pruneState PruneState) clearExpiredPendingImages() []error {
	var errs []error
	for _, key := range sortedPendingImageKeys(pruneState.PendingImages) {
		pending := pruneState.PendingImages[key]
		if pruneState.pendingImageLiveForKey(key, pending) {
			continue
		}
		releaseJob, acquired, err := state.TryAcquirePendingImageJobLock(key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !acquired {
			continue
		}
		if err := state.ClearExpiredPendingImage(key, time.Now(), pruneState.Age); err != nil {
			errs = append(errs, err)
		}
		releaseJob()
	}
	return errs
}

// allowsNativeImagePrune reports whether the runtime's native image-data prune
// may run. It reclaims cached image data that no sandbox references and cannot
// honor RetainKeys or pending-image markers, so it would discard the very image
// a retaining invocation (a `run`/`shell`, pre-loading) or a pending background
// build is about to use. Retaining nothing is necessary, not sufficient:
// nativePruneSpares has to allow the sweep too.
func (pruneState PruneState) allowsNativeImagePrune() bool {
	return len(pruneState.RetainKeys) == 0 && !pruneState.hasLivePendingImage()
}

// keepImage reports whether an msb image reference should be retained. artifact
// must be the parse of imageHandle's reference (the caller parses each listed
// reference once and passes it in, so a reference read back from the microsandbox
// cache is never parsed twice). A ref a kept sandbox still holds is always
// retained, as is every ref of a kept sandbox that holds none (its reference is
// unknown), one whose key the current invocation is about to use (the run's
// own project, so a run never reclaims the image it is about to import), and
// one retained by a live pending-image marker. Otherwise the ref survives while
// it parses an agent and was used within the prune age; a ref whose key is being
// pruned, an agent-less ref, and an aged-out one are surplus.
func keepImage(
	imageHandle msb.ImageHandle,
	artifact naming.ArtifactInfo,
	pruneState PruneState,
	keptImageRefs map[string]struct{},
) bool {
	if _, used := keptImageRefs[imageHandle.Reference()]; used {
		return true
	}
	key := state.Key{Slug: artifact.Slug, Agent: artifact.Agent}
	if pruneState.keptVMRefUnknown(key) {
		return true
	}
	if _, retain := pruneState.RetainKeys[key]; retain {
		return true
	}
	if pruneState.keepsPendingImage(imageHandle.Reference(), key) {
		return true
	}
	if pruneState.retires(key) {
		return false
	}
	return artifact.Agent != "" && imageWithinAge(imageHandle, pruneState.Age)
}

// imageWithinAge reports whether an image was used within the prune age, falling
// back to its creation time when it was never used. A zero age disables the
// recency rule and a zero timestamp counts as not-within-age.
func imageWithinAge(imageHandle msb.ImageHandle, age time.Duration) bool {
	if age <= 0 {
		return false
	}
	used := imageHandle.LastUsedAt()
	if used.IsZero() {
		used = imageHandle.CreatedAt()
	}
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="the boundary is an exact nanosecond equality between time.Since and the age, with no injectable clock to hit it; < and <= agree on every reachable input"
	return time.Since(used) < age
}

// volumeOlderThan reports whether a home volume was created at least age ago. An
// unknown creation time (the zero time the runtime reports when it cannot say)
// is never older than the age, so such a volume is kept rather than read as
// infinitely old. A non-positive age disables the age gate, so a threshold-less
// caller reclaims every unattached volume whose creation time is known.
func volumeOlderThan(createdAt time.Time, age time.Duration) bool {
	if createdAt.IsZero() {
		return false
	}
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="the boundary is an exact nanosecond equality between time.Since and the age, with no injectable clock to hit it; >= and > agree on every reachable input"
	return time.Since(createdAt) >= age
}

// referencedImages collects the image references that kept sandboxes currently
// point at. An image still in use by a kept sandbox must not be removed, even
// when it is a digest ref rather than a per-agent "-latest" tag (pre-redesign
// VMs), since msb rejects removal of an image its database still references.
func referencedImages(kept map[state.Key]msb.SandboxHandle) map[string]struct{} {
	result := make(map[string]struct{}, len(kept))
	for _, handle := range kept {
		if ref := handle.Image(); ref != "" {
			result[ref] = struct{}{}
		}
	}
	return result
}

// keySet indexes keys for membership tests, returning nil for none.
func keySet(keys []state.Key) map[state.Key]struct{} {
	if len(keys) == 0 {
		return nil
	}
	set := make(map[state.Key]struct{}, len(keys))
	for _, key := range keys {
		set[key] = struct{}{}
	}
	return set
}

// noteIdentity resolves a sandbox's project key and kind, reading its labels
// (authoritative for anything the launcher created) and falling back to the name
// heuristic for a sandbox created before the labels existed. A config read error
// degrades to the name fallback rather than failing the whole prune.
func noteIdentity(h msb.SandboxHandle) naming.ArtifactInfo {
	labels, _ := sandboxLabels(h)
	return naming.SandboxIdentity(h.Name(), labels)
}

// sandboxLabels reads a non-nil sandbox handle's labels. readErr is non-nil
// when the config read failed, so a caller that must not guess the identity
// from the name — the purge planner, which records what it reads as the
// plan's classification — can refuse the ambiguous ones instead of caching a
// fallback. Callers that degrade to the name heuristic ignore readErr. A
// handle with no config reads as label-less with no error.
func sandboxLabels(h msb.SandboxHandle) (map[string]string, error) {
	cfg, err := h.Config()
	if err != nil {
		return nil, err
	}
	var labels map[string]string
	if cfg != nil {
		labels = cfg.Labels
	}
	return labels, nil
}

// prunable reports whether a project VM should be reclaimed: a stopped VM older
// than the age threshold.
func prunable(h msb.SandboxHandle, age time.Duration) bool {
	return prunableAt(h.Status(), h.UpdatedAt(), age)
}

func prunableAt(status msb.SandboxStatus, updatedAt time.Time, age time.Duration) bool {
	if !msb.IsSandboxInactive(status) {
		return false
	}
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="the boundary is an exact nanosecond equality between time.Since and the threshold, with no injectable clock to hit it; >= and > agree on every reachable input"
	return time.Since(updatedAt) >= age
}
