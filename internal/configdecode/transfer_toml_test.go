package configdecode_test

import (
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

func parseTOML(t *testing.T, body string) *configdecode.TransferDocument {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(body), len(body))
	require.NoError(t, err, body)
	return document
}

func requireTOMLRoundTrip(t *testing.T, document *configdecode.TransferDocument) {
	t.Helper()
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	reparsed, err := configdecode.ParseTransfer(configdecode.FormatTOML, encoded, len(encoded))
	require.NoError(t, err, "encoded TOML: %s", encoded)
	requireTransferTreeEqual(t, document.Root, reparsed.Root)
}

func memberKeys(value *configdecode.TransferValue) []string {
	var keys []string
	for _, member := range value.Members {
		keys = append(keys, member.Key)
	}
	return keys
}

func TestParseTransferBuildsATOMLTreeWithSortedMembers(t *testing.T) {
	document := parseTOML(t, "z = 'last'\n[b]\nflag = true\n[[a]]\nn = 1\n")

	require.Equal(t, configdecode.FormatTOML, document.Format)
	require.Equal(t, []string{"a", "b", "z"}, memberKeys(document.Root))
	array := document.Root.Members[0].Value
	require.Equal(t, configdecode.TransferArray, array.Kind)
	require.Equal(t, configdecode.TransferObject, array.Elements[0].Kind)
	require.Equal(t, configdecode.TransferBool, document.Root.Members[1].Value.Members[0].Value.Kind)
	require.Equal(t, "true", document.Root.Members[1].Value.Members[0].Value.Scalar)
	require.Equal(t, "last", document.Root.Members[2].Value.Scalar)
}

func TestParseTransferReadsAnEmptyTOMLDocumentAsAnEmptyObject(t *testing.T) {
	for _, body := range []string{"", "# nothing\n"} {
		document := parseTOML(t, body)
		require.Equal(t, configdecode.TransferObject, document.Root.Kind, "body %q", body)
		require.Empty(t, document.Root.Members, "body %q", body)
	}
}

func TestParseTransferKeepsTOMLNumbersApartByKind(t *testing.T) {
	document := parseTOML(t, "a = 1.0\nb = 1\nc = 0x1F\nd = 1e300\ne = 9223372036854775807\nf = 1_000\ng = 1.25\n")

	var scalars []string
	for _, member := range document.Root.Members {
		require.Equal(t, configdecode.TransferNumber, member.Value.Kind, member.Key)
		scalars = append(scalars, member.Value.Scalar)
	}
	require.Equal(t, []string{"1.0", "1", "31", "1e+300", "9223372036854775807", "1000", "1.25"}, scalars)
	requireTOMLRoundTrip(t, document)
}

// TestParseTransferNumbersTOMLNodesByWalkPosition: two nodes must never share
// an offset, because a caller tells two refusals apart by reason and offset.
func TestParseTransferNumbersTOMLNodesByWalkPosition(t *testing.T) {
	document := parseTOML(t, "b = [true, false]\n[a]\nx = 1\n")

	table := document.Root.Members[0]
	array := document.Root.Members[1]
	require.Equal(t, 0, document.Root.Offset)
	require.Equal(t, 1, table.Value.Offset)
	require.Equal(t, 1, table.KeyOffset)
	require.Equal(t, 2, table.Value.Members[0].Value.Offset)
	require.Equal(t, 3, array.Value.Offset)
	require.Equal(t, 3, array.KeyOffset)
	require.Equal(t, 4, array.Value.Elements[0].Offset)
	require.Equal(t, 5, array.Value.Elements[1].Offset)
}

