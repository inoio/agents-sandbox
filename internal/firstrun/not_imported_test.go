package firstrun

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestNotImportedHooksListPerEventAndReasonWithoutACommand(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		hooks []transfer.Hook
		want  []NotImported
	}{
		"one hook per event": {
			hooks: []transfer.Hook{
				{Event: "Stop", Shown: "say done", Reason: "say drives the host desktop"},
				{Event: "Notification", Shown: "osascript -e 1", Reason: "osascript drives the host desktop"},
			},
			want: []NotImported{
				{Item: "Stop hook", Reason: "say drives the host desktop", File: "/m/settings.json"},
				{Item: "Notification hook", Reason: "osascript drives the host desktop", File: "/m/settings.json"},
			},
		},
		"several of one event and reason count theirs and agree": {
			hooks: []transfer.Hook{
				{Event: "Stop", Shown: "echo finished", Reason: notSelectedReason},
				{Event: "Notification", Shown: "osascript -e 2", Reason: "osascript drives the host desktop"},
				{Event: "Stop", Shown: "echo again", Reason: notSelectedReason},
			},
			want: []NotImported{
				{Item: "Stop hooks (2)", Reason: notSelectedReasonPlural, File: "/m/settings.json"},
				{Item: "Notification hook", Reason: "osascript drives the host desktop", File: "/m/settings.json"},
			},
		},
		"several keep the shared reason as it is": {
			hooks: []transfer.Hook{
				{Event: "Stop", Reason: needsNodeReason},
				{Event: "Stop", Reason: needsNodeReason},
				{Event: "Stop", Reason: needsNodeReason},
			},
			want: []NotImported{
				{Item: "Stop hooks (3)", Reason: needsNodeReason, File: "/m/settings.json"},
			},
		},
		"same event with different reasons stays apart": {
			hooks: []transfer.Hook{
				{Event: "Stop", Reason: notSelectedReason},
				{Event: "Stop", Reason: notInstalledReason},
			},
			want: []NotImported{
				{Item: "Stop hook", Reason: notSelectedReason, File: "/m/settings.json"},
				{Item: "Stop hook", Reason: notInstalledReason, File: "/m/settings.json"},
			},
		},
		"no command or matcher reaches the line": {
			hooks: []transfer.Hook{{
				Event: "Stop", Shown: "curl https://hooks.slack.com/services/T00/B00/x", Matcher: "secret-match",
				Reason: "needs a server the sandbox may not reach",
			}},
			want: []NotImported{
				{Item: "Stop hook", Reason: "needs a server the sandbox may not reach", File: "/m/settings.json"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(test.want, notImportedHooks(test.hooks, "/m/settings.json")); diff != "" {
				t.Errorf("hook parts (-want +got):\n%s", diff)
			}
		})
	}
}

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
