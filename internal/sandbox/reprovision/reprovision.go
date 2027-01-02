// Package reprovision provisions a project VM's agent config: it loads the
// merged agent config, home files, drop-in copy, and config mirror, writes them
// into the sandbox, and compares the provisioned config against the live VM.
package reprovision

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// defaultSandboxUser is the runtime user inside the project VM that the agent and
// home hooks run as. Provisioned files are chowned to this user because the
// microsandbox SDK's file writes create files owned by root.
const defaultSandboxUser = "dev"

// ProvisionOutcome reports what Provision wrote into the home.
type ProvisionOutcome struct {
	// LauncherHomeFiles is, by VM absolute path, the content the launcher
	// provisioned into the home: its content for the agent's main config, before
	// any setting the agent writes beside it, and the home, drop-in, and mirror
	// files it overwrites. A keep-login home file is left out, since whether it
	// is written depends on the sandbox, as is one changed or removed on the host
	// since the VM started, which the VM does not get. It is nil unless
	// HomeProvisioned.
	LauncherHomeFiles map[string][]byte
	// HomeProvisioned reports that Provision wrote every file into the sandbox
	// and reconciled the main config, so LauncherHomeFiles is what the home
	// holds.
	HomeProvisioned bool
	// UnappliedHomeFiles are the home files, by VM path, changed or removed on
	// the host since the VM started, which it does not hold as the host has them.
	UnappliedHomeFiles []string
	// RefusedBeforeWrite reports that Provision failed before its first write
	// or removal — its helper preflight, home-file plan, path resolution, or
	// mount validation refused — so Provision itself touched nothing and the
	// home config holds what the last provisioning left. Only a failure from
	// that phase sets it; a success and any failure from the writes
	// themselves leave it false.
	RefusedBeforeWrite bool
}

// Provision reconciles the agent's main config with the launcher's content
// (reconcileMainConfig), and writes the drop-in copy and the mirror into the
// sandbox. Before its first write or removal it plans the home files of this
// run from read-only checks — the written-home-files record of the VM start
// and, for a keep-login target, its current content — and then resolves every
// path it may touch in one guest exec, judging the planned writes: a write
// that resolves into a configured bind mount or /workspace fails the launch
// (ErrMountConflict, which the setup treats as fatal), wherever the
// surrounding symlink points; a cleanup path that resolves into one is
// skipped, and a failed resolution stops the writes like a mount conflict
// (ErrPathResolution). A failure of that phase, the guest helper preflight
// included, marks the outcome RefusedBeforeWrite: provisioning did not touch
// the VM, unlike a failure of the writes themselves, which a caller with a
// baseline over the home must retire.
// Provision writes each home file once per VM start, except a keep-login target holding a
// renewing login. Later attaches plan none of them and name the home files
// changed on the host instead (ForgetWrittenHomeFiles), so what the VM since
// made of a provisioned file — a symlink into a mount included — stays until
// the next start. It creates parent directories as needed, removes the marked stale paths, then chowns every written path and
// created directory to the runtime user so the files are readable by the agent
// and home hooks. The SDK's file writes create root-owned files and
// directories. ui reports each stale path as it is removed, so a deletion is
// never silent. It returns an outcome describing the home it wrote even on an
// error path, where HomeProvisioned is false.
func Provision(
	ctx context.Context, sb msb.SandboxExecutor, cf *ConfigFiles, ui termio.Logger,
) (ProvisionOutcome, error) {
	var outcome ProvisionOutcome
	retErr := runProvision(ctx, sb, cf, ui, &outcome)
	return outcome, retErr
}

