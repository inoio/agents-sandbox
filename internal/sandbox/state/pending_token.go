package state

import (
	"crypto/rand"
	"encoding/hex"
)

// NewPendingToken returns a fresh random ownership token for a pending
// live-modify or boot-setup record.
func NewPendingToken() string {
	var drawn [16]byte
	_, _ = rand.Read(drawn[:]) // crypto/rand.Read does not fail
	return hex.EncodeToString(drawn[:])
}
