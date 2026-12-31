package volume

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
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

// projectSandboxes returns the sandboxes of the key's project VM, in any state.
func projectSandboxes(ctx context.Context, client msb.Client, k state.Key) ([]msb.SandboxHandle, error) {
	sandboxes, err := client.ListSandboxes(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}
	ownedByKey := func(artifact naming.ArtifactInfo) bool {
		return !artifact.Task && artifact.Slug == k.Slug && (artifact.Agent == k.Agent || artifact.Agent == "")
	}
	var owned []msb.SandboxHandle
	for _, handle := range sandboxes {
		cfg, err := handle.Config()
		if err != nil {
			// Without labels only the name can rule the sandbox out: another
			// project's broken config must not block this one. The exact name
			// covers a slug that parses as carrying the legacy VM prefix.
			name := handle.Name()
			if name == k.Slug+"-"+k.Agent || ownedByKey(naming.SandboxIdentity(name, nil)) {
				return nil, fmt.Errorf("read sandbox config for %q: %w", handle.Name(), err)
			}
			continue
		}
		var labels map[string]string
		if cfg != nil {
			labels = cfg.Labels
		}
		if ownedByKey(naming.SandboxIdentity(handle.Name(), labels)) {
			owned = append(owned, handle)
		}
	}
	return owned, nil
}

// checkForActiveVMs checks if there are active VMs for the given key.
func checkForActiveVMs(ctx context.Context, client msb.Client, k state.Key) error {
	sandboxes, err := projectSandboxes(ctx, client, k)
	if err != nil {
		return err
	}
	for _, handle := range sandboxes {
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
	origin                             volumeOrigin
	// guard, if set, can refuse the commit under the state lock.
	guard func(*state.HomeState) error
}

// OpsUI is the role set home-volume operations need to prefill, copy, and clean
// up through throwaway sandboxes: level logging and a progress spinner.
type OpsUI interface {
	termio.Logger
	termio.SpinnerFactory
}

// EditUI adds the terminal check and post-session confirmation an edit session
// needs to OpsUI.
type EditUI interface {
	OpsUI
	termio.Confirmer
	HasTerminal() bool
	DiscardTypeAhead()
}

// CmdMigrate creates a new home volume, copies old files on top, updates state.
func CmdMigrate(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	ui OpsUI,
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
		origin:                             originCopy,
		guard:                              nil,
	}, ui)
}

// CmdReset creates a new home volume from image only, no copy.
func CmdReset(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	ui OpsUI,
) error {
	return resetHome(ctx, dclient, k, volumeName, info, rmOld, dryRun, nil, nil, ui)
}

// resetHome creates a fresh image-only home volume. beforeCommit, if set, runs
// after the prefill and before the state commit, outside the home-state lock; a
// failure discards the replacement volume.
func resetHome(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	guard func(*state.HomeState) error,
	beforeCommit func() error,
	ui OpsUI,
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
			if beforeCommit != nil {
				if err := beforeCommit(); err != nil {
					return err
				}
			}
			ui.Infof("reset to new home volume %q", newVolumeName)
			return nil
		},
		preserveReplacementOnCommitFailure: false,
		origin:                             originImage,
		guard:                              guard,
	}, ui)
}

// ErrEditNeedsTerminal refuses a non-dry-run volume edit without an operator
// terminal, before any replacement is created: no interactive session could run.
var ErrEditNeedsTerminal = errors.New(
	"volume edit needs an interactive terminal to run the transfer session",
)

// CmdEdit creates a new volume alongside the old for manual transfer.
func CmdEdit(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	ui EditUI,
) error {
	if !dryRun && !ui.HasTerminal() {
		return ErrEditNeedsTerminal
	}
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
				rmOld,
				ui,
			); err != nil {
				return err
			}
			ui.Infof("exited interactive session, new volume: %q", newVolumeName)
			return nil
		},
		preserveReplacementOnCommitFailure: true,
		origin:                             originUnknown,
		guard:                              nil,
	}, ui)
}

// sourceOrigin narrows a copy from another volume than the recorded one, whose
// mark says nothing about that source.
func sourceOrigin(origin volumeOrigin, source, recorded string) volumeOrigin {
	if origin == originCopy && source != recorded {
		return originUnknown
	}
	return origin
}