// runProvision runs the provisioning writes and fills outcome in the finalizer.
// Chown runs as a finalizer (try/finally): it executes whether the writes
// succeed or fail, so partially-provisioned root-owned paths are still
// reclaimed. Both the primary error and a chown error are joined so neither is
// lost.
func runProvision(
	ctx context.Context,
	sb msb.SandboxExecutor,
	cf *ConfigFiles,
	ui termio.Logger,
	outcome *ProvisionOutcome,
) (retErr error) {
	fs := sb.FS()
	paths := make([]string, 0)
	reconciled := false
	var homeFileRecord []byte
	var unappliedHomeFiles []string
	defer func() {
		retErr = finishProvision(
			ctx, sb, fs, cf, outcome, paths, homeFileRecord, reconciled, unappliedHomeFiles, retErr,
		)
	}()
	// The store exists from here on: provisioning reads the config and the
	// written-home-files record through it.
	store := &sandboxConfigStore{ctx: ctx, sb: sb, fs: fs, written: &paths}
	// Everything checksBeforeFirstWrite does runs before the first write or
	// removal, so a failure from it refused the provisioning: the outcome
	// marks it, and a caller with a baseline over the home keeps instead of
	// retiring it.
	planned, resolved, refuseErr := checksBeforeFirstWrite(ctx, sb, cf, store.read)
	if refuseErr != nil {
		outcome.RefusedBeforeWrite = true
		return refuseErr
	}
	homeFileRecord = planned.record // the record goes to finishProvision, which stores it after a successful run
	// Remove stale config first so it cannot shadow the files written below.
	// Best-effort: a stale sibling of the main config only shadows it, so a
	// failed removal is non-fatal.
	stalePaths := pathsOutsideBindMounts(slices.Concat(cf.Remove, cf.Retired), cf.BindMounts, resolved)
	removed := removeStalePaths(ctx, fs, stalePaths, ui)
	var reconcileErr error
	reconciled, reconcileErr = reconcileMainConfig(store, cf, resolved)
	if reconcileErr != nil {
		return fmt.Errorf("write the agent's main config: %w", reconcileErr)
	}
	unappliedHomeFiles = planned.unapplied(cf, removed, ui)
	groups := []struct {
		files map[string][]byte
		kind  string
	}{
		{planned.toWrite, "home file"},
		{cf.filesBesideMainConfig(cf.Provisioned), "provisioned file"},
		{cf.Mirror, "mirror file"},
	}
	for _, group := range groups {
		written, err := writeFileGroup(ctx, sb, fs, group.files, cf.Modes, group.kind)
		paths = append(paths, written...)
		if err != nil {
			return err
		}
	}
	made, err := layGuestHomeLinks(ctx, sb, fs, cf, resolved, ui)
	paths = append(paths, made...)
	if err != nil {
		return err
	}
	return applyStateDefaults(store, cf, resolved, ui)
}

// checksBeforeFirstWrite runs everything Provision does before its first write
// or removal: the guest helper preflight — a pre-helper VM cannot apply modes
// or ownership, so provisioning stops rather than leaving partially provisioned
// config behind — the home-file plan, which settles the writes this run makes
// from read-only record and keep-login checks, the one-shot path resolution
// that lets symlinks in the home volume be judged against the mounts, and the
// mount validation of the planned writes. Any failure leaves the VM untouched,
// which the caller needs because a baseline over the home survives it while a
// failure of the writes retires it.
func checksBeforeFirstWrite(
	ctx context.Context, sb msb.SandboxExecutor, cf *ConfigFiles, read func(string) ([]byte, bool),
) (plannedHomeFiles, map[string]pathResolution, error) {
	if err := guesthelper.Require(ctx, sb); err != nil {
		return plannedHomeFiles{}, nil, err
	}
	planned := planHomeFiles(read, cf)
	resolved, err := resolveProvisioningPaths(ctx, sb, cf)
	if err != nil {
		return plannedHomeFiles{}, nil, err
	}
	if err := validateResolvedMountWrites(cf, resolved, planned); err != nil {
		return plannedHomeFiles{}, nil, err
	}
	return planned, resolved, nil
}

// finishProvision completes a provisioning run: it chowns every written path,
// records the home files only after a successful run so a failed provisioning
// is retried by the next run, and fills outcome from the run's result.
func finishProvision(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	cf *ConfigFiles,
	outcome *ProvisionOutcome,
	paths []string,
	homeFileRecord []byte,
	reconciled bool,
	unappliedHomeFiles []string,
	retErr error,
) error {
	if len(paths) > 0 {
		if err := chownPaths(ctx, sb, paths); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}
	if retErr == nil && homeFileRecord != nil {
		if err := fs.Write(ctx, writtenHomeFilesPath, homeFileRecord); err != nil {
			retErr = fmt.Errorf("record the written home files: %w", err)
		}
	}
	outcome.UnappliedHomeFiles = unappliedHomeFiles
	outcome.HomeProvisioned = retErr == nil && reconciled
	if outcome.HomeProvisioned {
		outcome.LauncherHomeFiles = cf.launcherHomeFiles(outcome.UnappliedHomeFiles)
	}
	return retErr
}

