package reprovision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// stateFileMode keeps an agent's state file private: it holds login metadata.
const stateFileMode = 0o600

// StateDefault is an agent.StateDefault at its VM path.
type StateDefault struct {
	VMPath string
	Keys   map[string]any
	// OwnedFile is the launcher config-dir file whose OwnedKey table merges
	// into the state file, and OwnedKey is that table's key.
	OwnedFile string
	OwnedKey  string
	// Owned are the merged launcher entries, each owned as a whole.
	Owned map[string]any
	// BasePath records the owned entries last written to VMPath.
	BasePath string
}

// stateDefaultsFor returns the agent's state defaults at their VM paths.
func stateDefaultsFor(a agent.Agent, vmHome string) []StateDefault {
	defaulter, ok := agent.AsStateDefaulter(a)
	if !ok {
		return nil
	}
	var defaults []StateDefault
	for _, stateDefault := range defaulter.StateDefaults() {
		resolved := StateDefault{
			VMPath:    filepath.Join(vmHome, stateDefault.Path),
			Keys:      stateDefault.Keys,
			OwnedFile: "",
			OwnedKey:  "",
			Owned:     nil,
			BasePath:  "",
		}
		if stateDefault.LauncherTable != nil {
			resolved.OwnedFile = stateDefault.LauncherTable.File
			resolved.OwnedKey = stateDefault.LauncherTable.Key
			resolved.BasePath = mainConfigBasePath(vmHome, resolved.VMPath)
		}
		defaults = append(defaults, resolved)
	}
	return defaults
}

// loadLauncherTables fills each state default's Owned entries from its launcher
// file across the ordered agent config dirs, later dirs winning per entry.
func loadLauncherTables(defaults []StateDefault, dirs []string, ui termio.Logger) {
	for index := range defaults {
		if defaults[index].OwnedFile == "" || defaults[index].OwnedKey == "" {
			continue
		}
		defaults[index].Owned = loadLauncherTable(
			dirs,
			defaults[index].OwnedFile,
			defaults[index].OwnedKey,
			ui,
		)
	}
}

// loadLauncherTable merges the table at key from fileName in each dir, later
// dirs winning whole entries by name. A missing file is silent; an unreadable
// or invalid one is skipped with a warning, so the other scopes still merge.
func loadLauncherTable(dirs []string, fileName, key string, ui termio.Logger) map[string]any {
	var merged map[string]any
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, fileName)
		content, err := configread.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			if ui != nil {
				ui.Warnf("skipping %s: %v", path, err)
			}
			continue
		}
		entries, err := decodeLauncherTable(content, key)
		if err != nil {
			if ui != nil {
				ui.Warnf("skipping %s: %v", path, err)
			}
			continue
		}
		if len(entries) == 0 {
			continue
		}
		if merged == nil {
			merged = map[string]any{}
		}
		maps.Copy(merged, entries)
	}
	return merged
}

// decodeLauncherTable decodes a launcher table file and returns the object at
// key, with exact numbers and each entry's value kept whole.
func decodeLauncherTable(content []byte, key string) (map[string]any, error) {
	document, ok := decodeStateDocument(content)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	value, present := document[key]
	if !present {
		return map[string]any{}, nil
	}
	entries, isTable := value.(map[string]any)
	if !isTable {
		return nil, fmt.Errorf("%s is not a JSON object", key)
	}
	return entries, nil
}

// stateOwnedFiles names the launcher files the state defaults own, so the
// mirror does not copy them into the VM agent directory.
func stateOwnedFiles(defaults []StateDefault) []string {
	var files []string
	for _, stateDefault := range defaults {
		if stateDefault.OwnedFile != "" && !slices.Contains(files, stateDefault.OwnedFile) {
			files = append(files, stateDefault.OwnedFile)
		}
	}
	return files
}

// mergeStateDefaults sets keys in the JSON state document content (empty when
// the file does not exist yet), keeping every other key and the exact numbers.
// It returns the merged document, whether it changed, and whether content was a
// JSON object: the agent's state file is never overwritten with a guess.
func mergeStateDefaults(content []byte, keys map[string]any) ([]byte, bool, bool) {
	return mergeStateDefault(content, nil, StateDefault{
		VMPath:    "",
		Keys:      keys,
		OwnedFile: "",
		OwnedKey:  "",
		Owned:     nil,
		BasePath:  "",
	})
}

