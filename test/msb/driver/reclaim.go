package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/humanize"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
)

// DiskBudgetEnv caps the microsandbox cache and per-run state a reused suite
// root keeps between runs, as a human size (for example "20G"). Unset leaves the
// reset disabled, which is the fresh-root default: a fresh root is removed whole
// at teardown. A reused root never native-prunes its image cache, so a rebuilt
// runner image leaves its superseded data behind; this budget is what reclaims
// it.
const DiskBudgetEnv = "AGENTS_SANDBOX_MSB_DISK_BUDGET"

const (
	// mibBytes is the byte size of one MiB.
	mibBytes = 1024 * 1024
	// stateDocumentName is the per-project and launcher-global state file name.
	stateDocumentName = "state.yaml"
	// namedMountKind is how `sandbox inspect --format json` spells a named
	// volume mount; only those pin a home volume.
	namedMountKind = "named"
)

// DiskBudget returns the cache budget for a reused suite root in bytes and
// whether one is configured. A missing, unparsable, or zero value disables the
// reset rather than failing the suite on housekeeping.
func DiskBudget() (uint64, bool) {
	// ParseMemoryOK reports a missing or unparsable value as zero MiB, so its
	// ok result adds nothing to the zero check.
	//testenv:allow the smoke suite reads its own disk-budget override
	mib, _ := options.ParseMemoryOK(os.Getenv(DiskBudgetEnv))
	if mib == 0 {
		return 0, false
	}
	return uint64(mib) * mibBytes, true
}

// EnforceDiskBudget resets a reused suite root's cache when it outgrows
// DiskBudgetEnv. It removes the msb home and every persistent state root in one
// step: a state that named a removed volume would otherwise fail the next run's
// home-volume resolution. It runs at suite start, after the start sandbox sweep,
// and stands down when that sweep did not confirm no sandbox of either kind
// remains — a killed suite's VM can still be running against the home the reset
// would delete. The retained project dirs, the compiled launcher, tmp/, and each
// run's home apart from its state stay. It reports whether it reset, so the
// caller can skip the now-empty volume sweep, and reports a reset only when every
// removal path is gone: a partial reset leaves volumes behind the volume sweep
// still has to consider. Best-effort otherwise: a measurement or removal failure
// is logged, never fatal.
func EnforceDiskBudget(tb TB, root string, sandboxesSwept bool) bool {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only shifts the location a cleanup log reports; no behaviour depends on it"
	tb.Helper()

	budget, configured := DiskBudget()
	if !configured {
		return false
	}
	if !sandboxesSwept {
		tb.Logf("budget: the start sandbox sweep did not confirm the root is idle; skipping the cache reset")
		return false
	}
	total, err := apparentTreeSize(root)
	if err != nil {
		tb.Logf("budget: measure %s: %v", root, err)
		return false
	}
	if total <= budget {
		return false
	}
	retained, err := retainedTreeSize(root)
	if err != nil {
		tb.Logf("budget: measure retained data under %s: %v", root, err)
		return false
	}
	if retained >= budget {
		tb.Logf(
			"budget: %s of retained data under %s is at or over the %s budget; skipping the cache reset",
			humanize.FormatBytes(retained),
			root,
			humanize.FormatBytes(budget),
		)
		return false
	}
	reclaimed, complete := resetReusedRootCaches(tb, root)
	if !complete {
		tb.Logf(
			"budget: %s under %s exceeded the %s budget; the cache reset removed %s of it but not every path, so the volume sweep still runs",
			humanize.FormatBytes(total),
			root,
			humanize.FormatBytes(budget),
			humanize.FormatBytes(reclaimed),
		)
		return false
	}
	tb.Logf(
		"budget: %s under %s exceeded the %s budget; reset the cache and state (%s reclaimed), so this run is cold",
		humanize.FormatBytes(total),
		root,
		humanize.FormatBytes(budget),
		humanize.FormatBytes(reclaimed),
	)
	return true
}

