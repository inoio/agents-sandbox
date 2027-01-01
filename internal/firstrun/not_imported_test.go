package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestPluginKindReason(t *testing.T) {
	t.Parallel()
	const packageReason = "only a package name or an exact version such as `name@1.2.3` is imported, " +
		"and none that is very long or looks like a secret"
	for name, test := range map[string]struct {
		kind transfer.PluginKind
		want string
	}{
		"local path":   {transfer.PluginLocalPath, "it is a local path, and only the config is imported, not the plugin's file"},
		"with options": {transfer.PluginWithOptions, "it carries options, which are not imported"},
		"importable":   {transfer.PluginImportable, packageReason},
		"other source": {transfer.PluginOtherSource, packageReason},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, PluginKindReason(test.kind))
		})
	}
}
