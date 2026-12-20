package firstrun

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
)

// ReopenSetup offers the existing menu independently of the first-run record.
// The seed checks the same destinations again under its write lock.
func (f *Facts) ReopenSetup(paths configpaths.ConfigPaths) {
	f.reopenSetup = true
	if f.HasHostSetup() {
		profile, _ := agent.Lookup(f.Agent)
		_, f.seedConflict = setupSeedDirs(*f, profile, paths)
	}
}

// setupSeedDirs refuses to combine a retried seed with existing agent snippets.
// A primary directory created by either config or instruction seeding would
// also displace an active legacy config directory.
func setupSeedDirs(f Facts, profile agent.Agent, paths configpaths.ConfigPaths) ([]string, error) {
	source, err := reprovision.ResolveConfigSource(profile, configpaths.ConfigScopes(paths, f.Slug))
	if err != nil {
		return nil, fmt.Errorf("cannot check the existing agent configuration: %w", err)
	}
	userDirs, projectDir := reprovision.SourceDirs(source)
	dirs := append([]string(nil), userDirs...)
	if projectDir != "" {
		dirs = append(dirs, projectDir)
	}
	policy, strict := strictTransferPolicy(f.Agent, f.StrictTransfer)
	for _, dir := range dirs {
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("a host import cannot use the symlinked agent config directory %q", dir)
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("cannot check the existing agent configuration: %w", err)
		}
		if source.Fallback != "" {
			return nil, fmt.Errorf("a host import would displace the active legacy config directory %q", dir)
		}
		for _, entry := range entries {
			if agent.MergesSnippetName(f.Agent, entry.Name()) || strict && policy.UnitMember(entry.Name()) {
				return nil, fmt.Errorf(
					"a host import would overlap with the existing agent config %q",
					filepath.Join(dir, entry.Name()),
				)
			}
		}
	}
	return dirs, nil
}
