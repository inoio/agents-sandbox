package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// lookupMember follows member names from the document root; nil when a step
// is missing or not an object.
func lookupMember(document *configdecode.TransferDocument, names ...string) *configdecode.TransferValue {
	if document == nil {
		return nil
	}
	node := document.Root
	for _, name := range names {
		if node = lookupChild(node, name); node == nil {
			return nil
		}
	}
	return node
}

// LookupTransferPath follows member names from the document root; nil when a
// step is missing or not an object.
func LookupTransferPath(
	document *configdecode.TransferDocument, keyPath []string,
) *configdecode.TransferValue {
	return lookupMember(document, keyPath...)
}

// lookupChild returns node's member value named name; nil when it has none.
func lookupChild(node *configdecode.TransferValue, name string) *configdecode.TransferValue {
	index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
		return member.Key == name
	})
	if index < 0 {
		return nil
	}
	return node.Members[index].Value
}

// gomutants:disable-next-line RETURN_ZERO reason="Allow is the zero Disposition, so allow() is the zero Decision"
func allow() Decision { return Decision{Disposition: Allow, Reason: "", Binding: nil} }

func unreviewed() Decision {
	return Decision{Disposition: Unreviewed, Reason: ReasonUnsupportedPath, Binding: nil}
}

func refuse(reason TransferReason) Decision {
	return Decision{Disposition: Refuse, Reason: reason, Binding: nil}
}

// refuseNonString refuses a value outside a string row's domain; a reference
// refuses as one.
func refuseNonString(node *configdecode.TransferValue) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar holds no reference"
	if node.Kind == configdecode.TransferString && holdsReference(node.Scalar) {
		return refuse(ReasonUnauthorizedReference)
	}
	return refuse(ReasonValueOutsideDomain)
}

func inSet(node *configdecode.TransferValue, values []string) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="no reviewed value set holds a number, true, false, or null"
	if node.Kind == configdecode.TransferString && slices.Contains(values, node.Scalar) {
		return allow()
	}
	return refuseNonString(node)
}

// wordIn admits a known word, leaves an off-list plain string to the user
// tier, and still refuses other kinds and references.
func wordIn(node *configdecode.TransferValue, known bool) Decision {
	if node.Kind == configdecode.TransferString && known {
		return allow()
	}
	if node.Kind != configdecode.TransferString || holdsReference(node.Scalar) {
		return refuseNonString(node)
	}
	return unreviewed()
}

var (
	modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,99}$`)
	// opaqueModelName is a model name that is one long hex or base64 run
	// rather than a model id (ids carry hyphens or dots).
	opaqueModelName = regexp.MustCompile(`^[A-Za-z0-9+/]{32,}$`)
	// plainDNSName is a lowercase DNS name with at least two labels and a top
	// label that starts with a letter, so a bare label and an address never match.
	plainDNSName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?$`)
)

// matches admits a string pattern matches.
func matches(node *configdecode.TransferValue, pattern *regexp.Regexp) Decision {
	if node.Kind == configdecode.TransferString && pattern.MatchString(node.Scalar) {
		return allow()
	}
	return refuseNonString(node)
}

func modelNameDecision(node *configdecode.TransferValue) Decision {
	if opaqueModelName.MatchString(node.Scalar) {
		return refuse(ReasonValueOutsideDomain)
	}
	return matches(node, modelName)
}

func objectOnly(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferObject {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

func boolOnly(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferBool {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

// numberIn admits a number from low to high, and only an integral one when
// integer.
func numberIn(node *configdecode.TransferValue, low, high float64, integer bool) Decision {
	if node.Kind != configdecode.TransferNumber {
		return refuse(ReasonValueOutsideDomain)
	}
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="ParseFloat treats every bit size but 32 as 64"
	number, err := strconv.ParseFloat(node.Scalar, 64)
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a JSON number fails to parse only out of range, where ParseFloat returns an infinity or zero that the bounds or the integer check refuse"
	if err != nil || number < low || number > high || integer && number != math.Trunc(number) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}
