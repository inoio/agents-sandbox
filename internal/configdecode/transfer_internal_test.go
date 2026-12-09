package configdecode

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tailscale/hujson"
)

// transferTreeDepth is the parsed tree's nesting depth: a scalar is 0, and a
// container is one more than its deepest child.
func transferTreeDepth(value *TransferValue) int {
	switch value.Kind {
	case TransferObject:
		depth := 0
		for _, member := range value.Members {
			depth = max(depth, transferTreeDepth(member.Value))
		}
		return depth + 1
	case TransferArray:
		depth := 0
		for _, element := range value.Elements {
			depth = max(depth, transferTreeDepth(element))
		}
		return depth + 1
	case TransferString, TransferNumber, TransferBool, TransferNull:
		return 0
	}
	return 0
}

// FuzzTransferDepthScanIsConservative pins the safety property the JSON parse
// relies on: for any document hujson and the tree reader accept, the bracket
// scan counted at least as many nesting levels as the tree holds. The scan runs
// before hujson (which recurses without a limit), so an under-count would be a
// stack overflow rather than an error. Inputs above the bound are refused before
// either parse runs.
func FuzzTransferDepthScanIsConservative(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte(`{}`),
		[]byte(`{"a":1}`),
		[]byte(`{"a":{"b":[1,{"c":2}]}}`),
		[]byte(`[[[[[[]]]]]]`),
		[]byte("{\"a\":\"[not a bracket]\"}"),
		[]byte("{\n  // comment with { and [\n  \"a\": 1 /* { */\n}"),
		[]byte("{\"a\":1,}"),
		[]byte("\xef\xbb\xbf{\"a\":1}"),
		[]byte(`{"a":1}` + "\n" + `{"b":2}`),
		[]byte(`{a:1}`),
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		content := withoutTransferBOMAndWithNewline(data)

		// The scan must run before any parse that could recurse.
		if transferDepthExceededAt(content, MaxTransferDepth) >= 0 {
			return
		}
		if _, err := hujson.Standardize(content); err != nil {
			return
		}

		document, err := ParseTransfer(FormatJSON, data, len(data))
		if err != nil {
			return
		}
		parsedDepth := transferTreeDepth(document.Root)
		if parsedDepth == 0 {
			return
		}
		// The scan's maximum depth is at least parsedDepth exactly when it
		// exceeds parsedDepth-1.
		require.GreaterOrEqualf(
			t,
			transferDepthExceededAt(content, parsedDepth-1),
			0,
			"the bracket scan under-counted a tree of depth %d", parsedDepth,
		)
	})
}

// withoutTransferBOMAndWithNewline mirrors the bytes parseTransferJSON scans: one
// leading BOM stripped and a final newline appended.
func withoutTransferBOMAndWithNewline(data []byte) []byte {
	content := bytes.TrimPrefix(data, utf8BOM)
	content = append([]byte(nil), content...)
	return append(content, '\n')
}
