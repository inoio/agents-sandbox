package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// entryOmitter is the optional policy role that names the whole entries a seed
// may leave out of the import, such as an MCP server. Nothing smaller is
// omittable: dropping a permission rule or a restriction could widen access.
type entryOmitter interface {
	OmittableEntries(document *configdecode.TransferDocument) [][]string
}

// OmittableEntries returns the decoded path of each whole entry of document the
// policy lets a seed leave out, in document order; nil for a policy with none.
func OmittableEntries(policy TransferPolicy, document *configdecode.TransferDocument) [][]string {
	omitter, ok := policy.(entryOmitter)
	if !ok {
		return nil
	}
	return omitter.OmittableEntries(document)
}

// SafeEntryName reports whether a refusal prompt may print an entry id: a plain
// name that does not read as a secret or a mixed-case token.
func SafeEntryName(name string) bool {
	return entryName.MatchString(name) && !secretshape.LooksLikeSecretValue(name) &&
		!mixedCaseWithDigit.MatchString(name)
}

// PrintableName reports whether a refusal location may print name: a plain name
// without a run that reads as a token.
func PrintableName(name string) bool {
	return SafeEntryName(name) && !holdsOpaqueRun(name)
}

// holdsOpaqueRun reports whether name holds a long run without a separator that
// is no camelCase wording: it has a digit, one case only, or words too short to
// be words, as hex and random tokens do.
func holdsOpaqueRun(name string) bool {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit finds every run"
	return slices.ContainsFunc(longRun.FindAllString(name, -1), func(run string) bool {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit finds every word"
		words := camelWord.FindAllString(run, -1)
		return strings.ContainsAny(run, "0123456789") || run == strings.ToLower(run) || run == strings.ToUpper(run) ||
			len(run) < shortestMeanWord*len(words)
	})
}

// shortestMeanWord is the mean word length below which camelCase is noise.
const shortestMeanWord = 3

var (
	longRun   = regexp.MustCompile(`[A-Za-z0-9]{16,}`)
	camelWord = regexp.MustCompile(`[A-Z]+[a-z]*|[a-z]+`)
)

// mixedCaseWithDigit matches a name holding an upper-case letter and a digit,
// the shape of a mixed-case token rather than a server or setting name.
var mixedCaseWithDigit = regexp.MustCompile(`[A-Z].*[0-9]|[0-9].*[A-Z]`)

var entryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ReasonMeaning is the one-line meaning of a refusal reason.
func ReasonMeaning(reason TransferReason) string { return reasonMeanings[reason] }

// referenceScoper is the optional policy role that narrows where an omitted
// entry's name can be a reference: the settings the policy does not review.
type referenceScoper interface {
	referringSettings(document *configdecode.TransferDocument) *configdecode.TransferValue
}

// RemoveUntransferred removes from document what a seed of a policy that drops
// state leaves out of the copy: that state, and the top-level entries the user
// may leave out. Another policy's document is unchanged.
func RemoveUntransferred(policy TransferPolicy, document *configdecode.TransferDocument) {
	dropper, ok := policy.(stateDropper)
	if !ok {
		return
	}
	dropper.DropState(document)
	for _, path := range OmittableEntries(policy, document) {
		if len(path) == 1 {
			// Without a fingerprint nothing counts as changed.
			omitEntries(document, []OmitEntry{{Path: path, Fingerprint: ""}})
		}
	}
}

// SameSettings reports whether two config files hold the same settings, leaving
// aside the state policy drops. A file that cannot be read equals none.
func SameSettings(policy TransferPolicy, format configdecode.Format, first, second []byte) bool {
	settings := settingsBesideState(policy, format, first)
	return settings != nil && reflect.DeepEqual(settings, settingsBesideState(policy, format, second))
}

// settingsBesideState returns the file's settings without what policy drops, or
// nil for a file that cannot be read.
func settingsBesideState(policy TransferPolicy, format configdecode.Format, content []byte) map[string]any {
	document, err := configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
	if err != nil {
		return nil
	}
	if dropper, ok := policy.(stateDropper); ok {
		dropper.DropState(document)
	}
	// What the parser returned always encodes and decodes.
	encoded, _ := configdecode.Encode(document)
	settings, _ := configdecode.Decode(format, encoded)
	return settings
}

// ReferencesOmittedEntry reports whether document refers to one of the entries
// at the omitted paths, which the seed leaves out: a key or string value holds
// the entry's name as a whole word, in a setting policy does not review itself
// where it says which those are. A top-level setting has no name to refer to,
// so only the same setting in document counts for it.
func ReferencesOmittedEntry(
	policy TransferPolicy, document *configdecode.TransferDocument, omitted [][]string,
) bool {
	if document == nil {
		return false
	}
	var names []string
	for _, path := range omitted {
		if len(path) > 1 {
			names = append(names, path[len(path)-1])
		} else if lookupMember(document, path...) != nil {
			return true
		}
	}
	referring := document.Root
	if scoper, ok := policy.(referenceScoper); ok {
		referring = scoper.referringSettings(document)
	}
	return referencesAny(referring, names)
}

// OmitEntry names a whole entry to leave out and the fingerprint its value had
// when the user was asked; an empty fingerprint matches any value.
type OmitEntry struct {
	Path        []string
	Fingerprint string
}

// EntryFingerprint returns a digest of the value at path in document, or "" when
// no member is there.
func EntryFingerprint(document *configdecode.TransferDocument, path []string) string {
	if document == nil {
		return ""
	}
	node := document.Root
	for _, segment := range path {
		if node = lookupChildValue(node, segment); node == nil {
			return ""
		}
	}
	hasher := sha256.New()
	writeValue(hasher, node)
	return hex.EncodeToString(hasher.Sum(nil))
}

