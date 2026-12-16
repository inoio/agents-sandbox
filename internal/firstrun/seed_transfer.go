package firstrun

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// DeclareOffer asks the user to authorize the unreviewed paths that refused
// one host file, so the next walk can transfer them.
type DeclareOffer struct {
	Agent    string
	HostPath string
	// Paths are display-only: the declarable refusals' rendered locations,
	// e.g. ["mcp", "<key 1>"]. Use Pattern for the pattern to append.
	Paths   [][]string
	decoded []readback.DeclarablePath
}

// Pattern returns the dot-joined key pattern the Paths entry at index would
// append, built from the decoded path; a container's pattern also names its
// descendants. ok is false for an out-of-range index and for a path whose
// normalization is not the identity for every segment (an empty, "*", or "**"
// segment, or one keypattern.NormalizeKeyPath would split or lowercase): such
// a pattern would authorize a raw spelling or a sibling the user never named.
func (o DeclareOffer) Pattern(index int) (string, bool) {
	if index < 0 || index >= len(o.decoded) {
		return "", false
	}
	declarable := o.decoded[index]
	for _, segment := range declarable.Path {
		if segment == "*" || segment == "**" ||
			!slices.Equal(keypattern.NormalizeKeyPath(segment), []string{segment}) {
			return "", false
		}
	}
	pattern := strings.Join(declarable.Path, ".")
	if declarable.Container {
		pattern += ".**"
	}
	if _, err := keypattern.Compile(pattern); err != nil {
		// A key with a character no pattern spells, such as "/".
		return "", false
	}
	return pattern, true
}

// SeedOptions are the user path tier the seed applies and its declare offer.
type SeedOptions struct {
	Patterns []keypattern.Pattern
	// Declare runs the point-of-refusal offer and returns the offered
	// patterns (from offer.Pattern) the user accepted. nil means
	// non-interactive: it writes no pattern and does not re-walk.
	Declare func(DeclareOffer) (raw []string, accepted bool)
}

// transferredFile is one transfer-unit member after its walk.
type transferredFile struct {
	seedCandidate

	result readback.TransferResult
	// copied is false for a member the transfer never installs (config.json).
	copied bool
}

// transferUnit is the outcome of the strict seed's unit pass.
type transferUnit struct {
	declared     declaredSecrets
	installs     []transferredFile
	refusals     []string
	undeclarable int
	unsaved      bool
	// unconfirmed is true when the accepted patterns were saved but the save
	// could not be confirmed durable.
	unconfirmed bool
	// overreaching is true when an accepted pattern would also allow a path
	// the offer did not name.
	overreaching bool
	// checkedOnly holds the members checked but never copied (config.json).
	checkedOnly []string
	// acceptedPatterns are the offered patterns the installs rely on; they are
	// saved only once the unit's bindings and destinations are admitted.
	acceptedPatterns []string
}

// declarations is what the declare offers produced before the seed takes its
// lock: the patterns the user accepted and the paths they were offered for.
type declarations struct {
	raw          []string
	patterns     []keypattern.Pattern
	paths        []readback.DeclarablePath
	undeclarable int
}

// collectDeclarations walks every member once and runs the declare offer for
// each whose every refusal is an unreviewed path. It writes nothing: the seed
// revalidates the accepted patterns under its lock.
func (run seedRun) collectDeclarations(
	policy readback.TransferPolicy, members []seedCandidate, opts SeedOptions,
) declarations {
	var collected declarations
	declared := declaredEnvVarHosts(run.paths, run.slug)
	unit := parseUnit(policy, members)
	for _, member := range members {
		// A passing or unreadable member has no declarable refusal, so the
		// offer below skips it.
		file, _ := run.transferMember(policy, member, slices.Concat(opts.Patterns, collected.patterns), declared, unit)
		offer, offered, undeclarable, ok := run.declareOffer(file)
		collected.undeclarable += undeclarable
		if !ok {
			continue
		}
		raw, accepted := opts.Declare(offer)
		if !accepted {
			continue
		}
		for _, candidate := range offered {
			// A later member's walk applies the patterns accepted so far, so it
			// never offers one of them again.
			if !slices.Contains(raw, candidate.pattern) {
				continue
			}
			// Every offered pattern compiles: Pattern checked it.
			compiled, _ := keypattern.Compile(candidate.pattern)
			collected.raw = append(collected.raw, candidate.pattern)
			collected.patterns = append(collected.patterns, compiled)
			collected.paths = append(collected.paths, offer.decoded[candidate.index])
		}
	}
	return collected
}

