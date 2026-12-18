package state

import (
	"fmt"
	"os"
	"path/filepath"
)

// SlugDir returns the state directory holding everything one project slug owns:
// the per-agent state files, the per-project claims, and the per-agent client
// leases. It is the agent-agnostic parent of KeyDir.
func SlugDir(slug string) string {
	return slugDir(slug)
}

// StatefulAgentNames returns the agent names that have a state file under slug.
// A missing slug directory, or a subdirectory without a state file, is not an
// agent and is skipped.
func StatefulAgentNames(slug string) ([]string, error) {
	dir := SlugDir(slug)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read state dir %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, entry.Name(), "state.yaml")); err == nil {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}
