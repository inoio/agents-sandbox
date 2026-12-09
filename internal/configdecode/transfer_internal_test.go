package configdecode

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/go-json-experiment/json/jsontext"
	"github.com/stretchr/testify/require"
	"github.com/tailscale/hujson"
	"go.yaml.in/yaml/v4"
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

// referenceYAMLOffset is the pre-index implementation: it rescans the document
// prefix for every node. TestTransferYAMLOffsetIndexesLines pins that the
// indexed lookup returns the same byte for every node, including after many
// lines and a multibyte line.
func referenceYAMLOffset(data []byte, node *yaml.Node) int {
	if node == nil || node.Line < 1 || node.Column < 1 {
		return 0
	}
	index := 0
	for line := 1; line < node.Line && index < len(data); {
		if data[index] == '\n' {
			line++
		}
		index++
	}
	for column := 1; column < node.Column && index < len(data); column++ {
		_, size := utf8.DecodeRune(data[index:])
		index += size
	}
	return index
}

func TestTransferYAMLOffsetIndexesLines(t *testing.T) {
	var builder strings.Builder
	for index := range 200 {
		builder.WriteString("key")
		builder.WriteString(strconv.Itoa(index))
		builder.WriteString(": value\n")
	}
	builder.WriteString("unicode: \"héllo → 世界\"\n")
	builder.WriteString("last: 1\n")
	data := []byte(builder.String())

	var document yaml.Node
	require.NoError(t, yaml.Unmarshal(data, &document))
	offsets := newYAMLOffsets(data)

	require.Len(t, strings.Split(string(data), "\n"), len(offsets.lineStarts))

	var assertOffsets func(node *yaml.Node)
	assertOffsets = func(node *yaml.Node) {
		require.Equal(t, referenceYAMLOffset(data, node), offsets.offset(node),
			"line %d column %d", node.Line, node.Column)
		for _, child := range node.Content {
			assertOffsets(child)
		}
	}
	assertOffsets(&document)

	require.True(t, strings.HasPrefix(string(data[offsets.lineStarts[200]:]), "unicode:"))
}

func requireInternalRefusal(t *testing.T, err error, want TransferReason) {
	t.Helper()
	require.Error(t, err)
	var refusal *TransferError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, want, refusal.Reason, "error: %v", err)
}

func TestTransferYAMLReaderRefusesANonDocumentAndAStream(t *testing.T) {
	data := []byte("a: 1\n")
	reader := transferYAMLReader{offsets: newYAMLOffsets(data)}

	_, err := reader.readDocument(&yaml.Node{Kind: yaml.MappingNode, Line: 1, Column: 1}, nil, 1)
	requireInternalRefusal(t, err, TransferInvalidSyntax)

	_, err = reader.readNode(&yaml.Node{Kind: yaml.StreamNode, Line: 1, Column: 1}, nil, 1)
	requireInternalRefusal(t, err, TransferInvalidSyntax)

	_, err = reader.readNode(&yaml.Node{Kind: yaml.DocumentNode, Line: 1, Column: 1}, nil, 1)
	requireInternalRefusal(t, err, TransferInvalidSyntax)
}

// TestTransferDepthScanToleratesUnterminatedConstructs pins the scan's bounds:
// an unterminated string or block comment, and a slash that opens neither, run
// to the end without a panic or an offset.
func TestTransferDepthScanToleratesUnterminatedConstructs(t *testing.T) {
	for _, input := range []string{
		`{"a":"unterminated`,
		`{"a": /* unterminated`,
		`{"a": /not-a-comment`,
	} {
		require.Equal(t, -1, transferDepthExceededAt([]byte(input), MaxTransferDepth), input)
	}
}

func TestTransferYAMLOffsetHandlesAnInvalidNode(t *testing.T) {
	data := []byte("a: 1\n")
	offsets := newYAMLOffsets(data)
	require.Equal(t, 0, offsets.offset(nil))
	require.Equal(t, 0, offsets.offset(&yaml.Node{Line: 0, Column: 1}))
	require.Equal(t, len(data), offsets.offset(&yaml.Node{Line: 99, Column: 1}))
}

func TestReadMappingRefusesAnOddContentList(t *testing.T) {
	data := []byte("a: 1\n")
	reader := transferYAMLReader{offsets: newYAMLOffsets(data)}
	_, err := reader.readMapping(&yaml.Node{
		Kind:    yaml.MappingNode,
		Line:    1,
		Column:  1,
		Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "a"}},
	}, nil, 1)
	requireInternalRefusal(t, err, TransferInvalidSyntax)
}

