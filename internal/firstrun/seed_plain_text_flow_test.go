package firstrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestSeedAsksPerCollidingValueListsEveryOccurrenceAndCopiesApprovedPlainText(t *testing.T) {
	const document = `{"provider":{"lm-studio":{"name":"plainvalue42",` +
		`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}},"plainvalue42":"x"}`
	var approvals []transfer.PlainTextOccurrence

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{{"opencode.jsonc", document}},
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			review := offer.Review(nil, nil)
			require.Len(t, review.PlainTextCollisions, 1)
			collision := review.PlainTextCollisions[0]
			require.Equal(t, "plainvalue42", collision.Value)
			require.Len(t, collision.Occurrences, 2)
			if diff := cmp.Diff(
				[]string{"provider.lm-studio.name", "plainvalue42"},
				[]string{
					strings.Join(collision.Occurrences[0].QuestionLocation, "."),
					strings.Join(collision.Occurrences[1].QuestionLocation, "."),
				},
			); diff != "" {
				t.Errorf("question locations (-want +got):\n%s", diff)
			}
			for _, occurrence := range collision.Occurrences {
				approvals = append(approvals, occurrence.Occurrence)
			}
			require.Empty(t, offer.Review(nil, approvals).PlainTextCollisions,
				"the offer's review applies the approved plain-text occurrences")
			return SummaryAnswer{
				LeftOut: leavingOut(offer, nil, approvals), ImportNothing: false, Refusal: "",
				PlainTextApprovals: approvals, DeclinedPlainText: false,
			}
		}})

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"apiKey": "${LM_STUDIO_API_KEY}"`)
	require.Contains(t, managed, `"name": "plainvalue42"`)
	require.Contains(t, managed, `"plainvalue42": "x"`)
}

func TestSeedLeavesOutOnNoWithDependantsAndTheConfigHint(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": "model = \"m\"\n" +
		"model_provider = \"corp\"\n[model_providers.corp]\nname = \"plainvalue42\"\n" +
		"base_url = \"https://llm.corp.example/v1\"\nexperimental_bearer_token = \"plainvalue42\"\n"})
	var declinedSettings []string

	result, err := host.seed(t, true, SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
		review := offer.Review(nil, nil)
		require.Len(t, review.PlainTextCollisions, 1)
		leftOut := leavingOut(offer, slices.Clone(review.PlainTextCollisions[0].Settings), nil)
		for _, index := range leftOut {
			declinedSettings = append(declinedSettings, review.Settings[index].Name)
		}
		return SummaryAnswer{
			LeftOut: leftOut, ImportNothing: false, Refusal: "",
			PlainTextApprovals: nil, DeclinedPlainText: true,
		}
	}})

	require.NoError(t, err)
	require.Zero(t, result.Secrets)
	require.Contains(t, declinedSettings, "model_providers.corp")
	require.Contains(t, declinedSettings, "model_provider")
	require.NotEmpty(t, result.PlainTextLeftOutHint)
	require.Contains(t, result.PlainTextLeftOutHint, filepath.Join(host.slugDir, "codex"))
	require.Contains(t, result.PlainTextLeftOutHint, "env.secret.yaml")
	require.Contains(t, result.PlainTextLeftOutHint, "${NAME}")
	require.NotContains(t, result.PlainTextLeftOutHint, "plainvalue42")
	managed := host.read(t, "config.toml")
	require.NotContains(t, managed, "plainvalue42")
	require.NotContains(t, managed, "model_providers.corp")
}

func TestSeedImportsNothingAfterACollisionOfferWhenAborted(t *testing.T) {
	const document = `{"provider":{"lm-studio":{"name":"plainvalue42",` +
		`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{{"opencode.jsonc", document}},
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			require.NotEmpty(t, offer.Review(nil, nil).PlainTextCollisions)
			return SummaryAnswer{LeftOut: nil, ImportNothing: true, Refusal: ""}
		}})

	require.NoError(t, err)
	require.True(t, result.ImportDeclined)
	require.Zero(t, result.Secrets)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedRefusesAShortCollidingValueWithoutATerminalAndHidesIt(t *testing.T) {
	const document = `{"provider":{"corp":{"options":{"baseURL":"https://llm.corp.example/v1","apiKey":"zq7"}}},` +
		`"zq7":"x"}`

	_, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.jsonc", document}}, SeedOptions{})

	require.Error(t, err)
	require.ErrorContains(t, err, "the member name at `<key 1>` has the same value as the credential at "+
		"`provider.corp.options.apiKey` in `")
	require.NotContains(t, err.Error(), "zq7")
}

