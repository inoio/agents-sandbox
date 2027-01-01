package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestPlainTextLeftOutHintNamesConfigDirSecretFileAndPlaceholder(t *testing.T) {
	t.Parallel()
	hint := PlainTextLeftOutHint("/home/u/.config/agents-sandbox/slugs/widget/codex")

	require.Contains(t, hint, "/home/u/.config/agents-sandbox/slugs/widget/codex")
	require.Contains(t, hint, "env.secret.yaml")
	require.Contains(t, hint, "${NAME}")
	require.Contains(t, hint, "instead of writing the key into the config")
}

func TestPlainTextCollisionRefusalWithoutOccurrencesIsEmpty(t *testing.T) {
	t.Parallel()

	require.Empty(t, plainTextCollisionRefusal("opencode2", transfer.ImportPlainTextCollision{}))
}

func TestApproveEveryPlainTextCollisionApprovesEveryOccurrence(t *testing.T) {
	t.Parallel()
	first := transfer.PlainTextOccurrence{File: "f", Path: []string{"theme"}, Member: false, Value: "abc"}
	second := transfer.PlainTextOccurrence{File: "f", Path: []string{"note"}, Member: true, Value: "abc"}
	review := transfer.ImportReview{
		Settings: nil, LeftOutPaths: nil, Refusals: nil,
		PlainTextProviders: nil,
		PlainTextCollisions: []transfer.ImportPlainTextCollision{{
			Value: "abc",
			Occurrences: []transfer.ImportPlainTextOccurrence{
				{Occurrence: first}, {Occurrence: second},
			},
			Settings: nil,
		}},
	}
	offer := SummaryOffer{
		Agent: "opencode2", HostPaths: nil, Hidden: nil, Programs: nil,
		Review: func([]int, []transfer.PlainTextOccurrence) transfer.ImportReview { return review },
	}

	answer := approveEveryPlainTextCollision(offer)

	require.Equal(t, []transfer.PlainTextOccurrence{first, second}, answer.PlainTextApprovals)
}
