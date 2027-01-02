package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// syncHomeManifestOnKeep merges the image's current home manifest into the
// existing volume when it differs from the recorded one, then records the new
// digest and manifest. State is only written after the merge succeeds; a
// missing image manifest records the digest alone, and a missing state is a
// no-op. Under skipVM nothing is read or written.
func (vm *Manager) syncHomeManifestOnKeep(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	oldVolume string,
	info image.ImageInfo,
	skipVM bool,
	ui OpsUI,
) error {
	if skipVM {
		return nil
	}
	release, err := acquireVolumeWriteLock(ctx, oldVolume, func() {
		ui.Infof("waiting for the volume edit session on %q to finish before merging the home volume", oldVolume)
	})
	if err != nil {
		return fmt.Errorf(
			"wait for home volume %q to become writable (finish any volume edit session and retry): %w",
			oldVolume,
			err,
		)
	}
	defer release()
	st, err := state.ReadState(k)
	if err != nil {
		if errors.Is(err, state.ErrStateNotFound) {
			return vm.RecordHomeImage(k, info.Digest, ui)
		}
		return fmt.Errorf("read home state: %w", err)
	}
	if st.HomeVolume != oldVolume {
		return fmt.Errorf(
			"home volume changed concurrently before merge (planned %q, recorded %q): %w",
			oldVolume,
			st.HomeVolume,
			errHomeStateChangedConcurrently,
		)
	}
	imageRef := imageRefFor(info)
	theirs, fallback, err := vm.readHomeManifestForKeep(ctx, k, imageRef, oldVolume, info.Digest, ui)
	if err != nil {
		return err
	}
	if fallback {
		return nil
	}
	// ReadHomeManifest already validated the manifest, so it encodes.
	encodedTheirs, _ := theirs.Encode()
	manifest := string(encodedTheirs)
	if st.HomeManifest == manifest {
		return vm.recordHomeImageAndManifest(k, info.Digest, manifest, oldVolume, st.HomeManifest)
	}
	var base *homemanifest.Manifest
	if st.HomeManifest != "" {
		parsedBase, parseErr := homemanifest.Parse([]byte(st.HomeManifest))
		if parseErr != nil {
			return fmt.Errorf("recorded home manifest: %w", parseErr)
		}
		base = &parsedBase
	}
	result, err := vm.mergeHomeVolume(ctx, client, k, oldVolume, info, base, theirs, ui)
	if err != nil {
		return err
	}
	for _, conflict := range result.Conflicts {
		ui.Infof("home file changed in both the image and the volume; kept your version: %s", conflict)
	}
	if base == nil && result.Kept > 0 {
		noun := "paths"
		if result.Kept == 1 {
			noun = "path"
		}
		ui.Infof("merged the image's home into the volume; kept %d existing %s", result.Kept, noun)
	}
	return vm.recordHomeImageAndManifest(k, info.Digest, manifest, oldVolume, st.HomeManifest)
}

func (vm *Manager) mergeHomeVolume(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	oldVolume string,
	info image.ImageInfo,
	base *homemanifest.Manifest,
	theirs homemanifest.Manifest,
	ui OpsUI,
) (homemanifest.MergeResult, error) {
	// A request of validated manifests and plain fields always encodes.
	request, _ := json.Marshal(homemanifest.MergeRequest{Base: base, Theirs: theirs})
	var result homemanifest.MergeResult
	err := withThrowawaySandbox(ctx, vm.dclient, client, k, info, throwawaySandbox{
		purpose: "home merge",
		mounts: map[string]msb.MountConfig{
			homeMount: msb.Mount.Named(oldVolume, msb.MountOptions{}),
		},
		spinnerLabel: "",
	}, ui, func(sb msb.Sandbox, _ termio.Spinner) error {
		out, execErr := sb.Exec(
			ctx,
			guest.HelperPath,
			[]string{"home-merge", homeMount},
			msb.ExecRequest{User: guest.RootUser, StdinBytes: request},
		)
		if execErr != nil {
			return errors.Join(fmt.Errorf("run home merge: %w", execErr), handPartialMergedHomeToUser(ctx, sb))
		}
		if !out.Success() {
			return errors.Join(
				fmt.Errorf("home merge failed (exit %d): %s", out.ExitCode(), out.Stderr()),
				handPartialMergedHomeToUser(ctx, sb),
			)
		}
		if chownErr := chownVolumeTarget(ctx, sb, homeMount); chownErr != nil {
			chownFailure := fmt.Errorf("hand merged home files to %s: %w", guest.DefaultUser, chownErr)
			if cleanupErr := handPartialMergedHomeToUser(ctx, sb); cleanupErr != nil {
				return errors.Join(chownFailure, cleanupErr)
			}
			return chownFailure
		}
		if unmarshalErr := json.Unmarshal([]byte(out.Stdout()), &result); unmarshalErr != nil {
			return fmt.Errorf("parse home merge result: %w", unmarshalErr)
		}
		return nil
	})
	if err != nil {
		return homemanifest.MergeResult{}, err
	}
	return result, nil
}

