package viperconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/viper"
	oneyaml "oneyaml.dev/go"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/yamlfmt"
)

// ErrUnsupportedConfigFormat reports that a config file the launcher would have
// to edit is not YAML, so automatic edits cannot preserve its format. The file
// is left untouched and the caller surfaces the miss.
var ErrUnsupportedConfigFormat = errors.New("unsupported config file format for automated edits")

const (
	extYAML = ".yaml"
	extYML  = ".yml"
)

// evalSymlinks is the link-resolution seam, substituted by tests to exercise the
// resolution error path deterministically.
var evalSymlinks = filepath.EvalSymlinks

// LayerSettingOwner returns the directory of the highest-precedence file layer
// that sets key (project config > per-slug user config > generic user config),
// or ok=false when no file layer sets it. A layer whose file cannot be read or
// parsed is skipped, so one broken file cannot abort the whole resolution.
func LayerSettingOwner(paths configpaths.ConfigPaths, slug, key string) (string, bool) {
	layers := ConfigLayers(paths, slug)
	// ConfigLayers is lowest to highest precedence; walk it backwards so the
	// first match is the highest-precedence owner.
	for _, layer := range slices.Backward(layers) {
		// A non-file layer has an empty Path, which FindConfigFile reports as
		// no file, so layerSetsKey returns false without a separate guard.
		if layerSetsKey(layer.Path, key) {
			return layer.Path, true
		}
	}
	return "", false
}

// SettingValue returns the value the highest-precedence file layer that sets key
// holds, or ok=false when no file layer sets it. A layer whose file cannot be
// read or parsed is skipped, so one broken file cannot abort the resolution.
func SettingValue(paths configpaths.ConfigPaths, slug, key string) (any, bool) {
	layers := ConfigLayers(paths, slug)
	// ConfigLayers is lowest to highest precedence; walk it backwards so the
	// first match is the highest-precedence owner.
	for _, layer := range slices.Backward(layers) {
		if value, ok := layerValue(layer.Path, key); ok {
			return value, true
		}
	}
	return nil, false
}

// layerSetsKey reports whether the config file in dir resolves key, in whatever
// format that file uses.
func layerSetsKey(dir, key string) bool {
	_, ok := layerValue(dir, key)
	return ok
}

// layerValue returns the value the config file in dir holds for key, in
// whatever format that file uses. An absent, unreadable, or unparseable file
// reports not found.
func layerValue(dir, key string) (any, bool) {
	path, _, ok, _ := configdecode.FindFile(dir)
	// gomutants:disable-next-line BRANCH_IF reason="without a config file the empty path fails configread's open and the next guard returns false, so the body is redundant"
	if !ok {
		return nil, false
	}
	values, err := configdecode.DecodeFile(path, "launcher config")
	// A parse error must discard the values: the decoders fill earlier keys
	// before a later error, so the partial map can still hold the key.
	if err != nil {
		return nil, false
	}
	// The normalized map resolves a literal dotted key like viper does. It drops
	// a key whose value is nil (a bare `memory:` placeholder), so the raw values
	// are the fallback that still reports the layer as setting the key.
	if value, ok := mapValue(normalizeLayerKeys(values), key); ok {
		return value, true
	}
	return mapValue(values, key)
}

// normalizeLayerKeys folds a decoded document into the shape viper resolves: a
// literal dotted key such as `memory-autogrow.max` becomes a nested path, and
// keys are lowercased, matching ParseLayerSettings' layer merge.
func normalizeLayerKeys(values map[string]any) map[string]any {
	v := viper.New()
	// MergeConfigMap never fails; merging normalizes the keys as a layer would.
	_ = v.MergeConfigMap(values)
	return v.AllSettings()
}

// mapValue returns the value stored at the dotted key, descending through
// nested mappings. Keys are matched case-insensitively because viper resolves
// config keys that way, so a document spelling `Memory:` sets the effective
// `memory` key.
func mapValue(values map[string]any, key string) (any, bool) {
	var current any = values
	for segment := range strings.SplitSeq(key, ".") {
		mapping, ok := current.(map[string]any)
		// gomutants:disable-next-line BRANCH_IF reason="a non-mapping yields a nil mapping, and lookupKeyFold on a nil map returns ok=false at the next guard"
		if !ok {
			return nil, false
		}
		value, ok := lookupKeyFold(mapping, segment)
		if !ok {
			return nil, false
		}
		current = value
	}
	return current, true
}