// offeredPattern is the pattern an offer makes for its Paths entry at index.
type offeredPattern struct {
	index   int
	pattern string
}

// declareOffer builds the offer for a member whose every refusal is an
// unreviewed path: the offered pattern of each representable path, and the
// count of paths no pattern could represent. ok is false when the member is
// not declarable.
func (run seedRun) declareOffer(file transferredFile) (DeclareOffer, []offeredPattern, int, bool) {
	// Only an unreviewed-path refusal is declarable, so equal counts mean every
	// refusal is one; a refusal no walk produced has neither.
	if len(file.result.Declarable) == 0 || len(file.result.Declarable) != len(file.result.Refusals) {
		return DeclareOffer{}, nil, 0, false
	}
	offer := DeclareOffer{Agent: run.agentName, HostPath: file.hostPath, Paths: nil, decoded: file.result.Declarable}
	var offered []offeredPattern
	undeclarable := 0
	for index, refused := range file.result.Refusals {
		offer.Paths = append(offer.Paths, refused.Location)
		if pattern, ok := offer.Pattern(index); ok {
			offered = append(offered, offeredPattern{index: index, pattern: pattern})
		} else {
			undeclarable++
		}
	}
	return offer, offered, undeclarable, true
}

// transferSeedUnit walks every member of the harness's transfer unit through
// the strict transfer with the loaded and the accepted patterns, and returns
// what installs: every member or none. It refuses the unit when an accepted
// pattern reaches a path its offer did not name, and otherwise records the
// accepted patterns for the install to save.
func (run seedRun) transferSeedUnit(
	policy readback.TransferPolicy, members []seedCandidate, loaded []keypattern.Pattern, decl declarations,
) transferUnit {
	declared := declaredEnvVarHosts(run.paths, run.slug)
	unit := transferUnit{
		declared: declared, installs: nil, refusals: nil, undeclarable: decl.undeclarable,
		unsaved: false, unconfirmed: false, overreaching: false, checkedOnly: nil, acceptedPatterns: nil,
	}
	patterns := slices.Concat(loaded, decl.patterns)
	parsed := parseUnit(policy, members)
	var walked, considered []transferredFile
	for _, member := range members {
		file, refusal := run.transferMember(policy, member, patterns, declared, parsed)
		// A refused member's approvals still show what a saved pattern reaches.
		considered = append(considered, file)
		if refusal != "" {
			unit.refusals = append(unit.refusals, refusal)
			continue
		}
		walked = append(walked, file)
	}
	if overreaches(considered, loaded, decl.paths) {
		unit.overreaching = true
		return unit
	}
	if refusal := splitSpellingRefusal(policy, walked); refusal != "" {
		unit.refusals = append(unit.refusals, refusal)
	}
	if refusal := splitProviderRefusal(walked); refusal != "" {
		unit.refusals = append(unit.refusals, refusal)
	}
	if refusal := crossMemberResidue(walked); refusal != "" {
		unit.refusals = append(unit.refusals, refusal)
	}
	if len(unit.refusals) > 0 {
		return unit
	}
	for _, file := range walked {
		if file.copied {
			unit.installs = append(unit.installs, file)
		} else {
			unit.checkedOnly = append(unit.checkedOnly, file.hostPath)
		}
	}
	if len(unit.installs) > 0 {
		// A pattern no copy installs under would authorize nothing yet.
		unit.acceptedPatterns = decl.raw
	}
	return unit
}

// saveAcceptedPatterns appends the unit's accepted patterns to the per-slug
// scope as the install's last write, and reports whether the install stands:
// an unconfirmed save is in place, an unsaved one authorizes nothing, so the
// install rolls back.
func (run seedRun) saveAcceptedPatterns(unit *transferUnit) bool {
	if len(unit.acceptedPatterns) == 0 {
		return true
	}
	err := appendPatterns(run.paths, run.slug, run.agentName, unit.acceptedPatterns)
	switch {
	case errors.Is(err, atomicwrite.ErrInstalled):
		unit.unconfirmed = true
	case err != nil:
		unit.unsaved = true
		return false
	}
	return true
}

