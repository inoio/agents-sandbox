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

// TestTransferErrorRendersNoPath: the error text is safe to log or show; the
// decoded path stays a field for a policy-aware caller to redact and render.
func TestTransferErrorRendersNoPath(t *testing.T) {
	_, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"apiKey":"a","apiKey":"b"}`), 1<<20)
	require.Error(t, err)
	require.Contains(t, err.Error(), string(configdecode.TransferAmbiguousDocument))
	require.NotContains(t, err.Error(), "apiKey", "an untrusted member name is not rendered")
}
