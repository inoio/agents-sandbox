package transfer

import (
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// minSecretLength is the length from which a value counts as a credential:
// shorter ones are switches and words that stand in any config.
const minSecretLength = 8

// credentialsAt returns the values that may be credentials at or below paths in
// document. It reads them by key and shape, not by the policy, so that a value
// the walk refuses or cannot classify counts too.
func credentialsAt(document *configdecode.TransferDocument, paths [][]string) []string {
	var found removedValues
	for _, path := range paths {
		if node := lookupMember(document, path...); node != nil {
			var table string
			if len(path) > 1 {
				table = path[len(path)-2]
			}
			found.collect(table, path[len(path)-1], node)
		}
	}
	return found
}

// removedValues are the possible credentials collected so far.
type removedValues []string

// collect adds those of the value under key, in the table of that name, and of
// everything below it.
func (v *removedValues) collect(table, key string, node *configdecode.TransferValue) {
	for _, member := range node.Members {
		v.collect(key, member.Key, member.Value)
	}
	for index, element := range node.Elements {
		// A secret-named flag makes the next argument its value.
		if index > 0 && secretshape.ArgumentsLeakValue([]any{node.Elements[index-1].Scalar, element.Scalar}) {
			v.add(element.Scalar)
		}
		v.collect(table, key, element)
	}
	if mayBeCredential(table, key, node) {
		v.add(node.Scalar)
		// A header value may lead with its scheme ("Bearer …").
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="a single word is the value itself, so adding it again changes nothing"
		if words := strings.Fields(node.Scalar); len(words) > 1 {
			v.add(words[len(words)-1])
		}
	}
}

func (v *removedValues) add(value string) {
	if len(value) >= minSecretLength {
		*v = append(*v, value)
	}
}

// mayBeCredential reports whether the scalar under key, in the table of that
// name, reads as a credential.
func mayBeCredential(table, key string, node *configdecode.TransferValue) bool {
	return secretshape.EntryLeaksValue(key, node.Scalar) ||
		secretshape.TableLeaksValue(table, map[string]any{key: node.Scalar})
}
