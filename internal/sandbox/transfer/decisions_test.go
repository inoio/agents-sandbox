package transfer_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestLookupTransferPathReturnsTheMemberAndStopsAtANonObject(t *testing.T) {
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"a":1}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.NotNil(t, transfer.LookupTransferPath(document, []string{"a"}))
	require.Nil(t, transfer.LookupTransferPath(nil, []string{"a"}))
	require.Nil(t, transfer.LookupTransferPath(document, []string{"a", "b"}))
}
