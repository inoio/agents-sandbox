package firstrun

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// DeclareOffer asks the user to authorize the unreviewed paths that refused
// one host file, so the next walk can transfer them.
type DeclareOffer struct {
	Agent    string
	HostPath string
	// Paths are display-only: the declarable refusals' rendered locations,
	// e.g. ["mcp", "<key 1>"]. Use Pattern for the pattern to append.
	Paths   [][]string
	decoded []transfer.DeclarablePath
	// HeaderSecrets are the header tokens that accepting the offer stores as
	// secrets, from every member of the unit.
	HeaderSecrets []transfer.HeaderSecret
}

// Pattern returns the dot-joined key pattern the Paths entry at index would
// append, built from the decoded path; a container's pattern also names its
// descendants. ok is false for an out-of-range index and for a path with a
// key no pattern can spell (keypattern.Nameable), such as one holding "/".
func (o DeclareOffer) Pattern(index int) (string, bool) {
	if index < 0 || index >= len(o.decoded) {
		return "", false
	}
	declarable := o.decoded[index]
	if slices.ContainsFunc(declarable.Path, func(key string) bool { return !keypattern.Nameable(key) }) {
		return "", false
	}
	pattern := strings.Join(declarable.Path, ".")
	if declarable.Container {
		pattern += ".**"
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
	// OnLockWait is called once before the seed waits for the per-slug lock
	// another launcher holds, which a learn review may hold across its prompt;
	// nil waits silently.
	OnLockWait func()
	// OmitEntries offers to leave out whole entries (MCP servers, the formatter table) that refuse
	// an otherwise importable file, and reports whether the user accepted. nil
	// is non-interactive: nothing is left out.
	OmitEntries func(OmitOffer) bool
	// SelectHooks offers to import the hooks that can run in the sandbox and
	// leave out the rest. It returns those of the offer's Runnable the user
	// selected, and whether the user accepted; accepting also authorizes the
	// hooks path. Accepting none of a non-empty Runnable counts as declining.
	// nil is non-interactive: hooks are not split.
	SelectHooks func(HookOffer) ([]transfer.Hook, bool)
	// ImportNodeHooks is told the selected hooks that need node, which the
	// default image lacks, and reports whether to import them. nil imports them.
	ImportNodeHooks func(hooks []transfer.Hook) bool
	// CreateSecrets offers to create the secrets the config's {env:NAME}
	// references lack, each filled from the host environment variable of that
	// name, and reports whether the user accepted. nil is non-interactive: no
	// secret is created.
	CreateSecrets func(SecretOffer) bool
	// SelectPlugin asks whether to import or leave out one plugin entry. nil is
	// non-interactive: plugin lists are not split.
	SelectPlugin func(PluginOffer) PluginDecision
	// LookupEnv reads a host environment variable; nil reads the process's.
	LookupEnv func(name string) (string, bool)
}

// transferredFile is one transfer-unit member after its walk.
type transferredFile struct {
	seedCandidate

	result transfer.TransferResult
	// copied is false for a member the transfer never installs (config.json).
	copied bool
}

// transferUnit is the outcome of the strict seed's unit pass.
type transferUnit struct {
	declared     envsecret.TransferDeclarations
	installs     []transferredFile
	refusals     []string
	undeclarable int
	unsaved      bool
	// unconfirmed is true when the accepted patterns were saved but the save
	// could not be confirmed durable.
	unconfirmed bool
	// checkedOnly holds the members checked but never copied (config.json).
	checkedOnly []string
	// droppedState names the harness's own state the walk removed from a unit
	// that passed.
	droppedState []string
	// acceptedPatterns are the offered patterns the installs rely on; they are
	// saved only once the unit's bindings and destinations are admitted.
	acceptedPatterns []string
}

// declarations is what the declare offers produced before the seed takes its
// lock: the patterns the user accepted.
type declarations struct {
	// omit are the entries the accepted offers leave out, per host file;
	// omitted names them with their rendered locations.
	omit    map[string][]transfer.OmitEntry
	omitted []omittedEntry
	// hooks are the hooks the user agreed to import, per host file;
	// leftOutHooks names those that cannot run.
	hooks        map[string]hookSelection
	leftOutHooks []transfer.Hook
	// declinedHooks marks the host files whose hooks the user turned down: no
	// later question may authorize them.
	declinedHooks map[string]bool
	// plugins pin the plugin lists reviewed and name the entries to leave out,
	// per host file; leftOutPlugins names those.
	plugins        map[string]transfer.PluginSelection
	leftOutPlugins []string
	// refusingPlugins names the plugins the user kept when the unit would
	// import without them but not with them.
	refusingPlugins []string
	// stoppedAtPlugin names the plugin the user neither imported nor left out,
	// which refuses the unit.
	stoppedAtPlugin string
	// scripts are those the accepted hooks call.
	scripts []string
	// nodeHooks are the accepted hooks that need node.
	nodeHooks []transfer.Hook
	// created are the secrets the accepted offer names; their values are read
	// from the host environment under the lock.
	created []transfer.MissingSecret
	// headerSecrets are the header tokens the accepted offers named.
	headerSecrets []transfer.HeaderSecret
	raw           []string
	patterns      []keypattern.Pattern
	undeclarable  int
}

// collectDeclarations walks every member once and runs the declare offer for
// each whose every refusal is an unreviewed path. It writes nothing: the seed
// revalidates the accepted patterns under its lock.
func (run seedRun) collectDeclarations(
	policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) declarations {
	var collected declarations
	declared := envsecret.DeclaredForTransfer(run.paths, run.slug)
	// The secrets come first: a reference that lacks one refuses with the
	// unreviewed paths, which would hide their declare offer.
	if opts.CreateSecrets != nil {
		collected.created = run.offerMissingSecrets(policy, members, opts.Patterns, declared, opts)
	}
	run.offerLaterDeclarations(&collected, policy, members, opts)
	return collected
}

// offerLaterDeclarations runs the omission and declare offers on top of the
// secrets already in collected.created.
func (run seedRun) offerLaterDeclarations(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) {
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), collected.created)
	if opts.SelectHooks != nil {
		run.offerHooks(collected, policy, members, opts)
	}
	run.hooks = collected.hooks
	if opts.SelectPlugin != nil {
		run.offerPlugins(collected, policy, members, declared, opts)
	}
	run.plugins = collected.plugins
	if collected.stoppedAtPlugin != "" || len(collected.refusingPlugins) > 0 {
		// No later answer could make the unit import.
		return
	}
	if opts.OmitEntries != nil {
		collected.omit, collected.omitted = run.offerOmissions(policy, members, declared, opts)
		run.omit = collected.omit
	}
	if opts.Declare != nil {
		run.offerDeclarations(collected, policy, members, declared, opts)
	}
}

