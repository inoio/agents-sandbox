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

// credentialRule says what reads as a credential.
type credentialRule struct {
	// entry judges the scalar under key, in the table of that name, and pair a
	// record that names its value.
	entry func(table, key string, node *configdecode.TransferValue) bool
	pair  func(record map[string]any) bool
}

// The walk and the summary also count every entry of a table whose entries are
// secret by default; the screen of copied files counts what a name or a shape
// gives away, so that no plain word of such a table refuses a file.
var (
	anyCredential   = credentialRule{entry: mayBeCredential, pair: secretshape.NameValuePairLeaksValue}
	namedCredential = credentialRule{entry: isNamedCredential, pair: isNamedPair}
)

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
			found.collect(anyCredential, table, path[len(path)-1], node)
			var nested removedValues
			nested.collectSecretContext(path[len(path)-1], node, false)
			for _, value := range nested {
				if !slices.Contains(found[before:], value) {
					found = append(found, value)
				}
			}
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

// NamedCredentials are the values of content, read as the unit file at path,
// that are credentials by their key, flag or shape, whatever the policy says of
// them. Paths are left out, and a file that does not parse names none.
func NamedCredentials(path string, content []byte) []string {
	document, refusal := parseUnitDocument(UnitFile{Path: path, Content: content})
	if refusal != nil {
		return nil
	}
	var found removedValues
	found.collect(namedCredential, "", "", document.Root)
	found.addNested("", document.Root)
	return slices.DeleteFunc(found, isProgramPath)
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
func (v *removedValues) collect(rule credentialRule, table, key string, node *configdecode.TransferValue) {
	record, _ := transferToAny(node).(map[string]any)
	namedSecret := rule.pair(record)
	for _, member := range node.Members {
		v.collect(rule, key, member.Key, member.Value)
		if namedSecret && member.Key == "value" {
			v.addScalars(member.Value)
		}
	}
	for index, element := range node.Elements {
		// A secret-named flag makes the next argument its value.
		if index > 0 && secretshape.ArgumentsLeakValue([]any{node.Elements[index-1].Scalar, element.Scalar}) {
			v.add(element.Scalar)
		}
		v.collect(rule, table, key, element)
	}
	if rule.entry(table, key, node) {
		v.add(node.Scalar)
		// A header value may lead with its scheme ("Bearer …").
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="a single word is the value itself, so adding it again changes nothing"
		if words := strings.Fields(node.Scalar); len(words) > 1 {
			v.add(words[len(words)-1])
		}
		v.addPairValues(node.Scalar)
		for _, value := range secretshape.SecretFlagValues(node.Scalar) {
			v.add(value)
		}
	}
}

// describingKeys are the members that say what a credential is for or where it
// comes from, so their value is none.
var describingKeys = []string{"env", "file", "name", "provider", "source", "type", "url"}

// addNested adds the values below a member whose name is that of a stored
// secret; under is that name, and empty outside such a member.
func (v *removedValues) addNested(under string, node *configdecode.TransferValue) {
	for _, member := range node.Members {
		if under != "" && slices.Contains(describingKeys, member.Key) {
			continue
		}
		name := under
		if secretshape.NamesAStoredSecret(member.Key) {
			name = member.Key
		}
		v.addNested(name, member.Value)
	}
	for _, element := range node.Elements {
		v.addNested(under, element)
	}
	// Outside such a member only a value's shape counts, which collect reads too.
	if secretshape.EntryLeaksValue(under, node.Scalar) {
		v.add(node.Scalar)
	}
}

// collectSecretContext adds each literal under a secret-shaped key at or below
// node, carrying the setting's own key as context into its descendants.
func (v *removedValues) collectSecretContext(key string, node *configdecode.TransferValue, secret bool) {
	secret = secret || (secretshape.NamesAStoredSecret(key) &&
		secretshape.EntryLeaksValue(key, transferToAny(node)))
	for _, member := range node.Members {
		v.collectSecretContext(member.Key, member.Value, secret)
	}
	for _, element := range node.Elements {
		v.collectSecretContext(key, element, secret)
	}
	if secret && !secretshape.IsReferenceValue(node.Scalar) {
		v.add(node.Scalar)
	}
}

// addScalars adds every scalar at or below node.
func (v *removedValues) addScalars(node *configdecode.TransferValue) {
	v.add(node.Scalar)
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

// add counts a possible credential of eight characters or more. A value that is,
// as a whole, a ${NAME} or {env:NAME} reference names a declared variable and is
// no literal, so a member may use the same reference.
func (v *removedValues) add(value string) {
	if isVariableReference(value) {
		return
	}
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

// isNamedCredential reports whether key or the shape of the scalar under it
// gives a credential away.
func isNamedCredential(_, key string, node *configdecode.TransferValue) bool {
	return secretshape.EntryLeaksValue(key, node.Scalar)
}

// isNamedPair reports whether the name of a record makes its value a
// credential.
func isNamedPair(record map[string]any) bool {
	name, _ := record["name"].(string)
	return secretshape.EntryLeaksValue(name, record["value"])
}