// mergeStateDefault applies a state default's fill-missing keys and, when it
// owns a table, sets its entries whole and removes entries recorded in the base
// that it no longer sets. It returns the merged document, whether it changed,
// and whether content was a JSON object.
func mergeStateDefault(content, base []byte, stateDefault StateDefault) ([]byte, bool, bool) {
	document, ok := decodeStateDocument(content)
	if !ok {
		return nil, false, false
	}
	changed := setKeys(document, stateDefault.Keys)
	if stateDefault.OwnedKey != "" {
		baseEntries := stateBaseEntries(base, stateDefault.OwnedKey)
		if setOwnedEntries(document, stateDefault.OwnedKey, baseEntries, stateDefault.Owned) {
			changed = true
		}
	}
	if !changed {
		return nil, false, true
	}
	encoded, err := encodeStateDocument(document)
	// gomutants:disable-next-line RETURN_TRUE reason="a document decoded from JSON always encodes again, so err is always nil"
	return encoded, true, err == nil
}

// decodeStateDocument decodes a JSON state document with exact numbers; empty
// content is an empty object, and anything but a JSON object is not one.
func decodeStateDocument(content []byte) (map[string]any, bool) {
	document := map[string]any{}
	if len(bytes.TrimSpace(content)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(content))
		decoder.UseNumber()
		// A JSON null decodes into a nil document: not an object either.
		if err := decoder.Decode(&document); err != nil || document == nil {
			return nil, false
		}
	}
	return document, true
}

// encodeStateDocument encodes a state document with two-space indentation and
// no HTML escaping, so only the keys set here change in the file.
func encodeStateDocument(document map[string]any) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

// stateBaseEntries returns the launcher-owned entries recorded in base under
// key; a missing or undecodable base counts as none.
func stateBaseEntries(base []byte, key string) map[string]any {
	document, ok := decodeStateDocument(base)
	if !ok {
		return nil
	}
	entries, _ := document[key].(map[string]any)
	return entries
}

// setOwnedEntries replaces the owned entries of document[key] whole and removes
// entries recorded in base that owned no longer sets, keeping every other
// entry. It reports whether anything changed.
func setOwnedEntries(document map[string]any, key string, base, owned map[string]any) bool {
	current, isTable := document[key].(map[string]any)
	if !isTable && len(owned) == 0 {
		return false
	}
	changed := !isTable
	if !isTable {
		current = map[string]any{}
		document[key] = current
	}
	for name := range base {
		if _, stillOwned := owned[name]; stillOwned {
			continue
		}
		if _, present := current[name]; present {
			delete(current, name)
			changed = true
		}
	}
	for name, value := range owned {
		if existing, present := current[name]; present && reflect.DeepEqual(existing, value) {
			continue
		}
		current[name] = value
		changed = true
	}
	return changed
}

// stateBaseContent encodes the owned entries to record as the base, or nil
// when the launcher owns nothing.
func stateBaseContent(stateDefault StateDefault) ([]byte, error) {
	if stateDefault.OwnedKey == "" || len(stateDefault.Owned) == 0 {
		return nil, nil
	}
	return encodeStateDocument(map[string]any{stateDefault.OwnedKey: stateDefault.Owned})
}

// setKeys sets every key of keys that document lacks, descending into tables,
// and reports whether anything changed. A key whose value is an agent.IfAbsent
// gets its whole value only when it is missing; a value the agent recorded
// there is kept byte-for-byte, never merged key by key.
func setKeys(document, keys map[string]any) bool {
	changed := false
	for key, value := range keys {
		whole, setsMissingOnly := value.(agent.IfAbsent)
		if setsMissingOnly {
			if _, present := document[key]; !present {
				document[key] = map[string]any(whole)
				changed = true
			}
			continue
		}
		table, isTable := value.(map[string]any)
		if !isTable {
			// A default fills a missing key only; a value the agent or the user
			// set, such as an explicit false, is kept.
			if _, present := document[key]; !present {
				document[key] = value
				changed = true
			}
			continue
		}
		// A new or replaced table counts as a change through the keys set in it.
		nested, isNested := document[key].(map[string]any)
		if !isNested {
			nested = map[string]any{}
			document[key] = nested
		}
		if setKeys(nested, table) {
			changed = true
		}
	}
	return changed
}

