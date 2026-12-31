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

// locatedCredential is a possible credential value with the file and key path
// it comes from. The value stays in memory and is never rendered.
type locatedCredential struct {
	file  string
	path  []string
	value string
	// short marks a value below minSecretLength, compared only as a whole.
	//exhaustruct:optional
	short bool
	// provider is the credential binding's provider, empty for an unclassified
	// possible credential.
	//exhaustruct:optional
	provider string
}

// providerOfPath returns the provider whose entry keyPath lies in, empty
// outside a provider entry.
func providerOfPath(policy TransferPolicy, keyPath []string) string {
	providers, ok := policy.(providerEntries)
	if !ok {
		return ""
	}
	if entry := providerEntryOf(providers, keyPath); len(entry) > 0 {
		return entry[len(entry)-1]
	}
	return ""
}

// credentialsAt returns the values that may be credentials at or below paths in
// document. It reads them by key and shape, not by the policy, so that a value
// the walk refuses or cannot classify counts too.
func credentialsAt(document *configdecode.TransferDocument, paths [][]string) []string {
	return credentialValues(locatedCredentialsAt(document, paths))
}

// locatedCredentialsAt is credentialsAt with each value's key path. The file
// is left empty; the caller that knows it fills it in.
func locatedCredentialsAt(document *configdecode.TransferDocument, paths [][]string) []locatedCredential {
	var found removedValues
	for _, path := range paths {
		if node := lookupMember(document, path...); node != nil {
			var table string
			if len(path) > 1 {
				table = path[len(path)-2]
			}
			before := len(found)
			found.collect(anyCredential, table, path[len(path)-1], node, path)
			var nested removedValues
			nested.collectSecretContext(path[len(path)-1], node, path, false)
			for _, credential := range nested {
				if !slices.ContainsFunc(found[before:], func(seen locatedCredential) bool {
					return seen.value == credential.value
				}) {
					found = append(found, credential)
				}
			}
			if slices.Contains(claudeOmittableTopLevel, strings.Join(path, ".")) {
				found = append(
					found[:before],
					slices.DeleteFunc(found[before:], func(credential locatedCredential) bool {
						return isProgramPath(credential.value)
					})...)
			}
		}
	}
	return found
}

func credentialValues(found []locatedCredential) []string {
	var values []string
	for _, credential := range found {
		if credential.short {
			continue
		}
		values = append(values, credential.value)
	}
	return values
}

// collisionValues returns every value, also one below minSecretLength, for
// collision matching and path hiding that compares short values whole.
func collisionValues(found []locatedCredential) []string {
	values := make([]string, 0, len(found))
	for _, credential := range found {
		values = append(values, credential.value)
	}
	return values
}

// documentCredentials returns every value that may be a credential anywhere in
// documents, also a short one: callers match short values whole.
func documentCredentials(documents ...*configdecode.TransferDocument) []string {
	var found []string
	for _, document := range documents {
		found = append(found, collisionValues(locatedDocumentCredentials("", document))...)
	}
	return found
}

