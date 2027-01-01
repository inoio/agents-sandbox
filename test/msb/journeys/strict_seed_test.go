package journeys

import "testing"

func TestImportSummaryProblemNamesWhatIsMissingOrShown(t *testing.T) {
	t.Parallel()
	if err := importSummaryProblem("Leave out: formatter", []string{"formatter"}); err != nil {
		t.Errorf("a complete summary: %v", err)
	}
	for _, prompt := range []string{"Leave out:", "formatter " + strictSeedTokenValue, "formatter " + claudeSeedKeyValue} {
		if importSummaryProblem(prompt, []string{"formatter"}) == nil {
			t.Errorf("prompt %q: want a problem", prompt)
		}
	}
}