// SweepVolumes best-effort removes the home volumes in the suite's microsandbox
// home that no persistent state and no remaining sandbox owns. The keep set is
// ownership, not age: a volume is kept when any persistent state root under the
// suite root names it as a project's home (current or recovered) or an adoption
// claim owns it, or when a remaining sandbox mounts it at any guest path. A
// state that cannot be read or parsed aborts the sweep with nothing removed,
// because it cannot prove a volume unreferenced. A removal or listing failure is
// logged and retried by the next sweep.
func SweepVolumes(tb TB, root, binary, when string) {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only shifts the location a cleanup log reports; no behaviour depends on it"
	tb.Helper()

	keep, err := volumeKeepSet(root, binary)
	if err != nil {
		tb.Logf("%s: sweep volumes: %v", when, err)
		return
	}
	names, err := listVolumeNames(root, binary)
	if err != nil {
		tb.Logf("%s: sweep volumes: %v", when, err)
		return
	}
	for _, name := range names {
		if _, kept := keep[name]; kept {
			continue
		}
		if err := removeVolume(root, binary, name); err != nil {
			tb.Logf("%s: remove volume %s: %v", when, name, err)
			continue
		}
		tb.Logf("%s: removed unreferenced home volume %s", when, name)
	}
}

// volumeKeepSet unions the two owners of a home volume: every persistent state
// root under the suite root, and every sandbox still in the microsandbox home.
func volumeKeepSet(root, binary string) (map[string]struct{}, error) {
	keep, err := volumeReferencesUnder(root)
	if err != nil {
		return nil, err
	}
	mounted, err := mountedVolumeNames(root, binary)
	if err != nil {
		return nil, err
	}
	for name := range mounted {
		keep[name] = struct{}{}
	}
	return keep, nil
}

// volumeReferencesUnder returns the home volume names every persistent state
// root under root references. Both fields count: a state that sets a home volume
// and a pending recovered volume names both, because home resolution prefers the
// recovered one, and a launcher-global root state's adoption claims own the
// legacy volumes they recovered. A state that cannot be read or parsed is an
// error, so the caller fails closed.
func volumeReferencesUnder(root string) (map[string]struct{}, error) {
	stateRoots, err := persistentStateRoots(root)
	if err != nil {
		return nil, err
	}
	references := map[string]struct{}{}
	for _, stateRoot := range stateRoots {
		if err := collectStateVolumeReferences(stateRoot, references); err != nil {
			return nil, err
		}
	}
	return references, nil
}

// persistentStateRoots returns the agents-sandbox state directory under every
// XDG state home the suite keeps under root: the root state home the cleanup
// commands run under, and each harness run's own home.
func persistentStateRoots(root string) ([]string, error) {
	stateHomes, err := persistentStateHomes(root)
	if err != nil {
		return nil, err
	}
	stateRoots := make([]string, 0, len(stateHomes))
	for _, stateHome := range stateHomes {
		stateRoots = append(stateRoots, filepath.Join(stateHome, launcherStateDirName))
	}
	return stateRoots, nil
}

// persistentStateHomes returns the XDG state homes under root: the root state
// home and one per harness run under runs/. These are the paths a cache reset
// removes, so no state outlives the volumes and image data it names. A runs entry
// that is a symlink is an error rather than a skipped home: its state root would
// otherwise never enter the keep set the volume sweep protects, and the reset
// could not name it either.
func persistentStateHomes(root string) ([]string, error) {
	stateHomes := []string{filepath.Join(root, stateDirName)}
	entries, err := os.ReadDir(filepath.Join(root, runsDirName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read run homes under %s: %w", root, err)
	}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("run home %s under %s is a symlink", entry.Name(), root)
		}
		if entry.IsDir() {
			stateHomes = append(stateHomes, filepath.Join(root, runsDirName, entry.Name(), stateDirName))
		}
	}
	return stateHomes, nil
}

// collectStateVolumeReferences adds the home volume names one state root's
// documents refer to. The launcher-global root state is a direct child; project
// states sit at <slug>/state.yaml or <slug>/<agent>/state.yaml. A missing state
// root contributes nothing; an unreadable or unparsable document is an error, and
// so is a symlink anywhere under the root, because the walk does not follow one
// and would silently drop the references behind it.
func collectStateVolumeReferences(stateRoot string, references map[string]struct{}) error {
	info, err := os.Lstat(stateRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect state root %s: %w", stateRoot, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("inspect state root %s: it is a symlink", stateRoot)
	}
	err = filepath.WalkDir(stateRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", path)
		}
		if entry.IsDir() || entry.Name() != stateDocumentName {
			return nil
		}
		relative, err := filepath.Rel(stateRoot, path)
		// gomutants:disable-next-line BRANCH_IF reason="the walk derives path from stateRoot, so Rel never sees one absolute and one relative path"
		if err != nil {
			return err
		}
		document, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		switch len(strings.Split(relative, string(filepath.Separator))) {
		case 1:
			return collectAdoptedVolumes(path, document, references)
		case 2, 3:
			return collectProjectVolumes(path, document, references)
		default:
			return nil
		}
	})
	if err != nil {
		return fmt.Errorf("scan state references under %s: %w", stateRoot, err)
	}
	return nil
}

