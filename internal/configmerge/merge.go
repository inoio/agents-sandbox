// Package configmerge merges agent configuration snippet files matching a
// caller-supplied glob pattern into a single config document consumed by the
// sandbox, written as YAML for a .yaml/.yml config path, as TOML for a .toml
// path, and as JSON otherwise. It is agent-agnostic: the snippet pattern and
// config path come from the agent.
package configmerge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/filewalk"
	"github.com/inoio/agents-sandbox/internal/globmatch"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// SnippetNameMatches reports whether a file named name is a snippet the agent's
// pattern merges — the file provisioning actually reads (e.g. "opencode*.json*",
// "pi-*.{json,yaml}" or "settings*.json*"). A caller that proposes a managed
// snippet uses it to avoid naming a file the merge never reads.
func SnippetNameMatches(pattern, name string) bool {
	return globmatch.NameMatches(pattern, name)
}

// deepMerge merges override into base recursively. Objects are merged key by
// key; any other value in override replaces the base value. A key override sets
// moves after base's other keys, in override's order: opencode layers its own
// config files by appending each layer's permission rules and lets the last
// match win, so a re-set key must come after the rules it overrides. A nil
// override, a top-level null snippet, adds nothing.
func deepMerge(base, override *object) *object {
	result := newObject()
	for _, key := range base.orderedKeys() {
		if _, overridden := override.get(key); !overridden {
			result.set(key, base.values[key])
		}
	}
	for _, key := range override.orderedKeys() {
		value := override.values[key]
		// deepMerge(nil, overrideObject) copies the override, so a non-object
		// base value needs no special case: only the override decides.
		if overrideObject, ok := value.(*object); ok {
			value = deepMerge(base.childObject(key), overrideObject)
		}
		result.set(key, value)
	}
	return result
}

var readDir = os.ReadDir

// scanSnippets reads every file whose basename matches pattern across dirs and
// returns a single deep-merged map plus the ordered list of source files that
// produced it. Directory order is user first then project; within a directory
// files are merged in alphabetical order, so later files override earlier ones.
// The source list is in the same merge order.
// checkSnippetListing refuses an approved project snippet in dir that the
// listing lacks, so deleting one cannot silently drop its settings. The refusal
// is recorded for the run to stop on.
func checkSnippetListing(dir, pattern string, entries []os.DirEntry) {
	var listed []string
	for _, entry := range entries {
		listed = append(listed, filepath.Join(dir, entry.Name()))
	}
	_ = projectguard.CheckListing(dir, listed, func(rel string) bool {
		return !strings.ContainsRune(rel, filepath.Separator) && SnippetNameMatches(pattern, rel)
	})
}

func scanSnippets(dirs []string, pattern string) (*object, []string, []SkippedSnippet) {
	layers := make([]SnippetLayer, len(dirs))
	for index, dir := range dirs {
		layers[index] = SnippetLayer{Dir: dir, CandidateName: "", Candidate: nil, SourcePath: ""}
	}
	merged, sources, skipped, _ := scanSnippetLayers(layers, pattern, nil)
	return merged, sources, skipped
}

// scanSnippetLayers reads every file whose basename matches pattern across the
// layers and returns a single deep-merged map, the ordered list of source files
// that produced it, the skipped snippets, and, when ownership is non-nil, the
// layer index that owns each decoded key path. Directory order is layer order;
// within a layer files are merged in alphabetical order, so later files override
// earlier ones. A layer's candidate replaces (or adds) its file in name order.
func scanSnippetLayers(
	layers []SnippetLayer,
	pattern string,
	ownership Ownership,
) (*object, []string, []SkippedSnippet, Ownership) {
	var merged *object
	var sources []string
	var skipped []SkippedSnippet
	for index, layer := range layers {
		merged, sources, skipped = scanSnippetLayer(merged, sources, skipped, layer, index, pattern, ownership)
	}
	if merged == nil {
		merged = newObject()
	}
	return merged, sources, skipped, ownership
}

// scanSnippetLayer merges one layer's matching files into merged. A candidate
// whose name matches pattern is merged at its name position, replacing the
// on-disk file of that name and adding it when absent; a non-matching candidate
// leaves the layer exactly as scanSnippets treats its directory.
func scanSnippetLayer(
	merged *object,
	sources []string,
	skipped []SkippedSnippet,
	layer SnippetLayer,
	layerIndex int,
	pattern string,
	ownership Ownership,
) (*object, []string, []SkippedSnippet) {
	candidate := layer.CandidateName != "" && SnippetNameMatches(pattern, layer.CandidateName)
	// gomutants:disable-next-line BRANCH_IF reason="os.ReadDir of an empty path errors and the guard below continues, so skipping it agrees with falling through"
	if layer.Dir == "" {
		if !candidate {
			return merged, sources, skipped
		}
		return mergeCandidate(merged, sources, skipped, layer, layerIndex, ownership)
	}
	entries, err := readDir(layer.Dir)
	// readDir (os.ReadDir) can return the entries it read before an
	// error; those partial entries must be discarded, not merged.
	if err != nil {
		entries = nil
	}
	checkSnippetListing(layer.Dir, pattern, entries)
	if err != nil && !candidate {
		return merged, sources, skipped
	}
	// gomutants:disable-next-line STATEMENT_REMOVE reason="os.ReadDir already returns entries sorted by filename, so the explicit sort is order-preserving"
	sort.Slice(entries, func(i, j int) bool {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,RETURN_FALSE reason="filenames within a directory are unique and ReadDir already sorted them, so < and <= agree and always-false leaves the order unchanged"
		return entries[i].Name() < entries[j].Name()
	})
	return mergeLayerEntries(merged, sources, skipped, layer, layerIndex, pattern, candidate, entries, ownership)
}

