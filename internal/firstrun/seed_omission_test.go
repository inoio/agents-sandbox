package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestRemovedRefusalsAreTheOnesTheOmissionCleared(t *testing.T) {
	headerAt10 := transfer.TransferRefusal{Reason: transfer.ReasonMCPHeaderUnsupported, Location: nil, Offset: 10}
	credentialAt10 := transfer.TransferRefusal{Reason: transfer.ReasonExcludedPath, Location: nil, Offset: 10}
	headerAt20 := transfer.TransferRefusal{Reason: transfer.ReasonMCPHeaderUnsupported, Location: nil, Offset: 20}
	reference := transfer.TransferRefusal{Reason: transfer.ReasonOmittedEntryReferenced, Location: nil, Offset: -1}
	before := []transfer.TransferRefusal{headerAt10, credentialAt10, headerAt20}

	require.Equal(
		t,
		[]transfer.TransferRefusal{headerAt10, credentialAt10},
		removedRefusals(before, []transfer.TransferRefusal{headerAt20}),
	)
	require.Equal(
		t,
		[]transfer.TransferRefusal{credentialAt10},
		removedRefusals(before, []transfer.TransferRefusal{headerAt10, headerAt20}),
		"same offset and another reason is another refusal",
	)
	require.Equal(
		t,
		[]transfer.TransferRefusal{headerAt20},
		removedRefusals(before, []transfer.TransferRefusal{headerAt10, credentialAt10}),
		"same reason and another offset is another refusal",
	)
	require.Equal(t, before, removedRefusals(before, nil))
	require.Empty(
		t,
		removedRefusals(before, []transfer.TransferRefusal{reference}),
		"a reference left behind clears nothing",
	)
	require.Empty(t, removedRefusals(before, before))
}