// lookupKeyFold returns the value stored under key, matching the key the way
// viper resolves config keys: case-insensitively at every level. An exact match
// is preferred so a document holding both spellings resolves deterministically.
func lookupKeyFold(mapping map[string]any, key string) (any, bool) {
	if value, ok := mapping[key]; ok {
		return value, true
	}
	for existing, value := range mapping {
		if strings.EqualFold(existing, key) {
			return value, true
		}
	}
	return nil, false
}

// WriteSetting sets key to value in the config file in dir, creating config.yaml
// when the directory has no config file. It returns ErrUnsupportedConfigFormat
// (writing nothing) when dir holds a non-YAML config file, so a JSON5/JSON/JSONC
// file is never corrupted. A YAML file is edited through its document tree, so
// unrelated keys and the user's comments, spacing and styles survive. An edited
// file keeps its permissions; a created one is private (0600). key is a dotted
// path (network.egress-allow).
func WriteSetting(dir, key string, value any) error {
	return writeSetting(dir, strings.Split(key, "."), value, false)
}

// WriteSettingAt is WriteSetting for a key path given as segments, for a key
// whose own name holds a dot: a home: target such as .codex/auth.json. Segments
// match exactly, so case-distinct guest paths remain distinct.
func WriteSettingAt(dir string, keyPath []string, value any) error {
	return writeSetting(dir, keyPath, value, true)
}

// ValidateSettingAt checks the same document edit as WriteSettingAt without
// writing anything. Filesystem failures during the later write remain possible.
func ValidateSettingAt(dir string, keyPath []string, value any) error {
	_, err := prepareSetting(dir, keyPath, value, true)
	return err
}

type settingEdit struct {
	path, sourcePath string
	data             []byte
	mode             os.FileMode
}

func writeSetting(dir string, keyPath []string, value any, caseSensitive bool) error {
	edit, err := prepareSetting(dir, keyPath, value, caseSensitive)
	if err != nil {
		return err
	}
	if err := atomicwrite.WriteFileMode(edit.path, edit.data, edit.mode); err != nil {
		return err
	}
	projectguard.Accept(edit.sourcePath, edit.data)
	return nil
}

func prepareSetting(dir string, keyPath []string, value any, caseSensitive bool) (settingEdit, error) {
	if dir == "" {
		return settingEdit{}, fmt.Errorf("config dir is empty; the config path did not resolve")
	}
	path, ext, found, err := configdecode.FindFile(dir)
	if err != nil {
		return settingEdit{}, err
	}
	if !found {
		path = filepath.Join(dir, "config.yaml")
		data, editErr := editYAMLSetting(path, nil, keyPath, value, caseSensitive)
		return settingEdit{path: path, sourcePath: path, data: data, mode: 0o600}, editErr
	}
	if ext != extYAML && ext != extYML {
		return settingEdit{}, ErrUnsupportedConfigFormat
	}
	// Edit the link target, not the link: atomicwrite renames its temporary
	// file over path, which would replace a symlinked config with a regular file.
	target, err := evalSymlinks(path)
	if err != nil {
		return settingEdit{}, fmt.Errorf("resolve config file link %s: %w", path, err)
	}
	info, statErr := os.Stat(target)
	// The file is read as the approved project config it must still be, so a
	// change made since the approval is never edited into an approved file.
	data, readErr := projectguard.ReadFile(path, configread.ReadFile)
	if joined := errors.Join(statErr, readErr); joined != nil {
		return settingEdit{}, fmt.Errorf("read config file %s: %w", path, joined)
	}
	edited, err := editYAMLSetting(target, data, keyPath, value, caseSensitive)
	return settingEdit{path: target, sourcePath: path, data: edited, mode: info.Mode().Perm()}, err
}

