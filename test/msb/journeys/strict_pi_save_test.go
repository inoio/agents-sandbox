package journeys

import (
	"strings"
	"testing"
)

// TestPiSaveSettingsDocumentDecodesAndHoldsTheJourneyEdits pins the guest
// settings the strict-pi-save journey rewrites to: the seed's own settings
// beside the reviewed theme it covers and the unreviewed key the save must
// leave out.
func TestPiSaveSettingsDocumentDecodesAndHoldsTheJourneyEdits(t *testing.T) {
	t.Parallel()
	settings, err := decodeJSONSettings(piSaveSettingsDocument())
	if err != nil {
		t.Fatal(err)
	}
	if settings["theme"] != piSaveTheme {
		t.Errorf("theme = %v, want %q", settings["theme"], piSaveTheme)
	}
	if settings["experimentalFlags"] == nil {
		t.Errorf("the document lacks the unreviewed key the save must leave out:\n%s", piSaveSettingsDocument())
	}
	if settings["packages"] != nil || settings["httpProxy"] != nil {
		t.Errorf("the rewrite holds a settings pi refuses on import:\n%s", piSaveSettingsDocument())
	}
}

// TestPiSaveGuestEditsTargetTheSeedSpellings pins the guest-edit command: the
// sed scripts name strings the seed's files spell, and the command holds no
// host credential the VM must never see.
func TestPiSaveGuestEditsTargetTheSeedSpellings(t *testing.T) {
	t.Parallel()
	command := piSaveGuestEdits()
	for _, want := range []string{piSaveProviderNameEdit, piSaveMCPEnabledEdit} {
		if !strings.Contains(command, want) {
			t.Errorf("command %q lacks %q", want, command)
		}
	}
	if !strings.Contains(command, piSaveGuestSettings) ||
		!strings.Contains(command, piSaveGuestModels) || !strings.Contains(command, piSaveGuestMCP) {
		t.Errorf("command %q lacks one managed file", command)
	}
	for _, secret := range []string{piSeedAccessValue, piSeedAccessKeyEnvVar} {
		if strings.Contains(command, secret) {
			t.Errorf("the guest edit command holds %q", piSeedAccessKeyEnvVar)
		}
	}
}

// TestPiSaveProviderNameEditTargetsOneName pins the sed script on the seed's
// provider spelling, so the journey's edit rewrites only that one.
func TestPiSaveProviderNameEditTargetsOneName(t *testing.T) {
	t.Parallel()
	if piSaveProviderNameEdit != `s/"name":"Acme"/"name":"`+piSaveProviderName+`"/` {
		t.Fatal(piSaveProviderNameEdit)
	}
	if count := strings.Count(piSaveSettingsDocument(), `"name":"Acme"`); count != 0 {
		t.Errorf("the settings document names the provider %d times, want none", count)
	}
}
