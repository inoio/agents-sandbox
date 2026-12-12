package analyser

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestWriteBackWritesOnlyThePerSlugDelta pins O2 at the analyser flow: a key a
// higher layer owns is absent from the written content, and the finding text
// names the higher layer rather than the value.
func TestWriteBackWritesOnlyThePerSlugDelta(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"default_agent":"plan","snapshot":true}`)
	dirs := managedLayerDirs(t,
		map[string]string{},
		map[string]string{},
		map[string]string{"opencode.jsonc": `{"default_agent":"build"}`},
	)

	findings := ManagedConfigFindings(strictFacts(
		t, home, `{"default_agent":"build"}`, state.LearnBaselinePresent,
		dirs, nil, nil, nil, nil,
	))

	require.Len(t, findings, 1)
	managed := findings[0].Writes[0].ManagedConfig
	require.NotNil(t, managed)
	require.Contains(t, string(managed.Content), "snapshot")
	require.NotContains(t, string(managed.Content), "default_agent")
	require.Contains(t, findings[0].Writes[0].Text, "higher layer")
}

// TestWriteBackReportsAUserApprovedPath pins the provenance marker: a path the
// user's pattern admitted is held at its managed value, a successful write-back
// prints the user-approved diagnostic, and no value reaches it.
func TestWriteBackReportsAUserApprovedPath(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, `{"custom":{"setting":"keep"}}`)
	baseline := `{"custom":{"setting":"keep"}}`
	logger := &termiotest.Mock{}

	findings := ManagedConfigFindings(strictFacts(
		t, home, baseline, state.LearnBaselinePresent,
		managedLayerDirs(t, map[string]string{}, map[string]string{}),
		nil, nil, []keypattern.Pattern{mustPattern(t, "custom.**")}, logger,
	))

	require.Len(t, findings, 1)
	approved := strings.Join(logger.InfoCalls, "\n")
	require.Contains(t, approved, "user-approved path")
	require.NotContains(t, approved, "keep")
}
