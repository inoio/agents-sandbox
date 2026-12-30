package volume

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// HostCopyUI is the role set the host-copy question needs.
type HostCopyUI interface {
	OpsUI
	termio.Confirmer
	IsInteractive() bool
	DiscardTypeAhead()
}

// openQuestionPrefix marks HostCopySettledVolume while the question is open. A
// host copy or another answer overwrites the mark, so finding it again shows
// that neither happened in between.
const openQuestionPrefix = "asked:"

// HomeWithoutHostCopyResult reports whether the offer replaced the home volume.
type HomeWithoutHostCopyResult struct {
	Replaced bool
}

// errHostCopyAnswerDropped reports why the answer to the host-copy question
// cannot be written.
var errHostCopyAnswerDropped = errors.New("the project does not allow it any more")

// OfferHomeWithoutHostCopy is for a run with provision-host-config off. On a
// home volume that may hold an earlier host copy it offers a new one, as volume
// reset does, keeping the old one, removes the stopped project VM, and reports
// whether it replaced the volume and invalidated VM facts. Without an operator
// (which includes --yes), with a VM that is not safely inactive, and with an
// unreviewed learning session, it only warns. A declined volume is not asked
// about again.
func OfferHomeWithoutHostCopy(
	ctx context.Context,
	dclient docker.Client,
	k state.Key,
	info image.ImageInfo,
	ui HostCopyUI,
) (HomeWithoutHostCopyResult, error) {
	asked, err := state.ReadState(k)
	if errors.Is(err, state.ErrStateNotFound) {
		return HomeWithoutHostCopyResult{}, nil
	}
	if err != nil {
		return HomeWithoutHostCopyResult{}, fmt.Errorf("read state: %w", err)
	}
	old := asked.HomeVolume
	if old == "" || old == asked.HostCopySettledVolume {
		return HomeWithoutHostCopyResult{}, nil
	}
	ui.Warnf("provision-host-config is off, but home volume %q may hold a copy of your host's config from "+
		"before, credentials included. Setup does not wipe the volume: it reconciles the agent's main config and "+
		"removes sibling config-family files except explicit home: targets.", old)
	resetCommand := fmt.Sprintf("agents-sandbox volume reset --agent %s", k.Agent)
	if asked.Learn != nil {
		ui.Warnf("It has an unreviewed learning session: review it with `agents-sandbox config learn`, "+
			"then start a new home volume with `%s`.", resetCommand)
		return HomeWithoutHostCopyResult{}, nil
	}
	if !ui.IsInteractive() {
		ui.Warnf(
			"To start with a new home volume, rerun in an interactive terminal without `--yes` to be asked, or run `%s` "+
				"(--rm also removes the old one, with its sessions, logins and changes made in the sandbox).",
			resetCommand,
		)
		return HomeWithoutHostCopyResult{}, nil
	}
	if !projectVMsAreSafelyInactive(ctx, k) {
		ui.Warnf(
			"To start with a new home volume, stop any running project VM and make sure the launcher can confirm none are active, "+
				"then run again to be asked, or run `%s` "+
				"(--rm also removes the old one, with its sessions, logins and changes made in the sandbox).",
			resetCommand,
		)
		return HomeWithoutHostCopyResult{}, nil
	}

	ui.Infof("A new home volume starts from the image alone, without the copied settings and logins. " +
		"A stopped project VM is removed, with anything installed in it.")
	pending := openQuestionPrefix + rand.Text()
	if err = recordHostCopyAnswer(k, pending, &old); errors.Is(err, errHostCopyAnswerDropped) {
		ui.Warnf(
			"The home volume changed or was already settled before the question could be asked; run again to check the current volume.",
		)
		return HomeWithoutHostCopyResult{}, nil
	} else if err != nil {
		return HomeWithoutHostCopyResult{}, err
	}
	ui.DiscardTypeAhead()
	replace, err := ui.Confirm(
		"Start with a new home volume? A stopped project VM, if present, will be removed with anything installed in it.",
		false,
	)
	if err != nil {
		return HomeWithoutHostCopyResult{}, fmt.Errorf("confirm the home volume change: %w", err)
	}
	stillAsAsked := func(cur *state.HomeState) error {
		if cur.HomeVolume != old || cur.HostCopySettledVolume != pending || cur.Learn != nil {
			return errHostCopyAnswerDropped
		}
		return nil
	}
	var result HomeWithoutHostCopyResult
	if replace {
		err = replaceHome(ctx, dclient, k, info, stillAsAsked, ui)
	} else {
		err = settleHostCopyVolume(ctx, k, old, stillAsAsked)
	}
	switch {
	case errors.Is(err, errHostCopyAnswerDropped):
		ui.Warnf("Your answer could not be completed; no new home volume was recorded: %v. Run again to be asked.", err)
		return HomeWithoutHostCopyResult{}, nil
	case err != nil:
		return HomeWithoutHostCopyResult{}, err
	case replace:
		result.Replaced = true
		ui.Infof("Keeping the old volume %q. `agents-sandbox volume remove %s` removes it now, with its sessions, "+
			"logins and changes made in the sandbox.", old, old)
	default:
		ui.Infof("Keeping home volume %q. `%s` starts a new one later.", old, resetCommand)
	}
	return result, nil
}

func projectVMsAreSafelyInactive(ctx context.Context, k state.Key) bool {
	return requireNoActiveVM(ctx, k) == nil
}

