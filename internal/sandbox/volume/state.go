package volume

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// homeVolumeDecision is the outcome of the shared home-volume resolution: reuse
// the recorded volume, adopt a surviving one, or create fresh.
type homeVolumeDecision int

const (
	homeDecisionReuse homeVolumeDecision = iota
	homeDecisionRecover
	homeDecisionCreate
)

// homeVolumePlan is the single reuse → recover → create decision. ResolveHomeVolume
// commits it; PreviewHomeVolume reports it without writing. Keeping the decision
// in one place is what stops the --dry-run preview from drifting from the real
// path.
//
//exhaustruct:ignore
type homeVolumePlan struct {
	decision homeVolumeDecision
	// volume is the recorded volume to reuse (homeDecisionReuse) or the
	// surviving volume to adopt (homeDecisionRecover). Empty on create.
	volume string
	// candidate is the recovery candidate the decision was taken from, kept so
	// the commit path can retire a spent adoption claim. Empty when no recovery
	// was attempted (a recorded volume was reused).
	candidate string
	// recordedGone is true when the state named a volume that no longer
	// resolves, so the real caller warns before recovering or creating.
	recordedGone bool
	// stateReadErr is the error from reading state (nil when the document
	// read), so the real caller warns about a corrupt document.
	stateReadErr error
	// state is the snapshot for rechecking the home references under the lock.
	state *state.HomeState
}

// resolveHomeVolumePlan makes the shared reuse → recover → create decision with
// read-only lookups; committing it is the caller's job. Resolution order:
//
//  1. a pending RecoveredHomeVolume (recorded by a VM-only identity adoption)
//     is adopted if it still exists;
//  2. a recorded volume that still resolves is reused;
//  3. the live VM's mounted volume (recoveredVolume) is adopted if it still
//     exists, so a lost state file does not mint a duplicate volume and orphan
//     the previous one;
//  4. otherwise a fresh volume is created.
//
// A lookup error that is not true absence fails closed, so a transient
// error can never be mistaken for a gone volume.
func resolveHomeVolumePlan(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	findLiveHome func() (string, error),
) (homeVolumePlan, error) {
	st, stateReadErr := state.ReadState(k)
	if stateReadErr != nil {
		st = &state.HomeState{}
	}

	// A VM-only identity adoption destroyed the legacy VM and recorded its
	// home volume here first, because the VM is then gone and cannot be read.
	// Finish that recovery so the volume becomes the project's HomeVolume.
	if st.RecoveredHomeVolume != "" {
		plan, err := planFromRecoveryCandidate(ctx, client, st.RecoveredHomeVolume)
		plan.state = st
		return plan, err
	}

	if st.HomeVolume != "" {
		if _, err := client.GetVolume(ctx, st.HomeVolume); err == nil {
			return homeVolumePlan{decision: homeDecisionReuse, volume: st.HomeVolume, state: st}, nil
		} else if !msb.IsVolumeNotFound(err) {
			return homeVolumePlan{}, fmt.Errorf("checking home volume %q: %w", st.HomeVolume, err)
		}
	}

	recoveredVolume, err := findLiveHome()
	if err != nil {
		if st.Learn != nil {
			return homeVolumePlan{}, fmt.Errorf("checking the project VM for home-volume recovery: %w", err)
		}
		recoveredVolume = ""
	}
	plan, err := planFromRecoveryCandidate(ctx, client, recoveredVolume)
	plan.state = st
	plan.stateReadErr = stateReadErr
	plan.recordedGone = st.HomeVolume != ""
	return plan, err
}

// planFromRecoveryCandidate confirms candidate and returns the recover-or-create
// decision: the candidate when it still exists, otherwise a fresh create.
func planFromRecoveryCandidate(
	ctx context.Context,
	client msb.Client,
	candidate string,
) (homeVolumePlan, error) {
	recovered, ok, err := confirmedRecoveredVolume(ctx, client, candidate)
	if err != nil {
		return homeVolumePlan{}, err
	}
	if ok {
		return homeVolumePlan{
			decision:  homeDecisionRecover,
			volume:    recovered,
			candidate: candidate,
		}, nil
	}
	return homeVolumePlan{decision: homeDecisionCreate, candidate: candidate}, nil
}

