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

// PlainTextOccurrence identifies one exact occurrence of a credential value in
// a config file: the file and decoded path, and whether the match is a member
// name or a scalar value.
type PlainTextOccurrence struct {
	File   string
	Path   []string
	Member bool
	// Value is the colliding credential value, held in memory for matching
	// only and never rendered.
	Value string
}

// PlainTextCollision is one occurrence of a credential value beside the
// credential itself. Value is held in memory for the interactive question only
// and never rendered in a refusal or log.
type PlainTextCollision struct {
	Occurrence PlainTextOccurrence
	SourceFile string
	SourcePath []string
	Value      string
}

// collisionOccurrence is one place a credential value appears in a document.
type collisionOccurrence struct {
	path   []string
	member bool
}

// collisionMatches reports whether text matches value: a value shorter than
// minSecretLength matches only whole, while a longer one matches anywhere.
func collisionMatches(text, value string) bool {
	if value == "" {
		return false
	}
	if len(value) < minSecretLength {
		return text == value
	}
	return strings.Contains(text, value)
}

// containsValue reports whether any scalar or member name in node contains
// value. Every scalar keeps its source text in the output, so a number,
// boolean, or null can carry a literal key too.
func containsValue(node *configdecode.TransferValue, value string) bool {
	// Every kind but the two containers is a scalar.
	//exhaustive:ignore
	switch node.Kind {
	case configdecode.TransferObject:
		for _, member := range node.Members {
			if strings.Contains(member.Key, value) || containsValue(member.Value, value) {
				return true
			}
		}
	case configdecode.TransferArray:
		for _, element := range node.Elements {
			if containsValue(element, value) {
				return true
			}
		}
	default:
		return strings.Contains(node.Scalar, value)
	}
	return false
}

// collisionsIn returns every scalar or member name in node that matches value,
// in document order.
func collisionsIn(node *configdecode.TransferValue, value string, path []string) []collisionOccurrence {
	var occurrences []collisionOccurrence
	// Every kind but the two containers is a scalar.
	//exhaustive:ignore
	switch node.Kind {
	case configdecode.TransferObject:
		for _, member := range node.Members {
			memberPath := append(slices.Clone(path), member.Key)
			if collisionMatches(member.Key, value) {
				occurrences = append(occurrences, collisionOccurrence{path: memberPath, member: true})
			}
			occurrences = append(occurrences, collisionsIn(member.Value, value, memberPath)...)
		}
	case configdecode.TransferArray:
		for _, element := range node.Elements {
			occurrences = append(occurrences, collisionsIn(element, value, path)...)
		}
	default:
		if collisionMatches(node.Scalar, value) {
			occurrences = append(occurrences, collisionOccurrence{path: slices.Clone(path), member: false})
		}
	}
	return occurrences
}

// approvedPlainText reports whether approvals contain the exact occurrence of value.
func approvedPlainText(
	approvals []PlainTextOccurrence, file, value string, occurrence collisionOccurrence,
) bool {
	return slices.ContainsFunc(approvals, func(approval PlainTextOccurrence) bool {
		return approval.File == file && approval.Value == value && approval.Member == occurrence.member &&
			slices.Equal(approval.Path, occurrence.path)
	})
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
			rendered = append(rendered, termio.EscapeControl(segment))
			continue
		}
		unnamed++
		rendered = append(rendered, "<key "+strconv.Itoa(unnamed)+">")
	}
	return rendered
}

// ProviderNameNote is the import note naming a provider whose credential value
// is the provider name, which it keeps in plain text outside the provider's own
// credential fields.
func ProviderNameNote(provider string) string {
	return "The credential of provider `" + termio.EscapeControl(provider) +
		"` is just its name, so outside the provider's own credential fields the name stays in the " +
		"imported config in plain text."
}
