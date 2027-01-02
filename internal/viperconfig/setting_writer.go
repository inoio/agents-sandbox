package viperconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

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

// keyMatchMode selects how a setting edit walks an existing YAML document.
type keyMatchMode int

const (
	// configKeyMatch matches config keys case-insensitively and resolves a
	// literal dotted key ahead of a nested mapping, as viper reads them.
	configKeyMatch keyMatchMode = iota
	// nestedConfigKeyMatch matches config keys case-insensitively but walks
	// nested mappings only, leaving an inert literal dotted entry untouched.
	nestedConfigKeyMatch
	// exactPathMatch matches each segment case-sensitively, for a home: target.
	exactPathMatch
)

// LayerSettingOwner returns the directory of the file layer whose value the
// launcher resolves for key (project config > per-slug user config > group
// config dirs outer to inner > generic user config), or ok=false when no file
// layer sets it. It follows the same
// merge precedence as NewResolver: the file layers merge lowest to highest, and
// a literal dotted key such as memory-autogrow.max keeps shadowing a nested
// memory-autogrow.max at a higher layer because viper resolves the longest
// literal prefix first. A layer whose file cannot be read or parsed is skipped,
// so one broken file cannot abort the whole resolution.
func LayerSettingOwner(paths configpaths.ConfigPaths, slug, key string) (string, bool) {
	owner, _, ok, _ := mergedLayerSetting(paths, slug, key)
	return owner.dir, ok
}

// LayerSettingOwnerInfo returns the owner directory LayerSettingOwner reports,
// whether the winning layer supplies key through a literal dotted key rather
// than a nested mapping, and whether any layer sets it.
func LayerSettingOwnerInfo(paths configpaths.ConfigPaths, slug, key string) (string, bool, bool) {
	owner, _, ok, literal := mergedLayerSetting(paths, slug, key)
	return owner.dir, literal, ok
}

// SettingValue returns the value the launcher resolves for key from the file
// layers, or ok=false when no file layer sets it. Its owner is the layer
// LayerSettingOwner reports. A key whose winning value is an explicit null
// placeholder reports (nil, true), so a write replaces the placeholder rather
// than landing in a shadowed layer. A layer whose file cannot be read or parsed
// is skipped.
func SettingValue(paths configpaths.ConfigPaths, slug, key string) (any, bool) {
	_, value, ok, _ := mergedLayerSetting(paths, slug, key)
	return value, ok
}

// layerSetting is one readable config file layer and its decoded document.
type layerSetting struct {
	dir    string
	file   string
	values map[string]any
}

// sourcedSetting is a merged value and the index of the layer that supplied it.
// mapping is set for a nested mapping, so its leaves keep their own provenance.
type sourcedSetting struct {
	value   any
	mapping map[string]sourcedSetting
	layer   int
}

// mergedLayerSetting merges the readable file layers in precedence order and
// resolves key against the merged document the way viper does: a literal dotted
// key shadows a nested path at any layer because the longest literal prefix
// wins. The winning layer is the one the write must target for the next launch
// to resolve it.
func mergedLayerSetting(paths configpaths.ConfigPaths, slug, key string) (layerSetting, any, bool, bool) {
	layers := readableSettingLayers(paths, slug)
	merged := make(map[string]sourcedSetting)
	for index, layer := range layers {
		mergeSettingLayer(merged, layer.values, index)
	}
	path := strings.Split(key, ".")
	// Resolve a non-null value first, matching viper's read. A null placeholder
	// owns the key only when nothing else resolves, so a higher nested value is
	// not mistaken for a shadowed placeholder.
	setting, literal, ok := resolveSourcedSetting(merged, path, false)
	if !ok {
		setting, literal, ok = resolveSourcedSetting(merged, path, true)
	}
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="*new(layerSetting) is the same zero value as the explicit literal"
		return layerSetting{dir: "", file: "", values: nil}, nil, false, false
	}
	return layers[setting.layer], setting.value, true, literal
}

