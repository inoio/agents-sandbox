package reprovision

import (
	"maps"
	"os"
	"path/filepath"

	config "github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/termio"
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

// mainConfigStore reads and writes the main config and its base: the VM through
// the sandbox SDK, or a host directory for Materialize.
type mainConfigStore interface {
	// read returns a file's content (nil when it does not exist), and false
	// when it exists but cannot be read.
	read(path string) ([]byte, bool)
	// write writes data with mode, or with the store's default for mode 0.
	write(path string, data []byte, mode os.FileMode) error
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

// LauncherHomeFiles returns, by VM absolute path, the content the launcher
// provisioned into the home: its content for the agent's main
// config (launcherMainConfigContent), before any setting the agent writes beside
// it, and the home, drop-in, and mirror files it overwrites. A keep-login home
// file is left out, since whether it is written depends on the sandbox, as is
// one changed on the host since the VM started, which the VM does not get. The
// bool is false unless Provision wrote all of it into a sandbox and reconciled
// the main config, so the content is what the home holds.
func (cf *ConfigFiles) LauncherHomeFiles() (map[string][]byte, bool) {
	if !cf.homeProvisioned {
		return nil, false
	}
	files := make(map[string][]byte)
	for _, group := range []map[string][]byte{cf.filesBesideMainConfig(cf.Provisioned), cf.Mirror, cf.HomeFiles} {
		maps.Copy(files, group)
	}
	for path := range cf.KeepLogin {
		delete(files, path)
	}
	for _, path := range cf.unappliedHomeFiles {
		delete(files, path)
	}
	if content := cf.launcherMainConfigContent(); cf.MergedPath != "" && content != nil {
		files[cf.MergedPath] = content
	}
	return files, true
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
// and the bool reports false; one that does not decode is replaced by the
// launcher's content. formerCopy is what the drop-in copy wrote to the file when
// it no longer supplies it (nil otherwise): then a file that cannot be
// reconciled may hold a host credential, so it does not survive. Without
// launcher content, a file in a mount is the host's own and is left alone.
func reconcileMainConfig(
	store mainConfigStore, cf *ConfigFiles, formerCopy []byte, ui termio.Logger,
) (bool, error) {
	// gomutants:disable-next-line BRANCH_IF reason="without a merger there is no launcher content and no base path, so the reconciliation would keep and record nothing; the guard only spares the store a read of an empty path"
	if cf.MergedPath == "" {
		return true, nil
	}
	launcher := cf.launcherMainConfigContent()
	if len(launcher) == 0 && cf.isMounted(cf.MergedPath) {
		return true, nil
	}
	live, readable := store.read(cf.MergedPath)
	if !readable {
		// The agent's settings may be in it: leave it, and the base, for the
		// next run.
		return false, nil
	}
	outcome := decideMainConfig(store, cf, live, launcher, formerCopy, ui)
	if err := applyReconciliation(store, cf.MergedPath, outcome, cf.Modes[cf.MergedPath]); err != nil {
		return false, err // gomutants:disable RETURN_TRUE reason="Provision counts a home provisioned only without an error"
	}
	return true, recordMainConfigBase(store, cf.MergedBasePath, launcher)
}

func applyReconciliation(
	store mainConfigStore, path string, outcome config.Reconciliation, mode os.FileMode,
) error {
	switch outcome.Action {
	case config.ReconcileWrite:
		return store.write(path, outcome.Content, mode)
	case config.ReconcileRemove:
		return store.remove(path)
	case config.ReconcileKeep:
	}
	return nil
}

// decideMainConfig reads the base and returns what to do with the main config.
func decideMainConfig(
	store mainConfigStore, cf *ConfigFiles, live, launcher, formerCopy []byte, ui termio.Logger,
) config.Reconciliation {
	var base []byte
	if cf.MergedBasePath != "" {
		// An unreadable base counts as none.
		base, _ = store.read(cf.MergedBasePath)
	}
	reconcile := config.Reconcile
	if formerCopy != nil {
		reconcile = config.TakeBack
		// A run interrupted before it recorded the base still recorded the copy.
		if base == nil {
			base = formerCopy
		}
	}
	outcome, err := reconcile(cf.MergedPath, base, live, launcher)
	if err == nil {
		return outcome
	}
	if formerCopy != nil {
		warnUnreconcilableCopy(ui, cf.MergedPath)
	}
	if len(launcher) > 0 {
		return config.Reconciliation{Action: config.ReconcileWrite, Content: launcher}
	}
	if formerCopy != nil {
		return config.Reconciliation{Action: config.ReconcileRemove, Content: nil}
	}
	// gomutants:disable-next-line RETURN_ZERO reason="the keep outcome is the zero Reconciliation"
	return config.Reconciliation{Action: config.ReconcileKeep, Content: nil}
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
