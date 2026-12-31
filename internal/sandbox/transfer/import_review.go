package transfer

import (
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// ImportSetting is one redacted setting line for an import part or strict
// write-back part.
type ImportSetting struct {
	File string
	// Paths are the members this part holds; import leaves them out together.
	Paths [][]string
	// Name spells the paths, and Line is where the setting starts in File, 0
	// where the format gives none.
	Name string
	Line int
	// Shown is the value on the setting's line, without the values that become
	// secrets; Value is the whole, redacted value, escaped for display. Import
	// shows Value on request; save selection displays it inline when Selectable,
	// or Shown when Large.
	Shown string
	Value string
	// Selectable is true for a write-back line whose complete non-secret value
	// and setting name can be shown safely.
	Selectable bool
	// Large is true for a write-back value over the inline limit: its line shows
	// its size, its whole value is shown when switched on, and saving it needs a
	// separate confirmation.
	Large bool
	// TooLarge is true for a write-back value over the high bound, which is not
	// offered.
	TooLarge bool
	// Asked marks a write-back part that needs explicit user consent.
	Asked bool
	// ConsentDescription says what an asked write-back part authorizes.
	//exhaustruct:optional
	ConsentDescription string
	// Unreviewed marks a write-back part for a setting the policy has not
	// reviewed: its line shows only its name and type, and its whole redacted
	// value is shown on request.
	//exhaustruct:optional
	Unreviewed bool
	// Commands are the command lines a setting that runs a program shows whole,
	// and CopiesScript is true when an import copies the script one calls.
	// CommandHidden is true when a command cannot be shown, so it is not among
	// them.
	Commands      []string
	CopiesScript  bool
	CommandHidden bool
	// Secrets are the values taking the setting over stores as secrets.
	Secrets []HeaderSecret
	// Consent are the unreviewed paths taking the setting over authorizes.
	Consent []DeclarablePath
	Advice  ImportAdvice
	// Effect is what the setting does for the user.
	Effect EffectKind
	// Default says what applies in the sandbox without a setting that loosens or
	// restricts; empty when there is nothing to name.
	Default string
	// Reason says in a few words what the setting does; empty when harmless or
	// undecided.
	Reason string
	// Warning is what taking the setting over risks, for a setting the user
	// chooses at every import; empty otherwise.
	Warning string
	// LeftOutWarning is what leaving the setting out changes, or empty.
	LeftOutWarning string
	// MentionedBy indexes the settings that mention the MCP server this one
	// configures.
	MentionedBy []int
	// Refusal is why the walk refuses the setting in any case, so that it is
	// left out whatever the user chooses.
	Refusal *TransferRefusal
	// Missing are the secrets the setting needs and the import can offer to
	// store.
	Missing []MissingSecret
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
	// PlainTextProviders names the providers whose key equals the provider name
	// and stays in the imported config in clear text.
	PlainTextProviders []string
	// PlainTextCollisions groups the unapproved occurrences of a credential
	// value that also stands in a setting by value, with the settings each
	// occurrence covers.
	PlainTextCollisions []ImportPlainTextCollision
}

// ImportPlainTextOccurrence is one colliding occurrence in an import review.
// Location and SourcePath hide every credential, including the collision's
// value; QuestionLocation and QuestionSourcePath show a name equal to that
// value, for the interactive question only.
type ImportPlainTextOccurrence struct {
	Occurrence         PlainTextOccurrence
	Location           []string
	SourcePath         []string
	QuestionLocation   []string
	QuestionSourcePath []string
	SourceFile         string
}

// ImportPlainTextCollision is one credential value found in a setting of the
// unit, grouped across every occurrence. Value is for the interactive question
// only, never for a refusal, warning or log.
type ImportPlainTextCollision struct {
	Value       string
	Occurrences []ImportPlainTextOccurrence
	Settings    []int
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
	request   UnitWalkRequest
	table     rowTable
	settings  []unitSetting
	documents []UnitDocument
	// missing are the offerable secrets, per setting index.
	missing map[int][]MissingSecret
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
	req.Shared.collectPlainTextCollisions = true
	unauthorized := req
	req.Shared.authorizeAll = true
	walk := WalkUnit(req)
	//exhaustruct:ignore // the request's policy is a reviewed one, which has a table
	unit := importUnit{request: req, table: tabled.table()}
	refused, refusals := unit.divide(walk)
	if len(refusals) == 0 {
		refusals = crossFileRefusals(req.Policy, walk)
	}
	if len(refusals) > 0 {
		return ImportReview{
			Settings: nil, LeftOutPaths: nil, Refusals: refusals, PlainTextProviders: nil,
			PlainTextCollisions: nil,
		}
	}
	// A refused setting keeps the walk from naming what stands beside it.
	unauthorized.LeftOut = unit.paths(indexSet(slices.Collect(maps.Keys(refused))))
	consent := unit.consent(declarablePaths(WalkUnit(unauthorized)), refused)
	gone := indexSet(leftOut)
	for index := range refused {
		gone[index] = true
	}
	invalid, refusals, plainText, collisions := unit.refusedWithout(gone)
	consented := approvedPaths(walk)
	review := ImportReview{
		Settings:            make([]ImportSetting, len(unit.settings)),
		LeftOutPaths:        unit.paths(gone),
		Refusals:            refusals,
		PlainTextProviders:  plainText,
		PlainTextCollisions: collisions,
	}
	texts := unit.lineTexts(walk)
	parts := make([]settingPart, len(unit.settings))
	for index, setting := range unit.settings {
		parts[index] = setting.part
	}
	for index, setting := range unit.settings {
		judged := unit.judged(index, gone)
		advice := judged.effect.recommendation()
		reason := texts.reason(judged.effect)
		var warning string
		if judged.effect.askAlways {
			warning = reason
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="every undecided setting is the user tier's, so it is among the approved paths, and authorized changes no other advice without consent"
		if !judged.effect.askAlways && slices.ContainsFunc(consented[setting.file], func(path []string) bool {
			// gomutants:disable-next-line RETURN_TRUE reason="every undecided setting is the user tier's, so it is among the approved paths, and authorized changes no other advice without consent"
			return overlaps(path, setting.part.paths)
		}) {
			advice = authorized(advice, consent[index])
		}
		line := ImportSetting{
			File: setting.file, Paths: setting.part.paths, Consent: consent[index],
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="describe sets Line in every case"
			Name: "", Line: 0, Shown: "", Value: "", Selectable: false, Large: false, TooLarge: false,
			Asked: false, ConsentDescription: "",
			Commands: nil, CopiesScript: false, CommandHidden: false,
			Secrets: nil,
			Advice:  advice, Effect: judged.effect.kind, Default: judged.effect.without,
			Reason: reason, Warning: warning, LeftOutWarning: judged.leftOut,
			MentionedBy: staying(setting.part.mentionedBy(req.Policy, parts), gone),
			Refusal:     refused[index], Missing: unit.missing[index], Invalid: nil, Needs: nil,
		}
		if refusal := invalid[index]; refusal != nil {
			line.Invalid, line.Needs = refusal, unit.needs(index, gone)
		}
		texts.describe(&line, setting)
		review.Settings[index] = line
	}
	return review
}

// authorized is the advice for a setting with a path the user tier has to
// authorize. One that still needs consent is theirs to decide; one their saved
// patterns cover is decided already. A saved pattern never overrides advice to
// leave a setting out: what it now does may differ from when it was saved.
func authorized(advice ImportAdvice, consent []DeclarablePath) ImportAdvice {
	switch {
	case len(consent) == 0 && advice == AdviseNothing:
		return AdviseTakeOver
	case len(consent) > 0 && advice == AdviseTakeOver:
		// gomutants:disable-next-line RETURN_ZERO reason="AdviseNothing is the zero ImportAdvice"
		return AdviseNothing
	default:
		return advice
	}
}

func indexSet(indexes []int) map[int]bool {
	set := map[int]bool{}
	for _, index := range indexes {
		set[index] = true
	}
	return set
}

// declarablePaths are the unreviewed paths of each file.
func declarablePaths(walk UnitWalk) map[string][]DeclarablePath {
	declarable := map[string][]DeclarablePath{}
	for _, member := range walk.Copied() {
		declarable[member.File.Path] = member.Result.Declarable
	}
	return declarable
}

// consent returns what each setting needs authorized, never more than the
// setting itself. It refuses the settings that hold a path no pattern can name.
func (u *importUnit) consent(
	declarable map[string][]DeclarablePath, refused map[int]*TransferRefusal,
) map[int][]DeclarablePath {
	consent := map[int][]DeclarablePath{}
	for index, setting := range u.settings {
		if refused[index] != nil {
			continue
		}
		needed := setting.needed(declarable[setting.file])
		switch {
		case unnameable(needed):
			refusal := FileRefusal(ReasonUnsupportedPath)
			refused[index] = &refusal
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="storing no paths reads back as storing none"
		case len(needed) > 0:
			consent[index] = needed
		}
	}
	return consent
}

// needed is what of declarable the setting needs authorized. Where a whole table
// above the setting is declarable, only the setting's own members are named, so
// that consent for one does not cover its siblings.
func (s unitSetting) needed(declarable []DeclarablePath) []DeclarablePath {
	var needed []DeclarablePath
	for _, path := range declarable {
		for _, own := range s.part.paths {
			if !overlaps(path.Path, [][]string{own}) {
				continue
			}
			if len(path.Path) >= len(own) {
				needed = append(needed, path)
			} else {
				kind := lookupMember(s.document, own...).Kind
				needed = append(needed, DeclarablePath{
					Path: own, Container: kind == configdecode.TransferObject || kind == configdecode.TransferArray,
				})
			}
		}
	}
	return needed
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
		if document := member.Result.Original; document != nil {
			u.documents = append(u.documents, UnitDocument{File: member.File.Path, Document: document})
			for _, part := range u.table.parts(document) {
				u.settings = append(u.settings, unitSetting{file: member.File.Path, document: document, part: part})
			}
		}
		u.recordMissing(member.File.Path, member.Result.Missing)
		attributed, rest := u.attribute(member.File.Path, unofferable(member.Result))
		maps.Copy(refused, attributed)
		for _, refusal := range rest {
			refusals = append(refusals, UnitRefusal{File: member.File.Path, Refusal: refusal})
		}
	}
	return refused, refusals
}

func (u *importUnit) recordMissing(file string, missing []MissingSecret) {
	for _, secret := range missing {
		for index, setting := range u.settings {
			// gomutants:disable-next-line EXPRESSION_REMOVE reason="two files declaring one provider refuse the unit, which drops what is recorded"
			if setting.file == file && overlaps(secret.Path, setting.part.paths) {
				if u.missing == nil {
					u.missing = map[int][]MissingSecret{}
				}
				u.missing[index] = append(u.missing[index], secret)
			}
		}
	}
}

// unofferable are a walk's refusals that storing a secret would not clear.
func unofferable(result TransferResult) []TransferRefusal {
	return slices.DeleteFunc(slices.Clone(result.Refusals), func(refusal TransferRefusal) bool {
		return slices.ContainsFunc(result.Missing, func(secret MissingSecret) bool {
			return slices.Equal(secret.Path, refusal.path)
		})
	})
}

// approvedPaths are the paths of each file that need the user's authorization.
func approvedPaths(walk UnitWalk) map[string][][]string {
	approved := map[string][][]string{}
	for _, member := range walk.Copied() {
		approved[member.File.Path] = member.Result.Approved
	}
	return approved
}

// staying are the settings of indexes that are not in gone.
func staying(indexes []int, gone map[int]bool) []int {
	return slices.DeleteFunc(indexes, func(index int) bool { return gone[index] })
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
// refusal of each setting that stays, those no setting accounts for, the
// provider names whose keys stay plain text, and the grouped plain-text
// collisions.
func (u *importUnit) refusedWithout(
	gone map[int]bool,
) (map[int]*TransferRefusal, []UnitRefusal, []string, []ImportPlainTextCollision) {
	req := u.request
	req.LeftOut = u.paths(gone)
	refused := map[int]*TransferRefusal{}
	var refusals []UnitRefusal
	var plainText []string
	walk := WalkUnit(req)
	for _, member := range walk.Copied() {
		attributed, rest := u.attribute(member.File.Path, unofferable(member.Result))
		maps.Copy(refused, attributed)
		for _, refusal := range rest {
			refusals = append(refusals, UnitRefusal{File: member.File.Path, Refusal: refusal})
		}
		for _, provider := range member.Result.PlainTextProviders {
			if !slices.Contains(plainText, provider) {
				plainText = append(plainText, provider)
			}
		}
	}
	rawCollisions := walk.PlainTextCollisions()
	nameCredentials := walk.residueNameCredentials(walk.residueSources())
	return refused, refusals, plainText,
		u.plainTextCollisions(rawCollisions, nameCredentials, gone)
}

// plainTextCollisions groups raw collisions by value, renders their paths for
// display, and records the settings each occurrence covers.
func (u *importUnit) plainTextCollisions(
	raw []PlainTextCollision, nameCredentials []string, gone map[int]bool,
) []ImportPlainTextCollision {
	var groups []ImportPlainTextCollision
	for _, collision := range raw {
		shownCredentials := slices.DeleteFunc(slices.Clone(nameCredentials), func(value string) bool {
			return value == collision.Value
		})
		occurrence := ImportPlainTextOccurrence{
			Occurrence:         collision.Occurrence,
			Location:           renderCollisionPath(u.request.Policy, nameCredentials, collision.Occurrence.Path),
			SourcePath:         renderCollisionPath(u.request.Policy, nameCredentials, collision.SourcePath),
			QuestionLocation:   renderCollisionPath(u.request.Policy, shownCredentials, collision.Occurrence.Path),
			QuestionSourcePath: renderCollisionPath(u.request.Policy, shownCredentials, collision.SourcePath),
			SourceFile:         collision.SourceFile,
		}
		index := slices.IndexFunc(groups, func(group ImportPlainTextCollision) bool {
			return group.Value == collision.Value
		})
		if index < 0 {
			groups = append(groups, ImportPlainTextCollision{
				Value: collision.Value, Occurrences: nil, Settings: nil,
			})
			index = len(groups) - 1
		}
		group := &groups[index]
		group.Occurrences = append(group.Occurrences, occurrence)
		for settingIndex, setting := range u.settings {
			if gone[settingIndex] || setting.file != collision.Occurrence.File ||
				!overlaps(collision.Occurrence.Path, setting.part.paths) {
				continue
			}
			if !slices.Contains(group.Settings, settingIndex) {
				group.Settings = append(group.Settings, settingIndex)
			}
		}
	}
	return groups
}

// needs are the settings in gone that the setting at index cannot stay without:
// those without which alone it is refused. Each is tried alone because a list
// can need several.
func (u *importUnit) needs(index int, gone map[int]bool) []int {
	var needs []int
	for _, other := range slices.Sorted(maps.Keys(gone)) {
		if refused, _, _, _ := u.refusedWithout(map[int]bool{other: true}); refused[index] != nil {
			needs = append(needs, other)
		}
	}
	return needs
}

// allBut is gone without the setting at index.
func allBut(gone map[int]bool, index int) map[int]bool {
	rest := maps.Clone(gone)
	delete(rest, index)
	return rest
}

// judged is the setting at index as it reads in its file without the other
// settings in gone, since an effect can depend on them.
func (u *importUnit) judged(index int, gone map[int]bool) settingPart {
	setting := u.settings[index]
	remaining := u.paths(allBut(gone, index))
	document := cloneTransferDocument(setting.document)
	removeSettings(document, remaining[setting.file])
	parts := u.table.partsWithEffect(document, u.remainingEffectDocument(remaining, setting.file, document))
	return parts[slices.IndexFunc(parts, func(part settingPart) bool {
		return slices.Equal(part.paths[0], setting.part.paths[0])
	})]
}

// remainingEffectDocument merges the documents that stay in the import, with
// current standing in for its own file's document.
func (u *importUnit) remainingEffectDocument(
	remaining map[string][][]string, currentFile string, current *configdecode.TransferDocument,
) *configdecode.TransferDocument {
	members := make([]UnitDocument, 0, len(u.documents))
	for _, member := range u.documents {
		document := current
		if member.File != currentFile {
			document = cloneTransferDocument(member.Document)
			removeSettings(document, remaining[member.File])
		}
		members = append(members, UnitDocument{File: member.File, Document: document})
	}
	// The unit's members were checked for overlap before any setting is judged,
	// and removing settings cannot make them overlap.
	effect, _ := MergeUnit(u.request.Policy, members)
	return effect
}