// offerDeclarations runs the declare offer for each member whose every refusal
// is an unreviewed path and records what the user accepted in collected.
func (run seedRun) offerDeclarations(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate,
	declared envsecret.TransferDeclarations, opts SeedOptions,
) {
	for _, member := range members {
		// A passing or unreadable member has no declarable refusal, so the
		// offer below skips it.
		file := run.transferMember(
			policy, members, member, slices.Concat(opts.Patterns, collected.patterns), declared)
		if refusesOverPlugins(policy, file) {
			continue
		}
		offer, offered, undeclarable, ok := run.declareOffer(file)
		collected.undeclarable += undeclarable
		if !ok || collected.declinedHooks[member.hostPath] && declaresHooks(file) {
			continue
		}
		patterns := slices.Concat(opts.Patterns, collected.patterns)
		for _, candidate := range offered {
			compiled, _ := keypattern.Compile(candidate.pattern)
			patterns = append(patterns, compiled)
		}
		offer.HeaderSecrets = run.headerSecrets(policy, members, patterns, declared)
		raw, accepted := opts.Declare(offer)
		if !accepted {
			continue
		}
		collected.headerSecrets = append(collected.headerSecrets, offer.HeaderSecrets...)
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
		}
	}
}

// dryRunInstall reports what the seed would install, and whether it would, if
// the user accepted every offer after decl: the same offers, unit walk,
// admission, secret creation, and preconditions as the real run, with nothing
// written.
func (run seedRun) dryRunInstall(
	policy transfer.TransferPolicy, members []seedCandidate, decl declarations, opts SeedOptions,
) ([]admittedTransfer, bool) {
	snippets, err := run.reopenedSetupSnippets(policy)
	if err != nil {
		return nil, false
	}
	run.offerLaterDeclarations(&decl, policy, members, acceptEveryLaterOffer(opts))
	unit := run.transferSeedUnit(policy, members, opts.Patterns, decl)
	if len(unit.refusals) > 0 || setupSnippetConflict(policy, snippets, installedDocuments(unit.installs)) != nil {
		return nil, false
	}
	admitted, unbound := run.admitTransferred(unit.installs, unit.declared)
	_, refusal := run.addCreatedSecrets(decl.created, admitted, unit.declared)
	return admitted, unbound == "" && refusal == "" && run.installPreconditionsHold(policy, admitted)
}

