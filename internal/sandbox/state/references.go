package state

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

// walkProjectStates visits every project state file under the state root,
// skipping the launcher-global root document and state files deeper than the
// two known layouts. A state file that cannot be read or parsed is an error:
// the caller cannot prove the objects it references are unreferenced, so a
// destructive removal must fail closed (with an explicit override) rather
// than risk orphaning a project. A missing state root is a no-op: deleting
// the launcher state must not force --force on otherwise unreferenced
// objects, while an unreadable directory or file still fails closed.
func walkProjectStates(visit func(Key, *HomeState) error) error {
	root := stateRoot()
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if entry.IsDir() || entry.Name() != "state.yaml" {
			return nil
		}
		key, ok := keyForStateFile(root, path)
		if !ok {
			return nil
		}
		st, readErr := ReadState(key)
		if readErr != nil {
			return readErr
		}
		return visit(key, st)
	})
	if walkErr != nil {
		return fmt.Errorf("scan project state references: %w", walkErr)
	}
	return nil
}

// projectStateReferences walks every project state file once and maps an object
// name to the project keys that reference it; extract returns the object names
// a state references (none when it references none). Image references use it;
// volume references use the role-split volumeReferences.
func projectStateReferences(extract func(Key, *HomeState) []string) (map[string][]Key, error) {
	references := map[string][]Key{}
	err := walkProjectStates(func(key Key, st *HomeState) error {
		for _, name := range extract(key, st) {
			references[name] = append(references[name], key)
		}
		return nil
	})
	return references, err
}

// VolumeReferenceScans walks every project state file once and splits each
// recorded volume reference by its role: `home` (the settled or pending
// recovered volume, so a destructive removal can fail closed on an unreadable
// or corrupt state) and `retained` (a failed edit's kept replacements, whose
// owner kind volume ownership reports separately). A corrupted or unreadable
// project state fails both scans closed; a pending RecoveredHomeVolume counts
// as a home reference until home resolution recovers it.
func VolumeReferenceScans() (map[string][]Key, map[string][]Key, error) {
	homeReferences := map[string][]Key{}
	retainedReferences := map[string][]Key{}
	err := walkProjectStates(func(key Key, st *HomeState) error {
		home := st.HomeVolume
		if home == "" {
			home = st.RecoveredHomeVolume
		}
		if home != "" {
			homeReferences[home] = append(homeReferences[home], key)
		}
		for _, retained := range st.RetainedHomeVolumes {
			if retained != "" {
				retainedReferences[retained] = append(retainedReferences[retained], key)
			}
		}
		return nil
	})
	return homeReferences, retainedReferences, err
}

// ImageReferences maps each per-agent runner image reference to the project keys
// that own it. A project owns both the prefix-free runner image reference its
// slug and agent name derive (naming.RunnerImageRef) and the pre-change prefixed
// one (naming.DockerImageRef) that an image loaded by an earlier version sits
// under, whether or not its ImageDigest is set: ownership is state presence, not
// digest content. A legacy agent-less key owns none, because runner images are
// per-agent; a legacy VM pinned to a non-"-latest" ref is caught by the
// kept-sandbox scan in image.InUseImageReferences instead. Removal of an image a
// project state still owns must fail closed (see walkProjectStates).
func ImageReferences() (map[string][]Key, error) {
	return projectStateReferences(func(k Key, _ *HomeState) []string {
		if k.Agent == "" {
			return nil
		}
		return []string{naming.RunnerImageRef(k.Slug, k.Agent), naming.DockerImageRef(k.Slug, k.Agent)}
	})
}

// FormatKeys renders referencing project keys as "slug/agent" (or "slug" for a
// legacy agent-less key), sorted for stable output.
func FormatKeys(keys []Key) string {
	labels := make([]string, 0, len(keys))
	for _, k := range keys {
		if k.Agent == "" {
			labels = append(labels, k.Slug)
			continue
		}
		labels = append(labels, k.Slug+"/"+k.Agent)
	}
	sort.Strings(labels)
	return strings.Join(labels, ", ")
}

// keyForStateFile derives the project key for a state.yaml path discovered under
// root. The launcher-global root state file (<root>/state.yaml) is not a project
// state and returns false.
func keyForStateFile(root, path string) (Key, bool) {
	rel, _ := filepath.Rel(root, path)
	parts := strings.Split(rel, string(filepath.Separator))
	switch len(parts) {
	case 2:
		return Key{Slug: parts[0], Agent: ""}, true
	case 3:
		return Key{Slug: parts[0], Agent: parts[1]}, true
	default:
		return Key{}, false
	}
}
