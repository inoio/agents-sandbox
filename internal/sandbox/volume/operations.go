package volume

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/loginshell"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// checkForActiveVMs checks if there are active VMs for the given key.
func checkForActiveVMs(ctx context.Context, client msb.Client, k state.Key) error {
	sandboxes, err := client.ListSandboxes(ctx, nil)
	if err != nil {
		return fmt.Errorf("list sandboxes: %w", err)
	}
	for _, handle := range sandboxes {
		cfg, _ := handle.Config()
		var labels map[string]string
		if cfg != nil {
			labels = cfg.Labels
		}
		artifact := naming.SandboxIdentity(handle.Name(), labels)
		if artifact.Task {
			continue
		}
		if artifact.Slug == k.Slug && (artifact.Agent == k.Agent || artifact.Agent == "") {
			status := handle.Status()
			if !msb.IsSandboxInactive(status) {
				if msb.IsSandboxActive(status) {
					return fmt.Errorf(
						"VM still running for slug %q -- quit all sessions before migrating or resetting",
						k.Slug,
					)
				}
				return fmt.Errorf(
					"VM status %q is not safely inactive for slug %q -- quit all sessions before migrating or resetting",
					status,
					k.Slug,
				)
			}
		}
	}
	return nil
}

// volDryRunFunc returns the dry-run message string for the given operation.
// It receives the resolved source volume; the project slug and other context
// are captured by the enclosing command's closure.
type volDryRunFunc func(oldVolume string) string

// volMainFunc implements the operation's main behavior after volume
// preflight (state read, active-VM check, volume creation, prefill). It
// receives the operation's msb and docker clients, the resolved source volume
// and the freshly created target volume; the project slug, image tag, and UI
// are captured by the enclosing command's closure.
type volMainFunc func(client msb.Client, dclient docker.Client, oldVolume, newVolumeName string) error

// volCallbacks contains the callbacks for each volume operation variant.
type volCallbacks struct {
	dryRun volDryRunFunc
	main   volMainFunc
	// preserveReplacementOnCommitFailure keeps the replacement volume when the
	// final state write fails. edit sets it because its interactive session may
	// already have moved files out of the source; migrate and reset have no
	// session, so their replacement is safe to remove.
	preserveReplacementOnCommitFailure bool
}

// CmdMigrate creates a new home volume, copies old files on top, updates state.
func CmdMigrate(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	ui termio.UI,
) error {
	return volumeOp(ctx, dclient, k, volumeName, info, rmOld, dryRun, volCallbacks{
		dryRun: func(oldVolume string) string {
			return fmt.Sprintf(
				"dry-run: Would create volume %q, copy files from %q",
				HomeVolumeName(k),
				oldVolume,
			)
		},
		main: func(client msb.Client, dclient docker.Client, oldVolume, newVolumeName string) error {
			if err := NewManager(dclient).CopyVolume(
				ctx, client, k, oldVolume, newVolumeName, info, ui,
			); err != nil {
				return err
			}
			ui.Infof("migrated to new home volume %q (files copied from %q)", newVolumeName, oldVolume)
			return nil
		},
		preserveReplacementOnCommitFailure: false,
	}, ui)
}

// CmdReset creates a new home volume from image only, no copy.
func CmdReset(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	ui termio.UI,
) error {
	return volumeOp(ctx, dclient, k, volumeName, info, rmOld, dryRun, volCallbacks{
		dryRun: func(oldVolume string) string {
			return fmt.Sprintf(
				"dry-run: Would create fresh volume %q, remove %q",
				HomeVolumeName(k),
				oldVolume,
			)
		},
		main: func(_ msb.Client, _ docker.Client, _ string, newVolumeName string) error {
			ui.Infof("reset to new home volume %q", newVolumeName)
			return nil
		},
		preserveReplacementOnCommitFailure: false,
	}, ui)
}

// CmdEdit creates a new volume alongside the old for manual transfer.
func CmdEdit(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	ui termio.UI,
) error {
	return volumeOp(ctx, dclient, k, volumeName, info, rmOld, dryRun, volCallbacks{
		dryRun: func(oldVolume string) string {
			return fmt.Sprintf(
				"dry-run: Would create volume %q alongside %q for manual transfer",
				HomeVolumeName(k),
				oldVolume,
			)
		},
		main: func(client msb.Client, dclient docker.Client, oldVolume, newVolumeName string) error {
			if err := editVolumesInteractively(
				ctx,
				dclient,
				client,
				k,
				oldVolume,
				newVolumeName,
				info,
				ui,
			); err != nil {
				return err
			}
			ui.Infof("exited interactive session, new volume: %q", newVolumeName)
			return nil
		},
		preserveReplacementOnCommitFailure: true,
	}, ui)
}

