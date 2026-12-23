package guesthelper

import (
	"bytes"
	"testing"
)

func TestSplitHeaderRejectsOversizedPrefixAtBoundary(t *testing.T) {
	prefix := append(bytes.Repeat([]byte("a"), curlMaxHeaderBytes+1), "\r\n\r"...)
	block, rest, found, tooLarge := splitHeader(prefix, []byte("\nbody"))
	if !tooLarge || found || block != nil || rest != nil {
		t.Fatalf(
			"splitHeader() = (%q, %q, found=%v, tooLarge=%v), want tooLarge rejection",
			block, rest, found, tooLarge,
		)
	}
}
