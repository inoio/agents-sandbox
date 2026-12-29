package journeys

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexSavedPlainSettingsProblemRequiresTheManagedModelVerbosityAtRoot(t *testing.T) {
	require.NoError(t, codexSavedPlainSettingsProblem(map[string]string{
		"codex/config.toml": `model_verbosity = "high"`,
	}))

	for name, files := range map[string]map[string]string{
		"missing setting":       {"codex/config.toml": `model = "stub"`},
		"wrong file":            {"codex/other.toml": `model_verbosity = "high"`},
		"invalid TOML":          {"codex/config.toml": `model_verbosity =`},
		"inside the last table": {"codex/config.toml": "[features]\ndefault_mode_request_user_input = true\nmodel_verbosity = \"high\""},
	} {
		require.Error(t, codexSavedPlainSettingsProblem(files), name)
	}
}
