package transfer

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// TestPiHeaderValueOfClassifiesEachHeaderValue pins the shared classification:
// a refused header and its reason, a plain header that travels as written, and
// a credential header the endpoint rules scope.
func TestPiHeaderValueOfClassifiesEachHeaderValue(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		header   string
		node     *configdecode.TransferValue
		decision Decision
		kind     piHeaderKind
	}{
		"a plain header": {
			header: "X-Title", node: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "title"},
			decision: Decision{}, kind: piHeaderPlain,
		},
		"a credential header": {
			header: "X-Token", node: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "token"},
			decision: Decision{}, kind: piHeaderCredential,
		},
		"a cookie is refused": {
			header: "Cookie", node: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "a=b"},
			decision: refuseOutsideDomain(piNeverCopiedHeader), kind: piHeaderRefused,
		},
		"a plain header holding a reference": {
			header: "X-Title", node: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "$CORP"},
			decision: refuseOutsideDomain(piModelHeaderCredential), kind: piHeaderRefused,
		},
		"a plain header holding a token": {
			header: "X-Title", node: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: piPlainHeaderToken},
			decision: refuseOutsideDomain(piHeaderPlaintextToken), kind: piHeaderRefused,
		},
		"a non-string value": {
			header: "X-Token", node: &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "7"},
			decision: refuse(ReasonValueOutsideDomain), kind: piHeaderRefused,
		},
		"a command value": {
			header: "X-Token", node: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "!pass show x"},
			decision: refuseOutsideDomain(piRunsCommandMeaning), kind: piHeaderRefused,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decision, kind := piHeaderValueOf(test.header, test.node)
			if diff := cmp.Diff(test.decision, decision); diff != "" {
				t.Errorf("decision (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(test.kind, kind); diff != "" {
				t.Errorf("kind (-want +got):\n%s", diff)
			}
		})
	}
}

// TestPiCredentialHeaderNamesListsOnlyTheHeadersThatDeriveAName pins the owner
// count's filter: a plain, never-copied, or non-token name stores no derived
// secret, and a value that stores none derives none either.
func TestPiCredentialHeaderNamesListsOnlyTheHeadersThatDeriveAName(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		headers string
		want    []string
	}{
		"plain headers derive none": {
			headers: `{"X-Title":"title","X_Title":"token"}`,
			want:    []string{"X_Title"},
		},
		"never-copied headers derive none": {
			headers: `{"Proxy-Authorization":"proxy-token","Proxy_Authorization":"token"}`,
			want:    []string{"Proxy_Authorization"},
		},
		"a name that is no HTTP token derives none": {
			headers: `{"X Token":"token-one","X-Token":"token-two"}`,
			want:    []string{"X-Token"},
		},
		"a header that stores nothing derives none": {
			headers: `{"X-Token":"$CORP","X-Title":"title"}`,
			want:    nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := piDocument(t, `{"providers":{"corp":{"baseUrl":"https://llm.example.net/v1","headers":`+
				test.headers+`}}}`)
			got := piCredentialHeaderNames(document, "corp")
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("header names (-want +got):\n%s", diff)
			}
		})
	}
}

// TestPiHeaderStoresUnderDerivedNameJudgesOneLiteralToken pins when a header
// entry stores its secret under the derived name: only one literal token, not
// a command, a reference, several references, an empty token, or words.
func TestPiHeaderStoresUnderDerivedNameJudgesOneLiteralToken(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		node   *configdecode.TransferValue
		stores bool
	}{
		"one literal token": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "token"},
			stores: true,
		},
		"a scheme and a token": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "Bearer token"},
			stores: true,
		},
		"a command": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "!id"},
			stores: false,
		},
		"a reference": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "$CORP"},
			stores: false,
		},
		"several references": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "$ONE$TWO"},
			stores: false,
		},
		"a scheme without a token": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "Bearer "},
			stores: false,
		},
		"two words": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "a b"},
			stores: false,
		},
		"empty": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: ""},
			stores: false,
		},
		"a value that is no string": {
			node:   &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "7"},
			stores: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(test.stores, piHeaderStoresUnderDerivedName(test.node)); diff != "" {
				t.Errorf("stores (-want +got):\n%s", diff)
			}
		})
	}
}