// writeFileGroup writes each file's data, creating parent directories and
// applying any configured mode. It returns every created directory and written
// file for the caller's final chown. Modes are applied together after the
// writes, one helper exec per distinct mode, so a group of files costs a few
// execs rather than one per file.
func writeFileGroup(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	files map[string][]byte,
	modes map[string]os.FileMode,
	kind string,
) ([]string, error) {
	var written []string
	var modeTargets []fileMode
	for path, data := range files {
		made, err := mkdirAllFS(ctx, fs, filepath.Dir(path))
		written = append(written, made...)
		if err != nil {
			return written, errors.Join(err, applyFileModesForGroup(ctx, sb, modeTargets, kind))
		}
		if err := fs.Write(ctx, path, data); err != nil {
			writeErr := fmt.Errorf("write %s %s: %w", kind, path, err)
			return written, errors.Join(writeErr, applyFileModesForGroup(ctx, sb, modeTargets, kind))
		}
		written = append(written, path)
		if mode, ok := modes[path]; ok {
			modeTargets = append(modeTargets, fileMode{path: path, mode: mode})
		}
	}
	return written, applyFileModesForGroup(ctx, sb, modeTargets, kind)
}

// applyFileModesForGroup applies the collected modes, wrapping a failure with
// the group's kind. It also runs on a failed group write so files already
// written still get their configured mode.
func applyFileModesForGroup(ctx context.Context, sb msb.SandboxExecutor, targets []fileMode, kind string) error {
	if err := applyFileModes(ctx, sb, targets); err != nil {
		return fmt.Errorf("chmod %s files: %w", kind, err)
	}
	return nil
}

// fileMode is a written path paired with the permission bits it needs.
type fileMode struct {
	path string
	mode os.FileMode
}

// applyFileModes applies the permission bits after the SDK's root-owned writes.
// One helper call carries every path that shares a mode, so the cost is a few
// exec round-trips per provisioning run rather than one per file.
func applyFileModes(ctx context.Context, sb msb.SandboxExecutor, targets []fileMode) error {
	pathsByMode := make(map[os.FileMode][]string, len(targets))
	for _, target := range targets {
		pathsByMode[target.mode] = append(pathsByMode[target.mode], target.path)
	}
	for mode, paths := range pathsByMode {
		if err := guesthelper.Chmod(ctx, sb, mode, paths...); err != nil {
			return err
		}
	}
	return nil
}

// chmodFile applies ordinary host permission bits after the SDK writes a file.
// The mode and path are separate exec arguments so a host filename cannot alter
// the command being run in the VM.
func chmodFile(ctx context.Context, sb msb.SandboxExecutor, path string, mode os.FileMode) error {
	return guesthelper.Chmod(ctx, sb, mode, path)
}

// removeStalePaths deletes the marked stale paths so a previous provisioning
// run's host config cannot shadow the files written by Provision. Each removal
// is reported, so a path that disappears has a visible cause. Failures are
// non-fatal and also reported: the merged config is written to the last-loaded
// filename (e.g., opencode.jsonc), so a failed removal does not break the write.
// It returns the paths it removed, so the home-file comparison knows which
// removals the VM applied.
func removeStalePaths(ctx context.Context, fs msb.SandboxFS, remove []string, ui termio.Logger) []string {
	var removed []string
	for _, p := range remove {
		if err := fs.Remove(ctx, p); err != nil {
			ui.Verbosef("remove stale config %s failed: %v", p, err)
			continue
		}
		ui.Verbosef("removed stale config %s", p)
		removed = append(removed, p)
	}
	return removed
}

// pathsOutsideBindMounts returns paths that are neither by resolution nor as
// a directory entry at or below a configured bind-mount target or /workspace
// (resolvedUnderMounts), so a removal inside a mounted directory stays away
// from the mounted host files even when the path itself is a symlink out of
// the mount. Every path it holds has a resolution entry, and one without one
// compares lexically.
func pathsOutsideBindMounts(paths []string, bindMounts mounts.Mounts, resolved map[string]pathResolution) []string {
	targets := provisionedMountTargets(bindMounts)
	return slices.DeleteFunc(paths, func(path string) bool {
		return resolvedUnderMounts(resolved, targets, path)
	})
}

