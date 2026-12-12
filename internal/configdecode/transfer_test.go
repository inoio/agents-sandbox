package configdecode_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

func requireTransferRefusal(t *testing.T, err error, want configdecode.TransferReason) {
	t.Helper()
	require.Error(t, err)
	var transferErr *configdecode.TransferError
	require.ErrorAs(t, err, &transferErr)
	require.Equal(t, want, transferErr.Reason, "error: %v", err)
}

func TestParseTransferRefusesADuplicateMember(t *testing.T) {
	for _, body := range []string{
		`{"apiKey":"a","apiKey":"b"}`,
		`{"\u0061piKey":"a","apiKey":"b"}`,
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
	}
}

func TestParseTransferRefusesTrailingData(t *testing.T) {
	for _, body := range []string{
		`{"a":1}{}`,
		`{"a":1} x`,
		`{"a":1} /*`,
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestParseTransferRefusesJSON5OnlySyntax(t *testing.T) {
	for _, body := range []string{
		`{a:1}`,
		`{'a':1}`,
		`{a:0x10}`,
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestParseTransferStripsOneLeadingBOM(t *testing.T) {
	withOneBOM := "\xef\xbb\xbf" + `{"a":1}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(withOneBOM), len(withOneBOM))
	require.NoError(t, err)
	require.Len(t, document.Root.Members, 1)

	withTwoBOMs := "\xef\xbb\xbf\xef\xbb\xbf" + `{"a":1}`
	_, err = configdecode.ParseTransfer(configdecode.FormatJSON, []byte(withTwoBOMs), len(withTwoBOMs))
	requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
}

func TestParseTransferAcceptsAFinalLineCommentWithoutNewline(t *testing.T) {
	body := `{"a":1}//x`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)
	require.Equal(t, configdecode.TransferObject, document.Root.Kind)
}

func TestParseTransferRefusesDepthAboveTheBound(t *testing.T) {
	tooDeep := strings.Repeat("[", 65) + strings.Repeat("]", 65)
	_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(tooDeep), len(tooDeep))
	requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)

	atTheBound := strings.Repeat("[", 64) + strings.Repeat("]", 64)
	_, err = configdecode.ParseTransfer(configdecode.FormatJSON, []byte(atTheBound), len(atTheBound))
	require.NoError(t, err)
}

func TestParseTransferRefusesTooManyNodes(t *testing.T) {
	body := "[" + strings.TrimSuffix(strings.Repeat("0,", configdecode.MaxTransferNodes+1), ",") + "]"
	_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
}

func TestParseTransferRefusesOversizedInput(t *testing.T) {
	body := `{"a":123}`
	require.Len(t, body, 9)
	_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), 8)
	requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
}

func TestParseTransferPreservesMemberOrder(t *testing.T) {
	body := `{"b":1,"a":2}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)
	require.Len(t, document.Root.Members, 2)
	require.Equal(t, "b", document.Root.Members[0].Key)
	require.Equal(t, "a", document.Root.Members[1].Key)
	require.Less(t, document.Root.Members[0].KeyOffset, document.Root.Members[1].KeyOffset)
}

func TestParseTransferDecodesMemberNames(t *testing.T) {
	body := `{"\u0061piKey":"a"}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)
	require.Len(t, document.Root.Members, 1)
	require.Equal(t, "apiKey", document.Root.Members[0].Key)
}