// readableSettingLayers returns the file layers that could be decoded, lowest
// precedence first. A missing, unreadable, or unparseable file is skipped; a
// partially decoded map is discarded because the decoders fill earlier keys
// before a later error.
func readableSettingLayers(paths configpaths.ConfigPaths, slug string) []layerSetting {
	var layers []layerSetting
	for _, layer := range ConfigLayers(paths, slug) {
		// A non-file layer has an empty Path.
		if layer.Path == "" {
			continue
		}
		path, _, found, _ := configdecode.FindFile(layer.Path)
		if !found {
			continue
		}
		values, err := configdecode.DecodeFile(path, "launcher config")
		if err != nil {
			continue
		}
		layers = append(layers, layerSetting{dir: layer.Path, file: path, values: values})
	}
	return layers
}

// mergeSettingLayer merges one decoded document into the sourced document,
// mirroring viper's MergeConfigMap: keys are lowercased, a mapping replaces a
// scalar, and nested mappings merge. An incoming non-mapping does not replace
// an accumulated mapping: viper's mergeMaps switches on the accumulated value's
// type, so a scalar or null in a higher layer is skipped and the mapping keeps
// its leaves and their provenance.
func mergeSettingLayer(target map[string]sourcedSetting, source map[string]any, layer int) {
	for key, value := range source {
		key = strings.ToLower(key)
		sourceMapping, sourceIsMapping := asSettingMapping(value)
		existing, exists := target[key]
		if exists && existing.mapping != nil {
			if sourceIsMapping {
				mergeSettingLayer(existing.mapping, sourceMapping, layer)
				existing.layer = layer
				target[key] = existing
			}
			continue
		}
		merged := sourcedSetting{value: value, mapping: nil, layer: layer}
		if sourceIsMapping {
			merged.mapping = make(map[string]sourcedSetting)
			mergeSettingLayer(merged.mapping, sourceMapping, layer)
			merged.value = nil
		}
		target[key] = merged
	}
}

// asSettingMapping returns value as a string-keyed mapping, converting the
// map[any]any shape a YAML parser may produce.
func asSettingMapping(value any) (map[string]any, bool) {
	switch mapping := value.(type) {
	case map[string]any:
		return mapping, true
	case map[any]any:
		converted := make(map[string]any, len(mapping))
		for key, nested := range mapping {
			converted[fmt.Sprint(key)] = nested
		}
		return converted, true
	default:
		return nil, false
	}
}

// resolveSourcedSetting resolves a dotted key against the sourced document the
// way viper resolves it: longer literal prefixes win over shorter nested paths.
// An explicit null at the full key is present only when includeNil is set, so
// the caller counts a placeholder as the owner when no real value resolves, as
// a write must replace the placeholder rather than being shadowed. It also
// reports whether resolution traversed a literal dotted key.
func resolveSourcedSetting(
	root map[string]sourcedSetting,
	path []string,
	includeNil bool,
) (sourcedSetting, bool, bool) {
	for prefixLength := len(path); prefixLength > 0; prefixLength-- {
		prefix := strings.ToLower(strings.Join(path[:prefixLength], "."))
		setting, ok := root[prefix]
		if !ok {
			continue
		}
		if prefixLength == len(path) {
			if !includeNil && setting.mapping == nil && setting.value == nil {
				continue
			}
			return setting, prefixLength > 1, true
		}
		if setting.mapping == nil {
			continue
		}
		if resolved, nestedLiteral, found := resolveSourcedSetting(
			setting.mapping, path[prefixLength:], includeNil,
		); found {
			return resolved, prefixLength > 1 || nestedLiteral, true
		}
	}
	return sourcedSetting{}, false, false
}

// WriteSetting sets key to value in the config file in dir, creating config.yaml
// when the directory has no config file. It returns ErrUnsupportedConfigFormat
// (writing nothing) when dir holds a non-YAML config file, so a JSON5/JSON/JSONC
// file is never corrupted. A YAML file is edited through its document tree, so
// unrelated keys and the user's comments, spacing and styles survive. An edited
// file keeps its permissions; a created one is private (0600). key is a dotted
// path (network.egress-allow). It is the direct, unguarded primitive for a
// caller that already chose a trusted target; automatic launcher edits use
// WriteSettingForTarget so a target aliasing a group config file is refused.
//
//deadcode:ignore reason="direct trusted-target config writer kept as the unguarded primitive; automatic launcher edits use WriteSettingForTarget"
func WriteSetting(dir, key string, value any) error {
	edit, err := prepareSetting(dir, strings.Split(key, "."), value, configKeyMatch)
	if err != nil {
		return err
	}
	return commitSetting(edit)
}