// HomeVolumePlan is a resolved, not-yet-committed home-volume decision.
// Planning performs only read lookups so a caller that must settle the final
// run image before creating a fresh home can plan once and commit afterward.
type HomeVolumePlan struct {
	plan homeVolumePlan
}

// PlanHomeVolume resolves the home volume a run would use without writing.
// Callers that must inspect the decision before committing it use NeedsCreate
// and CommitHomeVolumePlan instead of resolving a second time.
func PlanHomeVolume(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	findLiveHome func() (string, error),
) (HomeVolumePlan, error) {
	plan, err := resolveHomeVolumePlan(ctx, client, k, findLiveHome)
	if err != nil {
		return HomeVolumePlan{}, err
	}
	return HomeVolumePlan{plan: plan}, nil
}

// NeedsCreate reports whether committing the plan creates and prefills a fresh
// home volume.
func (plan HomeVolumePlan) NeedsCreate() bool {
	return plan.plan.decision == homeDecisionCreate
}

// CommitHomeVolumePlan commits a plan returned by PlanHomeVolume: it adopts a
// surviving volume by writing recovered state, or creates and prefills a fresh
// volume. It never resolves the decision a second time.
func (vm *Manager) CommitHomeVolumePlan(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	info image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	plan HomeVolumePlan,
	ui OpsUI,
) (string, state.HomeState, error) {
	return vm.commitResolvedHomeVolumePlan(ctx, client, k, info, skipVM, fingerprints, plan.plan, ui)
}

// ResolveHomeVolume determines the home volume to mount for a project run and
// commits the decision: it repairs state and prefills a fresh volume. It shares
// resolveHomeVolumePlan with PreviewHomeVolume so the two cannot drift.
//
// skipVM passes through to EnsureNewHome: a fresh home is neither created nor
// recorded, because its prefill spawns a VM; the first real run creates it.
func (vm *Manager) ResolveHomeVolume(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	info image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	findLiveHome func() (string, error),
	ui OpsUI,
) (string, state.HomeState, error) {
	plan, err := resolveHomeVolumePlan(ctx, client, k, findLiveHome)
	if err != nil {
		return "", state.HomeState{}, err
	}
	return vm.commitResolvedHomeVolumePlan(ctx, client, k, info, skipVM, fingerprints, plan, ui)
}

// commitResolvedHomeVolumePlan warns about a stale state and commits the
// already-resolved plan.
func (vm *Manager) commitResolvedHomeVolumePlan(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	info image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	plan homeVolumePlan,
	ui OpsUI,
) (string, state.HomeState, error) {
	if plan.stateReadErr != nil && !errors.Is(plan.stateReadErr, state.ErrStateNotFound) {
		ui.Warnf("could not read state file for project %q: %v", k.Slug, plan.stateReadErr)
	}
	if plan.recordedGone && plan.decision == homeDecisionCreate {
		ui.Warnf("existing home volume %q not found, creating fresh", plan.state.HomeVolume)
	}
	if plan.decision == homeDecisionReuse {
		return plan.volume, *plan.state, nil
	}
	return vm.commitHomeVolumePlan(ctx, client, k, info, skipVM, fingerprints, plan, ui)
}

var errHomeReferencesChanged = errors.New("home volume changed concurrently; retry the run")

func (plan homeVolumePlan) checkHomeReferences(current *state.HomeState) error {
	if current.HomeVolume != plan.state.HomeVolume || current.RecoveredHomeVolume != plan.state.RecoveredHomeVolume {
		return errHomeReferencesChanged
	}
	return nil
}