// RemoveSetting deletes key from the config file in dir, preserving every other
// key, comment, and the file mode. It is a no-op when the file or the key is
// absent, and returns ErrUnsupportedConfigFormat for a non-YAML config.
//
// Removal is the harden contract: it narrows a broad setting or strips a
// misplaced secret. A key the file does not set leaves it byte-identical, so a
// decline or a repeated removal never rewrites the user's config, and a removal
// never creates config.yaml.
func RemoveSetting(dir, key string) error {
	if dir == "" {
		return fmt.Errorf("config dir is empty; the config path did not resolve")
	}
	path, ext, found, err := configdecode.FindFile(dir)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if ext != extYAML && ext != extYML {
		return ErrUnsupportedConfigFormat
	}
	// Edit the link target, not the link: atomicwrite renames its temporary
	// file over path, which would replace a symlinked config with a regular file.
	target, err := evalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve config file link %s: %w", path, err)
	}
	info, statErr := os.Stat(target)
	// The file is read as the approved project config it must still be, so a
	// change made since the approval is never edited into an approved file.
	data, readErr := projectguard.ReadFile(path, configread.ReadFile)
	if joined := errors.Join(statErr, readErr); joined != nil {
		return fmt.Errorf("read config file %s: %w", path, joined)
	}
	edited, err := removeYAMLSetting(target, data, info.Mode().Perm(), key)
	if err != nil {
		return err
	}
	if edited == nil {
		return nil
	}
	projectguard.Accept(path, edited)
	return nil
}

// removeYAMLSetting applies a removal of the dotted key to the YAML document in
// data, writes the result atomically to path with mode perm, and returns the
// written bytes. It returns nil bytes without writing when the key is absent, so
// an absent key is a byte-preserving no-op. A non-mapping root is refused, since
// the document cannot hold the key at all. An anchored value an alias still uses
// is refused by the document edit, leaving the file untouched.
func removeYAMLSetting(path string, data []byte, perm os.FileMode, key string) ([]byte, error) {
	document, err := oneyaml.Parse(data, oneyaml.Untrusted())
	if err != nil {
		return nil, yamlfmt.WrapErr(path, err)
	}
	edited, err := removeDocumentValue(document, strings.Split(key, "."))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if edited == nil {
		return nil, nil
	}
	return edited, atomicwrite.WriteFileMode(path, edited, perm)
}

// removeDocumentValue removes the dotted key from document and returns the new
// document bytes, or nil bytes when the key is absent. Entries are matched
// case-insensitively, mirroring viper's key resolution, so a removal reaches a
// differently-cased entry rather than leaving it in place.
func removeDocumentValue(document *oneyaml.Document, keyPath []string) ([]byte, error) {
	root := document.Root()
	if !root.IsValid() {
		return nil, nil
	}
	if root.Kind() != oneyaml.MappingNode {
		return nil, errors.New("config file root is not a mapping")
	}
	_, valueNode, found := resolveExistingPath(root, keyPath, false)
	if !found {
		return nil, nil
	}
	pointer, err := valueNode.Pointer()
	if err != nil {
		return nil, err
	}
	if err := document.Remove(pointer); err != nil {
		return nil, err
	}
	return document.Bytes(), nil
}

// editYAMLSetting returns the edited document bytes without writing them.
// An empty data set starts a new document.
func editYAMLSetting(path string, data []byte, keyPath []string, value any, caseSensitive bool) ([]byte, error) {
	document, err := oneyaml.Parse(data, oneyaml.Untrusted())
	if err != nil {
		return nil, yamlfmt.WrapErr(path, err)
	}
	edited, err := setDocumentValue(document, keyPath, value, caseSensitive)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return edited, nil
}

// setDocumentValue sets the dotted key to value on document and returns the new
// document bytes. An existing entry is replaced in place (keeping its spelling,
// comments and style); a missing key is added, creating intermediate mappings.
func setDocumentValue(document *oneyaml.Document, keyPath []string, value any, caseSensitive bool) ([]byte, error) {
	root := document.Root()
	if !root.IsValid() {
		if err := document.Set("", nestedValue(keyPath, value)); err != nil {
			return nil, err
		}
		return document.Bytes(), nil
	}
	if root.Kind() != oneyaml.MappingNode {
		return nil, errors.New("config file root is not a mapping")
	}
	tokens, valueNode, found := resolveExistingPath(root, keyPath, caseSensitive)
	if found {
		if err := ensureReplaceableValue(root, valueNode, keyPath); err != nil {
			return nil, err
		}
		pointer, err := valueNode.Pointer()
		if err != nil {
			return nil, err
		}
		if err := document.Set(pointer, value); err != nil {
			return nil, err
		}
		return document.Bytes(), nil
	}
	// The existing prefix resolves but the next segment does not: adding that
	// segment with the rest of the path nested creates the whole chain. A dotted
	// child the prefix does not resolve is created as a mapping of its own
	// segments, so a later write reaches it.
	target := slices.Concat(tokens, keyPath[len(tokens):len(tokens)+1])
	if err := document.Set(oneyaml.Pointer(target...), nestedValue(keyPath[len(tokens)+1:], value)); err != nil {
		return nil, err
	}
	edited := document.Bytes()
	if !bytes.HasSuffix(edited, []byte("\n")) {
		edited = append(bytes.Clone(edited), '\n')
	}
	return edited, nil
}