// overreaches reports whether a member's user-tier path is allowed by neither
// a loaded pattern nor an accepted offer's own path. A pattern matches the
// normalized path, so an offered "mcp.srv.**" would also reach "mcp.srv-other".
func overreaches(walked []transferredFile, loaded []keypattern.Pattern, accepted []readback.DeclarablePath) bool {
	for _, file := range walked {
		for _, approved := range file.result.Approved {
			if matchesAny(loaded, approved) || slices.ContainsFunc(accepted, func(path readback.DeclarablePath) bool {
				return within(approved, path)
			}) {
				continue
			}
			return true
		}
	}
	return false
}

func matchesAny(patterns []keypattern.Pattern, keyPath []string) bool {
	var normalized []string
	for _, segment := range keyPath {
		normalized = append(normalized, keypattern.NormalizeKeyPath(segment)...)
	}
	return slices.ContainsFunc(patterns, func(pattern keypattern.Pattern) bool { return pattern.Match(normalized) })
}

// within reports whether keyPath is the declarable path or, for a container,
// lies below it, comparing the raw keys. A leaf's consent names only the leaf,
// so a child the leaf grew while the offer was open is never approved by it.
func within(keyPath []string, declarable readback.DeclarablePath) bool {
	if !declarable.Container {
		return slices.Equal(keyPath, declarable.Path)
	}
	return len(keyPath) >= len(declarable.Path) && slices.Equal(keyPath[:len(declarable.Path)], declarable.Path)
}

// transferMember walks one member and returns its refusal text, empty when it
// passes. A member the transfer does not copy (config.json) passes only while
// it holds no path the write-back would hold fixed.
func (run seedRun) transferMember(
	policy readback.TransferPolicy, member seedCandidate, patterns []keypattern.Pattern,
	declared declaredSecrets, unit parsedUnit,
) (transferredFile, string) {
	skipped := transferredFile{seedCandidate: member, result: emptyTransferResult(), copied: false}
	content, ok := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="an unreadable member's empty result has nothing a unit check reads"
		return skipped, fmt.Sprintf(
			"Did not copy `%s`: it is unreadable or over the %d-byte cap.", member.hostPath, readback.MaxHashedBytes)
	}
	request := readback.TransferRequest{
		Path: member.path, Content: content, Agent: run.agentName, Direction: readback.TransferSeed,
		UserPatterns: patterns, DeclaredEnvVars: declared.hosts, LiteralPlaceholders: declared.literalPlaceholders,
		UnitDocuments: unit.besides(member),
	}
	if !policy.FileSupported(member.path) {
		document, refusal := run.uncopiedMember(policy, member, request)
		// The unit checks read its document, so it is kept although never copied.
		skipped.result.Original = document
		return skipped, refusal
	}
	result := readback.Transfer(request)
	file := transferredFile{seedCandidate: member, result: result, copied: true}
	return file, readback.Render(member.hostPath, run.agentName, readback.TransferSeed, result.Refusals)
}

// parsedUnit maps a unit member's host path to its parsed document.
type parsedUnit map[string]*configdecode.TransferDocument

// parseUnit parses every member the transfer copies: a name only an uncopied
// member (config.json) declares would not reach the sandbox. A member that
// does not read or parse refuses on its own walk, so it declares nothing here.
func parseUnit(policy readback.TransferPolicy, members []seedCandidate) parsedUnit {
	unit := parsedUnit{}
	for _, member := range members {
		if policy.FileSupported(member.path) {
			// An unreadable member reads as no content, which does not parse,
			// and a failed parse returns a nil document, which declares no name.
			content, _ := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
			format, _ := configdecode.FormatFor(member.path)
			unit[member.hostPath], _ = configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
		}
	}
	return unit
}

