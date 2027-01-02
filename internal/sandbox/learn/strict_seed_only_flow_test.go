package learn

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// The pi settings fixtures of this flow. mergedPiSettings is the settings.json
// the launcher merges pi's config from before a session: a generic default of
// the shared scope, the settings the per-slug import copied, a project
// snippet's tweak, and a sibling snippet's. It matches no single outside copy,
// so the session is judged against the file itself, before and after.
const mergedPiSettings = `{
  "tuiMode": "fullscreen",
  "theme": "solarized",
  "defaultProvider": "openrouter",
  "defaultModel": "xai/grok-4",
  "hideThinkingBlock": false,
  "quietStartup": false,
  "images": {"blockImages": true},
  "outputPad": 1
}`

// piSettingsReindentedWithState is pi's save of that file in a session that
// changed no setting (pi 1.12.0): the whole file re-indented, and the keys pi
// records about its own use appended — its changelog and extension changelog
// versions, the radius intro marker, deviceId, and trackingId.
const piSettingsReindentedWithState = `{
  "tuiMode": "fullscreen",
  "theme": "solarized",
  "defaultProvider": "openrouter",
  "defaultModel": "xai/grok-4",
  "hideThinkingBlock": false,
  "quietStartup": false,
  "images": { "blockImages": true },
  "outputPad": 1,
  "lastChangelogVersion": "1.12.0",
  "radiusIntroShown": true,
  "extensionChangelogVersions": {"codemode": "1.12.0"},
  "deviceId": "0d9c1d33-9d68-4758-927c-5c047874b8a4",
  "trackingId": "a4890e4f-2f37-4f6a-9dd0-241b8a3f47bb"
}`

// piSettingsWithAChangedModel is that rewrite with the defaultModel a project
// snippet held changed, the session change the warning stays for.
const piSettingsWithAChangedModel = `{
  "tuiMode": "fullscreen",
  "theme": "solarized",
  "defaultProvider": "openrouter",
  "defaultModel": "xai/quasar-alpha",
  "hideThinkingBlock": false,
  "quietStartup": false,
  "images": { "blockImages": true },
  "outputPad": 1,
  "lastChangelogVersion": "1.12.0",
  "radiusIntroShown": true,
  "deviceId": "0d9c1d33-9d68-4758-927c-5c047874b8a4"
}`

// piSettingsAfterRun runs one pi session's after-run over a merged settings.json
// and the content pi leaves behind: the baseline capture, the read-back, and the
// derived findings, with their logger returned for the warning.
func piSettingsAfterRun(t *testing.T, before, after string) ([]analyser.Finding, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	const piSettingsPath = ".pi/agent/settings.json"
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, piSettingsPath)), 0o750))
	testutil.WriteFile(t, home, piSettingsPath, before)

	baseline, err := readback.TakeManifest(home, "pi")
	require.NoError(t, err)
	testutil.WriteFile(t, home, piSettingsPath, after)
	readBackState, err := readback.Read(home, "pi", baseline)
	require.NoError(t, err)

	analysis := Analysis{
		Slug: "proj", Agent: "pi", Paths: configpaths.Get(), Home: home,
		Baseline: baseline, ReadBack: readBackState, StrictTransfer: true,
	}
	ui := &termiotest.Mock{}
	findings, err := analysis.Findings(ui)
	require.NoError(t, err)
	return findings, ui
}

// TestPiStateOnlySettingsRewriteStaysSilent pins #1799: pi's rewrite of the
// merged settings file with its own state alone persists nothing in the
// after-run — neither the strict seed-only warning nor a proposed copy.
func TestPiStateOnlySettingsRewriteStaysSilent(t *testing.T) {
	findings, ui := piSettingsAfterRun(t, mergedPiSettings, piSettingsReindentedWithState)

	require.Empty(t, findings)
	if diff := cmp.Diff([]string(nil), ui.WarnCalls); diff != "" {
		t.Errorf("WarnCalls (-want +got):\n%s", diff)
	}
}

// TestPiChangedSettingStillWarns: when the session changed a setting beside
// pi's own state, the after-run names it through its own baseline refusal once
// and proposes nothing.
func TestPiChangedSettingStillWarns(t *testing.T) {
	findings, ui := piSettingsAfterRun(t, mergedPiSettings, piSettingsWithAChangedModel)

	require.Empty(t, findings)
	if diff := cmp.Diff([]string{
		"Did not update pi's managed config: the launch baseline was not recorded, so no " +
			"new managed version is installed. Resolve the problem shown in the launch or provisioning warning before " +
			"starting pi again with learn mode.",
	}, ui.WarnCalls); diff != "" {
		t.Errorf("WarnCalls (-want +got):\n%s", diff)
	}
}