// commitHomeVolumePlan performs the writes for a non-reuse decision: it
// adopts the plan's surviving volume by writing a recovered state, or falls back
// to a fresh prefill when none survives.
//
// The rebuild runs through RecoverHomeState, the only wholesale writer: it
// repairs a missing or unparsable document, and a still-readable prior
// document (recorded volume gone) is carried forward so its fingerprints, which
// describe the live VM rather than the home volume, survive and dropping them
// does not trigger a spurious rebuild (see specs/vm/reconfig-decision.md).
func (vm *Manager) commitHomeVolumePlan(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	info image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	plan homeVolumePlan,
	ui OpsUI,
) (string, state.HomeState, error) {
	if plan.decision == homeDecisionCreate {
		volName, hs, err := vm.EnsureNewHome(ctx, client, k, info, skipVM, fingerprints, *plan.state, ui)
		if err == nil {
			clearAdoptionClaim(k, plan.candidate, ui)
		}
		return volName, hs, err
	}

	ui.Warnf(
		"state for project %q needs home-volume recovery; recovering home volume %q",
		k.Slug,
		plan.volume,
	)
	var recoveredState state.HomeState
	callbackRan := false
	hasReview := plan.state.Learn != nil
	if err := recoverHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if err := plan.checkHomeReferences(cur); err != nil {
			if cur.HomeVolume == plan.volume && cur.RecoveredHomeVolume == "" {
				callbackRan = true
				recoveredState = *cur
				return false, nil
			}
			return false, err
		}
		callbackRan = true
		hasReview = hasReview || cur.Learn != nil
		rebuild := !exists || cur.RecoveredHomeVolume != ""
		recoveredState = applyRecoveredHomeState(cur, plan.volume, info.Digest, rebuild, fingerprints)
		*cur = recoveredState
		return true, nil
	}); err != nil {
		if errors.Is(err, errHomeReferencesChanged) || hasReview {
			return "", state.HomeState{}, fmt.Errorf("recover home state: %w", err)
		}
		ui.Warnf("failed to recover state file: %v", err)
	} else {
		// The recovered volume is now the project's HomeVolume and the marker is
		// gone, so the adoption claim that recorded ownership is spent.
		clearAdoptionClaim(k, plan.volume, ui)
	}
	if !callbackRan {
		// The transaction failed before it could run the callback (lock or read
		// failure): still return a usable state rebuilt from the recovered
		// volume alone, carrying only the retained-replacement record forward.
		prior := new(state.HomeState)
		if plan.state != nil {
			prior.RetainedHomeVolumes = slices.Clone(plan.state.RetainedHomeVolumes)
			prior.RetainedHomeVolumeManifests = maps.Clone(plan.state.RetainedHomeVolumeManifests)
		}
		recoveredState = applyRecoveredHomeState(prior, plan.volume, info.Digest, true, fingerprints)
	}
	return plan.volume, recoveredState, nil
}

// clearAdoptionClaim retires a spent identity-adoption claim after the recovered
// volume has been folded into the project's own state. Best-effort: a stale
// claim is harmless once the legacy VM is gone, so a failure only warns.
func clearAdoptionClaim(k state.Key, volume string, ui termio.Logger) {
	if volume == "" {
		return
	}
	if err := clearAdoptedHomeVolume(k.Slug, volume); err != nil {
		ui.Warnf("failed to clear the adoption claim for volume %q: %v", volume, err)
	}
}

// confirmedRecoveredVolume returns the candidate volume when it is non-empty and
// still exists, so recovery only adopts a volume that can actually be mounted.
// Absence (the SDK's volume-not-found error) reports "not confirmed" with a nil
// error, falling back to a fresh prefill. Any other lookup error is a transient
// failure and is returned so the caller fails closed rather than duplicating the
// volume.
func confirmedRecoveredVolume(ctx context.Context, client msb.Client, candidate string) (string, bool, error) {
	if candidate == "" {
		return "", false, nil
	}
	if _, err := client.GetVolume(ctx, candidate); err != nil {
		if !msb.IsVolumeNotFound(err) {
			return "", false, fmt.Errorf("checking recovered home volume %q: %w", candidate, err)
		}
		return "", false, nil
	}
	return candidate, true, nil
}

