package transfer

import (
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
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
	// ConflictingFile is the other unit member that sets the refused location or
	// its alternate spelling.
	// It is empty when the refusal is not an overlap between members.
	//exhaustruct:optional
	ConflictingFile string
}

// UnitEffect parses the unit's members and merges the ones the transfer copies
// into the effect the harness applies. An uncopied member (opencode2's
// config.json) stays out of the effect, and refuses the unit when it holds a
// path the write-back compares. Members may not overlap: two members setting
// one value, splitting one ordered group, or carrying the two spellings of one
// pair refuse the unit, since the harness's order across its files is not a
// reviewed fact.
func UnitEffect(policy TransferPolicy, files []UnitFile) (*configdecode.TransferDocument, *UnitRefusal) {
	var members []UnitDocument
	var screeningMembers []UnitDocument
	for _, file := range files {
		document, refusal := parseUnitDocument(file)
		if refusal != nil {
			return nil, refusal
		}
		screeningMembers = append(screeningMembers, UnitDocument{File: file.Path, Document: document})
		if !policy.FileSupported(file.Path) {
			if HoldsComparedPath(policy, document.Root, nil) {
				return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonUnsupportedFile)}
			}
			continue
		}
		members = append(members, UnitDocument{File: file.Path, Document: document})
	}
	return mergeUnit(policy, members, screeningMembers)
}

// UnitDocument is a parsed unit member the transfer copies, by its path.
type UnitDocument struct {
	File     string
	Document *configdecode.TransferDocument
}

// MergeUnit merges the members in order into one effect, refusing any overlap:
// one value in two members, an ordered group split across them, or the two
// spellings of one pair. The seed and the write-back both decide a unit's shape
// here.
func MergeUnit(policy TransferPolicy, members []UnitDocument) (*configdecode.TransferDocument, *UnitRefusal) {
	return mergeUnit(policy, members, members)
}

func mergeUnit(
	policy TransferPolicy, members, screeningMembers []UnitDocument,
) (*configdecode.TransferDocument, *UnitRefusal) {
	effect := &configdecode.TransferDocument{
		Format: configdecode.FormatJSON,
		Root: &configdecode.TransferValue{
			// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="the merged root is built, not parsed, so no refusal or report ever reads its offset"
			Kind: configdecode.TransferObject, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: -1,
		},
	}
	for index, member := range members {
		conflictPath, disjoint := mergeDisjoint(policy, effect.Root, member.Document.Root, nil)
		if !disjoint {
			conflictingFile := memberHoldingPath(members[:index], conflictPath)
			return nil, unitOverlapRefusal(policy, screeningMembers, conflictingFile, member.File, conflictPath)
		}
	}
	if refusal := splitSpelling(policy, members, screeningMembers); refusal != nil {
		return nil, refusal
	}
	return effect, nil
}

// mergeDisjoint merges source's members into target, recursing into objects
// both hold, and reports false when both hold one value or one ordered group.
func mergeDisjoint(
	policy TransferPolicy, target, source *configdecode.TransferValue, keyPath []string,
) ([]string, bool) {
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
			return memberPath, false
		}
		if conflictPath, disjoint := mergeDisjoint(policy, existing, member.Value, memberPath); !disjoint {
			return conflictPath, false
		}
	}
	return nil, true
}

// memberHoldingPath finds the prior member that contributed a path already held in the merged target.
func memberHoldingPath(members []UnitDocument, keyPath []string) string {
	index := slices.IndexFunc(members, func(member UnitDocument) bool {
		return lookupMember(member.Document, keyPath...) != nil
	})
	return members[index].File
}

func unitOverlapRefusal(
	policy TransferPolicy, screeningMembers []UnitDocument, conflictingFile, file string, keyPath []string,
) *UnitRefusal {
	refusal := FileRefusal(ReasonAmbiguousDocument)
	refusal.Location = renderUnitLocation(policy, screeningMembers, keyPath)
	return &UnitRefusal{File: file, Refusal: refusal, ConflictingFile: conflictingFile}
}