// stateTempSuffix names the temporary file a state default is written to before
// it replaces the state file, so the agent never reads a half-written file.
const stateTempSuffix = ".agents-sandbox.tmp"

// applyStateDefaultsInSandbox merges each default into its state file in the
// VM, writing only a file the merge changed, and returns what it created or
// wrote for the caller's chown. A state file that is not a JSON object, or that
// exists but cannot be read, is left alone: it holds the agent's login and
// history, and is never replaced on a guess. The merged file replaces the old
// one by a rename.
func applyStateDefaultsInSandbox(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	defaults []StateDefault,
	ui termio.Logger,
) ([]string, error) {
	var written []string
	store := &sandboxConfigStore{ctx: ctx, sb: sb, fs: fs, written: &written}
	for _, stateDefault := range defaults {
		if err := applyStateDefaultInSandbox(ctx, sb, fs, store, stateDefault, ui, &written); err != nil {
			return written, err
		}
	}
	return written, nil
}

// applyStateDefaultInSandbox merges one state default into its state file and
// records the owned-entry base when it changed.
func applyStateDefaultInSandbox(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	store *sandboxConfigStore,
	stateDefault StateDefault,
	ui termio.Logger,
	written *[]string,
) error {
	content, readable := readStateInSandbox(ctx, fs, stateDefault.VMPath)
	if !readable {
		warnStateLeftAlone(ui, stateDefault.VMPath, "cannot be read")
		return nil
	}
	baseContent, baseReadable := readStateBase(store, stateDefault.BasePath)
	merged, changed, ok := mergeStateDefault(content, baseContent, stateDefault)
	if !ok {
		warnStateLeftAlone(ui, stateDefault.VMPath, "is not a JSON object")
		return nil
	}
	if changed {
		if err := writeReplacedState(ctx, sb, fs, stateDefault.VMPath, merged, written); err != nil {
			return err
		}
	}
	return recordStateBase(store, stateDefault, baseContent, baseReadable)
}

// warnStateLeftAlone warns that a state file was left untouched and why.
func warnStateLeftAlone(ui termio.Logger, path, reason string) {
	if ui != nil {
		ui.Warnf("agent state %s %s; leaving it alone", path, reason)
	}
}

// readStateBase reads a state default's recorded base; a missing base is empty.
func readStateBase(store mainConfigStore, basePath string) ([]byte, bool) {
	if basePath == "" {
		return nil, true
	}
	return store.read(basePath)
}

// writeReplacedState creates the parent directories, writes data beside path,
// and renames it over path, recording every created or written path.
func writeReplacedState(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	path string,
	data []byte,
	written *[]string,
) error {
	made, err := mkdirAllFS(ctx, fs, filepath.Dir(path))
	*written = append(*written, made...)
	if err != nil {
		return err
	}
	if err := replaceStateInSandbox(ctx, sb, fs, path, data); err != nil {
		return err
	}
	*written = append(*written, path)
	return nil
}

// recordStateBase records the owned entries as the state default's base, or
// removes the base when the launcher owns nothing, writing only on a change.
func recordStateBase(
	store mainConfigStore,
	stateDefault StateDefault,
	baseContent []byte,
	baseReadable bool,
) error {
	if stateDefault.OwnedKey == "" || stateDefault.BasePath == "" {
		return nil
	}
	desiredBase, err := stateBaseContent(stateDefault)
	if err != nil {
		return fmt.Errorf("encode agent state base %s: %w", stateDefault.BasePath, err)
	}
	if baseReadable && bytes.Equal(baseContent, desiredBase) {
		return nil
	}
	return recordMainConfigBase(store, stateDefault.BasePath, desiredBase)
}

// readStateInSandbox returns a state file's content (nil when it does not
// exist), and false when its existence or content cannot be read.
func readStateInSandbox(ctx context.Context, fs msb.SandboxFS, path string) ([]byte, bool) {
	exists, err := fs.Exists(ctx, path)
	if err != nil {
		return nil, false
	}
	if !exists {
		return nil, true
	}
	content, err := fs.Read(ctx, path)
	return content, err == nil
}