// applyRecoveredHomeState updates cur in place with the recovered volume and
// digest and returns the resulting document. Recovery owns HomeVolume,
// ImageDigest, and clearing RecoveredHomeVolume; it also clears HomeManifest
// when the recovered volume differs from the prior one, because the recorded
// baseline belongs to the previous volume. Every other field of a usable prior
// survives by default, including fields added to HomeState later. Learn is
// the exception: it survives only when it names the recovered volume,
// including across a rebuild from a pending adoption marker. With rebuild set
// (no usable prior: missing, unparsable, or carrying a pending
// identity-adoption marker), cur is reset to a fresh fingerprinted state so
// recovery never leaves a fingerprint-less state beside a live VM.
func applyRecoveredHomeState(
	cur *state.HomeState,
	recoveredVolume, digest string,
	rebuild bool,
	fingerprints state.Fingerprints,
) state.HomeState {
	learn := cur.Learn
	if rebuild {
		retained := slices.Clone(cur.RetainedHomeVolumes)
		retainedManifests := maps.Clone(cur.RetainedHomeVolumeManifests)
		*cur = state.NewHomeState(recoveredVolume, digest)
		*cur = fingerprints.Apply(*cur)
		cur.RetainedHomeVolumes = retained
		cur.RetainedHomeVolumeManifests = retainedManifests
	} else {
		if cur.HomeVolume != recoveredVolume {
			cur.HomeManifest = ""
			cur.PendingHomeSync = false
		}
		cur.HomeVolume = recoveredVolume
		cur.ImageDigest = digest
		cur.RecoveredHomeVolume = ""
	}
	if learn != nil && learn.HomeVolume == recoveredVolume {
		cur.Learn = learn
	} else {
		cur.Learn = nil
	}
	return *cur
}

// recoverHomeState is the wholesale state transaction a recovered or fresh home
// volume's state is written through. It is a seam because a state write fails only for
// environmental reasons that cannot be forced in-process (a read-only state
// directory, a full disk, a durability error, or an inode at the state path).
var recoverHomeState = state.RecoverHomeState

// EnsureNewHome creates a fresh home volume from the image and writes the state.
// It seeds the state with the desired config fingerprints so a fresh state is
// never fingerprint-less while its VM exists.
//
// Under skipVM nothing is created or written: the prefill spawns a throwaway
// VM, and recording an unprefilled volume would make every later run reuse an
// empty home. The would-be name and state are returned for the preview.
//
// A failed state write surfaces the error and removes the volume it just
// created, so a run never proceeds against a volume the launcher has no record
// of. The volume is kept when the write error reports an
// installed-but-not-durable document (state.WriteInstalled): the installed state
// already names it, so rolling it back would strand the state on a removed
// volume (see specs/state/state-model.md).
//
// The commit rechecks the home volume and review from the resolution
// snapshot. If another launcher committed a fresh volume, use that volume.
// If an owner saved a new review during prefill, retry resolution instead of
// replacing state based on a snapshot that did not account for that review.
func (vm *Manager) EnsureNewHome(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	info image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	observed state.HomeState,
	ui OpsUI,
) (string, state.HomeState, error) {
	if skipVM {
		volName := HomeVolumeName(k)
		hs := fingerprints.Apply(state.NewHomeState(volName, info.Digest))
		hs.RetainedHomeVolumes = slices.Clone(observed.RetainedHomeVolumes)
		hs.RetainedHomeVolumeManifests = maps.Clone(observed.RetainedHomeVolumeManifests)
		ui.Infof("dry-run-vm: would create and prefill home volume %q (deferred to the next run with a VM)", volName)
		return volName, hs, nil
	}

	volName, err := createHomeVolume(ctx, client, k)
	if err != nil {
		return "", state.HomeState{}, err
	}

	if err := vm.PrefillVolume(ctx, client, k, volName, info, ui); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), options.SandboxStopTimeout)
		defer cancel()
		vm.cleanupVolume(cleanupCtx, client, volName, ui)
		return "", state.HomeState{}, err
	}

	hs := fingerprints.Apply(state.NewHomeState(volName, info.Digest))
	hs.HostCopySettledVolume = volName
	hs.HomeManifest = vm.imageManifestForRecord(ctx, info, ui)
	var concurrentState *state.HomeState
	// Replace wholesale through the recovery transaction: a fresh home volume's
	// state is authoritative, and the path is also reached to repair a malformed
	// state file.
	if err := recoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		if cur.HomeVolume != "" && cur.HomeVolume != observed.HomeVolume {
			adopted := *cur
			concurrentState = &adopted
			// gomutants:disable-next-line RETURN_TRUE reason="writing back the unchanged concurrent document leaves the same state on disk"
			return false, nil
		}
		if cur.Learn != nil && (cur.RecoveredHomeVolume != observed.RecoveredHomeVolume ||
			!reflect.DeepEqual(cur.Learn, observed.Learn)) {
			return false, errors.New("learning session changed concurrently; retry the run to resolve its home")
		}
		hs.RetainedHomeVolumes = slices.Clone(cur.RetainedHomeVolumes)
		hs.RetainedHomeVolumeManifests = maps.Clone(cur.RetainedHomeVolumeManifests)
		*cur = hs
		return true, nil
	}); err != nil {
		vm.cleanupUncommittedVolume(ctx, client, volName, err, ui)
		return "", state.HomeState{}, err
	}
	if concurrentState != nil {
		ui.Infof("home volume %q was created concurrently, using it", concurrentState.HomeVolume)
		vm.cleanupVolume(ctx, client, volName, ui)
		return concurrentState.HomeVolume, *concurrentState, nil
	}
	return volName, hs, nil
}