// besides returns the documents of the unit's other members.
func (unit parsedUnit) besides(member seedCandidate) []*configdecode.TransferDocument {
	var documents []*configdecode.TransferDocument
	for hostPath, document := range unit {
		if hostPath != member.hostPath {
			documents = append(documents, document)
		}
	}
	return documents
}

// uncopiedMember checks a unit member the transfer never copies and returns
// its parsed document, or its refusal text: it refuses the unit when the
// member holds a path the write-back holds fixed, since opencode2 would apply
// it beside the managed config; otherwise it is skipped.
func (run seedRun) uncopiedMember(
	policy readback.TransferPolicy, member seedCandidate, request readback.TransferRequest,
) (*configdecode.TransferDocument, string) {
	format, _ := configdecode.FormatFor(member.path)
	document, err := configdecode.ParseTransfer(format, request.Content, readback.MaxHashedBytes)
	if err != nil || holdsFixedGroup(policy, document.Root, nil) {
		return nil, readback.Render(member.hostPath, run.agentName, readback.TransferSeed,
			[]readback.TransferRefusal{readback.FileRefusal(readback.ReasonUnsupportedFile)})
	}
	return document, ""
}

// holdsFixedGroup reports whether any path in the tree is one the policy's
// write-back compares.
func holdsFixedGroup(policy readback.TransferPolicy, node *configdecode.TransferValue, keyPath []string) bool {
	for _, member := range node.Members {
		childPath := append(slices.Clone(keyPath), member.Key)
		if policy.Compare(childPath) != readback.CompareNone || holdsFixedGroup(policy, member.Value, childPath) {
			return true
		}
	}
	return false
}

// splitSpellingRefusal refuses the unit as ambiguous when the two spellings
// of one pair are split across its members.
func splitSpellingRefusal(policy readback.TransferPolicy, walked []transferredFile) string {
	for _, pair := range policy.SpellingPairs() {
		var first, second []string
		for _, file := range walked {
			if lookupPath(file.result.Original, strings.Split(pair[0], ".")) {
				first = append(first, file.hostPath)
			}
			if lookupPath(file.result.Original, strings.Split(pair[1], ".")) {
				second = append(second, file.hostPath)
			}
		}
		if len(first) > 0 && len(second) > 0 {
			return readback.Render(second[0], "", readback.TransferSeed,
				[]readback.TransferRefusal{readback.FileRefusal(readback.ReasonAmbiguousDocument)})
		}
	}
	return ""
}

// crossMemberResidue refuses the unit when a literal one member's transfer
// replaced by a secret still appears in another member's installed document:
// each walk checks only its own. The check reads decoded values, so an
// escaped character does not hide the literal.
func crossMemberResidue(walked []transferredFile) string {
	for _, source := range walked {
		for _, credential := range source.result.Credentials {
			for _, file := range walked {
				// An uncopied member installs no document, so it never matches.
				if readback.DocumentContains(file.result.Installed, credential.Value) {
					return readback.Render(file.hostPath, "", readback.TransferSeed,
						[]readback.TransferRefusal{readback.FileRefusal(readback.ReasonExcludedPath)})
				}
			}
		}
	}
	return ""
}

// splitProviderRefusal refuses the unit as ambiguous when two members declare
// the same provider: the harness merges them, so one member's baseURL would
// redirect the other's key away from the host its secret is scoped to.
func splitProviderRefusal(walked []transferredFile) string {
	declaredBy := map[string]string{}
	for _, file := range walked {
		for _, provider := range memberNames(file.result.Original, "provider") {
			// A document cannot name one provider twice, so a seen provider
			// comes from an earlier member.
			if _, seen := declaredBy[provider]; seen {
				return readback.Render(file.hostPath, "", readback.TransferSeed,
					[]readback.TransferRefusal{readback.FileRefusal(readback.ReasonAmbiguousDocument)})
			}
			declaredBy[provider] = file.hostPath
		}
	}
	return ""
}

// memberNames returns the member names of the document root's object member
// key.
func memberNames(document *configdecode.TransferDocument, key string) []string {
	var names []string
	for _, member := range document.Root.Members {
		if member.Key != key {
			continue
		}
		for _, child := range member.Value.Members {
			names = append(names, child.Key)
		}
	}
	return names
}