// projectStateVolumes is the part of a project state document the volume sweep
// reads: the recorded home volume and the home volume a pending identity
// adoption recovered.
type projectStateVolumes struct {
	HomeVolume          string `yaml:"home_volume"`
	RecoveredHomeVolume string `yaml:"recovered_home_volume"`
}

// collectProjectVolumes adds a project state's home volume references.
func collectProjectVolumes(path string, document []byte, references map[string]struct{}) error {
	var state projectStateVolumes
	if err := yaml.Unmarshal(document, &state); err != nil {
		return fmt.Errorf("parse state %s: %w", path, err)
	}
	for _, name := range []string{state.HomeVolume, state.RecoveredHomeVolume} {
		if name != "" {
			references[name] = struct{}{}
		}
	}
	return nil
}

// rootStateAdoptions is the part of the launcher-global root state the volume
// sweep reads: the legacy volumes a checkout adopted.
type rootStateAdoptions struct {
	AdoptedHomeVolumes map[string]struct {
		Volume string `yaml:"volume"`
	} `yaml:"adopted_home_volumes"`
}

// collectAdoptedVolumes adds the volumes the root state's adoption claims own.
func collectAdoptedVolumes(path string, document []byte, references map[string]struct{}) error {
	var state rootStateAdoptions
	if err := yaml.Unmarshal(document, &state); err != nil {
		return fmt.Errorf("parse state %s: %w", path, err)
	}
	for _, adoption := range state.AdoptedHomeVolumes {
		if adoption.Volume != "" {
			references[adoption.Volume] = struct{}{}
		}
	}
	return nil
}

// mountedVolumeNames returns the named volumes every remaining sandbox mounts,
// task sandboxes included, at any guest path: /home/dev for a project VM, /mnt/home
// for a volume prefill, /src or /dst for a copy or edit. A listing or inspection
// failure is an error, because the sweep cannot then prove a volume unmounted.
func mountedVolumeNames(root, binary string) (map[string]struct{}, error) {
	names, err := listEverySandboxName(root, binary)
	if err != nil {
		return nil, err
	}
	mounted := map[string]struct{}{}
	for _, name := range names {
		detail, err := inspectSandboxMounts(root, binary, name)
		if err != nil {
			return nil, err
		}
		for _, mount := range detail.Mounts {
			if mount.Kind != namedMountKind || mount.Source == "" {
				continue
			}
			mounted[mount.Source] = struct{}{}
		}
	}
	return mounted, nil
}

// listedVolume is the part of `volume list --format json` the sweep reads.
type listedVolume struct {
	Name string `json:"name"`
}

