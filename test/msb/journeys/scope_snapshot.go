package journeys

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	scopeSnapshotDirectory = "<directory>"
	scopeSnapshotSymlink   = "<symlink:"
)

// StepCaptureScopeBaseline records the per-slug user scope before the run's
// scope changes so a later step can prove they left every pre-existing entry
// untouched. It stands after any step the run itself makes first (the #1525
// gate's provision-host-config write), so only the writes it guards count as
// the run's change.
func StepCaptureScopeBaseline() Step {
	return Step{Name: "the per-slug scope is recorded before the learning write", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		snapshot, err := snapshotScope(dir)
		if err != nil {
			return err
		}
		c.scopeBaseline = snapshot
		return nil
	}}
}

// StepAssertScopeUnchanged asserts the per-slug user scope holds the same
// entries with the same contents as the baseline StepCaptureScopeBaseline
// recorded.
func StepAssertScopeUnchanged() Step {
	return AsCheck(Step{Name: "the per-slug scope is unchanged", Run: func(c *Context) error {
		if c.scopeBaseline == nil {
			return errors.New("no per-slug scope baseline was recorded; run StepCaptureScopeBaseline first")
		}
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		current, err := snapshotScope(dir)
		if err != nil {
			return err
		}
		return compareScopeSnapshots(c.scopeBaseline, current)
	}})
}

// snapshotScope records every entry under dir by its path relative to dir:
// directories by kind, symlinks by target, and regular files by content. A
// missing dir is an empty snapshot.
func snapshotScope(dir string) (map[string]string, error) {
	return snapshotScopeWithReadlink(dir, os.Readlink)
}

func snapshotScopeWithReadlink(dir string, readlink func(string) (string, error)) (map[string]string, error) {
	snapshot := map[string]string{}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return snapshot, nil
	}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		// gomutants:disable-next-line BRANCH_IF reason="filepath.WalkDir supplies paths rooted at dir, so filepath.Rel cannot fail for a visited entry"
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		switch {
		case entry.IsDir():
			snapshot[rel] = scopeSnapshotDirectory
		case entry.Type()&os.ModeSymlink != 0:
			target, err := readlink(path)
			if err != nil {
				return err
			}
			snapshot[rel] = scopeSnapshotSymlink + target + ">"
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			snapshot[rel] = string(data)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("snapshot the per-slug scope %s: %w", dir, err)
	}
	return snapshot, nil
}

// compareScopeSnapshots reports every entry added, removed, or changed between
// before and after, naming paths only so a secret value never reaches an error.
func compareScopeSnapshots(before, after map[string]string) error {
	var differences []string
	for _, path := range slices.Sorted(maps.Keys(before)) {
		beforeContent := before[path]
		afterContent, present := after[path]
		if !present {
			differences = append(differences, "removed "+path)
			continue
		}
		if afterContent != beforeContent {
			differences = append(differences, "changed "+path)
		}
	}
	for path := range after {
		if _, present := before[path]; !present {
			differences = append(differences, "added "+path)
		}
	}
	if len(differences) == 0 {
		return nil
	}
	slices.Sort(differences)
	return fmt.Errorf("the per-slug scope changed: %s", strings.Join(differences, ", "))
}
