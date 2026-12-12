package learn

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// AgentConfigSnapshot is the launcher content the run provisioned as the
// agent's main config (merged snippets, or the host drop-in fallback), captured
// before the agent could edit the VM home. Content holds no raw credential:
// classified literals are placeholders before it is persisted, and a literal
// the transform cannot replace makes the snapshot unrecordable.
type AgentConfigSnapshot struct {
	// Path is the VM path of the agent's main config, which selects the decode
	// format and names the compared file.
	Path    string
	Content []byte
	// State records whether the content is present, verified empty, missing (no
	// record, including one written before the field existed), or unrecordable
	// (the capture refused to persist a credential it could not replace, so
	// nothing was stored).
	State state.LearnBaselineState
}

// learnSnapshotDirName is the directory under the user state dir that holds the
// learn snapshots. It mirrors the artefact tree so both are pruned together.
const learnSnapshotDirName = "learn"

// snapshotFileMode keeps a recorded snapshot private: it can carry launcher
// configuration the agent's own settings are compared against.
const snapshotFileMode = 0o600

// snapshotDirMode is the mode of the directory tree the snapshots live in.
const snapshotDirMode = 0o700

// agentConfigSnapshotFile is the on-disk envelope of a recorded snapshot: the
// VM config path the content belongs to, and the sanitized content itself.
type agentConfigSnapshotFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// saveAgentConfigSnapshot writes the sanitized snapshot beside the learn
// artefact and returns its owner-only path.
func saveAgentConfigSnapshot(checkoutSlug string, startedUnix int64, snapshot AgentConfigSnapshot) (string, error) {
	stateDir := configpaths.Get().UserStateDir()
	if !filepath.IsAbs(stateDir) {
		return "", fmt.Errorf("learn snapshot state dir %q is not absolute", stateDir)
	}
	dir := filepath.Join(stateDir, learnSnapshotDirName, checkoutSlug)
	if err := os.MkdirAll(dir, snapshotDirMode); err != nil {
		return "", fmt.Errorf("create learn snapshot directory: %w", err)
	}
	data, err := json.Marshal(agentConfigSnapshotFile{
		Path:    snapshot.Path,
		Content: string(snapshot.Content),
	})
	if err != nil {
		return "", fmt.Errorf("encode the agent config snapshot: %w", err)
	}
	reservation, err := os.CreateTemp(dir, strconv.FormatInt(startedUnix, 10)+"-*.config.json")
	if err != nil {
		return "", fmt.Errorf("reserve learn snapshot path: %w", err)
	}
	path := reservation.Name()
	if err := reservation.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close learn snapshot reservation: %w", err)
	}
	if err := atomicwrite.WriteFileMode(path, data, snapshotFileMode); err != nil {
		if !errors.Is(err, atomicwrite.ErrInstalled) {
			_ = os.Remove(path)
		}
		return "", fmt.Errorf("write the agent config snapshot: %w", err)
	}
	return path, nil
}

// loadAgentConfigSnapshot reads a recorded snapshot back.
func loadAgentConfigSnapshot(path string) (AgentConfigSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return AgentConfigSnapshot{}, fmt.Errorf("read the agent config snapshot: %w", err)
	}
	var stored agentConfigSnapshotFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return AgentConfigSnapshot{}, fmt.Errorf("decode the agent config snapshot: %w", err)
	}
	return AgentConfigSnapshot{
		Path:    stored.Path,
		Content: []byte(stored.Content),
		State:   state.LearnBaselinePresent,
	}, nil
}

// deleteAgentConfigSnapshot removes a recorded snapshot. A missing path is not
// an error: the after-run consumes its own record, and a replay may find the
// file already gone.
func deleteAgentConfigSnapshot(path string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the agent config snapshot: %w", err)
	}
	return nil
}

// LoadAgentConfigSnapshot resolves the recorded baseline a replay compares
// against. The recorded state decides, not the presence of a path: a verified
// empty baseline needs no file, a present one requires a readable snapshot (a
// missing or unreadable file reads as missing, so the comparison refuses as
// baseline-missing), and the zero value reads as missing for a record written
// before the field existed. An unrecordable baseline stays unrecordable.
func LoadAgentConfigSnapshot(record state.LearnSession) AgentConfigSnapshot {
	switch record.AgentConfigState {
	case state.LearnBaselineEmpty:
		return AgentConfigSnapshot{Path: "", Content: nil, State: state.LearnBaselineEmpty}
	case state.LearnBaselinePresent:
		if record.AgentConfigPath == "" {
			return AgentConfigSnapshot{Path: "", Content: nil, State: state.LearnBaselineMissing}
		}
		snapshot, err := loadAgentConfigSnapshot(record.AgentConfigPath)
		if err != nil {
			return AgentConfigSnapshot{Path: "", Content: nil, State: state.LearnBaselineMissing}
		}
		return snapshot
	case state.LearnBaselineUnrecordable:
		return AgentConfigSnapshot{Path: "", Content: nil, State: state.LearnBaselineUnrecordable}
	case state.LearnBaselineMissing:
		return AgentConfigSnapshot{Path: "", Content: nil, State: state.LearnBaselineMissing}
	default:
		return AgentConfigSnapshot{Path: "", Content: nil, State: state.LearnBaselineMissing}
	}
}