// volumeOp is the shared implementation for migrate, reset, and edit operations.
func volumeOp(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	cbs volCallbacks,
	ui termio.UI,
) error {
	client := msb.Get()

	st, err := state.ReadState(k)
	if err != nil {
		if errors.Is(err, state.ErrStateNotFound) {
			return fmt.Errorf("no state file found for project %q", k.Slug)
		}
		return fmt.Errorf("read state: %w", err)
	}

	oldVolume := volumeName
	if oldVolume == "" {
		oldVolume = st.HomeVolume
		if oldVolume == "" {
			// A VM-only identity adoption records the legacy home volume in
			// RecoveredHomeVolume before destroying the legacy VM, leaving HomeVolume
			// empty until home resolution runs. Use the pending volume as the source
			// so a first volume op works instead of failing.
			oldVolume = st.RecoveredHomeVolume
		}
		if oldVolume == "" {
			return errors.New("no volume to operate on: state has no home_volume set")
		}
	}

	if vmErr := checkForActiveVMs(ctx, client, k); vmErr != nil {
		return vmErr
	}

	if dryRun {
		ui.Info(cbs.dryRun(oldVolume))
		return nil
	}

	newVolumeName := HomeVolumeName(k)
	newVol, err := client.CreateVolume(ctx, newVolumeName, msb.VolumeSpec{Kind: msb.VolumeKindDir})
	if err != nil {
		return fmt.Errorf("create volume %s: %w", newVolumeName, err)
	}

	vm := NewManager(dclient)
	if err := vm.PrefillVolume(ctx, client, k, newVol.Name(), info, ui); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), options.SandboxStopTimeout)
		defer cancel()
		vm.cleanupVolume(cleanupCtx, client, newVolumeName, ui)
		return fmt.Errorf("prefill new volume: %w", err)
	}

	if err := cbs.main(client, dclient, oldVolume, newVolumeName); err != nil {
		if _, preserved := errors.AsType[*editSessionPreservedError](err); preserved {
			// The session started, so files may already have moved from the
			// source into the replacement. Removing it could destroy their only
			// copy; leave it for the operator under the name the error reports.
			return err
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), options.SandboxStopTimeout)
		defer cancel()
		vm.cleanupVolume(cleanupCtx, client, newVolumeName, ui)
		return err
	}

	// The operation replaced the volume a pending recovered-volume marker may
	// still record, so commitNewHomeVolume clears it.
	if err := commitNewHomeVolume(k, st.HomeVolume, newVolumeName, info.Digest, true); err != nil {
		return handleCommitFailure(
			ctx, client, vm, newVolumeName, err, cbs.preserveReplacementOnCommitFailure, ui,
		)
	}
	// If the operation replaced a volume an identity adoption preserved, its
	// claim is spent; retire it so it is not left stale.
	clearAdoptionClaim(k, oldVolume, ui)

	if rmOld {
		if err := client.RemoveVolume(ctx, oldVolume); err != nil {
			ui.Warnf("failed to remove old volume %q: %v", oldVolume, err)
		} else {
			ui.Infof("removed old volume %q", oldVolume)
		}
	}

	return nil
}

// editVolumesInteractively attaches a login shell to a throwaway sandbox that
// mounts the old volume at /src and the new one at /dst. The shell is first
// started non-interactively, as a start check. Its exit status is only logged.
// A probe error — the SDK cannot prove the shell never started, so its login
// profile may already have moved the operator's files into the replacement — and
// a dropped attach are reported as an editSessionPreservedError, so the caller
// keeps the replacement rather than deleting a possible only copy. A session
// that started and ended without an attach error still commits, whatever its
// exit status.
func editVolumesInteractively(
	ctx context.Context,
	dclient docker.Client,
	client msb.Client,
	k state.Key, oldVolume, newVolumeName string,
	info image.ImageInfo,
	ui termio.UI,
) error {
	return withThrowawaySandbox(ctx, dclient, client, k, info, throwawaySandbox{
		purpose: "edit",
		mounts: map[string]msb.MountConfig{
			srcMount: msb.Mount.Named(oldVolume, msb.MountOptions{}),
			dstMount: msb.Mount.Named(newVolumeName, msb.MountOptions{}),
		},
		spinnerLabel: "Starting interactive session with both volumes",
	}, ui, func(sb msb.Sandbox, spin termio.Spinner) error {
		ui.Infof("Both volumes mounted in session:")
		ui.Infof("  Old volume (source):  /src")
		ui.Infof("  New volume (target):  /dst")
		loginShell := loginshell.Ensure(ctx, k, sb.FS(), info.Digest, guest.DefaultUser, ui)
		ui.Infof("Checking the %s login shell…", loginShell)
		if err := confirmLoginShell(ctx, sb, loginShell, ui); err != nil {
			spin.StopError(err)
			if preserved, ok := errors.AsType[*editSessionPreservedError](err); ok {
				preserved.volume = newVolumeName
			}
			return err
		}
		ui.Infof("Type 'exit' to finish and return to the host.")
		spin.Stop()
		exitCode, err := sb.Attach(ctx, loginShell, "-l")
		if err != nil {
			return &editSessionPreservedError{shell: loginShell, volume: newVolumeName, cause: err}
		}
		if exitCode != 0 {
			ui.Verbosef("shell %s exited with status %d", loginShell, exitCode)
		}
		return nil
	})
}

