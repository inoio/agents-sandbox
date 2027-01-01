package reprovision

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// stateFileMode keeps an agent's state file private: it holds login metadata.
const stateFileMode = 0o600

// stateTempSuffix names the temporary file a state default is written to before
// it replaces the state file, so the agent never reads a half-written file.
const stateTempSuffix = ".agents-sandbox.tmp"

// StateDefault is an agent.StateDefault at its VM path.
type StateDefault struct {
	VMPath string
	Keys   map[string]any
	// Table, when set, names the launcher config-dir file whose entries at Key
	// merge into the state file, each owned as a whole.
	Table *agent.LauncherTable
	// Owned are the merged launcher entries.
	Owned map[string]any
	// BasePath records the owned entries last written to VMPath, beside it.
	BasePath string
	// Incomplete marks that a launcher file named by Table exists but could not
	// be read or decoded, so the launcher does not know the table's entries:
	// the merge then leaves the owned table and its base alone, and a server
	// the launcher wrote before is kept rather than removed.
	Incomplete bool
}

// stateDefaultsFor returns the agent's state defaults at their VM paths, with a
// launcher table's base derived beside its state file.
func stateDefaultsFor(a agent.Agent, vmHome string) []StateDefault {
	defaulter, ok := agent.AsStateDefaulter(a)
	if !ok {
		return nil
	}
	var defaults []StateDefault
	for _, stateDefault := range defaulter.StateDefaults() {
		resolved := StateDefault{
			VMPath:     filepath.Join(vmHome, stateDefault.Path),
			Keys:       stateDefault.Keys,
			Table:      nil,
			Owned:      nil,
			BasePath:   "",
			Incomplete: false,
		}
		if stateDefault.LauncherTable != nil {
			resolved.Table = stateDefault.LauncherTable
			resolved.BasePath = mainConfigBasePath(vmHome, resolved.VMPath)
		}
		defaults = append(defaults, resolved)
	}
	return defaults
}

// loadLauncherTables fills each state default's Owned entries from its launcher
// file across the ordered agent config dirs, later dirs winning whole entries.
func loadLauncherTables(defaults []StateDefault, dirs []string, ui termio.Logger) {
	for index := range defaults {
		table := defaults[index].Table
		if table == nil {
			continue
		}
		defaults[index].Owned, defaults[index].Incomplete = loadLauncherTable(dirs, table.File, table.Key, ui)
	}
}

// loadLauncherTable merges the table at key from fileName in each dir, later
// dirs winning whole entries by name, and reports whether a launcher file that
// exists could not be read or decoded: the entries such a file might hold are
// unknown, so the merge leaves the owned table and its base alone rather than
// removing servers the launcher wrote before. Reads verify the project layer's
// approval like every other project input, so a project file changed since the
// approval holds the merge off like an unreadable one. A missing file is silent.
func loadLauncherTable(dirs []string, fileName, key string, ui termio.Logger) (map[string]any, bool) {
	var merged map[string]any
	incomplete := false
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, fileName)
		content, err := projectguard.ReadFile(path, configread.ReadFile)
		if errors.Is(err, fs.ErrNotExist) && !errors.Is(err, projectguard.ErrNotApproved) {
			continue
		}
		entries := map[string]any{}
		if err == nil {
			entries, err = decodeLauncherTable(content, key)
		}
		if err != nil {
			incomplete = true
			ui.Warnf("skipping %s: %v", path, err)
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
	return merged, incomplete
}

// decodeLauncherTable decodes a launcher table file and returns the object at
// key, with exact numbers and each entry's value kept whole. An empty or
// whitespace-only file holds no table: it is invalid rather than an empty one,
// so a file truncated to nothing cannot remove the servers a base recorded.
func decodeLauncherTable(content []byte, key string) (map[string]any, error) {
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, errors.New("empty file")
	}
	document, ok := decodeStateDocument(content)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	value, present := document[key]
	if !present {
		return nil, nil //nolint:nilnil // a missing table contributes no entries, which is not an error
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
	for _, def := range defaults {
		if def.Table != nil && !slices.Contains(files, def.Table.File) {
			files = append(files, def.Table.File)
		}
	}
	return files
}