// mergeLayerEntries merges one layer's sorted entries, inserting the candidate
// at its name position when it has one.
func mergeLayerEntries(
	merged *object,
	sources []string,
	skipped []SkippedSnippet,
	layer SnippetLayer,
	layerIndex int,
	pattern string,
	candidate bool,
	entries []os.DirEntry,
	ownership Ownership,
) (*object, []string, []SkippedSnippet) {
	candidateMerged := false
	for _, entry := range entries {
		// Merge the candidate at its exact name position before comparing names
		// above it, so a directory named like the candidate cannot push the
		// candidate past the files that should follow it.
		if candidate && !candidateMerged && entry.Name() == layer.CandidateName {
			merged, sources, skipped = mergeCandidate(merged, sources, skipped, layer, layerIndex, ownership)
			candidateMerged = true
			continue
		}
		if candidate && !candidateMerged && entry.Name() > layer.CandidateName {
			merged, sources, skipped = mergeCandidate(merged, sources, skipped, layer, layerIndex, ownership)
			candidateMerged = true
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="a directory that slips past reaches os.ReadFile, which errors and the guard below continues, so IsDir is redundant"
		if entry.IsDir() || !SnippetNameMatches(pattern, entry.Name()) {
			continue
		}
		snippetPath := filepath.Join(layer.Dir, entry.Name())
		data, err := projectguard.ReadFile(snippetPath, configread.ReadFile)
		if err != nil {
			skipped = append(skipped, SkippedSnippet{Path: snippetPath, Err: err})
			continue
		}
		merged, sources, skipped = mergeSnippetContent(
			merged, sources, skipped, snippetPath, entry.Name(), data, layerIndex, ownership,
		)
	}
	if candidate && !candidateMerged {
		merged, sources, skipped = mergeCandidate(merged, sources, skipped, layer, layerIndex, ownership)
	}
	return merged, sources, skipped
}

// mergeCandidate merges a layer's proposed document as if it were the file
// named CandidateName in the layer's directory.
func mergeCandidate(
	merged *object,
	sources []string,
	skipped []SkippedSnippet,
	layer SnippetLayer,
	layerIndex int,
	ownership Ownership,
) (*object, []string, []SkippedSnippet) {
	snippetPath := layer.SourcePath
	if snippetPath == "" && layer.Dir != "" {
		snippetPath = filepath.Join(layer.Dir, layer.CandidateName)
	}
	return mergeSnippetContent(
		merged, sources, skipped, snippetPath, layer.CandidateName, layer.Candidate, layerIndex, ownership,
	)
}

// mergeSnippetContent decodes one snippet and merges it into merged, recording
// the layer that owns every key it sets. A snippet that does not decode is
// skipped, never fatal.
func mergeSnippetContent(
	merged *object,
	sources []string,
	skipped []SkippedSnippet,
	snippetPath, name string,
	data []byte,
	layerIndex int,
	ownership Ownership,
) (*object, []string, []SkippedSnippet) {
	cfg, err := decodeSnippet(name, data)
	if err != nil {
		return merged, sources, append(skipped, SkippedSnippet{Path: snippetPath, Err: err})
	}
	if ownership != nil {
		recordOwnership(merged, cfg, layerIndex, ownership, nil)
	}
	return deepMerge(merged, cfg), append(sources, snippetPath), skipped
}

// SkippedSnippet is a snippet file that matched the agent's pattern but could
// not be read or parsed, so it was left out of the merged config. Err carries
// the read or parse failure.
type SkippedSnippet struct {
	Path string
	Err  error
}

// MergedConfig is the outcome of merging snippet files: the marshaled config
// document and the ordered list of snippet files it came from. When no snippet
// merged, HasSnippets is false and Content and Sources are nil. Skipped names
// the matching snippets that could not be read or parsed.
type MergedConfig struct {
	Content     []byte
	Sources     []string
	Skipped     []SkippedSnippet
	HasSnippets bool
}

// BuildMerged merges all snippet files matching pattern across dirs, lowest
// precedence first, into a single config document for configPath: YAML when
// configPath ends in .yaml/.yml, TOML when it ends in .toml, indented JSON
// otherwise.
func BuildMerged(configPath, pattern string, dirs []string) (MergedConfig, error) {
	merged, sources, skipped := scanSnippets(dirs, pattern)
	if len(sources) == 0 {
		// No snippet merged: still report the matching files that could not be
		// read or parsed.
		return MergedConfig{Content: nil, Sources: nil, Skipped: skipped, HasSnippets: false}, nil
	}
	data, err := marshalConfig(configPath, merged)
	if err != nil {
		return MergedConfig{}, err
	}
	return MergedConfig{Content: data, Sources: sources, Skipped: skipped, HasSnippets: true}, nil
}

// marshalConfig encodes merged in the format configPath calls for: YAML for a
// .yaml/.yml path, TOML for a .toml path, indented JSON otherwise. A YAML
// config file (hermes' config.yaml) is both the agent's input and something
// users edit, so it is never handed a JSON document under a .yaml name.
func marshalConfig(configPath string, merged *object) ([]byte, error) {
	format, ok := configdecode.FormatFor(configPath)
	if !ok {
		format = configdecode.FormatJSON
	}
	if format == configdecode.FormatTOML {
		return toml.Marshal(merged.plain())
	}
	if format == configdecode.FormatYAML {
		return yaml.Marshal(merged.plain())
	}
	return marshalJSONConfig(merged)
}

// marshalJSONConfig encodes merged as indented JSON, members in order, which
// both JSON5 and JSONC readers accept.
func marshalJSONConfig(merged *object) ([]byte, error) {
	data, err := json.MarshalIndent(merged, "", "  ")
	if marshalerErr, ok := errors.AsType[*json.MarshalerError](err); ok {
		// Report the value that failed, not the internal type that wrapped it.
		err = marshalerErr.Unwrap()
	}
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// DocumentsEqual reports whether a and b decode to the same config document,
// parsed in the format configPath's extension calls for. A JSON-family document
// must also list its object members in the same order; YAML and TOML key order
// does not count. Either side failing to parse counts as a difference.
func DocumentsEqual(configPath string, a, b []byte) bool {
	documentA, aErr := decodeSnippet(configPath, a)
	documentB, bErr := decodeSnippet(configPath, b)
	if aErr != nil || bErr != nil {
		return false
	}
	return objectsEqual(documentA, documentB)
}

// MirrorEntry is one verbatim file the config-dir mirror provisions: its host
// source path, its VM destination path, and the file content.
type MirrorEntry struct {
	HostPath string
	VMPath   string
	Data     []byte
	Mode     os.FileMode
}

// ScanMirror walks dirs in order, lowest precedence first, recursively and
// returns the verbatim mirror entries: every file except top-level files whose
// basename matches the snippet pattern (they are merged, not mirrored) and
// top-level config-family names (reserved for the merged output). Later entries
// override earlier entries with the same destination path. Entries are sorted by
// VMPath for determinism. Unreadable files are skipped, never fatal.
func ScanMirror(pattern string, family []string, dirs []string, destDir string) []MirrorEntry {
	byDest := make(map[string]MirrorEntry)
	for _, dir := range dirs {
		// gomutants:disable-next-line BRANCH_IF reason="filewalk.Walk of an empty path swallows its Lstat error and visits nothing, so skipping it agrees with walking it"
		if dir == "" {
			continue
		}
		scanMirrorDir(pattern, family, dir, destDir, byDest)
	}
	dests := make([]string, 0, len(byDest))
	for dest := range byDest {
		dests = append(dests, dest)
	}
	sort.Strings(dests)
	entries := make([]MirrorEntry, 0, len(dests))
	for _, dest := range dests {
		entries = append(entries, byDest[dest])
	}
	return entries
}

// scanMirrorDir walks dir and adds every mirrorable file to byDest, keyed by
// its VM destination path under destDir. The walk cannot fail: it skips
// unreadable entries and its visit never returns an error.
func scanMirrorDir(pattern string, family []string, dir, destDir string, byDest map[string]MirrorEntry) {
	_ = filewalk.Walk(
		dir,
		func(rel string, isDir bool) bool {
			if isDir {
				return true
			}
			if strings.Contains(rel, string(filepath.Separator)) {
				return true
			}
			name := filepath.Base(rel)
			return !SnippetNameMatches(pattern, name) && !inFamily(family, name)
		},
		func(entry filewalk.Entry) error {
			dest := filepath.Join(destDir, entry.Rel)
			byDest[dest] = MirrorEntry{
				HostPath: entry.Path,
				VMPath:   dest,
				Data:     entry.Data,
				Mode:     entry.Mode,
			}
			return nil
		},
	)
}

// inFamily reports whether name is one of the reserved config-family names.
func inFamily(family []string, name string) bool {
	return slices.Contains(family, name)
}
