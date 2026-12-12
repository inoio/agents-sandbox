package learn

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// TestSnapshotErrorNamesNeitherHostPath pins that the snapshot failure the
// terminal prints keeps the action and the cause but drops the host paths an os
// path, link or syscall error carries, so the private state path cannot leak.
func TestSnapshotErrorNamesNeitherHostPath(t *testing.T) {
	const action = "write the agent config snapshot"
	const oldHostPath = "/home/agent/.local/state/learn/proj/prior.config.json"
	const newHostPath = "/home/agent/.local/state/learn/proj/1700000000-1.config.json"
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"path error", &os.PathError{Op: "open", Path: newHostPath, Err: os.ErrPermission}},
		{"link error", &os.LinkError{Op: "rename", Old: oldHostPath, New: newHostPath, Err: os.ErrPermission}},
		{
			"syscall error",
			&os.PathError{
				Op:   "rename",
				Path: newHostPath,
				Err:  &os.SyscallError{Syscall: "renameat", Err: os.ErrPermission},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := snapshotError(action, errors.Join(errors.New("rename temp file"), tc.err))
			message := err.Error()
			if strings.Contains(message, oldHostPath) || strings.Contains(message, newHostPath) {
				t.Errorf("error = %q, want no host path", message)
			}
			if !strings.Contains(message, action) || !strings.Contains(message, os.ErrPermission.Error()) {
				t.Errorf("error = %q, want the action and the cause", message)
			}
			if !errors.Is(err, os.ErrPermission) {
				t.Errorf("error = %v, want the cause still reachable", err)
			}
		})
	}
}

// TestSnapshotErrorKeepsAPathlessCause pins that a failure with no host path in
// it is kept whole, so a decode or a missing-state failure stays diagnosable.
func TestSnapshotErrorKeepsAPathlessCause(t *testing.T) {
	cause := errors.New("the learn snapshot state directory is not absolute")
	err := snapshotError("create the learn snapshot directory", cause)
	if !errors.Is(err, cause) {
		t.Errorf("error = %v, want the cause kept", err)
	}
}

// TestLoadAgentConfigSnapshotGatesOnTheRecordedState pins that replay trusts the
// recorded state rather than the presence of a path: present needs a readable
// file, empty needs none, and a legacy zero value or an unrecordable capture
// refuses instead of reading as a first write.
func TestLoadAgentConfigSnapshotGatesOnTheRecordedState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path, err := saveAgentConfigSnapshot("proj", time.Now().Unix(), AgentConfigSnapshot{
		Path:    "/home/dev/.config/opencode2/opencode.json",
		Content: []byte(`{"model":"demo/model"}`),
		State:   state.LearnBaselinePresent,
	})
	if err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	t.Cleanup(func() { _ = deleteAgentConfigSnapshot(path) })

	present := LoadAgentConfigSnapshot(state.LearnSession{
		AgentConfigPath:  path,
		AgentConfigState: state.LearnBaselinePresent,
	})
	if present.State != state.LearnBaselinePresent ||
		present.Path != "/home/dev/.config/opencode2/opencode.json" ||
		string(present.Content) != `{"model":"demo/model"}` {
		t.Errorf("present snapshot = %+v, want the recorded content", present)
	}

	if got := LoadAgentConfigSnapshot(
		state.LearnSession{AgentConfigState: state.LearnBaselineEmpty},
	); got.State != state.LearnBaselineEmpty {
		t.Errorf("empty baseline state = %q, want empty", got.State)
	}
	if got := LoadAgentConfigSnapshot(state.LearnSession{}); got.State != state.LearnBaselineMissing {
		t.Errorf("legacy record state = %q, want missing", got.State)
	}
	if got := LoadAgentConfigSnapshot(
		state.LearnSession{AgentConfigState: state.LearnBaselineUnrecordable},
	); got.State != state.LearnBaselineUnrecordable {
		t.Errorf("unrecordable baseline state = %q, want unrecordable", got.State)
	}
	if got := LoadAgentConfigSnapshot(state.LearnSession{
		AgentConfigPath:  path + ".gone",
		AgentConfigState: state.LearnBaselinePresent,
	}); got.State != state.LearnBaselineMissing {
		t.Errorf("missing snapshot file state = %q, want missing", got.State)
	}
}
