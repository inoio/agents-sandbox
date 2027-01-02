package journeys

import (
	"errors"
	"os/exec"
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

// TestPiSaveGuestEditScriptsRewriteThePrettyPrintedFiles pins the sed scripts
// on the spelling the launcher writes into the VM: an edit that matches nothing
// leaves the journey's provider and MCP assertions vacuous.
func TestPiSaveGuestEditScriptsRewriteThePrettyPrintedFiles(t *testing.T) {
	t.Parallel()
	cases := []struct{ script, input, want string }{
		{piSaveProviderNameEdit, `      "name": "Acme",`, `      "name": "` + piSaveProviderName + `",`},
		{piSaveMCPEnabledEdit, `      "enabled": false,`, `      "enabled": true,`},
	}
	for _, testCase := range cases {
		command := exec.Command("sed", testCase.script)
		command.Stdin = strings.NewReader(testCase.input + "\n")
		output, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSuffix(string(output), "\n"); got != testCase.want {
			t.Errorf("sed %q on %q = %q, want %q", testCase.script, testCase.input, got, testCase.want)
		}
	}
}

// TestSeedStubKeepingManagedModelsProvisionsNoModelsFile pins that the save
// journey's VM holds the seed's imported models file: a stub home file at that
// path replaces it, and its literal key refuses the whole write-back unit.
func TestSeedStubKeepingManagedModelsProvisionsNoModelsFile(t *testing.T) {
	t.Parallel()
	c := &Context{Harness: piHarness()}
	var provisioned map[string]string
	inner := Step{Name: "seed", Run: func(c *Context) error {
		if c.Harness.Stub.HomeFiles != nil {
			provisioned = c.Harness.Stub.HomeFiles("http://stub.invalid")
		}
		return nil
	}}
	if err := keepingManagedModels(inner).Run(c); err != nil {
		t.Fatal(err)
	}
	if _, found := provisioned[piModelsPath]; found {
		t.Errorf("the stub still provisions %s", piModelsPath)
	}
}

// TestPiSaveSettingsProblemNamesTheSettingsItMustNotHold pins the absence
// checks the managed-settings assertion makes: every key the save must not
// have written is named by the problem the step reports, and a save holding
// only pi's own settings reads clean.
func TestPiSaveSettingsProblemNamesTheSettingsItMustNotHold(t *testing.T) {
	t.Parallel()
	managed := func(key string) string {
		return `{"theme":"` + piSaveTheme + `","` + key + `":null}`
	}
	for _, absent := range []string{
		"experimentalFlags", "deviceId", "trackingId", "packages", "httpProxy",
	} {
		err := piSaveSettingsProblem(managed(absent))
		if err == nil || !strings.Contains(err.Error(), absent) {
			t.Errorf("piSaveSettingsProblem(%q) = %v, want the name of %q", managed(absent), err, absent)
		}
	}
	if err := piSaveSettingsProblem(`{"theme":"` + piSaveTheme + `"}`); err != nil {
		t.Errorf("piSaveSettingsProblem reported %v on pi's own settings only", err)
	}
}

func TestPiSaveSettingsProblemReportsAnUnreadableOrUnthemedFile(t *testing.T) {
	t.Parallel()
	for name, managed := range map[string]string{
		"unreadable":    `{`,
		"another theme": `{"theme":"other"}`,
	} {
		if piSaveSettingsProblem(managed) == nil {
			t.Errorf("%s: no problem reported for %q", name, managed)
		}
	}
}

func TestKeepingManagedModelsReturnsTheStepsError(t *testing.T) {
	t.Parallel()
	failure := errors.New("step failed")
	step := keepingManagedModels(Step{Run: func(*Context) error { return failure }})

	err := step.Run(&Context{})

	if !errors.Is(err, failure) {
		t.Errorf("err = %v, want %v", err, failure)
	}
}

func TestPiSaveSettingsProblemReportsTheDecodeFailureItself(t *testing.T) {
	t.Parallel()

	err := piSaveSettingsProblem(`{`)

	if err == nil || strings.Contains(err.Error(), "theme") {
		t.Errorf("err = %v, want the decode failure", err)
	}
}
