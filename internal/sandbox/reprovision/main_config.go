package reprovision

import (
	"maps"
	"os"
	"path/filepath"

	config "github.com/inoio/agents-sandbox/internal/configmerge"
)

// mainConfigBaseDir is where, under the VM home, the launcher records the
// content it last wrote to each agent's main config file. It lives on the home
// volume beside the file it describes, so both are reset together.
const mainConfigBaseDir = ".local/state/agents-sandbox/config-base"

// baseFileMode keeps a recorded base private: a drop-in copy can carry keys.
const baseFileMode = 0o600

// mainConfigBasePath returns where the base of the main config at mergedPath is
// recorded, or "" when mergedPath is not under vmHome.
func mainConfigBasePath(vmHome, mergedPath string) string {
	// A failed Rel returns "", which is not local either.
	rel, _ := filepath.Rel(vmHome, mergedPath)
	if !filepath.IsLocal(rel) {
		return ""
	}
	return filepath.Join(vmHome, mainConfigBaseDir, rel)
}

// mainConfigStore reads and writes config the launcher owns: the VM through the
// sandbox SDK, or a host directory for Materialize.
type mainConfigStore interface {
	// read returns a file's content (nil when it does not exist), and false
	// when it exists but cannot be read.
	read(path string) ([]byte, bool)
	// write writes data with mode, or with the store's default for mode 0.
	write(path string, data []byte, mode os.FileMode) error
	// replace atomically installs data at path with mode by renaming a freshly
	// written file over it, so the agent never reads a partial state file.
	replace(path string, data []byte, mode os.FileMode) error
	// remove removes a file; one that does not exist counts as removed.
	remove(path string) error
}

// mainConfigContent is the launcher's content for the agent's main config: the
// merged snippets, or without snippets the drop-in copy of the host file, or nil.
func (cf *ConfigFiles) mainConfigContent() []byte {
	if cf.HasSnippets {
		return cf.Merged
	}
	return cf.Provisioned[cf.MergedPath]
}

// launcherHomeFiles returns, by VM absolute path, the content the launcher
// provisioned into the home: its content for the agent's main
// config (launcherMainConfigContent), before any setting the agent writes beside
// it, and the home, drop-in, and mirror files it overwrites. A keep-login home
// file is left out, since whether it is written depends on the sandbox, as is
// one changed or removed on the host since the VM started, which the VM does not get.
func (cf *ConfigFiles) launcherHomeFiles(unapplied []string) map[string][]byte {
	files := make(map[string][]byte)
	for _, group := range []map[string][]byte{cf.filesBesideMainConfig(cf.Provisioned), cf.Mirror, cf.HomeFiles} {
		maps.Copy(files, group)
	}
	for path := range cf.KeepLogin {
		delete(files, path)
	}
	for _, path := range unapplied {
		delete(files, path)
	}
	if content := cf.launcherMainConfigContent(); cf.MergedPath != "" && content != nil {
		files[cf.MergedPath] = content
	}
	return files
}

// launcherMainConfigContent is mainConfigContent with a document that decodes to
// zero keys read as no content, so a keyless launcher document is neither
// reconciled as content nor recorded as the base. Without this, recording the raw
// keyless bytes would make the next run read them as a base and remove a file the
// run before kept. A document that does not decode is returned as written, which
// Reconcile then rejects.
func (cf *ConfigFiles) launcherMainConfigContent() []byte {
	launcher := cf.mainConfigContent()
	content, err := config.LauncherContent(cf.MergedPath, launcher)
	if err != nil {
		return launcher
	}
	return content
}

// filesBesideMainConfig returns files without the main config, which
// reconcileMainConfig writes.
func (cf *ConfigFiles) filesBesideMainConfig(files map[string][]byte) map[string][]byte {
	rest := maps.Clone(files)
	delete(rest, cf.MergedPath)
	return rest
}

// reconcileMainConfig brings the agent's main config file in line with the
// launcher's content (launcherMainConfigContent) without discarding the agent's
// own settings: configmerge.Reconcile against the recorded base decides, and the
// launcher's content becomes the new base. A launcher document with no keys owns
// nothing, so it is neither merged nor recorded as a base, and the outcome stays
// the same on every run. A file that cannot be read is left alone with its base,
// and the bool reports false. If the main config or its base is at or beneath
// a configured bind mount — lexically, through a symlink, or as a directory
// entry of a mounted directory (resolvedUnderMounts) — both are left untouched.
// A file that does not decode
// is replaced by the launcher's content.
func reconcileMainConfig(
	store mainConfigStore, cf *ConfigFiles, resolved map[string]pathResolution,
) (bool, error) {
	// gomutants:disable-next-line BRANCH_IF reason="without a merger there is no launcher content and no base path, so the reconciliation would keep and record nothing; the guard only spares the store a read of an empty path"
	if cf.MergedPath == "" {
		return true, nil
	}
	mountTargets := provisionedMountTargets(cf.BindMounts)
	if resolvedUnderMounts(resolved, mountTargets, cf.MergedPath) ||
		resolvedUnderMounts(resolved, mountTargets, cf.MergedBasePath) {
		return false, nil
	}
	live, readable := store.read(cf.MergedPath)
	if !readable {
		// The agent's settings may be in it: leave it, and the base, for the
		// next run.
		return false, nil
	}
	launcher := cf.launcherMainConfigContent()
	outcome := decideMainConfig(store, cf, live, launcher)
	switch outcome.Action {
	case config.ReconcileWrite:
		if err := store.write(cf.MergedPath, outcome.Content, cf.Modes[cf.MergedPath]); err != nil {
			return false, err // gomutants:disable RETURN_TRUE reason="Provision counts a home provisioned only without an error"
		}
	case config.ReconcileRemove:
		if err := store.remove(cf.MergedPath); err != nil {
			return false, err // gomutants:disable RETURN_TRUE reason="Provision counts a home provisioned only without an error"
		}
	case config.ReconcileKeep:
	}
	return true, recordMainConfigBase(store, cf.MergedBasePath, launcher)
}

// decideMainConfig reads the live file and the base and returns what to do with
// the main config.
func decideMainConfig(store mainConfigStore, cf *ConfigFiles, live, launcher []byte) config.Reconciliation {
	var base []byte
	if cf.MergedBasePath != "" {
		// An unreadable base counts as none.
		base, _ = store.read(cf.MergedBasePath)
	}
	outcome, err := config.Reconcile(cf.MergedPath, base, live, launcher)
	if err != nil {
		if len(launcher) == 0 {
			// gomutants:disable-next-line RETURN_ZERO reason="the keep outcome is the zero Reconciliation"
			return config.Reconciliation{Action: config.ReconcileKeep, Content: nil}
		}
		return config.Reconciliation{Action: config.ReconcileWrite, Content: launcher}
	}
	return outcome
}

// recordMainConfigBase records the launcher's content as the base of the next
// reconciliation, or removes the base when the launcher has no content. The
// caller passes launcherMainConfigContent, so a keyless launcher document has
// already read as no content here.
func recordMainConfigBase(store mainConfigStore, basePath string, launcher []byte) error {
	if basePath == "" {
		return nil
	}
	if len(launcher) == 0 {
		return store.remove(basePath)
	}
	return store.write(basePath, launcher, baseFileMode)
}
