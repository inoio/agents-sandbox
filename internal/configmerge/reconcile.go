package configmerge

import (
	"bytes"
	"fmt"
)

// ReconcileAction is what to do with an agent's main config file in the VM.
type ReconcileAction int

const (
	// ReconcileKeep leaves the VM file as it is.
	ReconcileKeep ReconcileAction = iota
	// ReconcileWrite replaces the VM file with Reconciliation.Content.
	ReconcileWrite
	// ReconcileRemove deletes the VM file: no key is left in it.
	ReconcileRemove
)

// Reconciliation is the outcome of Reconcile.
type Reconciliation struct {
	Action  ReconcileAction
	Content []byte
}

// LauncherContent returns the launcher's content for an agent's main config,
// with a document that decodes to zero keys read as no content: a `{}`, `null`,
// or comment-only document owns nothing, so it must neither create a file nor be
// recorded as the base the next run reconciles against. Reconcile nils such a
// document before deciding, so a caller that records the result as the base must
// use this too — otherwise the raw keyless bytes would be recorded and the next
// run would read them as a base and delete a file the run before kept. A
// document that does not decode is returned as written, with the decode error.
func LauncherContent(configPath string, launcher []byte) ([]byte, error) {
	document, err := decodeOrEmpty(configPath, launcher)
	if err != nil {
		return launcher, err
	}
	if document.len() == 0 {
		return nil, nil
	}
	return launcher, nil
}

// Reconcile decides an agent's main config file from three documents: base, the
// launcher's content last written to it (nil when none was recorded); live, the
// file in the VM (empty when it does not exist, cannot be read, or is empty);
// and launcher, the launcher's content now (nil when it has none). The launcher
// owns only the keys it writes: every key of launcher is set to the launcher's
// value, a key of base the launcher no longer writes is removed, every other key
// of live — the agent's own settings — is kept, and tables are merged key by key.
// A result equal to live leaves the file untouched, so its formatting and
// comments survive. A base that does not decode counts as none. A launcher
// document with no keys owns nothing (see LauncherContent): it neither creates a
// file nor keeps an empty one. An empty live file gets the launcher document as
// written. A live file or launcher document that does not decode is an error; the
// caller falls back to writing the launcher document.
func Reconcile(configPath string, base, live, launcher []byte) (Reconciliation, error) {
	launcher, err := LauncherContent(configPath, launcher)
	if err != nil {
		return Reconciliation{}, fmt.Errorf("decode the launcher's config for %s: %w", configPath, err)
	}
	if isEmptyDocument(live) {
		if isEmptyDocument(launcher) {
			// gomutants:disable-next-line RETURN_ZERO reason="the keep outcome is the zero Reconciliation"
			return Reconciliation{Action: ReconcileKeep, Content: nil}, nil
		}
		// A fresh file gets the launcher document as written.
		return Reconciliation{Action: ReconcileWrite, Content: launcher}, nil
	}
	if isEmptyDocument(base) && isEmptyDocument(launcher) {
		// gomutants:disable-next-line RETURN_ZERO reason="the keep outcome is the zero Reconciliation"
		return Reconciliation{Action: ReconcileKeep, Content: nil}, nil
	}
	liveDocument, err := decodeOrEmpty(configPath, live)
	if err != nil {
		return Reconciliation{}, fmt.Errorf("decode the agent's config %s: %w", configPath, err)
	}
	// A base that does not decode reads as a nil document: no keys.
	baseDocument, _ := decodeOrEmpty(configPath, base)
	// LauncherContent already decoded the launcher document without error.
	launcherDocument, _ := decodeOrEmpty(configPath, launcher)
	result := applyLauncherKeys(baseDocument, liveDocument, launcherDocument)
	if result.len() == 0 {
		return Reconciliation{Action: ReconcileRemove, Content: nil}, nil
	}
	if objectsEqual(result, liveDocument) {
		// gomutants:disable-next-line RETURN_ZERO reason="the keep outcome is the zero Reconciliation"
		return Reconciliation{Action: ReconcileKeep, Content: nil}, nil
	}
	// A marshal failure is reported so the caller can fall back to writing the
	// launcher document.
	content, err := marshalConfig(configPath, result)
	return Reconciliation{Action: ReconcileWrite, Content: content}, err
}