// replaceStateInSandbox writes data beside path, makes it private, and renames
// it over path.
func replaceStateInSandbox(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	path string,
	data []byte,
) error {
	temporary := path + stateTempSuffix
	if err := fs.Write(ctx, temporary, data); err != nil {
		return fmt.Errorf("write agent state %s: %w", path, err)
	}
	if err := renamePrivate(ctx, sb, fs, temporary, path); err != nil {
		_ = fs.Remove(ctx, temporary)
		return fmt.Errorf("replace agent state %s: %w", path, err)
	}
	return nil
}

// renamePrivate makes temporary private and renames it over path.
func renamePrivate(ctx context.Context, sb msb.SandboxExecutor, fs msb.SandboxFS, temporary, path string) error {
	if err := chmodFile(ctx, sb, temporary, stateFileMode); err != nil {
		return err
	}
	return fs.Rename(ctx, temporary, path)
}

// materializeStateDefaults is applyStateDefaultsInSandbox for a host directory.
func materializeStateDefaults(defaults []StateDefault, vmHome, targetDir string) error {
	store := hostConfigStore{vmHome: vmHome, targetDir: targetDir, hostHome: "", basePath: ""}
	for _, stateDefault := range defaults {
		if err := materializeStateDefault(store, vmHome, targetDir, stateDefault); err != nil {
			return err
		}
	}
	return nil
}

// materializeStateDefault merges one state default into its target file and
// records its owned-entry base.
func materializeStateDefault(
	store hostConfigStore,
	vmHome, targetDir string,
	stateDefault StateDefault,
) error {
	// A path outside the home maps to "", which reads as absent; the write
	// below reports it.
	dest, _ := targetPath(stateDefault.VMPath, vmHome, targetDir)
	content, err := os.ReadFile(dest)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	basePath := stateDefaultBasePath(vmHome, stateDefault)
	baseContent, baseReadable := readMaterializedStateBase(vmHome, targetDir, basePath)
	merged, changed, ok := mergeStateDefault(content, baseContent, stateDefault)
	if !ok {
		return nil
	}
	if changed {
		if err := atomicwrite.WriteFileMode(dest, merged, stateFileMode); err != nil {
			return fmt.Errorf("materialize agent state: %w", err)
		}
	}
	return recordMaterializedStateBase(store, stateDefault, basePath, baseContent, baseReadable)
}

// stateDefaultBasePath returns the state default's recorded base path, deriving
// it when an owned table has none.
func stateDefaultBasePath(vmHome string, stateDefault StateDefault) string {
	if stateDefault.BasePath != "" {
		return stateDefault.BasePath
	}
	if stateDefault.OwnedKey == "" {
		return ""
	}
	return mainConfigBasePath(vmHome, stateDefault.VMPath)
}

// readMaterializedStateBase reads a base under targetDir; a missing base is
// empty, an unreadable one is reported as unreadable.
func readMaterializedStateBase(vmHome, targetDir, basePath string) ([]byte, bool) {
	if basePath == "" {
		return nil, true
	}
	dest, _ := targetPath(basePath, vmHome, targetDir)
	content, err := os.ReadFile(dest)
	switch {
	case err == nil:
		return content, true
	case errors.Is(err, os.ErrNotExist):
		return nil, true
	default:
		return nil, false
	}
}

// recordMaterializedStateBase records or removes the target's base on a change.
func recordMaterializedStateBase(
	store hostConfigStore,
	stateDefault StateDefault,
	basePath string,
	baseContent []byte,
	baseReadable bool,
) error {
	if stateDefault.OwnedKey == "" || basePath == "" {
		return nil
	}
	desiredBase, err := stateBaseContent(stateDefault)
	if err != nil {
		return fmt.Errorf("encode agent base %s: %w", basePath, err)
	}
	if baseReadable && bytes.Equal(baseContent, desiredBase) {
		return nil
	}
	if len(desiredBase) == 0 {
		_ = store.remove(basePath)
		return nil
	}
	if err := store.write(basePath, desiredBase, baseFileMode); err != nil {
		return fmt.Errorf("materialize agent state base: %w", err)
	}
	return nil
}