func renderUnitLocation(policy TransferPolicy, members []UnitDocument, keyPath []string) []string {
	var credentials []string
	for _, member := range members {
		credentials = append(credentials, documentCredentials(member.Document)...)
	}

	location := make([]string, 0, len(keyPath))
	unnamed := 0
	for index, segment := range keyPath {
		segmentPath := keyPath[:index+1]
		if policy.StaticSegment(segmentPath) ||
			((shownSegment(policy, segmentPath) && !holdsOpaqueRun(segment) || PrintableName(segment)) &&
				!holdsAny(segment, credentials)) {
			location = append(location, segment)
			continue
		}
		unnamed++
		location = append(location, "<key "+strconv.Itoa(unnamed)+">")
	}
	return location
}

// HoldsComparedPath reports whether any path in the tree is one the policy's
// write-back compares.
func HoldsComparedPath(policy TransferPolicy, node *configdecode.TransferValue, keyPath []string) bool {
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		if policy.Compare(memberPath) != CompareNone || HoldsComparedPath(policy, member.Value, memberPath) {
			return true
		}
	}
	return false
}

// SplitRefusal refuses a unit whose members split one setting between them:
// the two spellings of one pair, one provider, or an MCP server's endpoint. The
// harness merges its files, so one member's baseURL or endpoint would redirect
// another's secret away from the host it is scoped to. It names the member
// that completes the split. A member the transfer never copies may take part.
func SplitRefusal(policy TransferPolicy, members []UnitDocument) *UnitRefusal {
	if refusal := splitSpelling(policy, members, members); refusal != nil {
		return refusal
	}
	documents := make([]*configdecode.TransferDocument, 0, len(members))
	for _, member := range members {
		documents = append(documents, member.Document)
	}
	if index, split := SplitProviderMember(documents); split {
		return &UnitRefusal{File: members[index].File, Refusal: FileRefusal(ReasonAmbiguousDocument)}
	}
	if index, split := SplitMCPServerMember(documents); split {
		return &UnitRefusal{File: members[index].File, Refusal: FileRefusal(ReasonSplitMCPServer)}
	}
	return nil
}

// splitSpelling refuses members that hold both spellings of one pair, naming
// the member holding each spelling when they are different.
func splitSpelling(
	policy TransferPolicy, members, screeningMembers []UnitDocument,
) *UnitRefusal {
	for _, pair := range policy.SpellingPairs() {
		first, second := strings.Split(pair[0], "."), strings.Split(pair[1], ".")
		var firstFile string
		var secondFile string
		for _, member := range members {
			if firstFile == "" && lookupMember(member.Document, first...) != nil {
				firstFile = member.File
			}
			if secondFile == "" && lookupMember(member.Document, second...) != nil {
				secondFile = member.File
			}
		}
		if firstFile != "" && secondFile != "" {
			refusal := FileRefusal(ReasonAmbiguousDocument)
			refusal.Location = renderUnitLocation(policy, screeningMembers, second)
			conflictingFile := ""
			if firstFile != secondFile {
				conflictingFile = firstFile
			}
			return &UnitRefusal{File: secondFile, Refusal: refusal, ConflictingFile: conflictingFile}
		}
	}
	return nil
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

// configUnitOf is the config unit the named harness's profile declares. A
// policy cannot review a harness whose profile names no unit, so a missing
// profile or capability stops the program instead of leaving the policy with an
// empty file set that supports nothing.
func configUnitOf(agentName string) agent.ConfigUnit {
	profile, found := agent.Lookup(agentName)
	if !found {
		panic("transfer: no agent profile named " + agentName)
	}
	unit, declared := agent.ConfigUnitOf(profile)
	if !declared {
		panic("transfer: agent " + agentName + " declares no config unit")
	}
	return unit
}