// isMountedPath reports whether path is a bind-mount target or one of its
// descendants.
func isMountedPath(path string, bindMountTargets []string) bool {
	for _, target := range bindMountTargets {
		relative, _ := filepath.Rel(target, path)
		if filepath.IsLocal(relative) {
			return true
		}
	}
	return false
}

// chownPaths runs a single recursive helper chown over the given paths so all
// provisioned files and created directories are owned by the runtime user.
func chownPaths(ctx context.Context, sb msb.SandboxExecutor, paths []string) error {
	// Deduplicate: mkdirAllFS may create the same ancestor for several writes.
	unique := make([]string, 0, len(paths))
	sort.Strings(paths)
	var last string
	for _, p := range paths {
		if p != last {
			unique = append(unique, p)
			last = p
		}
	}
	owner := defaultSandboxUser + ":" + defaultSandboxUser
	if err := guesthelper.ChownRecursive(ctx, sb, owner, unique...); err != nil {
		return fmt.Errorf("chown provisioned files: %w", err)
	}
	return nil
}

// mkdirAllFS creates path and all missing parents, tolerating existing dirs.
// It returns the directories it created, also when a later one fails, so the
// caller can still chown them.
func mkdirAllFS(ctx context.Context, fs msb.SandboxFS, path string) ([]string, error) {
	if path == "" || path == "/" || path == "." {
		return nil, nil
	}
	// Walk up to an existing ancestor, then mkdir each missing segment.
	if ok, _ := fs.Exists(ctx, path); ok {
		return nil, nil
	}
	made, prevErr := mkdirAllFS(ctx, fs, filepath.Dir(path))
	if prevErr != nil {
		return made, prevErr
	}
	if err := fs.Mkdir(ctx, path); err != nil {
		return made, err
	}
	made = append(made, path)
	return made, nil
}

// sandboxConfigStore is the mainConfigStore over the sandbox SDK. Every
// directory it creates and file it writes is recorded for Provision's chown.
type sandboxConfigStore struct {
	ctx     context.Context //nolint:containedctx // scoped to one Provision call
	sb      msb.SandboxExecutor
	fs      msb.SandboxFS
	written *[]string
}

func (s *sandboxConfigStore) read(path string) ([]byte, bool) {
	exists, err := s.fs.Exists(s.ctx, path)
	if err != nil {
		return nil, false
	}
	if !exists {
		return nil, true
	}
	content, err := s.fs.Read(s.ctx, path)
	return content, err == nil
}

func (s *sandboxConfigStore) write(path string, data []byte, mode os.FileMode) error {
	made, err := mkdirAllFS(s.ctx, s.fs, filepath.Dir(path))
	*s.written = append(*s.written, made...)
	if err != nil {
		return err
	}
	if err := s.fs.Write(s.ctx, path, data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	*s.written = append(*s.written, path)
	if mode != 0 {
		if err := chmodFile(s.ctx, s.sb, path, mode); err != nil {
			return fmt.Errorf("chmod %s: %w", path, err)
		}
	}
	return nil
}

// replace writes data to a temporary file beside path, makes it private, and
// renames it over path, recording the created directories and path for the
// caller's chown. A failed rename or chmod cleans up the temporary file.
func (s *sandboxConfigStore) replace(path string, data []byte, mode os.FileMode) error {
	made, err := mkdirAllFS(s.ctx, s.fs, filepath.Dir(path))
	*s.written = append(*s.written, made...)
	if err != nil {
		return err
	}
	temporary := path + stateTempSuffix
	if err := s.fs.Write(s.ctx, temporary, data); err != nil {
		return fmt.Errorf("write agent state %s: %w", path, err)
	}
	if err := chmodFile(s.ctx, s.sb, temporary, mode); err != nil {
		_ = s.fs.Remove(s.ctx, temporary)
		return fmt.Errorf("replace agent state %s: %w", path, err)
	}
	if err := s.fs.Rename(s.ctx, temporary, path); err != nil {
		_ = s.fs.Remove(s.ctx, temporary)
		return fmt.Errorf("replace agent state %s: %w", path, err)
	}
	*s.written = append(*s.written, path)
	return nil
}

func (s *sandboxConfigStore) remove(path string) error {
	removeErr := s.fs.Remove(s.ctx, path)
	if removeErr == nil {
		return nil
	}
	if exists, err := s.fs.Exists(s.ctx, path); err == nil && !exists {
		return nil
	}
	return fmt.Errorf("remove %s: %w", path, removeErr)
}