func TestReadValueRefusesAnEmptyDecoder(t *testing.T) {
	reader := transferReader{decoder: jsontext.NewDecoder(strings.NewReader(""))}
	_, err := reader.readValue(nil)
	requireInternalRefusal(t, err, TransferInvalidSyntax)
}

func TestTransferDepthScanHandlesATrailingSlash(t *testing.T) {
	require.Equal(t, -1, transferDepthExceededAt([]byte("/"), MaxTransferDepth))
}

func TestTransferYAMLReaderRefusesTooManyNodes(t *testing.T) {
	data := []byte("a: 1\n")
	reader := transferYAMLReader{offsets: newYAMLOffsets(data), nodes: MaxTransferNodes}
	_, err := reader.readNode(
		&yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagInt, Value: "1", Line: 1, Column: 1},
		nil,
		1,
	)
	requireInternalRefusal(t, err, TransferLimitExceeded)
}

func TestTransferYAMLReaderRefusesAnUnknownNodeKind(t *testing.T) {
	data := []byte("a: 1\n")
	reader := transferYAMLReader{offsets: newYAMLOffsets(data)}
	_, err := reader.readNode(&yaml.Node{Kind: yaml.Kind(99), Line: 1, Column: 1}, nil, 1)
	requireInternalRefusal(t, err, TransferInvalidSyntax)
}

func TestReadValueRefusesAClosingToken(t *testing.T) {
	for _, input := range []string{"[]", "{}"} {
		decoder := jsontext.NewDecoder(strings.NewReader(input))
		_, err := decoder.ReadToken()
		require.NoError(t, err)
		reader := transferReader{decoder: decoder}
		_, err = reader.readValue(nil)
		requireInternalRefusal(t, err, TransferInvalidSyntax)
	}
}

func TestTransferReaderRefusesMalformedDocuments(t *testing.T) {
	for _, input := range []string{"{1:2}", `{"a" 1}`, `{"a":}`, `{"a":1`, `[1`} {
		decoder := jsontext.NewDecoder(strings.NewReader(input), jsontext.AllowDuplicateNames(true))
		reader := transferReader{decoder: decoder}
		token, err := decoder.ReadToken()
		require.NoError(t, err, input)
		if token.Kind() == jsontext.KindBeginObject {
			_, err = reader.readObject(nil, 0)
		} else if token.Kind() == jsontext.KindBeginArray {
			_, err = reader.readArray(nil, 0)
		}
		requireInternalRefusal(t, err, TransferInvalidSyntax)
	}
}

func TestEncodeJSONReportsAWriterError(t *testing.T) {
	root := &TransferValue{Kind: TransferObject, Members: []TransferMember{{
		Key:   "a",
		Value: &TransferValue{Kind: TransferString, Scalar: "x"},
	}}}
	err := encodeTransferJSONTo(errorWriter{}, root)
	require.Error(t, err)
}

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

// TestTransferYAMLOffsetHandlesOneLongFlowLine pins the indexed columns on a
// single-line flow sequence, where resolving a column from the line start per
// node would be quadratic.
func TestTransferYAMLOffsetHandlesOneLongFlowLine(t *testing.T) {
	var builder strings.Builder
	builder.WriteString("items: [")
	for index := range 500 {
		if index > 0 {
			builder.WriteString(", ")
		}
		builder.WriteString(strconv.Itoa(index))
	}
	builder.WriteString("]\n")
	data := []byte(builder.String())

	var document yaml.Node
	require.NoError(t, yaml.Unmarshal(data, &document))
	offsets := newYAMLOffsets(data)

	var assertOffsets func(node *yaml.Node)
	assertOffsets = func(node *yaml.Node) {
		require.Equal(t, referenceYAMLOffset(data, node), offsets.offset(node),
			"line %d column %d", node.Line, node.Column)
		for _, child := range node.Content {
			assertOffsets(child)
		}
	}
	assertOffsets(&document)
}

// TestTransferYAMLOffsetHandlesBlankLines: a line with no characters keeps an
// empty column table, so many blank lines cost one line start each, and the
// node after them still resolves.
func TestTransferYAMLOffsetHandlesBlankLines(t *testing.T) {
	data := []byte(strings.Repeat("\n", 1000) + "a: 1\n")
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal(data, &document))
	offsets := newYAMLOffsets(data)

	var assertOffsets func(node *yaml.Node)
	assertOffsets = func(node *yaml.Node) {
		if node.Line > 0 {
			require.Equal(t, referenceYAMLOffset(data, node), offsets.offset(node),
				"line %d column %d", node.Line, node.Column)
		}
		for _, child := range node.Content {
			assertOffsets(child)
		}
	}
	assertOffsets(&document)
}
