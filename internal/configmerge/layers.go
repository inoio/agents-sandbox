package configmerge

import (
	"sort"
	"strconv"
	"strings"
)

// SnippetLayer is one merge layer: a directory whose matching snippet files
// merge into the config, plus an optional proposed document that replaces the
// on-disk file of the same name in its name position, or is added there when
// absent. A layer with no candidate behaves exactly as BuildMerged does for that
// directory.
type SnippetLayer struct {
	Dir           string
	CandidateName string
	Candidate     []byte
	// SourcePath is the path reported in MergedConfig.Sources for the
	// candidate when Dir is empty. A synthesized candidate, such as the host
	// drop-in baseline, has no directory to join, and reporting a bare basename
	// would be misleading. When SourcePath is empty and Dir is empty, the
	// candidate is still merged and counted toward HasSnippets but omitted from
	// Sources. Otherwise SourcePath empty means filepath.Join(Dir, CandidateName).
	SourcePath string
}

// Ownership maps a decoded key path, encoded by ownedPathKey, to the index of
// the layer whose value won the merge. Its granularity is the object member
// path: every leaf and array is owned by the layer that set it, and an object
// container by the layer that introduced or replaced it as an object. A higher
// layer that only merges into an existing object leaves the container's owner
// in place and owns the members it sets, so a candidate's container is not lost
// when a higher layer overrides one of its leaves. Array elements are not
// separate keys: an array is replaced as a whole, so the array path is the
// unit.
type Ownership map[string]int

// ownedPathKey encodes a decoded key path unambiguously: a length prefix per
// segment keeps a segment containing a separator from colliding with another
// path, so ["a\x00b"] and ["a", "b"] differ.
func ownedPathKey(path []string) string {
	var builder strings.Builder
	for _, segment := range path {
		builder.WriteString(strconv.Itoa(len(segment)))
		builder.WriteByte(':')
		builder.WriteString(segment)
	}
	return builder.String()
}

// OwnedPaths decodes an Ownership map back into the decoded key paths it maps,
// sorted by their encoding, so a caller can compare or report them without
// reimplementing the length-prefixed codec.
func OwnedPaths(ownership Ownership) [][]string {
	keys := make([]string, 0, len(ownership))
	for key := range ownership {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	paths := make([][]string, 0, len(keys))
	for _, key := range keys {
		paths = append(paths, decodeOwnedPathKey(key))
	}
	return paths
}

// decodeOwnedPathKey is ownedPathKey's inverse. It assumes a key produced by
// ownedPathKey and consumes the stated segment length rather than a separator.
func decodeOwnedPathKey(key string) []string {
	var path []string
	for len(key) > 0 {
		separator := strings.IndexByte(key, ':')
		if separator < 0 {
			return path
		}
		length, err := strconv.Atoi(key[:separator])
		if err != nil || length < 0 || separator+1+length > len(key) {
			return path
		}
		path = append(path, key[separator+1:separator+1+length])
		key = key[separator+1+length:]
	}
	return path
}

// BuildLayers merges the snippet files across layers in the same per-file decode
// and merge order BuildMerged uses: layer order, then filename order within a
// layer. A layer's candidate replaces the on-disk file of the same name, or is
// added at its name position when absent; a candidate whose name does not match
// pattern is ignored. Ownership records the winning layer for every decoded key
// path. The content and source rules are BuildMerged's: no merged snippet means
// nil content and sources, and a marshal failure returns no merged config.
func BuildLayers(configPath, pattern string, layers []SnippetLayer) (MergedConfig, Ownership, error) {
	merged, sources, skipped, ownership := scanSnippetLayers(layers, pattern, make(Ownership))
	if len(sources) == 0 {
		return MergedConfig{Content: nil, Sources: nil, Skipped: skipped, HasSnippets: false}, ownership, nil
	}
	data, err := marshalConfig(configPath, merged)
	if err != nil {
		return MergedConfig{}, ownership, err
	}
	return MergedConfig{
		Content:     data,
		Sources:     reportedSources(sources),
		Skipped:     skipped,
		HasSnippets: true,
	}, ownership, nil
}

// reportedSources drops the empty entries a synthesized candidate records when
// it has no host path to report. The candidate still counted toward the merge
// and HasSnippets.
func reportedSources(sources []string) []string {
	reported := make([]string, 0, len(sources))
	for _, source := range sources {
		if source != "" {
			reported = append(reported, source)
		}
	}
	if len(reported) == 0 {
		return nil
	}
	return reported
}

// recordOwnership records the key paths override contributes to the merge at
// layer, with base as the object merged into so far. An object container keeps
// the owner that introduced it; when a layer replaces a non-object with an
// object, the container becomes that layer's. A non-object value owns its whole
// path, so any stale descendants from an earlier value are cleared.
func recordOwnership(base, override *object, layer int, ownership Ownership, prefix []string) {
	for _, key := range override.orderedKeys() {
		path := make([]string, len(prefix)+1)
		copy(path, prefix)
		path[len(prefix)] = key
		keyPath := ownedPathKey(path)
		value := override.values[key]
		child, isObject := value.(*object)
		baseValue, _ := base.get(key)
		_, baseIsObject := baseValue.(*object)
		if !isObject {
			clearDescendantOwnership(ownership, keyPath)
			ownership[keyPath] = layer
			continue
		}
		// A path with no owner was never set by an earlier layer, so it also
		// has no base value to merge into; the base-value check is subsumed.
		if _, owned := ownership[keyPath]; !owned || !baseIsObject {
			clearDescendantOwnership(ownership, keyPath)
			ownership[keyPath] = layer
		}
		recordOwnership(base.childObject(key), child, layer, ownership, path)
	}
}

// clearDescendantOwnership drops every ownership entry below keyPath, whose
// length-prefixed encoding makes its descendants the keys with keyPath as a
// prefix. The entry at keyPath itself is the caller's to set.
func clearDescendantOwnership(ownership Ownership, keyPath string) {
	for key := range ownership {
		if len(key) > len(keyPath) && strings.HasPrefix(key, keyPath) {
			delete(ownership, key)
		}
	}
}
