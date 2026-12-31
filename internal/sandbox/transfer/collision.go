package transfer

import (
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// Collision names one occurrence of a credential value beside the credential
// itself: whether the match is a member name or a scalar value, and where the
// credential comes from. The paths are rendered for display, never raw values.
type Collision struct {
	Member     bool
	SourceFile string
	SourcePath []string
}

// collisionOccurrence is one place a credential value appears in a document.
type collisionOccurrence struct {
	path   []string
	member bool
}

// firstCollision returns the first scalar or member name in node that contains
// value, in document order. Every scalar keeps its source text in the output,
// so a number, boolean, or null can carry a literal key too.
func firstCollision(node *configdecode.TransferValue, value string, path []string) (collisionOccurrence, bool) {
	// Every kind but the two containers is a scalar.
	//exhaustive:ignore
	switch node.Kind {
	case configdecode.TransferObject:
		for _, member := range node.Members {
			memberPath := append(slices.Clone(path), member.Key)
			if strings.Contains(member.Key, value) {
				return collisionOccurrence{path: memberPath, member: true}, true
			}
			if occurrence, found := firstCollision(member.Value, value, memberPath); found {
				return occurrence, true
			}
		}
	case configdecode.TransferArray:
		for _, element := range node.Elements {
			if occurrence, found := firstCollision(element, value, path); found {
				return occurrence, true
			}
		}
	default:
		if strings.Contains(node.Scalar, value) {
			return collisionOccurrence{path: slices.Clone(path), member: false}, true
		}
	}
	return collisionOccurrence{}, false
}

// renderCollisionPath renders decoded path for a collision refusal: policy-named
// segments and safe names show escaped for control characters, and any segment
// holding a credential is numbered as other refusal locations are.
func renderCollisionPath(policy TransferPolicy, credentials []string, path []string) []string {
	rendered := make([]string, 0, len(path))
	unnamed := 0
	for index, segment := range path {
		segmentPath := path[:index+1]
		if (policy != nil && policy.StaticSegment(segmentPath)) ||
			((shownSegment(policy, segmentPath) && !holdsOpaqueRun(segment) || PrintableName(segment)) &&
				!holdsAny(segment, credentials)) {
			rendered = append(rendered, escapeReportName(segment))
			continue
		}
		unnamed++
		rendered = append(rendered, "<key "+strconv.Itoa(unnamed)+">")
	}
	return rendered
}

// ProviderNameNote is the import note naming a provider whose credential value
// equals the provider name and therefore stands in the config in clear text.
func ProviderNameNote(provider string) string {
	return "The key of provider `" + termio.EscapeControl(provider) +
		"` equals the provider name; the value stands in the config in clear text."
}

// escapeReportName escapes control and format characters, so a name cannot send
// terminal escape sequences, reorder text, or add lines to a report.
func escapeReportName(name string) string {
	return termio.EscapeControl(name)
}