// lookupPath reports whether the member names lead from the document root to
// a value.
func lookupPath(document *configdecode.TransferDocument, names []string) bool {
	node := document.Root
	for _, name := range names {
		index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
			return member.Key == name
		})
		if index < 0 {
			return false
		}
		node = node.Members[index].Value
	}
	return true
}

// declaredSecrets are the secrets the user scopes declare, resolved the way
// the runtime resolves them.
type declaredSecrets struct {
	// hosts maps each declared name to its host scopes.
	hosts map[string][]string
	// literalPlaceholders names the declarations whose placeholder is
	// envsecret.PlaceholderFor(name), the only ones a ${NAME} reference reaches.
	literalPlaceholders map[string]bool
	// projectOwned names the secrets the project's env.secret.yaml declares:
	// it overrides any user-scope secret the seed writes.
	projectOwned map[string]bool
}

// declaredEnvVarHosts maps each secret the user scopes declare to its host
// scopes, resolved the way the runtime resolves it: every scope's legacy
// env.secret loads before every scope's env.secret.yaml, and a later one wins.
// A winner from the project scope, one that allows any host, or one limited to
// named header fields authorizes no reference, so its name is left out: which
// header a provider sends its key in is not known to the seed.
func declaredEnvVarHosts(paths configpaths.ConfigPaths, slug string) declaredSecrets {
	type declaration struct {
		spec    envsecret.SecretSpec
		project bool
		legacy  bool
	}
	effective := map[string]declaration{}
	scopes := configpaths.ConfigScopes(paths, slug)
	for _, legacy := range []bool{true, false} {
		for _, scope := range scopes {
			for name, spec := range scopeSecretSpecs(scope, legacy) {
				effective[name] = declaration{
					spec:    spec,
					project: scope.Kind == configpaths.ScopeProject,
					legacy:  legacy,
				}
			}
		}
	}
	declared := declaredSecrets{
		hosts: map[string][]string{}, literalPlaceholders: map[string]bool{}, projectOwned: map[string]bool{},
	}
	for _, name := range slices.Sorted(maps.Keys(effective)) {
		winner := effective[name]
		if winner.project {
			// The seed writes the per-slug env.secret.yaml, which only the
			// project's own env.secret.yaml outranks.
			declared.projectOwned[name] = !winner.legacy
			continue
		}
		if winner.spec.AllowAnyHostDangerous || len(winner.spec.HeaderFields) > 0 {
			continue
		}
		declared.hosts[name] = slices.DeleteFunc(append([]string{winner.spec.Host}, winner.spec.Hosts...),
			func(host string) bool { return host == "" })
		if winner.spec.Placeholder == envsecret.PlaceholderFor(name) {
			declared.literalPlaceholders[name] = true
		}
	}
	return declared
}

// scopeSecretSpecs reads one scope's legacy or YAML secret declarations; an
// unreadable or malformed file declares nothing, as at runtime.
func scopeSecretSpecs(scope configpaths.ConfigScope, legacy bool) map[string]envsecret.SecretSpec {
	if legacy {
		return envsecret.ParseSecretSpecLegacy(scope.EnvSecretFile(), termio.DiscardLogger())
	}
	return envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), termio.DiscardLogger())
}

// admitTransferred decides every installing member's bindings before the seed
// writes anything: a credential another member claims differently, one a user
// scope declares differently, or one whose name the project scope declares
// refuses the whole unit, and so does a dependency neither introduced nor
// declared.
func (run seedRun) admitTransferred(installs []transferredFile, declared declaredSecrets) ([]admittedTransfer, string) {
	var claimed []readback.Credential
	for _, file := range installs {
		claimed = append(claimed, file.result.Credentials...)
	}
	run.conflicted = conflictedSeedEnvVars(claimed)
	var admitted []admittedTransfer
	for _, file := range installs {
		introduced := map[string]bool{}
		for _, credential := range file.result.Credentials {
			if declared.projectOwned[credential.EnvVar] {
				return nil, file.hostPath + " (" + credential.EnvVar + " is declared in the project's env.secret.yaml, which overrides the seed's secret)"
			}
			introduced[credential.EnvVar] = true
		}
		for _, name := range file.result.Dependencies {
			if _, ok := declared.hosts[name]; !ok && !introduced[name] {
				return nil, file.hostPath + " (" + name + " is referenced but not declared)"
			}
		}
		newBindings, err := run.bindings(file.result.Credentials)
		if err != nil {
			return nil, file.hostPath + " (" + err.Error() + ")"
		}
		admitted = append(admitted, admittedTransfer{transferredFile: file, newBindings: newBindings})
	}
	return admitted, ""
}