// reopenedSetupSnippets reads the existing agent config files a reopened setup
// would join, the way the seed does under its lock, so the dry run refuses an
// overlap before any offer. It is nil outside a reopened setup.
func (run seedRun) reopenedSetupSnippets(policy transfer.TransferPolicy) ([]string, error) {
	if !run.reopenSetup {
		return nil, nil
	}
	return setupSeedSnippets(run.profile, configpaths.ConfigScopes(run.paths, run.slug), policy)
}

// acceptEveryLaterOffer answers the plugin, omission and declare offers the way
// a user who accepts all of them would, and makes no secret offer.
func acceptEveryLaterOffer(opts SeedOptions) SeedOptions {
	// No policy offers both secrets and hooks, so a dry run selects none.
	opts.CreateSecrets, opts.SelectHooks = nil, nil
	if opts.SelectPlugin != nil {
		opts.SelectPlugin = leaveOutPlugin
	}
	if opts.OmitEntries != nil {
		opts.OmitEntries = func(OmitOffer) bool { return true }
	}
	if opts.Declare != nil {
		opts.Declare = func(offer DeclareOffer) ([]string, bool) {
			var patterns []string
			for index := range offer.Paths {
				if pattern, ok := offer.Pattern(index); ok {
					patterns = append(patterns, pattern)
				}
			}
			return patterns, true
		}
	}
	return opts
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
	offer := DeclareOffer{
		Agent:         run.agentName,
		HostPath:      file.hostPath,
		Paths:         nil,
		decoded:       file.result.Declarable,
		HeaderSecrets: nil,
	}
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
// what installs: every member or none. It records the accepted patterns for
// the install to save.
func (run seedRun) transferSeedUnit(
	policy transfer.TransferPolicy, members []seedCandidate, loaded []keypattern.Pattern, decl declarations,
) transferUnit {
	run.omit, run.hooks, run.plugins = decl.omit, decl.hooks, decl.plugins
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), decl.created)
	unit := transferUnit{
		declared: declared, installs: nil, refusals: nil, undeclarable: decl.undeclarable,
		unsaved: false, unconfirmed: false, checkedOnly: nil, droppedState: nil, acceptedPatterns: nil,
	}
	if decl.stoppedAtPlugin != "" {
		unit.refusals = append(unit.refusals, fmt.Sprintf(
			"The import stopped at the plugin `%s`, which you neither imported nor left out.", decl.stoppedAtPlugin))
	}
	patterns := slices.Concat(loaded, decl.patterns)
	var walked []transferredFile
	var kept transfer.UnitWalk
	results := run.walkSeedUnit(policy, members, patterns, declared)
	for _, result := range results {
		if result.refusal != "" {
			unit.refusals = append(unit.refusals, result.refusal)
			continue
		}
		walked = append(walked, result.file)
		kept.Members = append(kept.Members, result.walked)
	}
	unit.refusals = append(unit.refusals, crossMemberRefusals(policy, walked, kept, decl)...)
	if len(unit.refusals) > 0 {
		if len(decl.refusingPlugins) > 0 && !changedSinceQuestions(results) {
			unit.refusals = append([]string{fmt.Sprintf(
				"The plugins you kept (`%s`) are one reason the import does not work. "+
					"Run it again and leave them out.", strings.Join(decl.refusingPlugins, "`, `"))}, unit.refusals...)
		}
		consequence := "No part of this config unit was imported, including any otherwise eligible settings. " +
			"Existing managed config and secrets are unchanged."
		var eligible []string
		for _, file := range walked {
			if file.copied {
				eligible = append(eligible, "`"+filepath.Base(file.path)+"`")
			}
		}
		if len(eligible) > 0 {
			consequence = "No part of this config unit was imported, including otherwise eligible settings in " +
				strings.Join(eligible, ", ") + ". Existing managed config and secrets are unchanged."
		}
		unit.refusals[0] += " " + consequence + fmt.Sprintf(
			" Configure the settings you want manually in the per-slug agent config at `%s`. "+
				"If a config override replaces it, edit the config your agent actually uses.", run.targetDir)
		return unit
	}
	for _, file := range walked {
		unit.droppedState = append(unit.droppedState, droppedState(file.result)...)
		switch {
		case !file.copied:
			unit.checkedOnly = append(unit.checkedOnly, file.hostPath)
		case len(file.result.Content) != 0:
			// A TOML file that held only state and hooks has nothing left to copy.
			unit.installs = append(unit.installs, file)
		}
	}
	if len(unit.installs) > 0 {
		// A pattern no copy installs under would authorize nothing yet.
		unit.acceptedPatterns = decl.raw
	}
	return unit
}

