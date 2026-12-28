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
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// defaultSandboxUser is the runtime user inside the project VM that the agent and
// home hooks run as. Provisioned files are chowned to this user because the
// microsandbox SDK's file writes create files owned by root.
const defaultSandboxUser = "dev"

// Provision reconciles the agent's main config with the launcher's content
// (reconcileMainConfig), and writes the drop-in copy and the mirror into the
// sandbox. It writes each home file (but a keep-login target holding a
// renewing login) only until it has written them once since the VM started;
// after that it names the ones changed on the host instead
// (ForgetWrittenHomeFiles). It creates parent directories as needed, removes the marked stale paths, then chowns every written path and
// created directory to the runtime user so the files are readable by the agent
// and home hooks. The SDK's file writes create root-owned files and
// directories. ui reports each stale path as it is removed, so a deletion is
// never silent.
func Provision(ctx context.Context, sb msb.SandboxExecutor, cf *ConfigFiles, ui termio.Logger) (retErr error) {
	fs := sb.FS()
	paths := make([]string, 0)
	reconciled := false
	var homeFileRecord []byte
	// Chown runs as a finalizer (try/finally): it executes whether the writes
	// succeed or fail, so partially-provisioned root-owned paths are still
	// reclaimed. Both the primary error and a chown error are joined so neither
	// is lost.
	defer func() {
		if len(paths) > 0 {
			if err := chownPaths(ctx, sb, paths); err != nil {
				retErr = errors.Join(retErr, err)
			}
		}
		// Recorded last, so a failed provisioning is retried by the next run.
		if retErr == nil && homeFileRecord != nil {
			if err := fs.Write(ctx, writtenHomeFilesPath, homeFileRecord); err != nil {
				retErr = fmt.Errorf("record the written home files: %w", err)
			}
		}
		cf.homeProvisioned = retErr == nil && reconciled
	}()
	// A pre-helper VM cannot apply modes or ownership, so stop before removing
	// or writing files rather than leaving partially provisioned config behind.
	if requiresProvisioningHelper(cf) {
		if err := guesthelper.Require(ctx, sb); err != nil {
			return err
		}
	}
	store := &sandboxConfigStore{ctx: ctx, sb: sb, fs: fs, written: &paths}
	var mainConfigErr error
	if cf.homeMounts, mainConfigErr = readHomeMounts(store); mainConfigErr != nil {
		return mainConfigErr
	}
	// Remove stale config first so it cannot shadow the files written below.
	// Best-effort: a stale sibling of the main config only shadows it, so a
	// failed removal is non-fatal. In a mount it is the host's own file.
	removeStalePaths(ctx, fs, slices.DeleteFunc(slices.Concat(cf.Remove, cf.Retired), cf.isMounted), ui)
	reconciled, mainConfigErr = provisionMainConfig(store, cf, ui)
	if mainConfigErr != nil {
		return mainConfigErr
	}
	homeFiles, record := homeFilesForThisRun(store.read, cf, ui)
	homeFileRecord = record
	groups := []struct {
		files map[string][]byte
		kind  string
	}{
		{homeFiles, "home file"},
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
	written, err := applyStateDefaultsInSandbox(ctx, sb, fs, cf.StateDefaults)
	paths = append(paths, written...)
	return err
}

// provisionMainConfig reconciles the main config, between recording what the
// drop-in copy is about to write, or taking back what it wrote before, and
// storing that record.
func provisionMainConfig(store mainConfigStore, cf *ConfigFiles, ui termio.Logger) (bool, error) {
	var ledger *hostCopyLedger
	var former *formerCopy
	if cf.HostCopy != nil {
		var err error
		if ledger, err = openHostCopyLedger(store, cf, ui); err != nil {
			return false, err // gomutants:disable RETURN_TRUE reason="Provision counts a home provisioned only without an error"
		}
		if err = ledger.begin(); err != nil {
			return false, err // gomutants:disable RETURN_TRUE reason="Provision counts a home provisioned only without an error"
		}
		former = ledger.formerMainConfig()
	}
	reconciled, err := reconcileMainConfig(store, cf, former, ui)
	if err != nil {
		err = fmt.Errorf("write the agent's main config: %w", err)
	} else if ledger != nil {
		err = ledger.finish(reconciled)
	}
	return reconciled, err
}

// requiresProvisioningHelper reports whether cf has any home-provisioning work
// that reaches the filesystem, so an empty provisioning pass never pays the
// helper capability probe.
func requiresProvisioningHelper(cf *ConfigFiles) bool {
	return cf.HostCopy != nil ||
		len(cf.Remove) > 0 ||
		len(cf.Retired) > 0 ||
		cf.MergedPath != "" ||
		len(cf.HomeFiles) > 0 ||
		len(cf.Provisioned) > 0 ||
		len(cf.Mirror) > 0 ||
		len(cf.StateDefaults) > 0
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
func removeStalePaths(ctx context.Context, fs msb.SandboxFS, remove []string, ui termio.Logger) {
	for _, p := range remove {
		if err := fs.Remove(ctx, p); err != nil {
			ui.Verbosef("remove stale config %s failed: %v", p, err)
			continue
		}
		ui.Verbosef("removed stale config %s", p)
	}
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