// admittedTransfer is a transferred member whose bindings hold, with the
// secrets the seed writes for it.
type admittedTransfer struct {
	transferredFile

	newBindings []readback.Credential
}

// writeTransferSecrets writes a member's new secrets. It is a seam so a test
// can fail it after the unit was admitted.
var writeTransferSecrets = writeSeedSecrets

// writeManagedCopy writes one managed config copy. It is a seam so a test can
// fail a write after the rename.
var writeManagedCopy = atomicwrite.WriteFileMode

// removeManagedCopy removes a copy a failed install wrote. It is a seam so a
// test can fail the rollback.
var removeManagedCopy = os.Remove

// appendPatterns saves accepted patterns to the per-slug scope. It is a seam so
// a test can fail the save after the rename.
var appendPatterns = learnpatterns.Append

// existingCopies returns the managed unit members already in the per-slug
// agent config dir, whether or not the unit would write them: one that
// appeared while the offer was open is the user's, the seed never overwrites
// it, and the harness would merge it with what the seed writes. A dir it
// cannot list is returned itself, so the seed refuses rather than guess.
func (run seedRun) existingCopies(policy readback.TransferPolicy) []string {
	entries, err := os.ReadDir(run.targetDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []string{run.targetDir}
	}
	var existing []string
	for _, entry := range entries {
		if policy.FileSupported(entry.Name()) {
			existing = append(existing, filepath.Join(run.targetDir, entry.Name()))
		}
	}
	return existing
}

func (run seedRun) managedTarget(file admittedTransfer) string {
	return filepath.Join(run.targetDir, filepath.Base(file.hostPath))
}

// installOutcome is what installTransferred did: the secrets it migrated and
// what a failed install's rollback could not undo.
type installOutcome struct {
	migrated int
	// leftoverCopies are managed copies the install wrote and could not remove.
	leftoverCopies []string
	// unrestoredSecretFile is the secret file the rollback could not restore,
	// empty when it was restored or never written.
	unrestoredSecretFile string
	// unconfirmed are the files an install wrote whose durability could not be
	// confirmed: each is in place, so it is reported, never rolled back.
	unconfirmed []string
}

// installed reports whether a write's content is in place, recording path as
// unconfirmed when only a durability step after the rename failed.
func (o *installOutcome) installed(path string, err error) bool {
	if err == nil {
		// A later write that is confirmed supersedes an earlier unconfirmed one.
		o.unconfirmed = slices.DeleteFunc(o.unconfirmed, func(unconfirmed string) bool { return unconfirmed == path })
		return true
	}
	if errors.Is(err, atomicwrite.ErrInstalled) {
		if !slices.Contains(o.unconfirmed, path) {
			o.unconfirmed = append(o.unconfirmed, path)
		}
		return true
	}
	return false
}

// errPatternsUnsaved fails an install whose accepted patterns could not be saved.
var errPatternsUnsaved = errors.New("the accepted patterns could not be saved")

// writesSecrets reports whether installing admitted writes a secret.
func writesSecrets(admitted []admittedTransfer) bool {
	return slices.ContainsFunc(admitted, func(file admittedTransfer) bool { return len(file.newBindings) > 0 })
}

// secretFile is the per-slug env.secret.yaml the install writes.
func (run seedRun) secretFile() string {
	return filepath.Join(run.scopeDir, configpaths.EnvSecretFileName+".yaml")
}