// droppedState names the state a member's walk removed.
func droppedState(result transfer.TransferResult) []string {
	var names []string
	for _, path := range result.DroppedState {
		names = append(names, strings.Join(path, "."))
	}
	return names
}

// changedSinceQuestions reports whether a member refuses because a setting the
// questions covered changed after them.
func changedSinceQuestions(results []seedMemberWalk) bool {
	return slices.ContainsFunc(results, func(result seedMemberWalk) bool {
		return slices.ContainsFunc(result.file.result.Refusals, func(refusal transfer.TransferRefusal) bool {
			return refusal.Reason == transfer.ReasonOmittedEntryChanged
		})
	})
}

// seedMemberWalk is one member's outcome of the unit walk.
type seedMemberWalk struct {
	file transferredFile
	// walked is the shared walk's member; zero for a member that was unreadable.
	walked transfer.WalkedMember
	// refusal is the member's rendered refusal text, empty when it passes.
	refusal string
}

// walkSeedUnit reads every member and walks the unit through the shared unit
// walk, once, with the loaded and accepted patterns. A member the transfer does
// not copy (config.json) passes only while it holds no path the write-back would
// hold fixed; an unreadable or over-cap member refuses on its own.
func (run seedRun) walkSeedUnit(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations,
) []seedMemberWalk {
	results := make([]seedMemberWalk, len(members))
	var files []transfer.UnitFile
	var readable []int
	for index, member := range members {
		results[index].file = transferredFile{seedCandidate: member, result: emptyTransferResult(), copied: false}
		content, ok := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
		if !ok {
			// gomutants:disable-next-line RETURN_ZERO reason="an unreadable member's empty result has nothing a unit check reads"
			results[index].refusal = fmt.Sprintf(
				"Did not copy `%s`: it is unreadable or over the %d-byte cap.",
				member.hostPath,
				readback.MaxHashedBytes,
			)
			continue
		}
		// The host path names the member: the relative path is not unique, and
		// the policy reads only its base name.
		files = append(files, transfer.UnitFile{Path: member.hostPath, Content: content})
		readable = append(readable, index)
	}
	walk := transfer.WalkUnit(transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed, Files: files,
		Shared: transfer.TransferRequest{
			Path: "", Content: nil, Policy: nil, Direction: transfer.TransferSeed, UserPatterns: patterns,
			DeclaredEnvVars: declared.Hosts, HeaderScopes: declared.HeaderBound,
			LiteralPlaceholders: declared.LiteralPlaceholders, UnitDocuments: nil, Omit: nil,
			OmitPaths: omittedPaths(run.omit), PruneHooks: "", KeptHooks: nil,
			HookScripts:  run.hookScripts.check,
			PrunePlugins: transfer.PluginSelection{Fingerprint: "", Left: nil},
		},
		Adjust: func(position int, request *transfer.TransferRequest) {
			request.Omit = run.omit[members[readable[position]].hostPath]
			selection := run.hooks[members[readable[position]].hostPath]
			request.PruneHooks, request.KeptHooks = selection.fingerprint, selection.kept
			request.PrunePlugins = run.plugins[members[readable[position]].hostPath]
		},
	})
	for position, walked := range walk.Members {
		index := readable[position]
		results[index].walked = walked
		hostPath := members[index].hostPath
		if walked.Copied {
			results[index].file.result = walked.Result
			results[index].file.copied = true
			results[index].refusal = transfer.Render(
				hostPath,
				run.agentName,
				transfer.TransferSeed,
				walked.Result.Refusals,
			)
			continue
		}
		if walked.Refusal != nil {
			results[index].refusal = transfer.Render(
				hostPath, run.agentName, transfer.TransferSeed, []transfer.TransferRefusal{walked.Refusal.Refusal})
		}
	}
	return results
}