func TestParseTransferRefusesADuplicateTOMLKeyInEverySpelling(t *testing.T) {
	for _, body := range []string{
		"a = 1\na = 2\n",
		"a = 1\n\"a\" = 2\n",
		"a = 1\n\"\\u0061\" = 2\n",
		"a.b = 1\n[a]\nb = 2\n",
		"a = { b = 1, b = 2 }\n",
		"a = { b = 1 }\n[a]\nc = 2\n",
		"[a]\n[a]\n",
		"a = 1\n[a]\n",
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestParseTransferRefusesInvalidTOML(t *testing.T) {
	for _, body := range []string{"a =", "a = 9223372036854775808\n", "a = " + strings.Repeat("[", 20000)} {
		_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestParseTransferRefusesTOMLValuesWithoutAJSONType(t *testing.T) {
	for _, value := range []string{
		"2026-01-02", "03:04:05", "2026-01-02T03:04:05", "2026-01-02T03:04:05Z", "inf", "-inf", "nan",
	} {
		body := "[a]\nb = [" + value + "]\n"
		_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(body), len(body))
		requireTransferRefusal(t, err, configdecode.TransferAmbiguousDocument)
		var transferErr *configdecode.TransferError
		require.ErrorAs(t, err, &transferErr)
		require.Equal(t, []string{"a", "b", "0"}, transferErr.Path, value)
	}
}

func TestParseTransferBoundsTOMLDepth(t *testing.T) {
	// The root table is the first level.
	parseTOML(t, "a = "+strings.Repeat("[", 63)+strings.Repeat("]", 63))
	parseTOML(t, "["+strings.Repeat("a.", 62)+"a]\n")

	for _, tooDeep := range []string{
		"a = " + strings.Repeat("[", 64) + strings.Repeat("]", 64),
		"[" + strings.Repeat("a.", 64) + "a]\n",
	} {
		_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(tooDeep), len(tooDeep))
		requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
	}
}

func TestParseTransferBoundsTOMLNodes(t *testing.T) {
	arrayOfZeros := func(length int) string {
		return "a = [" + strings.Repeat("0,", length) + "]"
	}
	// The root table and the array are two nodes.
	parseTOML(t, arrayOfZeros(configdecode.MaxTransferNodes-2))

	body := arrayOfZeros(configdecode.MaxTransferNodes - 1)
	_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(body), len(body))
	requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
}

func TestParseTransferReportsNoOffsetForARefusedTOMLInput(t *testing.T) {
	for body, maxBytes := range map[string]int{"a = 1\n": 5, "a =": 3} {
		_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(body), maxBytes)

		var transferErr *configdecode.TransferError
		require.ErrorAs(t, err, &transferErr)
		require.Zero(t, transferErr.Offset, body)
	}
}

func TestParseTransferRefusesAnOversizedTOMLDocument(t *testing.T) {
	_, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte("a = 1\n"), 5)
	requireTransferRefusal(t, err, configdecode.TransferLimitExceeded)
}

func TestEncodeRoundTripsTOML(t *testing.T) {
	for _, body := range []string{
		"\"a.b\" = 1\n\"\" = 2\n\"with space\" = 'x'\n['q\"uote'.\"new\\nline\"]\nk = \"line\\nbreak\\u0000\"\n",
		"a = [[1, 2], [], [[\"x\"]]]\nb = []\n",
		"a = [{ b = 1 }, { c = { d = [] } }]\nmixed = [1, { e = 2.5 }]\n",
		"[empty]\n[[tables]]\n[[tables]]\nn = -1\n",
		"a = -2.5\nb = -3\nc = false\n",
	} {
		requireTOMLRoundTrip(t, parseTOML(t, body))
	}
}

func TestEncodeWritesAJSONSourcedTreeAsTOML(t *testing.T) {
	body := `{"b":{"n":1e3},"a":"x","c":2}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
	require.NoError(t, err)
	document.Format = configdecode.FormatTOML

	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)

	require.Equal(t, "a = 'x'\nc = 2\n\n[b]\nn = 1000.0\n", string(encoded))
}

func TestEncodeRefusesWhatTOMLCannotHold(t *testing.T) {
	for _, body := range []string{
		`1`,
		`[{}]`,
		`{"a":null}`,
		`{"a":[null]}`,
		`{"a":{"b":null}}`,
		`{"a":9223372036854775808}`,
		`{"a":1e999}`,
	} {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(body), len(body))
		require.NoError(t, err, body)
		document.Format = configdecode.FormatTOML

		_, err = configdecode.Encode(document)

		requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
	}
}

func TestEncodeWritesYAMLScalarSpellingsAsTheirTOMLValues(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatYAML,
		[]byte("upper: TRUE\ntitle: True\nlower: FALSE\nhex: 0x1E\noctal: 0o17\ngrouped: 1_000\n"), 1024)
	require.NoError(t, err)
	document.Format = configdecode.FormatTOML

	encoded, err := configdecode.Encode(document)

	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, toml.Unmarshal(encoded, &decoded))
	require.Equal(t, map[string]any{
		"upper": true, "title": true, "lower": false,
		"hex": int64(30), "octal": int64(15), "grouped": int64(1000),
	}, decoded)
}

func TestEncodeRefusesABooleanItCannotRead(t *testing.T) {
	t.Parallel()
	document := parseTOML(t, "a = true\n")
	document.Root.Members[0].Value.Scalar = "yes"

	_, err := configdecode.Encode(document)

	requireTransferRefusal(t, err, configdecode.TransferInvalidSyntax)
}
