package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestUnsureOfHooksNamesOnlyAScriptTheScreenIsUnsureOf(t *testing.T) {
	host := scriptsHome(t, map[string]string{"check.sh": unsureHookScript})
	scripts := newHookScripts(host, t.TempDir(), nil)
	hooks := []transfer.Hook{
		{Event: "Stop", Command: "bash ~/.claude/hooks/check.sh", Script: "check.sh"},
		{Event: "Stop", Command: "echo done"},
		{Event: "Stop", Command: "bash ~/.claude/hooks/missing.sh", Script: "missing.sh"},
	}

	unsure := unsureOfHooks(scripts, hooks)

	require.Len(t, unsure, 1, "only the hook whose script the screen is unsure of names a find")
	require.Equal(t, UnsureSecret{
		Line:     2,
		Text:     `echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md`,
		Variable: "CORP_TOKEN",
	}, unsure[hooks[0]])
}
