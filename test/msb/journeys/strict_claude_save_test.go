package journeys

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeSavedSettingsProblemRequiresTheModelAndItsEffort(t *testing.T) {
	t.Parallel()
	saved := `{"model":"claude-opus-5-5","modelSettings":{"claude-opus-5-5":{"effortLevel":"high"}}}`
	require.NoError(t, claudeSavedSettingsProblem(map[string]string{"a/claude/settings.json": saved}))

	for name, test := range map[string]struct{ content, want string }{
		"another model":  {`{"model":"sonnet"}`, `model "sonnet"`},
		"no effort":      {`{"model":"claude-opus-5-5"}`, `effort "" for claude-opus-5-5`},
		"not a settings": {``, "parse the managed settings"},
	} {
		err := claudeSavedSettingsProblem(map[string]string{"a/claude/settings.json": test.content})

		require.ErrorContains(t, err, test.want, name)
	}
	var syntax *json.SyntaxError
	require.ErrorAs(t, claudeSavedSettingsProblem(map[string]string{}), &syntax)
	require.Error(t, claudeSavedSettingsProblem(map[string]string{"a/claude/other.json": saved}))
}