// handPartialMergedHomeToUser hands a partially written merge result to the
// runtime user under a fresh bounded context, so cancellation of the merge does
// not leave root-owned entries in the volume.
func handPartialMergedHomeToUser(ctx context.Context, sb msb.Sandbox) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), options.SandboxStopTimeout)
	defer cancel()
	if err := chownVolumeTarget(cleanupCtx, sb, homeMount); err != nil {
		return fmt.Errorf("hand partially merged home files to %s: %w", guest.DefaultUser, err)
	}
	return nil
}

// readHomeManifestForKeep reads the image's home manifest and applies the
// no-manifest and read-failure fallbacks, reporting fallback=true when no merge
// should run. Both fallbacks reject a concurrent change of the recorded home
// volume instead of letting the launch proceed on the old volume.
func (vm *Manager) readHomeManifestForKeep(
	ctx context.Context,
	k state.Key,
	imageRef, oldVolume, digest string,
	ui OpsUI,
) (homemanifest.Manifest, bool, error) {
	theirs, err := image.ReadHomeManifest(ctx, vm.dclient, imageRef)
	if err == nil {
		return theirs, false, nil
	}
	switch {
	case errors.Is(err, image.ErrNoHomeManifest):
		if checkErr := checkHomeVolumeUnchanged(k, oldVolume); checkErr != nil {
			return homemanifest.Manifest{}, false, checkErr
		}
		return homemanifest.Manifest{}, true, vm.RecordHomeImage(k, digest, ui)
	case errors.Is(err, image.ErrMalformedHomeManifest):
		return homemanifest.Manifest{}, false, err
	default:
		if checkErr := checkHomeVolumeUnchanged(k, oldVolume); checkErr != nil {
			return homemanifest.Manifest{}, false, checkErr
		}
		ui.Warnf(
			"failed to read home manifest from image %s: %v; leaving the home volume unchanged (retrying next run)",
			imageRef,
			err,
		)
		return homemanifest.Manifest{}, true, nil
	}
}

var errHomeStateChangedConcurrently = errors.New("home state changed concurrently; retry the run")

// checkHomeVolumeUnchanged rejects a merge fallback when another operation
// recorded a different home volume while the image manifest was being read, so
// the launch does not proceed on the old volume.
func checkHomeVolumeUnchanged(k state.Key, oldVolume string) error {
	cur, err := state.ReadState(k)
	if err != nil {
		if errors.Is(err, state.ErrStateNotFound) {
			return nil
		}
		return fmt.Errorf("read home state: %w", err)
	}
	if cur.HomeVolume != oldVolume {
		return fmt.Errorf(
			"home volume changed concurrently before merge (planned %q, recorded %q): %w",
			oldVolume,
			cur.HomeVolume,
			errHomeStateChangedConcurrently,
		)
	}
	return nil
}

// recordHomeImageAndManifest updates the stored image digest and home manifest
// for a project, preserving every other state field, only when the volume and
// base manifest are still the values the merge was planned from. Missing state
// is a no-op.
func (vm *Manager) recordHomeImageAndManifest(
	k state.Key,
	digest, manifest, expectedVolume, expectedBaseManifest string,
) error {
	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		if cur.HomeVolume != expectedVolume || cur.HomeManifest != expectedBaseManifest {
			// gomutants:disable-next-line RETURN_TRUE reason="WithHomeState discards the write flag when fn returns an error"
			return false, fmt.Errorf("record home image and manifest: %w", errHomeStateChangedConcurrently)
		}
		cur.ImageDigest = digest
		cur.HomeManifest = manifest
		cur.PendingHomeSync = false
		return true, nil
	}); err != nil {
		return err
	}
	return nil
}