// mergeStateDefault applies a state default's fill-missing keys to the JSON
// state document content (empty when the file does not exist yet) and, when the
// launcher's table is known, sets its entries whole under the table's key,
// removing the entries recorded in base that it no longer sets. Every other key
// stays, exact numbers included; entries are never merged field by field. It
// returns the merged document, whether it changed, and whether content was a
// JSON object: the agent's state file is never overwritten with a guess.
func mergeStateDefault(content, base []byte, def StateDefault) ([]byte, bool, bool) {
	document, ok := decodeStateDocument(content)
	if !ok {
		return nil, false, false
	}
	changed := setKeys(document, def.Keys)
	if def.Table != nil && !def.Incomplete {
		baseEntries := stateBaseEntries(base, def.Table.Key)
		if setOwnedEntries(document, def.Table.Key, baseEntries, def.Owned) {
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
// content is an empty object, and anything but a JSON object is not one. Input
// trailing the first value makes a file no document either: a truncated or
// concatenated one must not read as the value it starts with.
func decodeStateDocument(content []byte) (map[string]any, bool) {
	document := map[string]any{}
	if len(bytes.TrimSpace(content)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(content))
		decoder.UseNumber()
		// A JSON null decodes into a nil document: not an object either.
		if err := decoder.Decode(&document); err != nil || document == nil {
			return nil, false
		}
		if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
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
	document, _ := decodeStateDocument(base)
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

// applyStateDefaults merges each state default into its file at the store's
// side, as one code path for Provision's VM home and Materialize's host target
// (reconcileMainConfig is the same over the same interface). A state file or
// its recorded base at or beneath a configured bind mount — lexically or
// through a symlink — is left untouched, as the mounted main config is, so the
// base is never written through a mount. It writes only a file the merge
// changed, replacing it by rename with mode 0600, and leaves a file that cannot
// be read or is not a JSON object alone with a warning, base untouched. An
// owned table's base is recorded only when its launcher files were read
// completely, so it tracks exactly the entries the launcher wrote.
func applyStateDefaults(
	store mainConfigStore, cf *ConfigFiles, resolved map[string]pathResolution, ui termio.Logger,
) error {
	mountTargets := provisionedMountTargets(cf.BindMounts)
	for _, def := range cf.StateDefaults {
		if resolvedUnderMounts(resolved, mountTargets, def.VMPath) ||
			resolvedUnderMounts(resolved, mountTargets, def.BasePath) {
			continue
		}
		live, readable := store.read(def.VMPath)
		if !readable {
			ui.Warnf("agent state %s cannot be read; leaving it alone", def.VMPath)
			continue
		}
		var base []byte
		baseReadable := true
		if def.BasePath != "" {
			base, baseReadable = store.read(def.BasePath)
		}
		merged, changed, object := mergeStateDefault(live, base, def)
		if !object {
			ui.Warnf("agent state %s is not a JSON object; leaving it alone", def.VMPath)
			continue
		}
		if changed {
			if err := store.replace(def.VMPath, merged, stateFileMode); err != nil {
				return err
			}
		}
		if err := recordOwnedBase(store, def, base, baseReadable); err != nil {
			return err
		}
	}
	return nil
}

// recordOwnedBase replaces an owned table's base with the launcher's own
// entries, or removes it through the main config's rule when the launcher owns
// none any more. A base already holding the entries stays, as does the base of
// a table the launcher could not read completely. A default without a launcher
// table has no entries and no base path, so the unchanged comparison keeps it
// from touching a base.
func recordOwnedBase(store mainConfigStore, def StateDefault, base []byte, baseReadable bool) error {
	if def.Incomplete {
		return nil
	}
	// An owned table with no entries is no base; the entries decoded from JSON
	// encode again, so the error is nil.
	var desired []byte
	if len(def.Owned) > 0 {
		desired, _ = encodeStateDocument(map[string]any{def.Table.Key: def.Owned})
	}
	if baseReadable && bytes.Equal(base, desired) {
		return nil
	}
	return recordMainConfigBase(store, def.BasePath, desired)
}
