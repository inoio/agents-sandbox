package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestOfferPluginsRecordsEveryListItAsksAbout(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostPath := filepath.Join(t.TempDir(), "opencode.jsonc")
	require.NoError(t, os.WriteFile(hostPath, []byte(`{"plugin":["a"],"plugins":["b"]}`), 0o600))
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	run := seedRun{
		agentName: "opencode2", paths: configpaths.Get(), slug: "widget-abc",
		targetDir: filepath.Join(t.TempDir(), "opencode2"),
	}
	var collected declarations

	run.offerPlugins(&collected, policy, []seedCandidate{{hostPath: hostPath, path: "opencode.jsonc"}},
		envsecret.TransferDeclarations{}, SeedOptions{SelectPlugin: leaveOutPlugin})

	require.Equal(t, map[string][]string{hostPath: {keyPlugin, keyPlugins}}, collected.askedPlugins)
}