// volumeOp is the shared implementation for migrate, reset, and edit operations.
func volumeOp(
	ctx context.Context,
	dclient docker.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	rmOld, dryRun bool,
	cbs volCallbacks,
	ui OpsUI,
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
			// A 0.6–0.8 VM-only identity adoption recorded the legacy home volume in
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
	homeManifest := vm.imageManifestForRecord(ctx, info.Digest, ui)
	if err := commitNewHomeVolume(
		k,
		st.HomeVolume,
		newVolumeName,
		info.Digest,
		true,
		sourceOrigin(cbs.origin, oldVolume, st.HomeVolume),
		cbs.guard,
		homeManifest,
	); err != nil {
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

// editVolumesInteractively resolves and start-checks the guest login shell in a
// separate mount-free sandbox, then attaches it to a throwaway sandbox that
// mounts the old volume at /src and the new one at /dst. Keeping the check away
// from the volumes means a login profile cannot write them before the operator
// has a terminal, and a failed check cannot have touched the transfer.
//
// A clean exit (status 0) is not by itself proof that the shell reached a
// prompt: a login profile can exit 0 during startup, before the operator sees
// the session. The attach result carries no interactivity signal, so a clean
// exit is committed only after the operator confirms the transfer. A non-zero
// status may likewise be a shell that died during startup; it is reported as an
// editSessionPreservedError without asking, as is a dropped attach. Every
// unverified outcome keeps the replacement rather than delete a possible only
// copy.
func editVolumesInteractively(
	ctx context.Context,
	dclient docker.Client,
	client msb.Client,
	k state.Key, oldVolume, newVolumeName string,
	info image.ImageInfo,
	removeSource bool,
	ui EditUI,
) error {
	loginShell, err := checkLoginShell(ctx, dclient, client, k, info, ui)
	if err != nil {
		return err
	}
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
		ui.Infof("Type 'exit' to finish and return to the host.")
		spin.Stop()
		exitCode, err := sb.Attach(ctx, loginShell, "-l")
		if err != nil {
			return &editSessionPreservedError{shell: loginShell, volume: newVolumeName, cause: err}
		}
		if exitCode != 0 {
			return &editSessionPreservedError{
				shell:  loginShell,
				volume: newVolumeName,
				cause:  fmt.Errorf("shell exited with status %d", exitCode),
			}
		}
		if err := confirmEditTransfer(ui, oldVolume, newVolumeName, removeSource); err != nil {
			return &editSessionPreservedError{shell: loginShell, volume: newVolumeName, cause: err}
		}
		return nil
	})
}

// errEditTransferNotConfirmed is the cause of a preserved replacement when the
// operator declines the confirmation that follows a clean session exit.
var errEditTransferNotConfirmed = errors.New("operator did not confirm the transfer")

// confirmEditTransfer asks the operator to confirm recording the replacement
// after a clean session exit. The attach result cannot show whether the shell
// ever reached a prompt, so the operator, who saw the session, is the only
// evidence that the transfer happened. A decline or a failed prompt is treated
// as no verified transfer: the caller preserves the replacement and skips --rm
// rather than activate a replacement the operator did not acknowledge. --yes
// answers the confirmation through the prompter's assume-yes path.
type editConfirmUI interface {
	termio.Confirmer
	DiscardTypeAhead()
}

func confirmEditTransfer(
	ui editConfirmUI,
	sourceVolume, replacementVolume string,
	removeSource bool,
) error {
	prompt := fmt.Sprintf(
		"Record replacement volume %q as the project home volume?",
		replacementVolume,
	)
	if removeSource {
		prompt = fmt.Sprintf(
			"Record replacement volume %q and remove source volume %q?",
			replacementVolume,
			sourceVolume,
		)
	}
	// Input typed for the guest shell can remain unread on stdin; never let it
	// answer this prompt.
	ui.DiscardTypeAhead()
	confirmed, err := ui.Confirm(prompt, false)
	if err != nil {
		return fmt.Errorf("confirm the edit transfer: %w", err)
	}
	if !confirmed {
		return errEditTransferNotConfirmed
	}
	return nil
}