// WriteSettingAt is WriteSetting for a key path given as segments, for a key
// whose own name holds a dot: a home: target such as .codex/auth.json. Segments
// match exactly, so case-distinct guest paths remain distinct. Automatic
// launcher edits use WriteSettingAtForTarget for the group-target guard.
//
//deadcode:ignore reason="direct trusted-target config writer kept as the unguarded primitive; automatic launcher edits use WriteSettingAtForTarget"
func WriteSettingAt(dir string, keyPath []string, value any) error {
	edit, err := prepareSetting(dir, keyPath, value, exactPathMatch)
	if err != nil {
		return err
	}
	return commitSetting(edit)
}

// WriteSettingForTarget writes key=value to dir, choosing a literal dotted
// entry when another layer supplies key through a literal dotted key: viper
// resolves a literal dotted key ahead of a nested mapping at any layer, so a
// nested write to a higher layer would stay shadowed. A nested winner, or a
// write to the owner's own directory where WriteSetting replaces an existing
// literal key in place, keeps the nested write. A nested winner writes the
// nested mapping path even when dir holds an inert literal dotted null, which
// stays untouched rather than being promoted to a literal value. A write whose
// resolved target aliases a project group config file is refused, so a symlink
// in a writable layer cannot make automation rewrite a shared group config.
func WriteSettingForTarget(paths configpaths.ConfigPaths, slug, dir, key string, value any) error {
	edit, err := prepareSettingForTarget(paths, slug, dir, key, value)
	if err != nil {
		return err
	}
	return commitGuardedSetting(paths, slug, edit)
}

// WriteSettingAtForTarget is WriteSettingAt with the project-group write guard:
// a write whose resolved target aliases a group config file is refused before
// anything is committed.
func WriteSettingAtForTarget(
	paths configpaths.ConfigPaths,
	slug, dir string,
	keyPath []string,
	value any,
) error {
	edit, err := prepareSetting(dir, keyPath, value, exactPathMatch)
	if err != nil {
		return err
	}
	return commitGuardedSetting(paths, slug, edit)
}

// ValidateSettingAtForTarget checks the same document edit and group-target
// refusal as WriteSettingAtForTarget without writing anything.
func ValidateSettingAtForTarget(
	paths configpaths.ConfigPaths,
	slug, dir string,
	keyPath []string,
	value any,
) error {
	edit, err := prepareSetting(dir, keyPath, value, exactPathMatch)
	if err != nil {
		return err
	}
	return rejectGroupConfigWriteTarget(paths, slug, edit.path)
}

// commitGuardedSetting refuses a staged edit whose target aliases a project
// group config file, then commits it.
func commitGuardedSetting(paths configpaths.ConfigPaths, slug string, edit settingEdit) error {
	if err := rejectGroupConfigWriteTarget(paths, slug, edit.path); err != nil {
		return err
	}
	return commitSetting(edit)
}

// prepareSettingForTarget prepares the edit WriteSettingForTarget commits for
// key=value in dir, choosing the literal or nested key shape from the layer that
// currently owns key.
func prepareSettingForTarget(
	paths configpaths.ConfigPaths,
	slug, dir, key string,
	value any,
) (settingEdit, error) {
	owner, literal, ok := LayerSettingOwnerInfo(paths, slug, key)
	keyPath := strings.Split(key, ".")
	mode := configKeyMatch
	switch {
	case literal && owner != dir:
		keyPath = []string{key}
	case ok && !literal:
		mode = nestedConfigKeyMatch
	}
	return prepareSetting(dir, keyPath, value, mode)
}

// SettingWriteLeavesNull reports whether applying the pending
// WriteSettingForTarget edit for key=value in dir leaves an explicit null at
// key's path in the resulting config file, such as an inert literal dotted null
// beside a nested value. Callers updating a recorded launcher config approval
// use it to decide whether to keep the key's null entry.
func SettingWriteLeavesNull(
	paths configpaths.ConfigPaths,
	slug, dir, key string,
	value any,
) (bool, error) {
	edit, err := prepareSettingForTarget(paths, slug, dir, key, value)
	if err != nil {
		return false, err
	}
	// The launcher-facing source path carries the config extension when a
	// symlinked config.yaml points at an extensionless target; the resolved
	// edit path need not have one. A decode failure is returned rather than
	// read as "no null", which would drop a null the file still holds.
	parsed, err := parseSettingProbe(edit.sourcePath, edit.data)
	if err != nil {
		return false, err
	}
	return slices.Contains(parsed.NullPaths, strings.ToLower(key)), nil
}

