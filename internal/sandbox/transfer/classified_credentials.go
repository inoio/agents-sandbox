package transfer

import "github.com/inoio/agents-sandbox/internal/sandbox/readback"

// ClassifiedCredentials are the literal credentials policy's walk classifies in
// content, read as the unit file at path, whether or not the file would
// transfer: a refused walk replaces none.
func ClassifiedCredentials(policy TransferPolicy, path string, content []byte) []readback.Credential {
	// A setting the user has yet to consent to is classified like any other.
	//exhaustruct:ignore // only the classification counts, which needs no patterns and no declarations
	walk := walkTransfer(policy, true, TransferRequest{
		Path: path, Content: content, Policy: policy, Direction: TransferSeed, authorizeAll: true,
	})
	var credentials []readback.Credential
	for _, static := range walk.statics {
		credentials = append(credentials, credentialForNode(static, path))
	}
	return credentials
}