// loginShellProbeTimeout bounds the login-shell probe, so a login profile that
// blocks cannot stall volume edit. It matches the short bounded guest probes
// (containerProbeTimeout, diskProbeTimeout).
const loginShellProbeTimeout = 10 * time.Second

// errLoginShellProbeNoResult is the cause of a probe that answered with neither
// a result nor an error, which a conforming adapter never does.
var errLoginShellProbeNoResult = errors.New("login-shell probe returned no result")

// confirmLoginShell starts loginShell non-interactively before the interactive
// attach, as a start check rather than a gate.
//
// The probe's exit status is not a gate. Login profiles may legitimately fail
// a non-interactive `-c true` (an interactive-only profile exits nonzero), so a
// probe that ran is always followed by the interactive attach; a nonzero exit is
// only reported at verbose level.
//
// What decides the replacement volume's fate is the error. The SDK cannot prove
// in general that a failed exec never started the shell: Exec blocks until the
// command exits, and a guest request dropped after the process began surfaces
// as a plain internal error (the reserved never-started kinds are not emitted),
// so the login profile may already have moved files from the source into the
// replacement. The only answer that establishes that nothing ran is a result
// without an error, so every probe error preserves the replacement as an
// editSessionPreservedError and only a result-less answer from a misbehaving
// adapter takes the pre-start path. The result is read only after err == nil:
// the SDK returns a nil result with an error, and a typed nil result must not
// have its methods called.
func confirmLoginShell(ctx context.Context, sb msb.Sandbox, loginShell string, ui termio.Logger) error {
	out, err := sb.Exec(ctx, loginShell, []string{"-l", "-c", "true"}, msb.ExecRequest{Timeout: loginShellProbeTimeout})
	if err != nil {
		// The volume name is filled in by the caller, which knows the
		// replacement mounted at /dst.
		startedOrUnknown := &editSessionPreservedError{shell: loginShell, volume: "", cause: err}
		return startedOrUnknown
	}
	if out == nil {
		return &editSessionStartError{shell: loginShell, cause: errLoginShellProbeNoResult}
	}
	if !out.Success() {
		ui.Verbosef(
			"login shell probe %s -l -c true exited with status %d: %s",
			loginShell,
			out.ExitCode(),
			strings.TrimSpace(out.Stderr()),
		)
	}
	return nil
}

// editSessionStartError reports a probe that answered with no result and no
// error, which a conforming adapter never does. Nothing can be attributed to a
// shell that produced no answer, so the caller removes the replacement and
// keeps the previous volume.
type editSessionStartError struct {
	shell string
	cause error
}

func (e *editSessionStartError) Error() string {
	return fmt.Sprintf("edit session via %s could not start: %v", e.shell, e.cause)
}

func (e *editSessionStartError) Unwrap() error {
	return e.cause
}

// editSessionPreservedError reports an edit session that started and then ended
// abnormally: the interactive attach dropped, or the login profile failed the
// pre-session probe. The replacement may already hold files moved from the
// source, so volumeOp keeps it instead of removing it and surfaces its name here.
type editSessionPreservedError struct {
	shell  string
	volume string
	cause  error
}

func (e *editSessionPreservedError) Error() string {
	return fmt.Sprintf(
		"edit session via %s ended abnormally: %v; replacement home volume %q was kept with the files transferred so far",
		e.shell,
		e.cause,
		e.volume,
	)
}

func (e *editSessionPreservedError) Unwrap() error {
	return e.cause
}

// editCommitPreservedError reports an edit session that ran but whose
// replacement volume could not be recorded as the project's home volume. The
// replacement may hold files moved out of the source, so it is kept for the
// operator to recover rather than removed.
type editCommitPreservedError struct {
	volume string
	cause  error
}

func (e *editCommitPreservedError) Error() string {
	return fmt.Sprintf(
		"could not record the replacement home volume: %v; replacement home volume %q was kept with the files transferred during the edit session",
		e.cause,
		e.volume,
	)
}

func (e *editCommitPreservedError) Unwrap() error {
	return e.cause
}

// handleCommitFailure decides the replacement volume's fate after the final
// state write failed. An edit session may already have moved files from the
// source into the replacement, so edit preserves it and reports its name;
// migrate and reset have no session, so their replacement is removed. A write
// that installed the state despite returning an error is never cleaned up.
func handleCommitFailure(
	ctx context.Context,
	client msb.Client,
	vm *Manager,
	name string,
	commitErr error,
	preserve bool,
	ui termio.Logger,
) error {
	if preserve && !state.WriteInstalled(commitErr) {
		return &editCommitPreservedError{volume: name, cause: commitErr}
	}
	vm.cleanupUncommittedVolume(ctx, client, name, commitErr, ui)
	return commitErr
}