// requireNoActiveVM drops the answer while a VM of the project is not safely
// inactive or cannot be listed.
func requireNoActiveVM(ctx context.Context, k state.Key) error {
	if err := checkForActiveVMs(ctx, msb.Get(), k); err != nil {
		return fmt.Errorf("%w: %w", errHostCopyAnswerDropped, err)
	}
	return nil
}

// replaceHome resets the home volume under the project-VM lock, so no launch
// starts a VM meanwhile. After the prefill it rechecks guard, removes the
// stopped VMs that mount the old volume outside the home-state lock, and commits
// the new volume with guard checked again under that lock.
func replaceHome(
	ctx context.Context,
	dclient docker.Client,
	k state.Key,
	info image.ImageInfo,
	guard func(*state.HomeState) error,
	ui OpsUI,
) error {
	release, err := state.LockProjectVMForDestroy(k, k.Slug, false, false)
	if err != nil {
		return fmt.Errorf("%w: %w", errHostCopyAnswerDropped, err)
	}
	defer release()
	// The reset refuses an active VM with an error; here it only drops the answer.
	if err = requireNoActiveVM(ctx, k); err != nil {
		return err
	}
	var goneVMs []string
	err = resetHome(ctx, dclient, k, "", info, false, false, guard, func() error {
		if guard != nil {
			cur, readErr := state.ReadState(k)
			if errors.Is(readErr, state.ErrStateNotFound) {
				cur = new(state.HomeState)
			} else if readErr != nil {
				return readErr
			}
			if guardErr := guard(cur); guardErr != nil {
				return guardErr
			}
		}
		var removeErr error
		goneVMs, removeErr = removeProjectVMs(ctx, k)
		return removeErr
	}, ui)
	// The caller still holds the removed VM, so this answer must not be dropped silently.
	if goneVMs == nil || err == nil {
		return err
	}
	if errors.Is(err, errHostCopyAnswerDropped) {
		err = errors.New(err.Error())
	}
	return fmt.Errorf("removed the stopped project VM before this failed: %w; run agents-sandbox again", err)
}

// removeProjectVMs returns the VMs that are gone once all of them are.
func removeProjectVMs(ctx context.Context, k state.Key) ([]string, error) {
	sandboxes, err := projectSandboxes(ctx, msb.Get(), k)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errHostCopyAnswerDropped, err)
	}
	var removed []string
	var alreadyGone []string
	for _, handle := range sandboxes {
		if err := handle.Remove(ctx); err != nil {
			if msb.IsNotFound(err) {
				alreadyGone = append(alreadyGone, handle.Name())
				continue
			}
			switch {
			case len(removed) > 0 && len(alreadyGone) > 0:
				return nil, fmt.Errorf(
					"removed stopped VM(s) %q and found stopped VM(s) %q already gone; "+
						"could not remove sandbox %q: %w; run agents-sandbox again",
					removed, alreadyGone, handle.Name(), err,
				)
			case len(removed) > 0:
				return nil, fmt.Errorf(
					"removed stopped VM(s) %q; could not remove sandbox %q: %w; run agents-sandbox again",
					removed, handle.Name(), err,
				)
			case len(alreadyGone) > 0:
				return nil, fmt.Errorf(
					"stopped VM(s) %q were already gone; could not remove sandbox %q: %w; run agents-sandbox again",
					alreadyGone, handle.Name(), err,
				)
			default:
				return nil, fmt.Errorf(
					"%w: remove sandbox %q: %w",
					errHostCopyAnswerDropped, handle.Name(), err,
				)
			}
		}
		removed = append(removed, handle.Name())
	}
	return append(removed, alreadyGone...), nil
}

func settleHostCopyVolume(
	ctx context.Context,
	k state.Key,
	volumeName string,
	guard func(*state.HomeState) error,
) error {
	release, err := state.LockProjectVMForDestroy(k, k.Slug, false, false)
	if err != nil {
		return fmt.Errorf("%w: %w", errHostCopyAnswerDropped, err)
	}
	defer release()
	if err := requireNoActiveVM(ctx, k); err != nil {
		return err
	}

	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		if err := guard(cur); err != nil {
			// gomutants:disable-next-line RETURN_TRUE reason="WithHomeState writes nothing when fn returns an error"
			return false, err
		}
		cur.HostCopySettledVolume = volumeName
		return true, nil
	}); err != nil {
		return fmt.Errorf("keep the home volume: %w", err)
	}
	return nil
}

// ForgetHostCopyAnswer marks the project's home volume as one that may hold a
// host copy. A run that copies host config calls it before it writes.
func ForgetHostCopyAnswer(k state.Key) error {
	return recordHostCopyAnswer(k, "", nil)
}

func recordHostCopyAnswer(k state.Key, settledVolume string, expectedHomeVolume *string) error {
	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if expectedHomeVolume != nil &&
			(cur.HomeVolume != *expectedHomeVolume || cur.HostCopySettledVolume == *expectedHomeVolume) {
			// gomutants:disable-next-line RETURN_TRUE reason="WithHomeState writes nothing when its callback returns an error"
			return false, errHostCopyAnswerDropped
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="writing back an unchanged mark leaves the same state on disk"
		if !exists || cur.HostCopySettledVolume == settledVolume {
			return false, nil
		}
		cur.HostCopySettledVolume = settledVolume
		return true, nil
	}); err != nil {
		return fmt.Errorf("record the host copy of the home volume: %w", err)
	}
	return nil
}