// homeVolumeNameAttempts bounds the retries when a generated home volume name is
// already taken.
const homeVolumeNameAttempts = 3

// homeVolumeNameGranularity is the timestamp resolution of HomeVolumeName:
// waiting this long yields a new name.
const homeVolumeNameGranularity = time.Second

// sleepForNextHomeVolumeName is the retry wait between home-volume name attempts.
var sleepForNextHomeVolumeName = time.Sleep

// createHomeVolume creates a fresh home volume and returns its name.
// HomeVolumeName has second granularity, so two sessions starting in the same
// second generate the same name; the loser retries with the next name.
func createHomeVolume(ctx context.Context, client msb.Client, k state.Key) (string, error) {
	var err error
	for attempt := 1; ; attempt++ {
		volName := HomeVolumeName(k)
		_, err = client.CreateVolume(ctx, volName, msb.VolumeSpec{Kind: msb.VolumeKindDir})
		if err == nil {
			return volName, nil
		}
		if !msb.IsVolumeAlreadyExists(err) || attempt == homeVolumeNameAttempts {
			return "", fmt.Errorf("create volume %s: %w", volName, err)
		}
		sleepForNextHomeVolumeName(homeVolumeNameGranularity)
	}
}

// imageRefFor resolves the Docker reference to read an image's home manifest
// from: the content digest when recorded, else the Docker tag.
func imageRefFor(info image.ImageInfo) string {
	if info.Digest != "" {
		return info.Digest
	}
	return info.DockerTag
}

// imageManifestForRecord returns the canonical home manifest carried by info
// for recording on a new home volume, or empty when the image has no manifest
// or it cannot be read. A missing manifest is normal for pre-manifest images;
// any other read failure warns and leaves the manifest empty.
func (vm *Manager) imageManifestForRecord(
	ctx context.Context,
	info image.ImageInfo,
	ui termio.Logger,
) string {
	imageRef := imageRefFor(info)
	manifest, err := image.ReadHomeManifest(ctx, vm.dclient, imageRef)
	if err != nil {
		if !errors.Is(err, image.ErrNoHomeManifest) {
			ui.Warnf("failed to read home manifest from image %s: %v", imageRef, err)
		}
		return ""
	}
	// ReadHomeManifest already validated the manifest, so it encodes.
	encoded, _ := manifest.Encode()
	return string(encoded)
}

// RecordHomeImage updates the stored image digest for a project to the
// current digest, preserving the tracked home volume. It is called after the
// image-change prompt so subsequent runs no longer detect a mismatch and do
// not re-prompt. Missing state is a no-op.
func (vm *Manager) RecordHomeImage(k state.Key, currentDigest string, ui termio.Logger) error {
	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.ImageDigest = currentDigest
		cur.PendingHomeSync = false
		return true, nil
	}); err != nil {
		ui.Warnf("failed to update state file: %v", err)
		return err
	}
	return nil
}