// secretFileIsLink reports whether the secret file is a symbolic link, dangling
// or not: its target may be shared with another repository, whose seed the
// slug lock does not serialize, so a snapshot restore could undo that seed.
func (run seedRun) secretFileIsLink() bool {
	info, err := os.Lstat(run.secretFile())
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// installTransferred writes every admitted member's new secrets, then every
// managed copy, then the unit's accepted patterns. It snapshots the secret file, under the config read bound,
// only when it writes a secret. A failure removes the copies this call wrote
// and restores the secret file as it was, so the unit installs whole or not at
// all and a failed seed leaves no declaration behind; the outcome names what
// that rollback could not undo.
func (run seedRun) installTransferred(admitted []admittedTransfer, unit *transferUnit) (installOutcome, error) {
	var outcome installOutcome
	var secrets *fileSnapshot
	if writesSecrets(admitted) {
		snapshot, err := snapshotFile(run.secretFile())
		if err != nil {
			return installOutcome{}, err
		}
		secrets = snapshot
	}
	var written []string
	rollBack := func(cause error) (installOutcome, error) {
		leftoverCopies, unrestoredSecretFile := run.rollBack(written, secrets)
		// A rolled-back write is no longer in place, so none is unconfirmed.
		return installOutcome{
			migrated: 0, leftoverCopies: leftoverCopies, unrestoredSecretFile: unrestoredSecretFile, unconfirmed: nil,
		}, cause
	}
	for _, file := range admitted {
		for _, credential := range file.newBindings {
			// One secret per write, so a write already in place never stops
			// the next one.
			err := writeTransferSecrets(run.scopeDir, []readback.Credential{credential})
			if !outcome.installed(secrets.path, err) {
				return rollBack(err)
			}
		}
		outcome.migrated += len(file.result.Credentials)
	}
	for _, file := range admitted {
		target := run.managedTarget(file)
		err := writeManagedCopy(target, file.result.Content, managedConfigMode)
		if !outcome.installed(target, err) {
			// gomutants:disable-next-line ERRORF_WRAP reason="the caller reports a failed install by its files and never reads the cause"
			return rollBack(fmt.Errorf("write managed config %s: %w", file.path, err))
		}
		written = append(written, target)
	}
	if !run.saveAcceptedPatterns(unit) {
		return rollBack(errPatternsUnsaved)
	}
	return outcome, nil
}

// rollBack removes the copies a failed install wrote and, when the install
// writes secrets, restores the secret file from its snapshot. It returns the
// copies it could not remove and the secret file it could not restore, which
// may hold the user's own declarations and is never offered for removal.
func (run seedRun) rollBack(written []string, secrets *fileSnapshot) ([]string, string) {
	var leftoverCopies []string
	for _, path := range written {
		if ignoreError(removeManagedCopy(path), os.ErrNotExist) != nil {
			leftoverCopies = append(leftoverCopies, path)
		}
	}
	if secrets != nil && secrets.restore() != nil {
		return leftoverCopies, secrets.path
	}
	return leftoverCopies, ""
}

// fileSnapshot is a file's content and mode before the seed wrote it, or its
// absence.
type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

func snapshotFile(path string) (*fileSnapshot, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="restore removes a file that did not exist, so its mode is never read"
		return &fileSnapshot{path: path, existed: false, data: nil, mode: 0}, nil
	}
	// gomutants:disable-next-line BRANCH_IF reason="a path stat cannot read, the read cannot open either, and it fails with the same error"
	if err != nil {
		return nil, fmt.Errorf("read %s before the seed writes it: %w", path, err)
	}
	data, err := configread.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s before the seed writes it: %w", path, err)
	}
	return &fileSnapshot{path: path, existed: true, data: data, mode: info.Mode().Perm()}, nil
}

// restore puts the file back as the snapshot found it.
func (s fileSnapshot) restore() error {
	if !s.existed {
		return ignoreError(removeManagedCopy(s.path), os.ErrNotExist)
	}
	return ignoreError(atomicwrite.WriteFileMode(s.path, s.data, s.mode), atomicwrite.ErrInstalled)
}

// ignoreError returns err unless it is ignored: a copy already gone needs no
// removal, and a write whose only failure followed the rename is in place.
func ignoreError(err, ignored error) error {
	if errors.Is(err, ignored) {
		return nil
	}
	return err
}

// emptyTransferResult is the result of a member no walk produced.
func emptyTransferResult() readback.TransferResult {
	//exhaustruct:ignore // no walk ran, so every field is empty
	return readback.TransferResult{}
}
