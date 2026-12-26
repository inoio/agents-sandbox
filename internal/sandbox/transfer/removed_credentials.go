package transfer

import (
	"slices"
	"strings"
	"unicode"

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
			before := len(found)
			found.collect(table, path[len(path)-1], node)
			if slices.Contains(claudeOmittableTopLevel, strings.Join(path, ".")) {
				found = append(found[:before], slices.DeleteFunc(found[before:], isProgramPath)...)
			}
		}
	}
	return found
}

// documentCredentials returns every value that may be a credential anywhere in
// documents.
func documentCredentials(documents ...*configdecode.TransferDocument) []string {
	var found []string
	for _, document := range documents {
		var paths [][]string
		for _, member := range document.Root.Members {
			paths = append(paths, []string{member.Key})
		}
		found = append(found, credentialsAt(document, paths)...)
	}
	return found
}

// isProgramPath reports whether a value of a credential helper's command is the
// path of a program or file, which yields the credential and is not one.
func isProgramPath(value string) bool {
	return secretshape.IsFilesystemPath(value) && !secretshape.LooksLikeSecretValue(value)
}

// removedValues are the possible credentials collected so far.
type removedValues []string

// collect adds those of the value under key, in the table of that name, and of
// everything below it.
func (v *removedValues) collect(table, key string, node *configdecode.TransferValue) {
	record, _ := transferToAny(node).(map[string]any)
	namedSecret := secretshape.NameValuePairLeaksValue(record)
	for _, member := range node.Members {
		v.collect(key, member.Key, member.Value)
		if namedSecret && member.Key == "value" {
			v.addScalars(member.Value)
		}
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
		v.addPairValues(node.Scalar)
	}
}

// addScalars adds every scalar at or below node that is no variable reference.
func (v *removedValues) addScalars(node *configdecode.TransferValue) {
	if !isVariableReference(node.Scalar) {
		v.add(node.Scalar)
	}
	for _, member := range node.Members {
		v.addScalars(member.Value)
	}
	for _, element := range node.Elements {
		v.addScalars(element)
	}
}

// isVariableReference reports whether value is only a ${NAME} or {env:NAME}
// reference. One with a fallback or with text around it may hold a secret.
func isVariableReference(value string) bool {
	form, name, _ := referenceName(value)
	return (form == ReferenceDollar || form == ReferenceEnv) && isEnvVarName(name)
}

func (v *removedValues) add(value string) {
	if len(value) >= minSecretLength {
		*v = append(*v, value)
	}
}

// addPairValues adds the value of each name=value pair in text, as a cookie, a
// query, or a parameter list writes them.
func (v *removedValues) addPairValues(text string) {
	for _, pair := range strings.FieldsFunc(text, isPairDelimiter) {
		if _, value, paired := strings.Cut(pair, "="); paired {
			v.add(strings.Trim(value, `"'`))
		}
	}
}

func isPairDelimiter(character rune) bool {
	return unicode.IsSpace(character) || strings.ContainsRune(";&,", character)
}

// mayBeCredential reports whether the scalar under key, in the table of that
// name, reads as a credential.
func mayBeCredential(table, key string, node *configdecode.TransferValue) bool {
	return secretshape.EntryLeaksValue(key, node.Scalar) ||
		secretshape.TableLeaksValue(table, map[string]any{key: node.Scalar})
}