// locatedDocumentCredentials returns every value that may be a credential
// anywhere in document, with its key path and file.
func locatedDocumentCredentials(file string, document *configdecode.TransferDocument) []locatedCredential {
	var paths [][]string
	for _, member := range document.Root.Members {
		paths = append(paths, []string{member.Key})
	}
	found := locatedCredentialsAt(document, paths)
	for index := range found {
		found[index].file = file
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
	found.collect(namedCredential, "", "", document.Root, nil)
	found.addNested("", document.Root, nil)
	return credentialValues(slices.DeleteFunc(found, func(credential locatedCredential) bool {
		return isProgramPath(credential.value)
	}))
}

// isProgramPath reports whether a value of a credential helper's command is the
// path of a program or file, which yields the credential and is not one.
func isProgramPath(value string) bool {
	return secretshape.IsFilesystemPath(value) && !secretshape.LooksLikeSecretValue(value)
}

// removedValues are the possible credentials collected so far.
type removedValues []locatedCredential

// collect adds those of the value under key, in the table of that name, and of
// everything below it.
func (v *removedValues) collect(
	rule credentialRule, table, key string, node *configdecode.TransferValue, path []string,
) {
	record, _ := transferToAny(node).(map[string]any)
	namedSecret := rule.pair(record)
	for _, member := range node.Members {
		memberPath := append(slices.Clone(path), member.Key)
		v.collect(rule, key, member.Key, member.Value, memberPath)
		if namedSecret && member.Key == "value" {
			v.addScalars(member.Value, memberPath)
		}
	}
	for index, element := range node.Elements {
		// A secret-named flag makes the next argument its value.
		if index > 0 && secretshape.ArgumentsLeakValue([]any{node.Elements[index-1].Scalar, element.Scalar}) {
			v.add(element.Scalar, path)
		}
		v.collect(rule, table, key, element, path)
	}
	if rule.entry(table, key, node) {
		v.add(node.Scalar, path)
		// A header value may lead with its scheme ("Bearer …").
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="a single word is the value itself, so adding it again changes nothing"
		if words := strings.Fields(node.Scalar); len(words) > 1 {
			v.add(words[len(words)-1], path)
		}
		v.addPairValues(node.Scalar, path)
		for _, value := range secretshape.SecretFlagValues(node.Scalar) {
			v.add(value, path)
		}
	}
}

// describingKeys are the members that say what a credential is for or where it
// comes from, so their value is none.
var describingKeys = []string{"env", "file", "name", "provider", "source", "type", "url"}

// addNested adds the values below a member whose name is that of a stored
// secret; under is that name, and empty outside such a member.
func (v *removedValues) addNested(under string, node *configdecode.TransferValue, path []string) {
	for _, member := range node.Members {
		if under != "" && slices.Contains(describingKeys, member.Key) {
			continue
		}
		name := under
		if secretshape.NamesAStoredSecret(member.Key) {
			name = member.Key
		}
		v.addNested(name, member.Value, append(slices.Clone(path), member.Key))
	}
	for _, element := range node.Elements {
		v.addNested(under, element, path)
	}
	// Outside such a member only a value's shape counts, which collect reads too.
	if secretshape.EntryLeaksValue(under, node.Scalar) {
		v.add(node.Scalar, path)
	}
}

// collectSecretContext adds each literal under a secret-shaped key at or below
// node, carrying the setting's own key as context into its descendants.
func (v *removedValues) collectSecretContext(
	key string,
	node *configdecode.TransferValue,
	path []string,
	secret bool,
) {
	secret = secret || (secretshape.NamesAStoredSecret(key) &&
		secretshape.EntryLeaksValue(key, transferToAny(node)))
	for _, member := range node.Members {
		v.collectSecretContext(member.Key, member.Value, append(slices.Clone(path), member.Key), secret)
	}
	for _, element := range node.Elements {
		v.collectSecretContext(key, element, path, secret)
	}
	if secret && !secretshape.IsReferenceValue(node.Scalar) {
		v.add(node.Scalar, path)
	}
}

// addScalars adds every scalar at or below node.
func (v *removedValues) addScalars(node *configdecode.TransferValue, path []string) {
	v.add(node.Scalar, path)
	for _, member := range node.Members {
		v.addScalars(member.Value, append(slices.Clone(path), member.Key))
	}
	for _, element := range node.Elements {
		v.addScalars(element, path)
	}
}

// isVariableReference reports whether value is only a ${NAME} or {env:NAME}
// reference. One with a fallback or with text around it may hold a secret.
func isVariableReference(value string) bool {
	form, name, _ := referenceName(value)
	return (form == ReferenceDollar || form == ReferenceEnv) && isEnvVarName(name)
}

// add records a possible credential. A value that is, as a whole, a ${NAME} or
// {env:NAME} reference names a declared variable and is no literal, so a member
// may use the same reference. A short value is marked, so only whole-value
// collision matching and path hiding use it.
func (v *removedValues) add(value string, path []string) {
	if value == "" || isVariableReference(value) {
		return
	}
	*v = append(*v, locatedCredential{
		file: "", path: slices.Clone(path), value: value, short: len(value) < minSecretLength,
	})
}

// addPairValues adds the value of each name=value pair in text, as a cookie, a
// query, or a parameter list writes them.
func (v *removedValues) addPairValues(text string, path []string) {
	for _, pair := range strings.FieldsFunc(text, isPairDelimiter) {
		if _, value, paired := strings.Cut(pair, "="); paired {
			v.add(strings.Trim(value, `"'`), path)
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