func TestParseTransferReportsAScalarKind(t *testing.T) {
	body := `{"s":"x","n":1,"b":true,"z":null,"o":{},"a":[]}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)

	wantKinds := map[string]configdecode.TransferKind{
		"s": configdecode.TransferString,
		"n": configdecode.TransferNumber,
		"b": configdecode.TransferBool,
		"z": configdecode.TransferNull,
		"o": configdecode.TransferObject,
		"a": configdecode.TransferArray,
	}
	require.Len(t, document.Root.Members, len(wantKinds))
	for _, member := range document.Root.Members {
		require.Equal(t, wantKinds[member.Key], member.Value.Kind, "member %q", member.Key)
	}
}

func parseTransferYAML(t *testing.T, body string) (*configdecode.TransferDocument, error) {
	t.Helper()
	return configdecode.ParseTransfer(configdecode.FormatYAML, []byte(body), len(body))
}

// TestParseTransferRefusesNonFiniteYAMLFloats pins that a non-finite YAML float
// is refused before it becomes a transfer node: the transfer tree has no
// representation for infinity or NaN, so `.inf`, `-.inf`, and `.nan` are
// invalid syntax, and the error names no scalar value. Finite floats and JSON's
// numbers are unaffected.
func TestParseTransferRefusesNonFiniteYAMLFloats(t *testing.T) {
	for _, body := range []string{
		"a: .inf\n",
		"a: -.inf\n",
		"a: .nan\n",
		"a: .Inf\n",
		"a: .NaN\n",
		"a: !!float 1e999\n",
	} {
		_, err := parseTransferYAML(t, body)
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
		require.NotContains(t, err.Error(), ".inf")
		require.NotContains(t, err.Error(), ".nan")
	}

	document, err := parseTransferYAML(t, "a: 1.5\n")
	require.NoError(t, err)
	require.Equal(t, configdecode.TransferNumber, document.Root.Members[0].Value.Kind)
	require.Equal(t, "1.5", document.Root.Members[0].Value.Scalar)

	body := `{"a":1.5,"b":-2}`
	_, err = configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)
}

func TestParseTransferRefusesADuplicateYAMLKey(t *testing.T) {
	for _, body := range []string{
		"a: 1\na: 2\n",
		"a: 1\n\"a\": 2\n",
	} {
		_, err := parseTransferYAML(t, body)
		requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
	}
}

func TestParseTransferRefusesANonStringYAMLKey(t *testing.T) {
	for _, body := range []string{
		"true: 1\n",
		"1: 1\n",
	} {
		_, err := parseTransferYAML(t, body)
		requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
	}
}

func TestParseTransferRefusesAYAMLAlias(t *testing.T) {
	for _, body := range []string{
		"a: &x 1\nb: *x\n",
		"a: &x 1\n",
	} {
		_, err := parseTransferYAML(t, body)
		requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
	}
}

func TestParseTransferRefusesACustomYAMLTag(t *testing.T) {
	_, err := parseTransferYAML(t, "a: !secret x\n")
	requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
}

func TestParseTransferRefusesASecondYAMLDocument(t *testing.T) {
	_, err := parseTransferYAML(t, "a: 1\n---\nb: 2\n")
	requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
}

func TestParseTransferPreservesYAMLMappingOrder(t *testing.T) {
	document, err := parseTransferYAML(t, "b: 1\na: 2\n")
	require.NoError(t, err)
	require.Len(t, document.Root.Members, 2)
	require.Equal(t, "b", document.Root.Members[0].Key)
	require.Equal(t, "a", document.Root.Members[1].Key)
	require.Less(t, document.Root.Members[0].KeyOffset, document.Root.Members[1].KeyOffset)
}

func TestParseTransferMapsYAMLScalars(t *testing.T) {
	body := "s: x\nn: 1\nf: 1.5\nb: true\nz: null\nt: !!str 5\nq: \"5\"\n"
	document, err := parseTransferYAML(t, body)
	require.NoError(t, err)

	wantKinds := map[string]configdecode.TransferKind{
		"s": configdecode.TransferString,
		"n": configdecode.TransferNumber,
		"f": configdecode.TransferNumber,
		"b": configdecode.TransferBool,
		"z": configdecode.TransferNull,
		"t": configdecode.TransferString,
		"q": configdecode.TransferString,
	}
	require.Len(t, document.Root.Members, len(wantKinds))
	for _, member := range document.Root.Members {
		require.Equal(t, wantKinds[member.Key], member.Value.Kind, "member %q", member.Key)
	}
}

func requireTransferTreeEqual(t *testing.T, want, got *configdecode.TransferValue) {
	t.Helper()
	require.Equal(t, want.Kind, got.Kind)
	require.Equal(t, want.Scalar, got.Scalar)
	require.Equal(t, want.Tag, got.Tag)
	require.Len(t, got.Members, len(want.Members))
	for index, member := range want.Members {
		require.Equal(t, member.Key, got.Members[index].Key)
		requireTransferTreeEqual(t, member.Value, got.Members[index].Value)
	}
	require.Len(t, got.Elements, len(want.Elements))
	for index, element := range want.Elements {
		requireTransferTreeEqual(t, element, got.Elements[index])
	}
}

func encodeTransferJSON(t *testing.T, body string) []byte {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	return encoded
}

func TestEncodePreservesObjectMemberOrder(t *testing.T) {
	encoded := encodeTransferJSON(t, `{"b":1,"a":2}`)
	require.Less(t, strings.Index(string(encoded), `"b"`), strings.Index(string(encoded), `"a"`))

	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, len(encoded))
	require.NoError(t, err)
	require.Len(t, document.Root.Members, 2)
	require.Equal(t, "b", document.Root.Members[0].Key)
	require.Equal(t, "a", document.Root.Members[1].Key)
}

func TestEncodeDropsComments(t *testing.T) {
	encoded := encodeTransferJSON(t, "{\n  // line\n  \"a\": 1, /* block */\n  \"b\": 2\n}")
	require.NotContains(t, string(encoded), "//")
	require.NotContains(t, string(encoded), "/*")
	_, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, len(encoded))
	require.NoError(t, err)
}

func TestEncodeRoundTripsTheTree(t *testing.T) {
	for _, body := range []string{
		`{"b":1,"a":[1,{"c":2},[3,4]],"z":null,"s":"text","t":true}`,
		`{}`,
		`[]`,
		`"scalar"`,
		`123`,
		`null`,
	} {
		encoded := encodeTransferJSON(t, body)
		want, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
		require.NoError(t, err)
		got, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, len(encoded))
		require.NoError(t, err, "body %s", body)
		requireTransferTreeEqual(t, want.Root, got.Root)
	}
}

func TestEncodeKeepsScalarSemantics(t *testing.T) {
	body := `{"i":1,"f":1.5,"e":1e3,"t":true,"n":false,"z":null,"s":"1"}`
	encoded := encodeTransferJSON(t, body)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, len(encoded))
	require.NoError(t, err)

	want := map[string]struct {
		kind   configdecode.TransferKind
		scalar string
	}{
		"i": {configdecode.TransferNumber, "1"},
		"f": {configdecode.TransferNumber, "1.5"},
		"e": {configdecode.TransferNumber, "1e3"},
		"t": {configdecode.TransferBool, "true"},
		"n": {configdecode.TransferBool, "false"},
		"z": {configdecode.TransferNull, "null"},
		"s": {configdecode.TransferString, "1"},
	}
	require.Len(t, document.Root.Members, len(want))
	for _, member := range document.Root.Members {
		required, ok := want[member.Key]
		require.True(t, ok, "unexpected member %q", member.Key)
		require.Equal(t, required.kind, member.Value.Kind, "member %q", member.Key)
		require.Equal(t, required.scalar, member.Value.Scalar, "member %q", member.Key)
	}
}

func TestEncodeEscapesAString(t *testing.T) {
	body := `{"k":"quote \" backslash \\ newline \n end"}`
	encoded := encodeTransferJSON(t, body)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, len(encoded))
	require.NoError(t, err)
	require.Len(t, document.Root.Members, 1)
	require.Equal(t, "quote \" backslash \\ newline \n end", document.Root.Members[0].Value.Scalar)
}

// TestEncodePreservesYAMLNumericTags pins that a scalar's parsed tag, not its
// text, decides the emitted numeric form: a `!!float` integer keeps its float
// tag, and a hexadecimal integer keeps `!!int` despite containing an 'E'.
func TestEncodePreservesYAMLNumericTags(t *testing.T) {
	for _, test := range []struct {
		input string
		tag   string
	}{
		{"n: !!float 9007199254740993\n", "!!float"},
		{"n: 0x1E\n", "!!int"},
	} {
		document, err := configdecode.ParseTransfer(configdecode.FormatYAML, []byte(test.input), len(test.input))
		require.NoError(t, err, test.input)
		require.Equal(t, test.tag, document.Root.Members[0].Value.Tag)

		encoded, err := configdecode.Encode(document)
		require.NoError(t, err, test.input)
		reparsed, err := configdecode.ParseTransfer(configdecode.FormatYAML, encoded, len(encoded))
		require.NoError(t, err, "encoded YAML: %s", encoded)
		requireTransferTreeEqual(t, document.Root, reparsed.Root)
		require.Equal(t, test.tag, reparsed.Root.Members[0].Value.Tag)
	}
}

func TestEncodeWritesYAML(t *testing.T) {
	document, err := parseTransferYAML(t, "b: 1\na:\n  - x\n  - \"1\"\ns: \"001\"\n")
	require.NoError(t, err)

	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)

	reparsed, err := configdecode.ParseTransfer(configdecode.FormatYAML, encoded, len(encoded))
	require.NoError(t, err, "encoded YAML: %s", encoded)
	requireTransferTreeEqual(t, document.Root, reparsed.Root)

	require.Len(t, reparsed.Root.Members, 3)
	require.Equal(t, "b", reparsed.Root.Members[0].Key)
	require.Equal(t, "a", reparsed.Root.Members[1].Key)
	require.Equal(t, "s", reparsed.Root.Members[2].Key)
	require.Equal(t, configdecode.TransferString, reparsed.Root.Members[2].Value.Kind)
	require.Equal(t, "001", reparsed.Root.Members[2].Value.Scalar)
}

func TestEncodeRefusesANilDocument(t *testing.T) {
	_, err := configdecode.Encode(nil)
	require.Error(t, err)
}

func TestEncodeRefusesAnUnknownFormat(t *testing.T) {
	document := &configdecode.TransferDocument{
		Format: configdecode.Format(99),
		Root:   &configdecode.TransferValue{Kind: configdecode.TransferNull, Scalar: "null"},
	}
	_, err := configdecode.Encode(document)
	requireTransferRefusal(t, err, configdecode.TransferUnsupportedFormat)
}

// TestTransferErrorRendersNoPath: the error text is safe to log or show; the
// decoded path stays a field for a policy-aware caller to redact and render.
func TestTransferErrorRendersNoPath(t *testing.T) {
	_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"apiKey":"a","apiKey":"b"}`), 1<<20)
	require.Error(t, err)
	require.Contains(t, err.Error(), string(configdecode.TransferAmbiguousDocument))
	require.NotContains(t, err.Error(), "apiKey", "an untrusted member name is not rendered")
}

