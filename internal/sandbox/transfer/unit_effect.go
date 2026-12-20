package transfer

import (
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// UnitFile is one member of a harness's config unit as read from a home: its
// home-relative path and its content.
type UnitFile struct {
	Path    string
	Content []byte
}

// UnitRefusal is a refusal of one unit member, by its home-relative path.
type UnitRefusal struct {
	File    string
	Refusal TransferRefusal
}

// UnitEffect parses the unit's members and merges the ones the transfer copies
// into the effect the harness applies. An uncopied member (opencode2's
// config.json) stays out of the effect, and refuses the unit when it holds a
// path the write-back compares. Members may not overlap: two members setting
// one value, splitting one ordered group, or carrying the two spellings of one
// pair refuse the unit, since the harness's order across its files is not a
// reviewed fact.
func UnitEffect(policy TransferPolicy, files []UnitFile) (*configdecode.TransferDocument, *UnitRefusal) {
	var members []unitDocument
	for _, file := range files {
		format, known := configdecode.FormatFor(path.Base(file.Path))
		if !known {
			return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonUnsupportedFile)}
		}
		document, err := configdecode.ParseTransfer(format, file.Content, readback.MaxHashedBytes)
		if err != nil {
			return nil, &UnitRefusal{File: file.Path, Refusal: parseRefusal(err)}
		}
		if document.Root.Kind != configdecode.TransferObject {
			return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonValueOutsideDomain)}
		}
		if !policy.FileSupported(file.Path) {
			if holdsComparedPath(policy, document.Root, nil) {
				return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonUnsupportedFile)}
			}
			continue
		}
		members = append(members, unitDocument{file: file.Path, document: document})
	}
	return mergeUnit(policy, members)
}

// unitDocument is a parsed unit member the transfer copies.
type unitDocument struct {
	file     string
	document *configdecode.TransferDocument
}

// mergeUnit merges the members in order into one effect, refusing any overlap.
func mergeUnit(policy TransferPolicy, members []unitDocument) (*configdecode.TransferDocument, *UnitRefusal) {
	effect := &configdecode.TransferDocument{
		Format: configdecode.FormatJSON,
		Root: &configdecode.TransferValue{
			// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="the merged root is built, not parsed, so no refusal or report ever reads its offset"
			Kind: configdecode.TransferObject, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: -1,
		},
	}
	for _, member := range members {
		if !mergeDisjoint(policy, effect.Root, member.document.Root, nil) {
			return nil, &UnitRefusal{File: member.file, Refusal: FileRefusal(ReasonAmbiguousDocument)}
		}
	}
	for _, pair := range policy.SpellingPairs() {
		if lookupMember(effect, strings.Split(pair[0], ".")...) != nil &&
			lookupMember(effect, strings.Split(pair[1], ".")...) != nil {
			return nil, &UnitRefusal{File: members[len(members)-1].file, Refusal: FileRefusal(ReasonAmbiguousDocument)}
		}
	}
	return effect, nil
}

// mergeDisjoint merges source's members into target, recursing into objects
// both hold, and reports false when both hold one value or one ordered group.
func mergeDisjoint(policy TransferPolicy, target, source *configdecode.TransferValue, keyPath []string) bool {
	for _, member := range source.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		index := slices.IndexFunc(target.Members, func(existing configdecode.TransferMember) bool {
			return existing.Key == member.Key
		})
		if index < 0 {
			target.Members = append(target.Members, configdecode.TransferMember{
				Key: member.Key, KeyOffset: member.KeyOffset, Value: cloneTransferValue(member.Value),
			})
			continue
		}
		existing := target.Members[index].Value
		if existing.Kind != configdecode.TransferObject || member.Value.Kind != configdecode.TransferObject ||
			policy.Compare(memberPath) == CompareOrderedGroup {
			return false
		}
		if !mergeDisjoint(policy, existing, member.Value, memberPath) {
			return false
		}
	}
	return true
}

// holdsComparedPath reports whether any path in the tree is one the policy's
// write-back compares.
func holdsComparedPath(policy TransferPolicy, node *configdecode.TransferValue, keyPath []string) bool {
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		if policy.Compare(memberPath) != CompareNone || holdsComparedPath(policy, member.Value, memberPath) {
			return true
		}
	}
	return false
}

// ReadUnit reads the policy's unit files that exist under home. A member that
// is not a regular file inside the home, or exceeds the read-back cap, refuses
// the unit rather than being left out of it.
func ReadUnit(home string, policy WriteBackPolicy) ([]UnitFile, *UnitRefusal) {
	var files []UnitFile
	for _, rel := range policy.UnitFiles() {
		info, err := readback.LstatInHome(home, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, &UnitRefusal{File: rel, Refusal: FileRefusal(ReasonUnsupportedFile)}
		}
		content, ok := readback.ReadHomeFile(home, rel, readback.MaxHashedBytes)
		if !ok {
			return nil, &UnitRefusal{File: rel, Refusal: FileRefusal(ReasonLimitExceeded)}
		}
		files = append(files, UnitFile{Path: rel, Content: content})
	}
	return files, nil
}