// parseSettingProbe decodes the edited bytes for SettingWriteLeavesNull;
// substituted by tests to exercise the decode-error path, which an edit
// produced by this package's writer cannot normally trigger.
var parseSettingProbe = ParseLayerSettings

// rejectGroupConfigWriteTarget refuses an automatic config write whose resolved
// target aliases any config file candidate of a project group layer for slug.
// Group discovery ignores the approval filter: an unapproved group is hidden
// from reads, but a symlink to its config file still targets a shared group
// file that automation must not edit.
func rejectGroupConfigWriteTarget(paths configpaths.ConfigPaths, slug, target string) error {
	targetForms := pathAliasForms(target)
	for _, layer := range ConfigLayers(configpaths.WithProjectLayer(paths), slug) {
		if layer.Name != LayerNameGroupConfig {
			continue
		}
		for _, candidate := range configpaths.ConfigFileCandidates(layer.Path) {
			if slices.ContainsFunc(pathAliasForms(candidate), func(form string) bool {
				return slices.Contains(targetForms, form)
			}) {
				return fmt.Errorf(
					"refusing automatic config write to %s: it resolves to project group config file %s, which is shared and read-only to automation; remove the link or write to the per-slug config file instead",
					target,
					candidate,
				)
			}
		}
	}
	return nil
}

// pathAliasForms returns path's cleaned, absolute, and symlink-resolved forms,
// so two spellings of one file compare equal.
func pathAliasForms(path string) []string {
	forms := []string{filepath.Clean(path)}
	if absolute, err := filepath.Abs(path); err == nil {
		forms = append(forms, filepath.Clean(absolute))
	}
	if resolved, ok := resolveExistingAncestor(path); ok {
		forms = append(forms, filepath.Clean(resolved))
		if absolute, absErr := filepath.Abs(resolved); absErr == nil {
			forms = append(forms, filepath.Clean(absolute))
		}
	}
	return slices.Compact(forms)
}

