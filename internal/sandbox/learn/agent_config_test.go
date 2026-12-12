package learn

import (
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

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