// checkLoginShell resolves the guest login shell and proves it starts. It runs
// in a throwaway sandbox with no volume mounted, so the login profile cannot
// modify either the source or the replacement. A check failure is therefore a
// pre-start failure: nothing was transferred and the caller may remove the
// replacement. A shell path beneath an edit mount is replaced by DefaultShell,
// because the mount-free check would otherwise test the image's file while the
// session would run the volume's.
func checkLoginShell(
	ctx context.Context,
	dclient docker.Client,
	client msb.Client,
	k state.Key,
	info image.ImageInfo,
	ui OpsUI,
) (string, error) {
	var loginShell string
	err := withThrowawaySandbox(ctx, dclient, client, k, info, throwawaySandbox{
		purpose:      "login-shell check",
		mounts:       nil,
		spinnerLabel: "Checking the guest login shell",
	}, ui, func(sb msb.Sandbox, spin termio.Spinner) error {
		loginShell = loginshell.Ensure(ctx, k, sb.FS(), info.Digest, guest.DefaultUser, ui)
		if shellInsideAnEditMount(loginShell) {
			// The mount-free check sees the image's file at this path, but the
			// edit sandbox mounts a volume over it. Never run the session
			// through a volume-provided executable; fall back like any other
			// unusable shell.
			ui.Verbosef(
				"login shell %s resolves beneath a volume mount; using %s for the edit session",
				loginShell,
				loginshell.DefaultShell,
			)
			loginShell = loginshell.DefaultShell
		}
		ui.Infof("Checking the %s login shell…", loginShell)
		if err := confirmLoginShell(ctx, sb, loginShell, ui); err != nil {
			spin.StopError(err)
			return err
		}
		spin.Stop()
		return nil
	})
	if err != nil {
		return "", err
	}
	return loginShell, nil
}

// shellInsideAnEditMount reports whether shell is an edit mount point, a path
// beneath one, or carries a ".." element. The edit sandbox mounts volumes over
// /src and /dst, so a shell resolved there in the mount-free check is not the
// executable the session would run. A ".." element is rejected outright: a
// lexical clean cannot follow a volume-provided symlink, so the kernel could
// resolve the path into a mount even when the cleaned form looks safe.
func shellInsideAnEditMount(shell string) bool {
	if slices.Contains(strings.Split(shell, "/"), "..") {
		return true
	}
	clean := path.Clean(shell)
	for _, mount := range []string{srcMount, dstMount} {
		if clean == mount || strings.HasPrefix(clean, mount+"/") {
			return true
		}
	}
	return false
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
// The probe runs in a sandbox with no volume mounted (see checkLoginShell), so
// its login profile cannot read or write the source or the replacement. Its exit
// status is not a gate: login profiles may legitimately fail a non-interactive
// `-c true` (an interactive-only profile exits nonzero), so a probe that ran is
// always followed by the interactive attach; a nonzero exit is only reported at
// verbose level. Any probe error — a timeout, a dropped request, a transport
// failure, or a result-less answer — is a pre-start failure: nothing could have
// reached the volumes, so the caller may remove the replacement. The result is
// read only after err == nil: the SDK returns a nil result with an error, and a
// typed nil result must not have its methods called.
func confirmLoginShell(ctx context.Context, sb msb.Sandbox, loginShell string, ui termio.Logger) error {
	out, err := sb.Exec(ctx, loginShell, []string{"-l", "-c", "true"}, msb.ExecRequest{Timeout: loginShellProbeTimeout})
	if err != nil {
		return &editSessionStartError{shell: loginShell, cause: err}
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

// editSessionStartError reports a login-shell start check that did not answer:
// an exec error or a result-less answer. The check runs with no volume mounted,
// so nothing can have been written to the replacement; the caller removes it and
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

// editSessionPreservedError reports an edit session that did not verify a
// transfer: the interactive attach dropped, the shell exited non-zero (it may
// never have become interactive), or the operator did not confirm a clean exit.
// The replacement may already hold files moved from the source, so volumeOp
// keeps it instead of removing it and surfaces its name here.
type editSessionPreservedError struct {
	shell  string
	volume string
	cause  error
}

func (e *editSessionPreservedError) Error() string {
	return fmt.Sprintf(
		"edit session via %s did not verify a transfer: %v; replacement home volume %q was kept with the files transferred so far; it is not recorded, so recover its files before volume prune reclaims it",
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