// transferMember returns one member's outcome of the unit walk.
func (run seedRun) transferMember(
	policy transfer.TransferPolicy, members []seedCandidate, member seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations,
) transferredFile {
	index := slices.IndexFunc(
		members,
		func(candidate seedCandidate) bool { return candidate.hostPath == member.hostPath },
	)
	return run.walkSeedUnit(policy, members, patterns, declared)[index].file
}

// unitShapeRefusals refuses the unit the way the write-back does, through the
// same transfer entry points: a setting split across members (a member the
// transfer never copies takes part), then any overlap among the copied ones.
func unitShapeRefusals(policy transfer.TransferPolicy, kept transfer.UnitWalk) []string {
	var refusals []string
	split := transfer.SplitRefusal(policy, kept.Documents())
	if split != nil {
		refusals = append(refusals, renderUnitRefusal(policy.Name(), split))
	}
	if _, refusal := transfer.MergeUnit(policy, kept.Originals()); refusal != nil {
		// The merge repeats a split the first check already named, possibly
		// against another member.
		if split == nil || split.Refusal.Reason != refusal.Refusal.Reason {
			refusals = append(refusals, renderUnitRefusal(policy.Name(), refusal))
		}
	}
	return refusals
}

func renderUnitRefusal(agentName string, refusal *transfer.UnitRefusal) string {
	return transfer.Render(
		refusal.File,
		agentName,
		transfer.TransferSeed,
		[]transfer.TransferRefusal{refusal.Refusal},
	)
}

// crossMemberRefusals are the refusals that only the walked members together
// show: a setting split across them, a token the dialog did not name, and
// residue one member leaves for another.
func crossMemberRefusals(
	policy transfer.TransferPolicy, walked []transferredFile, kept transfer.UnitWalk, decl declarations,
) []string {
	refusals := unitShapeRefusals(policy, kept)
	residue := ""
	if refusal := kept.Residue(); refusal != nil {
		residue = renderUnitRefusal(policy.Name(), refusal)
	}
	for _, refusal := range []string{unofferedHeaderSecretRefusal(walked, decl), residue} {
		if refusal != "" {
			refusals = append(refusals, refusal)
		}
	}
	return refusals
}

// emptyTransferResult is the result of a member no walk produced.
func emptyTransferResult() transfer.TransferResult {
	//exhaustruct:ignore // no walk ran, so every field is empty
	return transfer.TransferResult{}
}
