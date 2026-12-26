//deadcode:ignore reason="the import summary dialog (#1458) reads the review; until then only tests do"
package transfer

import (
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// ImportSetting is one setting of the import summary: a part of a unit file,
// which an import takes over or leaves out as a whole.
type ImportSetting struct {
	File string
	// Paths are the members that leaving the setting out removes.
	Paths  [][]string
	Advice ImportAdvice
	// Reason says in a few words what the setting does; empty when harmless or
	// undecided.
	Reason string
	// LeftOutWarning is what leaving the setting out changes, or empty.
	LeftOutWarning string
	// MentionedBy indexes the settings that mention the MCP server this one
	// configures.
	MentionedBy []int
	// Refusal is why the walk refuses the setting in any case, so that it is
	// left out whatever the user chooses.
	Refusal *TransferRefusal
	// Invalid is why a setting that stays does not work with what is left out,
	// and Needs indexes the left-out settings it cannot stay without.
	Invalid *TransferRefusal
	Needs   []int
}

// ImportReview is what an import summary shows for one choice of settings.
type ImportReview struct {
	Settings []ImportSetting
	// LeftOutPaths are the settings to remove, per file, for UnitWalkRequest.
	LeftOutPaths map[string][][]string
	// Refusals refuse the unit as a whole, whatever is left out.
	Refusals []UnitRefusal
}

// tabledPolicy is the role of a reviewed policy that divides a file into the
// settings of the import summary.
type tabledPolicy interface {
	table() rowTable
}

func (claudeCodePolicy) table() rowTable { return claudeCodeTable }

func (codexPolicy) table() rowTable { return codexTable }

// unitSetting is a part with the file it is in.
type unitSetting struct {
	file     string
	document *configdecode.TransferDocument
	part     settingPart
}

// importUnit is a unit divided into its settings.
type importUnit struct {
	request  UnitWalkRequest
	table    rowTable
	settings []unitSetting
}

// ReviewImport lists the settings of a unit for the choice to leave out those
// at the leftOut indexes, judged against what would then be written. The
// request is the seed's; its LeftOut is ignored. The indexes of a unit's
// settings are the same for every choice.
func ReviewImport(req UnitWalkRequest, leftOut []int) ImportReview {
	tabled, ok := req.Policy.(tabledPolicy)
	if !ok {
		//exhaustruct:ignore // there is nothing to list
		return ImportReview{Refusals: []UnitRefusal{{File: "", Refusal: FileRefusal(ReasonHarnessUnsupported)}}}
	}
	req.LeftOut = nil
	req.Shared.authorizeAll = true
	walk := WalkUnit(req)
	//exhaustruct:ignore // the request's policy is a reviewed one, which has a table
	unit := importUnit{request: req, table: tabled.table()}
	refused, refusals := unit.divide(walk)
	if len(refusals) == 0 {
		refusals = crossFileRefusals(req.Policy, walk)
	}
	if len(refusals) > 0 {
		return ImportReview{Settings: nil, LeftOutPaths: nil, Refusals: refusals}
	}
	gone := map[int]bool{}
	for _, index := range leftOut {
		gone[index] = true
	}
	for index := range refused {
		gone[index] = true
	}
	invalid, refusals := unit.refusedWithout(gone)
	review := ImportReview{
		Settings:     make([]ImportSetting, len(unit.settings)),
		LeftOutPaths: unit.paths(gone),
		Refusals:     refusals,
	}
	parts := make([]settingPart, len(unit.settings))
	for index, setting := range unit.settings {
		parts[index] = setting.part
	}
	for index, setting := range unit.settings {
		judged := unit.judged(index, gone)
		line := ImportSetting{
			File: setting.file, Paths: setting.part.paths,
			Advice: judged.effect.recommendation(), Reason: judged.effect.reason, LeftOutWarning: judged.leftOut,
			MentionedBy: setting.part.mentionedBy(req.Policy, parts),
			Refusal:     refused[index], Invalid: nil, Needs: nil,
		}
		if refusal := invalid[index]; refusal != nil && !gone[index] {
			line.Invalid, line.Needs = refusal, unit.needs(index, gone)
		}
		review.Settings[index] = line
	}
	return review
}

// divide collects the settings of the walked members and returns the refusal of
// each refused one, and the refusals no single setting accounts for.
func (u *importUnit) divide(walk UnitWalk) (map[int]*TransferRefusal, []UnitRefusal) {
	refused := map[int]*TransferRefusal{}
	var refusals []UnitRefusal
	for _, member := range walk.Members {
		if !member.Copied {
			refusals = append(refusals, member.Refusals()...)
			continue
		}
		// A file that does not parse has no document and no settings.
		if document := member.Result.Original; document != nil && document.Root.Kind == configdecode.TransferObject {
			for _, part := range u.table.parts(document) {
				u.settings = append(u.settings, unitSetting{file: member.File.Path, document: document, part: part})
			}
		}
		attributed, rest := u.attribute(member.File.Path, member.Result.Refusals)
		maps.Copy(refused, attributed)
		for _, refusal := range rest {
			refusals = append(refusals, UnitRefusal{File: member.File.Path, Refusal: refusal})
		}
	}
	return refused, refusals
}

// attribute assigns each refusal of one file to the settings of that file at,
// below or above the refused path, the highest one each. It returns those no
// setting accounts for.
func (u *importUnit) attribute(file string, refusals []TransferRefusal) (map[int]*TransferRefusal, []TransferRefusal) {
	held := map[int][]TransferRefusal{}
	var rest []TransferRefusal
	for _, refusal := range refusals {
		found := false
		// An ambiguous spelling refuses the unit, not one of its settings.
		if refusal.Reason != ReasonAmbiguousDocument {
			for index, setting := range u.settings {
				if setting.file == file && overlaps(refusal.path, setting.part.paths) {
					held[index] = append(held[index], refusal)
					found = true
				}
			}
		}
		if !found {
			rest = append(rest, refusal)
		}
	}
	attributed := map[int]*TransferRefusal{}
	for index, of := range held {
		highest, _ := Highest(of)
		attributed[index] = &highest
	}
	return attributed, rest
}

// overlaps reports whether path lies at, below or above one of paths.
func overlaps(path []string, paths [][]string) bool {
	return len(path) > 0 && slices.ContainsFunc(paths, func(other []string) bool {
		common := min(len(path), len(other))
		return slices.Equal(path[:common], other[:common])
	})
}

// crossFileRefusals are the refusals that only the files together show.
func crossFileRefusals(policy TransferPolicy, walk UnitWalk) []UnitRefusal {
	if split := SplitRefusal(policy, walk.Documents()); split != nil {
		return []UnitRefusal{*split}
	}
	if _, overlap := MergeUnit(policy, walk.Originals()); overlap != nil {
		return []UnitRefusal{*overlap}
	}
	return nil
}

// paths are the members of the settings in gone, per file.
func (u *importUnit) paths(gone map[int]bool) map[string][][]string {
	paths := map[string][][]string{}
	for index, setting := range u.settings {
		if gone[index] {
			paths[setting.file] = append(paths[setting.file], setting.part.paths...)
		}
	}
	return paths
}

// refusedWithout walks the unit without the settings in gone and returns the
// refusal of each setting that stays, and those no setting accounts for.
func (u *importUnit) refusedWithout(gone map[int]bool) (map[int]*TransferRefusal, []UnitRefusal) {
	req := u.request
	req.LeftOut = u.paths(gone)
	refused := map[int]*TransferRefusal{}
	var refusals []UnitRefusal
	for _, member := range WalkUnit(req).Copied() {
		attributed, rest := u.attribute(member.File.Path, member.Result.Refusals)
		maps.Copy(refused, attributed)
		for _, refusal := range rest {
			refusals = append(refusals, UnitRefusal{File: member.File.Path, Refusal: refusal})
		}
	}
	return refused, refusals
}

// needs are the settings in gone that the setting at index cannot stay without:
// those whose return clears its refusal.
func (u *importUnit) needs(index int, gone map[int]bool) []int {
	var needs []int
	for other := range u.settings {
		if !gone[other] {
			continue
		}
		delete(gone, other)
		if refused, _ := u.refusedWithout(gone); refused[index] == nil {
			needs = append(needs, other)
		}
		gone[other] = true
	}
	return needs
}

// judged is the setting at index as it reads in its file without the other
// settings in gone, since an effect can depend on them.
func (u *importUnit) judged(index int, gone map[int]bool) settingPart {
	setting := u.settings[index]
	document := cloneTransferDocument(setting.document)
	for other, removed := range u.settings {
		if other != index && gone[other] && removed.file == setting.file {
			removeSettings(document, removed.part.paths)
		}
	}
	parts := u.table.parts(document)
	return parts[slices.IndexFunc(parts, func(part settingPart) bool {
		return slices.Equal(part.paths[0], setting.part.paths[0])
	})]
}
