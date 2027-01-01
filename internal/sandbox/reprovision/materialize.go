package reprovision

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// chmodPath is the file-permission seam. A real filesystem makes Chmod's failure
// branch impractical to trigger, and it cannot fail as root in the hermetic
// envelope, so tests substitute it to exercise the error handling.
var chmodPath = os.Chmod

// Materialize writes cf's desired config into a host directory, the host-target
// counterpart of Provision. Provision writes the same ConfigFiles into a VM via
// the sandbox SDK; Materialize writes them under targetDir instead, mapping each
// VM-absolute path relative to vmHome. It is for host-side tooling that needs the
// exact config the launcher would provision into a sandbox, such as seeding a
// host directory for a tool that runs the agent without a VM. A removal that
// would delete a file of the host home cf was loaded from is skipped, so a
// target reaching that home keeps the host's own config.
func Materialize(cf *ConfigFiles, vmHome, targetDir string) error {
	store := hostConfigStore{
		vmHome: vmHome, targetDir: targetDir,
		hostHome: cf.HostHome,
	}
	// Remove stale targets first so a previous materialization cannot shadow the
	// files written below. Best-effort, as Provision's removal is: the merged
	// config is written to the last-loaded filename, so a failed removal is
	// non-fatal.
	for _, vmPath := range cf.Remove {
		if _, err := targetPath(vmPath, vmHome, targetDir); err != nil {
			return err
		}
		_ = store.remove(vmPath)
	}
	// Materialize targets a host machine with no VM resolution: the lexical
	// mounted-path skip still applies through resolvedTo with an empty resolution.
	if _, err := reconcileMainConfig(store, cf, nil); err != nil {
		return fmt.Errorf("materialize the agent's main config: %w", err)
	}
	groups := []struct {
		files map[string][]byte
		kind  string
	}{
		{homeFilesToWrite(store.read, cf.HomeFiles, cf.KeepLogin), "home file"},
		{cf.filesBesideMainConfig(cf.Provisioned), "provisioned file"},
		{cf.Mirror, "mirror file"},
	}
	for _, group := range groups {
		for vmPath, data := range group.files {
			if err := writeMaterializedFile(vmPath, data, cf.Modes, vmHome, targetDir); err != nil {
				return fmt.Errorf("materialize %s: %w", group.kind, err)
			}
		}
	}
	if err := applyStateDefaults(store, cf, nil, termio.DiscardLogger()); err != nil {
		return fmt.Errorf("materialize the agent's state defaults: %w", err)
	}
	return nil
}

// writeMaterializedFile creates the destination's parent directories and writes
// data, applying the mapped mode or the 0644 default.
func writeMaterializedFile(
	vmPath string,
	data []byte,
	modes map[string]os.FileMode,
	vmHome, targetDir string,
) error {
	dest, err := targetPath(vmPath, vmHome, targetDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return fmt.Errorf("create parent directory for %s: %w", dest, err)
	}
	mode := os.FileMode(0o644)
	if mapped, ok := modes[vmPath]; ok {
		mode = mapped
	}
	if err := os.WriteFile(dest, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", dest, err)
	}
	// os.WriteFile applies the mode only when it creates the file and lets the
	// umask trim it, so chmod afterwards to honour the mapped mode exactly.
	if err := chmodPath(dest, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", dest, err)
	}
	return nil
}

// targetPath maps a VM-absolute path to its host destination under targetDir by
// taking the path relative to vmHome. A path that is not under vmHome is an
// error rather than silently escaping targetDir through a ".." relative path.
func targetPath(vmPath, vmHome, targetDir string) (string, error) {
	rel, err := filepath.Rel(vmHome, vmPath)
	if err != nil {
		return "", fmt.Errorf("map VM path %q under %q: %w", vmPath, vmHome, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("VM path %q is not under home %q", vmPath, vmHome)
	}
	return filepath.Join(targetDir, rel), nil
}

// hostConfigStore is the mainConfigStore over a host directory, mapping each VM
// path under vmHome into targetDir.
type hostConfigStore struct{ vmHome, targetDir, hostHome string }

func (s hostConfigStore) read(vmPath string) ([]byte, bool) {
	// A path outside the home maps to "", which reads as absent; a write to
	// it reports the error.
	dest, _ := targetPath(vmPath, s.vmHome, s.targetDir)
	content, err := os.ReadFile(dest)
	// A parent that is not a directory means the file cannot exist either.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, true
	}
	return content, err == nil
}

func (s hostConfigStore) write(vmPath string, data []byte, mode os.FileMode) error {
	modes := map[string]os.FileMode{}
	if mode != 0 {
		modes[vmPath] = mode
	}
	return writeMaterializedFile(vmPath, data, modes, s.vmHome, s.targetDir)
}

// replace installs data by the same atomic rename the VM write uses, so a
// reader of the target file sees the old or the new content whole.
func (s hostConfigStore) replace(vmPath string, data []byte, mode os.FileMode) error {
	dest, err := targetPath(vmPath, s.vmHome, s.targetDir)
	if err != nil {
		return err
	}
	return atomicwrite.WriteFileMode(dest, data, mode)
}

// remove removes the materialized file: a missing file counts as removed, while
// any other removal failure is returned so a recorded base cannot stay stale.
// Materialize's stale-target cleanup discards the error for best-effort
// removal. A file of the host home is kept; a recorded base is the launcher's
// own record and goes wherever it is.
func (s hostConfigStore) remove(vmPath string) error {
	// A path outside the home maps to "", which no removal affects.
	dest, _ := targetPath(vmPath, s.vmHome, s.targetDir)
	if !isRecordedBasePath(vmPath, s.vmHome) && s.isHostFile(vmPath, dest) {
		return nil
	}
	if err := os.Remove(dest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// isRecordedBasePath reports whether vmPath is, or is below, where the launcher
// records what it wrote beside the VM home.
func isRecordedBasePath(vmPath, vmHome string) bool {
	rel, _ := filepath.Rel(filepath.Join(vmHome, mainConfigBaseDir), vmPath)
	return filepath.IsLocal(rel)
}

// isHostFile reports whether dest is, after following symlinks, the host home's
// file at the same home-relative path as vmPath.
func (s hostConfigStore) isHostFile(vmPath, dest string) bool {
	if s.hostHome == "" {
		return false
	}
	// A path outside the home maps to "", which no stat finds.
	source, _ := targetPath(vmPath, s.vmHome, s.hostHome)
	// SameFile is false for the nil info of a file that cannot be read.
	sourceInfo, _ := os.Stat(source)
	destInfo, _ := os.Stat(dest)
	return os.SameFile(sourceInfo, destInfo)
}