// resolveExistingPath walks keyPath through root and reports the key spellings of the longest
// existing prefix, the node the full path resolves to, and whether it resolved. At each
// level it first tries the rest of the dotted path as one literal key, because viper
// resolves a literal `memory-autogrow.max:` exactly like the nested mapping, so the edit
// must target the entry that is actually there. The literal join applies only to
// case-insensitive config keys, never to WriteSettingAt's literal path segments.
func resolveExistingPath(root oneyaml.Node, keyPath []string, caseSensitive bool) ([]string, oneyaml.Node, bool) {
	var tokens []string
	current := root
	for index := 0; index < len(keyPath); {
		if !caseSensitive {
			if key, next, ok := findEntry(current, strings.Join(keyPath[index:], "."), caseSensitive); ok {
				return append(tokens, key.Value()), next, true
			}
		}
		key, next, ok := findEntry(current, keyPath[index], caseSensitive)
		if !ok {
			// gomutants:disable-next-line RETURN_ZERO reason="the caller reads the node only when found is true, so the not-found node is discarded"
			return tokens, current, false
		}
		tokens = append(tokens, key.Value())
		current = next
		index++
	}
	// gomutants:disable-next-line RETURN_ZERO reason="the caller reads tokens only on the not-found path, so the found-path tokens are discarded"
	return tokens, current, true
}

// findEntry matches config keys case-insensitively unless the caller addresses
// literal path segments. A non-mapping yields no entry.
func findEntry(mapping oneyaml.Node, segment string, caseSensitive bool) (oneyaml.Node, oneyaml.Node, bool) {
	for existingKey, existingValue := range mapping.Entries() {
		if existingKey.Value() == segment || (!caseSensitive && strings.EqualFold(existingKey.Value(), segment)) {
			return existingKey, existingValue, true
		}
	}
	return oneyaml.Node{}, oneyaml.Node{}, false
}

// nestedValue wraps value in nested mappings for the dotted keyPath suffix, so
// setting the first segment of the suffix creates the whole remaining chain.
func nestedValue(keyPath []string, value any) any {
	for _, segment := range slices.Backward(keyPath) {
		value = map[string]any{segment: value}
	}
	return value
}

// ensureReplaceableValue refuses to replace an anchored value that an alias
// elsewhere in the document references: replacing it would change every alias
// too, so the value is left untouched rather than edited surprisingly.
func ensureReplaceableValue(root, value oneyaml.Node, keyPath []string) error {
	anchor := value.Anchor()
	// gomutants:disable-next-line BRANCH_IF reason="no alias names the empty anchor, so anchorReferenced reports false and the fall-through returns nil too"
	if anchor == "" {
		return nil
	}
	if anchorReferenced(root, anchor) {
		return fmt.Errorf(
			"value %s is a YAML anchor referenced elsewhere; refusing to edit",
			strings.Join(keyPath, "."),
		)
	}
	return nil
}

// anchorReferenced reports whether any alias in the document references anchor.
func anchorReferenced(node oneyaml.Node, anchor string) bool {
	switch node.Kind() {
	case oneyaml.AliasNode:
		return node.AliasName() == anchor
	case oneyaml.MappingNode:
		for key, value := range node.Entries() {
			if anchorReferenced(key, anchor) || anchorReferenced(value, anchor) {
				return true
			}
		}
	case oneyaml.SequenceNode:
		for item := range node.Items() {
			if anchorReferenced(item, anchor) {
				return true
			}
		}
	case oneyaml.ScalarNode, oneyaml.InvalidNode:
		// gomutants:disable-next-line BRANCH_CASE reason="removing the body falls through to the trailing return false, the same value"
		return false
	}
	return false
}