// writeValue streams a value's kind, scalar, and children into out with every
// string length-prefixed and every group count-prefixed, so two distinct values
// never frame to the same bytes and the output grows linearly with the value.
func writeValue(out hash.Hash, node *configdecode.TransferValue) {
	writeFramed(out, fmt.Sprintf("%d/%d/%d", node.Kind, len(node.Members), len(node.Elements)))
	writeFramed(out, node.Scalar)
	for _, member := range node.Members {
		writeFramed(out, member.Key)
		writeValue(out, member.Value)
	}
	for _, element := range node.Elements {
		writeValue(out, element)
	}
}

func writeFramed(out hash.Hash, text string) {
	// A hash writer never fails.
	_, _ = out.Write([]byte(strconv.Itoa(len(text)) + ":" + text))
}

// omitEntries removes the member each entry names from document and returns the
// paths it removed. changed reports an entry whose value no longer matches its
// fingerprint: nothing is removed for it. An entry that names no member is
// ignored.
func omitEntries(document *configdecode.TransferDocument, entries []OmitEntry) ([][]string, bool) {
	var removed [][]string
	changed := false
	for _, entry := range entries {
		parent := document.Root
		for _, segment := range entry.Path[:len(entry.Path)-1] {
			if parent = lookupChildValue(parent, segment); parent == nil {
				break
			}
		}
		if parent == nil {
			continue
		}
		last := entry.Path[len(entry.Path)-1]
		child := lookupChildValue(parent, last)
		if child == nil {
			continue
		}
		if entry.Fingerprint != "" && EntryFingerprint(document, entry.Path) != entry.Fingerprint {
			changed = true
			continue
		}
		parent.Members = slices.DeleteFunc(parent.Members, func(member configdecode.TransferMember) bool {
			return member.Key == last
		})
		removed = append(removed, entry.Path)
	}
	return removed, changed
}

// removeSettings removes the member at each path, and every table above it that
// the removal empties. A path the document lacks is ignored.
func removeSettings(document *configdecode.TransferDocument, paths [][]string) {
	for _, path := range paths {
		for depth := len(path); depth > 0; depth-- {
			// Without a fingerprint nothing counts as changed.
			omitEntries(document, []OmitEntry{{Path: path[:depth], Fingerprint: ""}})
			if table := lookupMember(document, path[:depth-1]...); table == nil || len(table.Members) > 0 {
				break
			}
		}
	}
}

func lookupChildValue(node *configdecode.TransferValue, name string) *configdecode.TransferValue {
	index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool { return member.Key == name })
	if index < 0 {
		return nil
	}
	return node.Members[index].Value
}

// referencesAny reports whether a key or string value anywhere under node holds
// one of names as a whole word, the way a tool name such as "jira_search" or a
// permission pattern "jira_*" refers to the MCP server "jira". It ignores case
// and treats a character the harness rewrites in a tool name as an underscore.
// It is strict on purpose: a remaining setting that might refer to a dropped
// server keeps the import refused.
func referencesAny(node *configdecode.TransferValue, names []string) bool {
	return referencesWords(node, wordVariants(names))
}

func referencesWords(node *configdecode.TransferValue, words []*regexp.Regexp) bool {
	if node == nil {
		return false
	}
	if node.Kind == configdecode.TransferString && holdsWord(node.Scalar, words) {
		return true
	}
	for _, member := range node.Members {
		if holdsWord(member.Key, words) || referencesWords(member.Value, words) {
			return true
		}
	}
	return slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
		return referencesWords(element, words)
	})
}

// wordVariants returns the names in their tool-name spellings (see
// toolSpelling and utf16Spelling), without the empty name, which would match
// everywhere.
func wordVariants(names []string) []*regexp.Regexp {
	var words []*regexp.Regexp
	for _, name := range names {
		if name == "" {
			continue
		}
		spellings := []string{toolSpelling(name)}
		if utf16 := utf16Spelling(name); utf16 != spellings[0] {
			spellings = append(spellings, utf16)
		}
		for _, spelling := range spellings {
			words = append(words, regexp.MustCompile(`(?:^|[^a-z0-9])`+regexp.QuoteMeta(spelling)+`(?:$|[^a-z0-9])`))
		}
	}
	return words
}

// toolSpelling lower-cases text and rewrites every character outside a-z and
// 0-9 to "_", the way a harness spells a server name inside a tool name.
func toolSpelling(text string) string {
	return strings.Map(func(character rune) rune {
		lowered := unicode.ToLower(character)
		if lowered >= 'a' && lowered <= 'z' || lowered >= '0' && lowered <= '9' {
			return lowered
		}
		return '_'
	}, text)
}

// utf16Spelling is toolSpelling for a harness that replaces UTF-16 code units,
// so a character outside the basic plane becomes two underscores.
func utf16Spelling(text string) string {
	var spelled strings.Builder
	for _, character := range text {
		replacement := toolSpelling(string(character))
		spelled.WriteString(strings.Repeat(replacement, len(utf16.Encode([]rune{character}))))
	}
	return spelled.String()
}

// holdsWord reports whether text, in tool-name spelling, holds one of the words
// bounded by characters that are no ASCII letter or digit.
func holdsWord(text string, words []*regexp.Regexp) bool {
	text = toolSpelling(text)
	return slices.ContainsFunc(words, func(word *regexp.Regexp) bool { return word.MatchString(text) })
}