// transferGrammarSeeds are the plan's grammar cases: accepted shapes, every
// refusal class, and the boundaries the parser bounds.
func transferGrammarSeeds() [][]byte {
	return [][]byte{
		[]byte(`{}`),
		[]byte(`{"a":1}`),
		[]byte(`{"apiKey":"a","apiKey":"b"}`),
		[]byte(`{"\u0061piKey":"a","apiKey":"b"}`),
		[]byte(`{"s":"x","n":1,"b":true,"z":null,"o":{},"a":[]}`),
		[]byte(`{"a":1}{}`),
		[]byte(`{a:1}`),
		[]byte("{\"a\":1}//x"),
		[]byte("\xef\xbb\xbf{\"a\":1}"),
		[]byte("a: 1\n"),
		[]byte("---"),
		[]byte("a: &x 1\nb: *x\n"),
		[]byte("a: !secret x\n"),
		[]byte("a: 1\n---\nb: 2\n"),
		[]byte("a = 1\n"),
		[]byte(""),
		{0x00, 0xff, '{', '[', '"'},
	}
}

// FuzzParseTransferNeverPanics feeds arbitrary bytes to every format: a refusal
// is expected for most inputs, but a panic is never. The byte bound is the
// input's own length, so the limit paths are exercised by the seeds instead.
func FuzzParseTransferNeverPanics(f *testing.F) {
	for _, seed := range transferGrammarSeeds() {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip("keep a fuzz case bounded")
		}
		for _, format := range []configdecode.Format{
			configdecode.FormatJSON,
			configdecode.FormatYAML,
			configdecode.FormatTOML,
		} {
			_, _ = configdecode.ParseTransfer(format, data, len(data))
		}
	})
}

