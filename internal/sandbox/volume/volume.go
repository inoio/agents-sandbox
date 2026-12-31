package volume

import (
	"context"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// Mount point constants used by volume operations (prefill, copy, edit).
const (
	homeMount = "/mnt/home"
	srcMount  = "/src"
	dstMount  = "/dst"
)

// homeVolumeClock is the clock HomeVolumeName timestamps from.
var homeVolumeClock = time.Now

// HomeVolumeName generates a prefix-free volume name for the given
// project/agent key with a UTC timestamp.
func HomeVolumeName(k state.Key) string {
	ts := homeVolumeClock().UTC().Format("20060102T150405")
	return naming.HomeVolumeName(k.Slug, k.Agent, ts)
}

// Manager manages home-volume lifecycle for projects. It holds only the
// injected Docker client (for loading the runner image into a throwaway
// sandbox); each operation takes the UI it reports through as a parameter.
type Manager struct {
	dclient docker.Client
}

// NewManager returns a volume manager that loads the runner image through the
// given Docker client, resolved once at the command boundary. A zero-value
// Manager{} is not usable: the throwaway-sandbox path needs the client, so
// always construct through NewManager.
func NewManager(dclient docker.Client) *Manager {
	return &Manager{dclient: dclient}
}

// PrefillVolume builds a throwaway sandbox from the given image, mounts the
// target home volume at /mnt/home, and copies the image's home directory onto it.
// The throwaway sandbox is stopped and removed afterwards. The copy reads from
// the image rootfs, which carries no host xattrs, so unlike CopyVolume it is not
// affected by a volume's unreadable security.selinux label. It uses the same tar
// pipe as CopyVolume, so a custom base needs no cp.
func (vm *Manager) PrefillVolume(
	ctx context.Context,
	client msb.Client,
	k state.Key, volumeName string,
	info image.ImageInfo,
	ui OpsUI,
) error {
	return withThrowawaySandbox(ctx, vm.dclient, client, k, info, throwawaySandbox{
		purpose: "prefill",
		mounts: map[string]msb.MountConfig{
			homeMount: msb.Mount.Named(volumeName, msb.MountOptions{}),
		},
		spinnerLabel: "Preparing home volume",
	}, ui, func(sb msb.Sandbox, spin termio.Spinner) error {
		return runShell(ctx, sb, spin, shellStep{
			execErrPrefix: "prefill copy",
			failurePrefix: "prefill copy failed",
			script:        prefillScript(),
			after: func(ctx context.Context) error {
				return chownVolumeTarget(ctx, sb, homeMount)
			},
		})
	})
}

// ApplyHomeAction executes the action the user chose, always keeping the old
// volume. It returns the home volume to mount for this run.
//
// State is only written when the action actually executes successfully; a real
// run creates the new volume, prefills it (spawning a VM), copies files for
// migrate (spawning another VM), and then records the new volume and current
// digest. ActionKeep merges changed image home files into the old volume in one
// throwaway VM before recording the digest and manifest. A skipVM prepare
// records nothing and spawns no VM for any action.
func (vm *Manager) ApplyHomeAction(
	ctx context.Context,
	client msb.Client,
	k state.Key, oldVolume string,
	info image.ImageInfo,
	action VolumeAction,
	skipVM bool,
	ui OpsUI,
) (string, error) {
	if action == ActionKeep {
		if err := vm.syncHomeManifestOnKeep(ctx, client, k, oldVolume, info, skipVM, ui); err != nil {
			return "", err
		}
		return oldVolume, nil
	}

	label := actionLabel(action)
	if skipVM {
		ui.Infof("dry-run-vm: %s deferred; not applied without running a VM (old %q kept)", label, oldVolume)
		return oldVolume, nil
	}

	newVol, err := client.CreateVolume(ctx, HomeVolumeName(k), msb.VolumeSpec{Kind: msb.VolumeKindDir})
	if err != nil {
		return "", fmt.Errorf("create volume: %w", err)
	}
	newName := newVol.Name()

	if err := vm.PrefillVolume(ctx, client, k, newName, info, ui); err != nil {
		vm.cleanupVolume(ctx, client, newName, ui)
		return "", err
	}

	if action == ActionMigrate {
		if err := vm.CopyVolume(ctx, client, k, oldVolume, newName, info, ui); err != nil {
			vm.cleanupVolume(ctx, client, newName, ui)
			return "", err
		}
	}

	// ResolveHomeVolume settles any recovered-volume marker before a home action
	// runs, so a marker present now was set concurrently and must be kept.
	homeManifest := vm.imageManifestForRecord(ctx, info.Digest, ui)
	if err := commitNewHomeVolume(
		k, oldVolume, newName, info.Digest, false, originOf(action), nil, homeManifest,
	); err != nil {
		vm.cleanupUncommittedVolume(ctx, client, newName, err, ui)
		return "", err
	}
	ui.Infof("%s to new home volume %q (old %q kept)", label, newName, oldVolume)
	return newName, nil
}

// originOf is where the content of a home action's new volume comes from.
func originOf(action VolumeAction) volumeOrigin {
	origin := originImage
	if action == ActionMigrate {
		origin = originCopy
	}
	return origin
}

// cleanupVolume removes the given volume best-effort after a failed operation
// that created it, so an uncommitted volume does not linger as an orphan.
func (vm *Manager) cleanupVolume(ctx context.Context, client msb.Client, name string, ui termio.Logger) {
	if err := client.RemoveVolume(ctx, name); err != nil {
		ui.Warnf("failed to remove new volume %q after error: %v", name, err)
	}
}

// cleanupUncommittedVolume removes name after a failed commit, unless the
// commit error means the rename already installed the state that names it (a
// post-rename durability failure): deleting the volume then would leave the
// saved state pointing at a removed volume.
func (vm *Manager) cleanupUncommittedVolume(
	ctx context.Context, client msb.Client, name string, commitErr error, ui termio.Logger,
) {
	if state.WriteInstalled(commitErr) {
		return
	}
	vm.cleanupVolume(ctx, client, name, ui)
}

// copySourceFailedMarker is where copyTreeCommand records a failing source
// archive; it lives on the throwaway sandbox's rootfs, not on a volume.
const copySourceFailedMarker = "/tmp/copy-source-failed"

// copyVolumeScript copies the old home volume onto the new one in the copy
// sandbox; chownVolumeTarget hands the copied tree to dev through the guest
// helper afterwards. It needs tar in the runner image, which
// image.launcherGuestTools enforces.
var copyVolumeScript = copyHomeScript(srcMount, dstMount)

// prefillScript copies the image's home directory onto a new volume; it uses
// tar rather than cp so the runner floor has one copy tool, the one migrate
// already needs.
func prefillScript() string {
	return copyHomeScript("/home/dev", homeMount)
}

// copyHomeScript copies source's contents onto target.
func copyHomeScript(source, target string) string {
	return copyTreeCommand(source, target, copySourceFailedMarker)
}

// chownVolumeTarget hands target to the runtime user through the guest helper,
// so the volume copy needs no guest chown.
func chownVolumeTarget(ctx context.Context, sb msb.Sandbox, target string) error {
	owner := guest.DefaultUser + ":" + guest.DefaultUser
	return guesthelper.ChownRecursive(ctx, sb, owner, target)
}

// copyTreeCommand returns a shell command that copies the contents of source
// onto target, setting the mode and timestamps of files that already exist in
// target too, and preserving symlinks, but not extended attributes: a volume
// exposes the host's xattrs (an SELinux host's security.selinux label), and
// reading those fails with ERANGE, so `cp -a` cannot copy from a volume. A tar
// that supports --sparse (GNU tar) keeps sparse files' holes unallocated, as
// `cp -a` did; BusyBox tar lacks the option and copies them in full. sh may
// lack pipefail, so a failing archive writer is recorded in sourceFailedMarker
// and fails the command.
func copyTreeCommand(source, target, sourceFailedMarker string) string {
	return "sparse=; tar --sparse --version >/dev/null 2>&1 && sparse=--sparse; " +
		"{ tar -C " + source + " $sparse -cf - . || echo failed > " + sourceFailedMarker + "; }" +
		" | tar -C " + target + " -xpf -" +
		" && [ ! -e " + sourceFailedMarker + " ]"
}

// CopyVolume copies the contents of the old home volume on top of the newly
// created one via a throwaway sandbox that mounts both.
func (vm *Manager) CopyVolume(
	ctx context.Context,
	client msb.Client,
	k state.Key, oldVolume, newVolume string,
	info image.ImageInfo,
	ui OpsUI,
) error {
	return withThrowawaySandbox(ctx, vm.dclient, client, k, info, throwawaySandbox{
		purpose: "copy",
		mounts: map[string]msb.MountConfig{
			srcMount: msb.Mount.Named(oldVolume, msb.MountOptions{}),
			dstMount: msb.Mount.Named(newVolume, msb.MountOptions{}),
		},
		// The copy spinner starts only once the sandbox is up.
		spinnerLabel: "",
	}, ui, func(sb msb.Sandbox, _ termio.Spinner) error {
		spin := ui.Spinner("Copying files from existing home volume")
		return runShell(ctx, sb, spin, shellStep{
			execErrPrefix: "copy files",
			failurePrefix: "copy failed",
			script:        copyVolumeScript,
			after: func(ctx context.Context) error {
				return chownVolumeTarget(ctx, sb, dstMount)
			},
		})
	})
}