// resolveExistingAncestor resolves path's symlinks through its deepest existing
// ancestor and appends the missing suffix, so a target file not created yet
// still compares with the path its parent directory links resolve to.
func resolveExistingAncestor(path string) (string, bool) {
	suffix := ""
	current := path
	for {
		if resolved, err := evalSymlinks(current); err == nil {
			return filepath.Join(resolved, suffix), true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		suffix = filepath.Join(filepath.Base(current), suffix)
		current = parent
	}
}

type settingEdit struct {
	path, sourcePath string
	data             []byte
	mode             os.FileMode
}

func commitSetting(edit settingEdit) error {
	// An edit the next load would refuse is never published.
	if len(edit.data) > configread.MaxBytes {
		return fmt.Errorf("edit config file %s: %w", edit.path, configread.ErrTooLarge)
	}
	if err := atomicwrite.WriteFileMode(edit.path, edit.data, edit.mode); err != nil {
		return err
	}
	projectguard.Accept(edit.sourcePath, edit.data)
	return nil
}

func prepareSetting(dir string, keyPath []string, value any, mode keyMatchMode) (settingEdit, error) {
	if dir == "" {
		return settingEdit{}, fmt.Errorf("config dir is empty; the config path did not resolve")
	}
	path, ext, found, err := configdecode.FindFile(dir)
	if err != nil {
		return settingEdit{}, err
	}
	if !found {
		path = filepath.Join(dir, "config.yaml")
		data, editErr := editYAMLSetting(path, nil, keyPath, value, mode)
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
	edited, err := editYAMLSetting(target, data, keyPath, value, mode)
	return settingEdit{path: target, sourcePath: path, data: edited, mode: info.Mode().Perm()}, err
}

// RemoveSetting deletes key from the config file in dir, preserving every other
// key, comment, and the file mode. It is a no-op when the file or the key is
// absent, and returns ErrUnsupportedConfigFormat for a non-YAML config.
//
// Removal is the harden contract: it narrows a broad setting or strips a
// misplaced secret. A key the file does not set leaves it byte-identical, so a
// decline or a repeated removal never rewrites the user's config, and a removal
// never creates config.yaml. It is the direct, unguarded primitive for a
// trusted target; automatic launcher edits use RemoveSettingForTarget.
//
//deadcode:ignore reason="direct trusted-target config remover kept as the unguarded primitive; automatic launcher edits use RemoveSettingForTarget"
func RemoveSetting(dir, key string) error {
	edit, err := prepareSettingRemoval(dir, key)
	if err != nil {
		return err
	}
	return commitSettingRemoval(edit)
}

// RemoveSettingForTarget is RemoveSetting with the project-group write guard: a
// removal whose resolved target aliases a group config file is refused before
// anything is committed.
func RemoveSettingForTarget(paths configpaths.ConfigPaths, slug, dir, key string) error {
	edit, err := prepareSettingRemoval(dir, key)
	if err != nil {
		return err
	}
	if !edit.changed {
		return nil
	}
	if err := rejectGroupConfigWriteTarget(paths, slug, edit.path); err != nil {
		return err
	}
	return commitSettingRemoval(edit)
}

// settingRemoval is one staged removal edit. changed is false when the file or
// key is absent, which is a byte-preserving no-op.
type settingRemoval struct {
	path, sourcePath string
	data             []byte
	mode             os.FileMode
	changed          bool
}

func prepareSettingRemoval(dir, key string) (settingRemoval, error) {
	if dir == "" {
		return settingRemoval{}, fmt.Errorf("config dir is empty; the config path did not resolve")
	}
	path, ext, found, err := configdecode.FindFile(dir)
	if err != nil {
		return settingRemoval{}, err
	}
	if !found {
		return settingRemoval{}, nil
	}
	if ext != extYAML && ext != extYML {
		return settingRemoval{}, ErrUnsupportedConfigFormat
	}
	// Edit the link target, not the link: atomicwrite renames its temporary
	// file over path, which would replace a symlinked config with a regular file.
	target, err := evalSymlinks(path)
	if err != nil {
		return settingRemoval{}, fmt.Errorf("resolve config file link %s: %w", path, err)
	}
	info, statErr := os.Stat(target)
	// The file is read as the approved project config it must still be, so a
	// change made since the approval is never edited into an approved file.
	data, readErr := projectguard.ReadFile(path, configread.ReadFile)
	if joined := errors.Join(statErr, readErr); joined != nil {
		return settingRemoval{}, fmt.Errorf("read config file %s: %w", path, joined)
	}
	edited, changed, err := editYAMLSettingRemoval(target, data, key)
	if err != nil {
		return settingRemoval{}, err
	}
	return settingRemoval{
		path:       target,
		sourcePath: path,
		data:       edited,
		mode:       info.Mode().Perm(),
		changed:    changed,
	}, nil
}

func commitSettingRemoval(edit settingRemoval) error {
	if !edit.changed {
		return nil
	}
	return commitSetting(settingEdit{
		path:       edit.path,
		sourcePath: edit.sourcePath,
		data:       edit.data,
		mode:       edit.mode,
	})
}

// editYAMLSettingRemoval applies a removal of the dotted key to the YAML
// document in data and returns the edited bytes, reporting whether the key was
// present. An absent key returns changed=false without touching the file. A
// non-mapping root is refused, since the document cannot hold the key at all.
// An anchored value an alias still uses is refused by the document edit,
// leaving the file untouched.
func editYAMLSettingRemoval(path string, data []byte, key string) ([]byte, bool, error) {
	document, err := oneyaml.Parse(data, oneyaml.Untrusted())
	if err != nil {
		return nil, false, yamlfmt.WrapErr(path, err)
	}
	edited, err := removeDocumentValue(document, strings.Split(key, "."))
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	if edited == nil {
		return nil, false, nil
	}
	return edited, true, nil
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
	_, _, valueNode, found := resolveExistingPath(root, keyPath, configKeyMatch)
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
func editYAMLSetting(path string, data []byte, keyPath []string, value any, mode keyMatchMode) ([]byte, error) {
	document, err := oneyaml.Parse(data, oneyaml.Untrusted())
	if err != nil {
		return nil, yamlfmt.WrapErr(path, err)
	}
	edited, err := setDocumentValue(document, keyPath, value, mode)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return edited, nil
}

// setDocumentValue sets the dotted key to value on document and returns the new
// document bytes. An existing entry is replaced in place (keeping its spelling,
// comments and style); a missing key is added, creating intermediate mappings.
func setDocumentValue(document *oneyaml.Document, keyPath []string, value any, mode keyMatchMode) ([]byte, error) {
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
	tokens, consumed, valueNode, found := resolveExistingPath(root, keyPath, mode)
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
	target := slices.Concat(tokens, keyPath[consumed:consumed+1])
	if err := document.Set(oneyaml.Pointer(target...), nestedValue(keyPath[consumed+1:], value)); err != nil {
		return nil, err
	}
	edited := document.Bytes()
	if !bytes.HasSuffix(edited, []byte("\n")) {
		edited = append(bytes.Clone(edited), '\n')
	}
	return edited, nil
}

// resolveExistingPath walks keyPath through root and reports the key spellings of the longest
// existing prefix, the number of keyPath segments that prefix consumed, the node the full
// path resolves to, and whether it resolved. In config-key mode each level tries literal
// prefixes of the remaining dotted path from longest to shortest, as resolveSourcedSetting
// does, because viper resolves the longest literal key first, so the edit must target the
// entry that is actually there. Nested-only mode walks mappings segment by segment, leaving
// an inert literal dotted entry untouched. exactPathMatch never joins a literal key,
// preserving Reference-path case sensitivity.
func resolveExistingPath(
	root oneyaml.Node,
	keyPath []string,
	mode keyMatchMode,
) ([]string, int, oneyaml.Node, bool) {
	if mode == configKeyMatch {
		return resolveConfigKeyPath(root, keyPath, 0)
	}
	var tokens []string
	current := root
	index := 0
	caseSensitive := mode == exactPathMatch
	for index < len(keyPath) {
		key, next, ok := findEntry(current, keyPath[index], caseSensitive)
		if !ok {
			// gomutants:disable-next-line RETURN_ZERO reason="the caller reads the node only when found is true, so the not-found node is discarded"
			return tokens, index, current, false
		}
		tokens = append(tokens, key.Value())
		current = next
		index++
	}
	// gomutants:disable-next-line RETURN_ZERO reason="the caller reads only the node when found is true, so the found-path tokens are discarded"
	return tokens, index, current, true
}

// resolveConfigKeyPath resolves keyPath from index within current, trying
// literal prefixes longest to shortest at each level and falling back to a
// shorter prefix when a longer one cannot resolve the rest. A multi-segment
// literal key matched to a non-mapping value is skipped as a parent so the
// caller creates the nested mapping instead of failing beneath it. When no full
// path resolves it returns the deepest existing prefix walked so the caller can
// create the missing suffix beneath it.
func resolveConfigKeyPath(
	current oneyaml.Node,
	keyPath []string,
	index int,
) ([]string, int, oneyaml.Node, bool) {
	remaining := len(keyPath) - index
	var partialTokens []string
	partialIndex := index
	partialNode := current
	for prefixLength := remaining; prefixLength >= 1; prefixLength-- {
		literal := strings.Join(keyPath[index:index+prefixLength], ".")
		key, next, ok := findEntry(current, literal, false)
		if !ok {
			continue
		}
		if prefixLength == remaining {
			return []string{key.Value()}, index + prefixLength, next, true
		}
		// A multi-segment literal scalar cannot be a parent; ignore it so the
		// write creates the nested mapping instead of failing beneath it. A
		// scalar reached one segment at a time still propagates as the deepest
		// partial node, so the caller keeps its error rather than replacing it.
		if prefixLength > 1 && next.Kind() != oneyaml.MappingNode {
			continue
		}
		childTokens, childIndex, childNode, childFound := resolveConfigKeyPath(
			next, keyPath, index+prefixLength,
		)
		tokens := append([]string{key.Value()}, childTokens...)
		if childFound {
			return tokens, childIndex, childNode, true
		}
		if childIndex > partialIndex {
			partialTokens, partialIndex, partialNode = tokens, childIndex, childNode
		}
	}
	return partialTokens, partialIndex, partialNode, false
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