// FuzzEncodeRoundTrips parses a valid JSON or YAML document, encodes it, and
// requires the reparsed tree to be equal: kinds, scalars, member and element
// order, ignoring offsets.
func FuzzEncodeRoundTrips(f *testing.F) {
	for _, seed := range transferGrammarSeeds() {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip("keep a fuzz case bounded")
		}
		for _, format := range []configdecode.Format{configdecode.FormatJSON, configdecode.FormatYAML} {
			document, err := configdecode.ParseTransfer(format, data, len(data))
			if err != nil {
				continue
			}
			encoded, err := configdecode.Encode(document)
			require.NoErrorf(t, err, "format %d encoded a parsed document", format)
			reparsed, err := configdecode.ParseTransfer(format, encoded, len(encoded))
			require.NoErrorf(t, err, "format %d reparsed its encoding: %s", format, encoded)
			requireTransferTreeEqual(t, document.Root, reparsed.Root)
		}
	})
}

// TestEncodeRoundTripsAnImplicitYAMLNull: a bare document marker and an empty
// mapping value parse to a null with no text; the tree keeps the canonical
// "null" so the encoding parses again.
func TestEncodeRoundTripsAnImplicitYAMLNull(t *testing.T) {
	for _, input := range []string{"---", "---\n...\n", "a:"} {
		document, err := configdecode.ParseTransfer(configdecode.FormatYAML, []byte(input), 1<<20)
		require.NoError(t, err, input)
		encoded, err := configdecode.Encode(document)
		require.NoError(t, err, input)
		reparsed, err := configdecode.ParseTransfer(configdecode.FormatYAML, encoded, 1<<20)
		require.NoError(t, err, "input %q encoded %q", input, encoded)
		requireTransferTreeEqual(t, document.Root, reparsed.Root)
	}
}