// listVolumeNames returns the home volumes the isolated launcher lists.
func listVolumeNames(root, binary string) ([]string, error) {
	out, err := launcherOutput(root, binary, "volume", "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var volumes []listedVolume
	if err := json.Unmarshal(out, &volumes); err != nil {
		return nil, fmt.Errorf("parse `volume list --format json`: %w", err)
	}
	names := make([]string, 0, len(volumes))
	for _, volume := range volumes {
		if volume.Name != "" {
			names = append(names, volume.Name)
		}
	}
	return names, nil
}

// inspectedSandbox is the part of `sandbox inspect --format json` the sweep
// reads: the mounts pinning a volume. The source is the volume name for a named
// mount.
type inspectedSandbox struct {
	Mounts []inspectedSandboxMount `json:"mounts"`
}

type inspectedSandboxMount struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

// inspectSandboxMounts returns the mounts of a sandbox by name.
func inspectSandboxMounts(root, binary, name string) (inspectedSandbox, error) {
	out, err := launcherOutput(root, binary, "sandbox", "inspect", name, "--format", "json")
	if err != nil {
		return inspectedSandbox{}, err
	}
	var detail inspectedSandbox
	if err := json.Unmarshal(out, &detail); err != nil {
		return inspectedSandbox{}, fmt.Errorf("parse `sandbox inspect %s --format json`: %w", name, err)
	}
	return detail, nil
}

// removeVolume removes one home volume. --force is required because the child's
// state root is only one of the state roots the sweep unions; the sweep's keep
// set is the authority, not the CLI's own reference check. --yes skips the
// removal prompt, which would otherwise block a non-interactive child.
func removeVolume(root, binary, name string) error {
	_, err := launcherOutput(root, binary, "volume", "remove", "--force", "--yes", name)
	return err
}

// resetReusedRootCaches removes the msb home and every persistent state home,
// returning the apparent size before removal and whether the removal is complete:
// false when a path it cannot enumerate or resolve is left behind, or one removal
// failed. It logs each failure and keeps going, so one unremovable path does not
// spare the rest. Each path is removed by name, so a final symlink goes as a link
// and its target is untouched; a path whose parent resolves outside root — a
// symlinked runs/ or data/ under it — is refused rather than followed, so the reset
// never deletes outside the tree it measures.
func resetReusedRootCaches(tb TB, root string) (reclaimed uint64, complete bool) {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only shifts the location a cleanup log reports; no behaviour depends on it"
	tb.Helper()

	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		tb.Logf("budget: resolve %s: %v", root, err)
		return 0, false
	}
	stateHomes, err := persistentStateHomes(root)
	if err != nil {
		tb.Logf("budget: %v", err)
	}
	complete = err == nil
	for _, path := range append([]string{MsbHomeUnderRoot(root)}, stateHomes...) {
		size, sizeErr := apparentTreeSize(path)
		if sizeErr != nil {
			tb.Logf("budget: measure %s: %v", path, sizeErr)
		}
		if resetErr := removeWithinRoot(canonicalRoot, path); resetErr != nil {
			tb.Logf("budget: remove %s: %v", path, resetErr)
			complete = false
			continue
		}
		reclaimed += size
	}
	return reclaimed, complete
}

// removeWithinRoot removes path when its parent resolves inside root. A path that
// does not exist needs no removal; an entry that does exist is removed by name, so
// a symlink — dangling or not — goes as a link and its target is never followed. An
// ancestor that resolves outside root through a symlink makes the parent resolve
// outside, which is refused rather than followed, so the removal cannot reach
// outside the tree the budget measured.
//
// The check is exact for the paths a reset passes, which are filepath.Join products
// of clean components: such a path's cleaned parent is a literal prefix, so
// resolving the parent matches what the kernel resolves for the entry. A lexical
// ".." through a link would not, and no reset path spells one.
func removeWithinRoot(root, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root, parent)
	if err != nil {
		return err
	}
	if !filepath.IsLocal(relative) {
		return fmt.Errorf("parent resolves outside %s, to %s", root, parent)
	}
	return os.RemoveAll(path)
}

// retainedTreeSize returns the apparent size of the data a cache reset keeps:
// the root minus the msb home and the state homes it would remove. It bounds the
// reset to roots whose cache is what pushes them over budget.
func retainedTreeSize(root string) (uint64, error) {
	total, err := apparentTreeSize(root)
	if err != nil {
		return 0, err
	}
	stateHomes, err := persistentStateHomes(root)
	if err != nil {
		return 0, err
	}
	for _, path := range append([]string{MsbHomeUnderRoot(root)}, stateHomes...) {
		size, err := apparentTreeSize(path)
		if err != nil {
			return 0, err
		}
		total = subtractFloorZero(total, size)
	}
	return total, nil
}

// subtractFloorZero subtracts part from whole without underflowing, for a size
// walk that may count an entry the other walk skipped.
func subtractFloorZero(whole, part uint64) uint64 {
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="part == whole returns zero from either branch; the boundary cannot change the result"
	if part >= whole {
		return 0
	}
	return whole - part
}

// apparentTreeSize returns the summed apparent size of the regular files under
// path, without following symlinks: a linked image store outside the root is one
// entry, not its target. A missing path is zero.
func apparentTreeSize(path string) (uint64, error) {
	var size uint64
	err := filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		info, err := entry.Info()
		if err != nil {
			// gomutants:disable-next-line BRANCH_IF reason="only a concurrent removal between ReadDir and Info makes the entry vanish"
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode().IsRegular() {
			size += uint64(info.Size())
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return size, nil
}