func TestSeedResidueRefusalRendersItsLocationWithThePolicy(t *testing.T) {
	const document = `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"X.Trace":"plainvalue42"}}}},"provider":{"corp":{"options":{"apiKey":"plainvalue42"}}}}`

	_, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.jsonc", document}}, SeedOptions{
		Patterns:       omitTestPatterns(t, "mcp.**"),
		ChooseSettings: takeEverySetting,
	})

	require.Error(t, err)
	require.ErrorContains(t, err, "the value at `mcp.servers.jira.headers.X.Trace` has the same value as "+
		"the credential at `provider.corp.options.apiKey`")
	require.NotContains(t, err.Error(), "<key")
}

func TestSeedAsksNothingForAProviderNameCollisionAndNotesIt(t *testing.T) {
	var collisions []transfer.ImportPlainTextCollision

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{{
		"opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"lm-studio",` +
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}}}`,
	}},
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			collisions = offer.Review(nil, nil).PlainTextCollisions
			return takeEverySetting(offer)
		}})

	require.NoError(t, err)
	require.Empty(t, collisions)
	require.Empty(t, result.PlainTextLeftOutHint)
	require.Equal(t, []string{"lm-studio"}, result.PlainTextProviders)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"apiKey": "${LM_STUDIO_API_KEY}"`)
	require.Contains(t, managed, `"name": "lm-studio"`)
}

func TestSeedRefusesApprovedPlainTextWhenTheConfigChangedUnderTheLock(t *testing.T) {
	const document = `{"provider":{"lm-studio":{"name":"plainvalue42",` +
		`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`

	slugDir, _, err := opencode2SeedInOrder(t, [][2]string{{"opencode.jsonc", document}},
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			review := offer.Review(nil, nil)
			require.Len(t, review.PlainTextCollisions, 1)
			approvals := make([]transfer.PlainTextOccurrence, 0, len(review.PlainTextCollisions[0].Occurrences))
			for _, occurrence := range review.PlainTextCollisions[0].Occurrences {
				approvals = append(approvals, occurrence.Occurrence)
			}
			require.NoError(t, os.WriteFile(offer.HostPaths[0],
				[]byte(strings.Replace(document, "plainvalue42", "changedvalue99", 1)), 0o600))
			return SummaryAnswer{
				LeftOut: nil, ImportNothing: false, Refusal: "",
				PlainTextApprovals: approvals, DeclinedPlainText: false,
			}
		}})

	require.ErrorContains(t, err, "changed after the import read it")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedCopiesAnInstructionFileHoldingAShortLeftOutCredential(t *testing.T) {
	settings := `{"mcpServers":{"jira":{"url":"u","headers":{"X-Tenant":"zq7"}}},"model":"opus"}`
	slugDir, result, err := claudeCodeStrictSeedIn(t, settings, map[string]string{
		".claude/CLAUDE.md": "zq7\n",
	}, SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
		leftOut := leavingOut(offer, nil, nil)
		for index, setting := range offer.Review(nil, nil).Settings {
			if setting.Name == "mcpServers.jira" {
				leftOut = append(leftOut, index)
			}
		}
		return SummaryAnswer{LeftOut: leftOut, ImportNothing: false, Refusal: ""}
	}})

	require.NoError(t, err)
	require.Equal(t, 1, result.InstructionFiles)
	content, err := os.ReadFile(filepath.Join(slugDir, "claude", "CLAUDE.md"))
	require.NoError(t, err)
	require.Equal(t, "zq7\n", string(content))
}