func TestEncodeRefusesATOMLDocument(t *testing.T) {
	document := &configdecode.TransferDocument{
		Format: configdecode.FormatTOML,
		Root:   &configdecode.TransferValue{Kind: configdecode.TransferNull, Scalar: "null"},
	}
	_, err := configdecode.Encode(document)
	requireTransferRefusal(t, err, configdecode.TransferUnsupportedFormat)
}

func TestEncodeRefusesAnUnknownKind(t *testing.T) {
	for _, format := range []configdecode.Format{configdecode.FormatJSON, configdecode.FormatYAML} {
		document := &configdecode.TransferDocument{
			Format: format,
			Root:   &configdecode.TransferValue{Kind: configdecode.TransferKind(99)},
		}
		_, err := configdecode.Encode(document)
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestParseTransferRefusesAnOversizedYAMLDocument(t *testing.T) {
	_, err := configdecode.ParseTransfer(configdecode.FormatYAML, []byte("a: 1\n"), 2)
	requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
}

func TestParseTransferRefusesAnUnknownFormat(t *testing.T) {
	_, err := configdecode.ParseTransfer(configdecode.Format(99), []byte("{}"), 2)
	requireTransferRefusal(t, err, configdecode.TransferUnsupportedFormat)
}

func TestParseTransferRefusesATaggedMappingOrSequence(t *testing.T) {
	for _, body := range []string{
		"a: !foo {b: 1}\n",
		"a: !foo [1]\n",
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatYAML, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
	}
}

func TestParseTransferRefusesYAMLDepthAboveTheBound(t *testing.T) {
	for _, body := range []string{
		strings.Repeat("{a: ", 66) + "1" + strings.Repeat("}", 66),
		strings.Repeat("[", 66) + strings.Repeat("]", 66),
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatYAML, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
	}
}

func TestParseTransferPropagatesASequenceElementRefusal(t *testing.T) {
	body := "- !foo x\n"
	_, err := configdecode.ParseTransfer(configdecode.FormatYAML, []byte(body), len(body))
	requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
}

func TestEncodeYAMLDerivesATagWhenNoneIsStored(t *testing.T) {
	document := &configdecode.TransferDocument{
		Format: configdecode.FormatYAML,
		Root: &configdecode.TransferValue{
			Kind: configdecode.TransferObject,
			Members: []configdecode.TransferMember{{
				Key:   "n",
				Value: &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "1"},
			}},
		},
	}
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)

	reparsed, err := configdecode.ParseTransfer(configdecode.FormatYAML, encoded, len(encoded))
	require.NoError(t, err, "encoded YAML: %s", encoded)
	require.Equal(t, "!!int", reparsed.Root.Members[0].Value.Tag)
}

func TestEncodeRefusesAnUnknownKindNestedInYAML(t *testing.T) {
	for _, root := range []*configdecode.TransferValue{
		{Kind: configdecode.TransferObject, Members: []configdecode.TransferMember{{
			Key:   "a",
			Value: &configdecode.TransferValue{Kind: configdecode.TransferKind(99)},
		}}},
		{Kind: configdecode.TransferArray, Elements: []*configdecode.TransferValue{
			{Kind: configdecode.TransferKind(99)},
		}},
	} {
		_, err := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatYAML, Root: root})
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestEncodeRefusesAnUnknownKindNestedInJSON(t *testing.T) {
	for _, root := range []*configdecode.TransferValue{
		{Kind: configdecode.TransferObject, Members: []configdecode.TransferMember{{
			Key:   "a",
			Value: &configdecode.TransferValue{Kind: configdecode.TransferKind(99)},
		}}},
		{Kind: configdecode.TransferArray, Elements: []*configdecode.TransferValue{
			{Kind: configdecode.TransferKind(99)},
		}},
	} {
		_, err := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root})
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestEncodeJSONRefusesAnInvalidUTF8Key(t *testing.T) {
	document := &configdecode.TransferDocument{
		Format: configdecode.FormatJSON,
		Root: &configdecode.TransferValue{
			Kind: configdecode.TransferObject,
			Members: []configdecode.TransferMember{{
				Key:   "\xff",
				Value: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "x"},
			}},
		},
	}
	_, err := configdecode.Encode(document)
	require.Error(t, err)
}
