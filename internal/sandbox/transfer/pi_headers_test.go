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