// UnionKeys returns a document with every key of recorded and written, for use as
// the base of a Reconcile that removes what either of them wrote. The value of a
// key both hold is recorded's, unless only written's is no table: then the key is
// not the agent's at any depth. It fails when a document does not decode or the
// union cannot be encoded, because then the keys are unknown. The result is never nil.
func UnionKeys(configPath string, recorded, written []byte) ([]byte, error) {
	recordedDocument, err := decodeOrEmpty(configPath, recorded)
	if err != nil {
		return nil, fmt.Errorf("decode the recorded content of %s: %w", configPath, err)
	}
	writtenDocument, err := decodeOrEmpty(configPath, written)
	if err != nil {
		return nil, fmt.Errorf("decode what was written to %s: %w", configPath, err)
	}
	union, err := marshalConfig(configPath, unionKeys(recordedDocument, writtenDocument))
	if err != nil {
		return nil, fmt.Errorf("encode the keys written to %s: %w", configPath, err)
	}
	return append([]byte{}, union...), nil
}

func unionKeys(recorded, written *object) *object {
	union := newObject()
	for _, key := range recorded.orderedKeys() {
		union.set(key, recorded.values[key])
	}
	for _, key := range written.orderedKeys() {
		value := written.values[key]
		recordedValue, isRecorded := recorded.get(key)
		recordedTable, isRecordedTable := recordedValue.(*object)
		writtenTable, isWrittenTable := value.(*object)
		switch {
		case isRecordedTable && isWrittenTable:
			union.set(key, unionKeys(recordedTable, writtenTable))
		case !isRecorded || isRecordedTable:
			union.set(key, value)
		}
	}
	return union
}

func isEmptyDocument(data []byte) bool { return len(bytes.TrimSpace(data)) == 0 }

// decodeOrEmpty decodes data in configPath's format; an empty document, and a
// top-level null document (YAML "null", "~" or "---"; JSON "null"), has no keys.
func decodeOrEmpty(configPath string, data []byte) (*object, error) {
	if isEmptyDocument(data) {
		return newObject(), nil
	}
	return decodeSnippet(configPath, data)
}

// applyLauncherKeys returns live with every key of launcher set to the
// launcher's value and every key of base the launcher no longer writes removed;
// a table on both sides is merged key by key, so the agent's keys inside it
// survive. opencode reads a permission object's members as rules where the last
// match wins, so order is part of the launcher's value: the launcher's keys
// stand in the launcher's relative order, a new launcher key goes right after
// the launcher key before it (or before the first launcher key the file holds),
// and every other key keeps its place.
func applyLauncherKeys(base, live, launcher *object) *object {
	result := newObject()
	for _, key := range launcherOrder(live, launcher) {
		value, inLauncher := launcher.get(key)
		if !inLauncher {
			if kept, keep := agentValue(base, live, key); keep {
				result.set(key, kept)
			}
			continue
		}
		// A launcher table over no live table comes out as the launcher table.
		if launcherTable, ok := value.(*object); ok {
			value = applyLauncherKeys(base.childObject(key), live.childObject(key), launcherTable)
		}
		result.set(key, value)
	}
	return result
}

// agentValue returns what stays of live's key, which the launcher does not
// write: the agent's own value, nothing when the launcher wrote the key before
// (it is in base), or for a table the launcher wrote before, the agent's keys
// left in it, if any.
func agentValue(base, live *object, key string) (any, bool) {
	if _, launcherWroteIt := base.get(key); !launcherWroteIt {
		return live.values[key], true
	}
	baseTable := base.childObject(key)
	if baseTable == nil {
		return nil, false
	}
	nested := applyLauncherKeys(baseTable, live.childObject(key), nil)
	return nested, nested.len() > 0
}

// launcherOrder returns the keys of live and launcher in the order
// applyLauncherKeys writes them: live's order, with the launcher keys live holds
// put into the launcher's relative order within the slots they occupy, and each
// launcher key live lacks right after the launcher key before it (a leading run
// before the first launcher key live holds, or at the end when live holds none).
func launcherOrder(live, launcher *object) []string {
	var leading []string
	following := map[string][]string{}
	var held []string
	for _, key := range launcher.orderedKeys() {
		switch _, inLive := live.get(key); {
		case inLive:
			held = append(held, key)
		case len(held) == 0:
			leading = append(leading, key)
		default:
			anchor := held[len(held)-1]
			following[anchor] = append(following[anchor], key)
		}
	}
	isHeld := make(map[string]bool, len(held))
	for _, key := range held {
		isHeld[key] = true
	}
	var order []string
	next := 0
	for _, key := range live.orderedKeys() {
		if !isHeld[key] {
			order = append(order, key)
			continue
		}
		if next == 0 {
			order = append(order, leading...)
		}
		key = held[next]
		next++
		order = append(order, key)
		order = append(order, following[key]...)
	}
	if len(held) == 0 {
		order = append(order, leading...)
	}
	return order
}
