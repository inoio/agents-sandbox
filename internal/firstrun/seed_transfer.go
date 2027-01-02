package firstrun

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// SeedOptions are the user path tier the seed applies and its questions.
type SeedOptions struct {
	Patterns []keypattern.Pattern
	// ChooseSettings shows the import summary of the config unit and returns
	// what the user chose. nil is non-interactive: the unit is imported only when
	// every setting is recommended for taking over.
	ChooseSettings func(SummaryOffer) SummaryAnswer
	// OnLockWait is called once before the seed waits for the per-slug lock
	// another launcher holds, which a learn review may hold across its prompt;
	// nil waits silently.
	OnLockWait func()
	// SelectHooks offers to import the hooks that can run in the sandbox and
	// leave out the rest. It returns those of the offer's Runnable the user
	// selected, and whether the user accepted; accepting also authorizes the
	// hooks path. Accepting none of a non-empty Runnable counts as declining.
	// nil is non-interactive: hooks are not split.
	SelectHooks func(HookOffer) ([]transfer.Hook, bool)
	// SelectCommands offers to import the local MCP server commands that can
	// run in the sandbox. It returns those of the offer's Runnable selected and
	// whether the user accepted; accepting none of a non-empty Runnable counts
	// as declining. nil is non-interactive: commands are not split.
	SelectCommands func(CommandOffer) ([]transfer.Command, bool)
	// ImportNodeHooks is told the selected hooks that need node, which the
	// default image lacks, and reports whether to import them. nil imports them.
	ImportNodeHooks func(hooks []transfer.Hook) bool
	// ImportNodeSettings is the same for the settings taken over that need node,
	// each named with its command; false leaves them out. nil imports them.
	ImportNodeSettings func(settings []string) bool
	// CreateSecrets offers to create the secrets the config's references
	// ({env:NAME}, codex's env_key or bearer_token_env_var) lack, each filled
	// from the host environment variable of that name, and reports whether the
	// user accepted. nil is non-interactive: no secret is created.
	CreateSecrets func(SecretOffer) bool
	// SelectPlugin asks whether to import or leave out one plugin entry. nil is
	// non-interactive: plugin lists are not split.
	SelectPlugin func(PluginOffer) PluginDecision
	// ImportSkill asks whether to copy one skill that holds more than Markdown.
	// nil is non-interactive: no such skill is copied.
	ImportSkill func(SkillOffer) bool
	// LookupEnv reads a host environment variable; nil reads the process's.
	LookupEnv func(name string) (string, bool)
}

// transferredFile is one transfer-unit member after its walk.
type transferredFile struct {
	seedCandidate

	result transfer.TransferResult
	// copied is false for a member the transfer never installs.
	copied bool
}

// transferUnit is the outcome of the strict seed's unit pass.
type transferUnit struct {
	declared envsecret.TransferDeclarations
	installs []transferredFile
	refusals []string
	unsaved  bool
	// unconfirmed is true when the accepted patterns were saved but the save
	// could not be confirmed durable.
	unconfirmed bool
	// checkedOnly holds the members checked but never copied.
	checkedOnly []string
	// droppedState names the harness's own state the walk removed from a unit
	// that passed.
	droppedState []string
	// acceptedPatterns are the offered patterns the installs rely on; they are
	// saved only once the unit's bindings and destinations are admitted.
	acceptedPatterns []string
}

// declarations is what the questions produced before the seed takes its
// lock.
type declarations struct {
	// leftOut are the settings the import summary leaves out, per host file, and
	// leftOutNames what the report calls them.
	leftOut      map[string][][]string
	leftOutNames []string
	// leftOutReasons says per summary index why the setting is left out.
	leftOutReasons map[int]string
	// leftOutSettings, leftOutCommands, leftOutHookParts and leftOutPluginParts
	// are what stays on the host, each with its reason and host file.
	leftOutSettings    []NotImported
	leftOutCommands    []NotImported
	leftOutHookParts   []NotImported
	leftOutPluginParts []NotImported
	// walkRefusals says per summary index what the review's own pass refused
	// and what it left unfound beside the left-out set: a setting left out on
	// the answer's words is recomputed beside what remains, which drops its
	// own refusal, so the record keeps the walk's reason from the pass with it.
	walkRefusals []string
	// seen fingerprints the unit's files as the questions read them, nil when the
	// import stopped before the settings.
	seen map[string][sha256.Size]byte
	// existingCopy is a managed copy that kept the settings from being asked
	// about, empty when there was none.
	existingCopy string
	// importNothing is true when the user chose to import nothing.
	importNothing bool
	// refusal is why the unit is not imported without asking the user.
	refusal string
	// hooks are the hooks the user agreed to import, per host file;
	// leftOutHooks names those that cannot run.
	hooks        map[string]hookSelection
	leftOutHooks []transfer.Hook
	// plugins pin the plugin lists reviewed and name the entries to leave out,
	// per host file; leftOutPlugins names those.
	plugins        map[string]transfer.PluginSelection
	leftOutPlugins []string
	// commands pin the MCP command entries reviewed and name the ones to leave
	// out, per host file; askedCommands are the exact paths the command
	// question decided.
	commands            map[string]transfer.CommandSelection
	askedCommands       map[string][][]string
	unconsentedCommands bool
	// dryRun marks the synthetic dry-run answers, which ask no command offer.
	dryRun bool
	// askedPlugins are the plugin lists asked about, per host file.
	askedPlugins map[string][]string
	// refusingPlugins names the plugins the user kept when the unit would
	// import without them but not with them.
	refusingPlugins []string
	// stoppedAtPlugin names the plugin the user neither imported nor left out,
	// which refuses the unit.
	stoppedAtPlugin string
	// scripts are those the accepted hooks and programs call.
	scripts []string
	// nodeHooks are the accepted hooks that need node.
	nodeHooks []transfer.Hook
	// nodeSettings names the settings taken over that need node.
	nodeSettings []string
	// created are the secrets the accepted offer names; their values are read
	// from the host environment under the lock.
	created []transfer.MissingSecret
	// unitRefusals refuse the unit as a whole, so no summary was shown.
	unitRefusals []transfer.UnitRefusal
	// headerSecrets are the header tokens the summary named.
	headerSecrets []transfer.HeaderSecret
	// plainTextApprovals approve the exact occurrences the summary approved to
	// copy as plain text.
	plainTextApprovals []transfer.PlainTextOccurrence
	// plainTextDeclined is true when the user left out a setting whose value
	// collides with a credential.
	plainTextDeclined bool
	raw               []string
	patterns          []keypattern.Pattern
}

// authorize accepts the unreviewed path pattern raw for this import.
func (collected *declarations) authorize(raw ...string) {
	for _, pattern := range raw {
		if slices.Contains(collected.raw, pattern) {
			continue
		}
		// Callers pass patterns built from nameable paths and list keys.
		compiled, _ := keypattern.Compile(pattern)
		collected.raw = append(collected.raw, pattern)
		collected.patterns = append(collected.patterns, compiled)
	}
}

// collectDeclarations asks the seed's questions. It writes nothing: the seed
// revalidates what was accepted under its lock.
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

// offerLaterDeclarations asks about hooks, plugins, and settings on top of the
// secrets already in collected.created.
func (run seedRun) offerLaterDeclarations(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) {
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), collected.created)
	if opts.SelectHooks != nil {
		run.offerHooks(collected, policy, members, opts)
	}
	run.hooks = collected.hooks
	// A dry run after the plugin question keeps the answers it carries.
	if opts.SelectPlugin != nil && collected.plugins == nil {
		run.offerPlugins(collected, policy, members, declared, opts)
	}
	run.plugins = collected.plugins
	if collected.importNothing || collected.stoppedAtPlugin != "" || len(collected.refusingPlugins) > 0 {
		// No later answer could make the unit import.
		return
	}
	if opts.SelectCommands != nil {
		run.offerCommands(collected, policy, members, opts)
	} else if !collected.dryRun && collected.commands == nil {
		run.noteUnconsentedCommands(collected, policy, members, opts)
	}
	run.commands = collected.commands
	run.offerSettings(collected, policy, members, declared, opts)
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
	decl.dryRun = true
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
	return setupSeedSnippets(run.profile, configpaths.ConfigScopesWithGroups(run.paths, run.slug), policy)
}

// acceptEveryLaterOffer answers the plugin and settings offers the way a user
// who accepts all of them would, and makes no secret offer.
func acceptEveryLaterOffer(opts SeedOptions) SeedOptions {
	// Hooks imported apart from the config (codex) are chosen before the dry
	// run, and no policy whose hooks travel in the config offers secrets.
	opts.CreateSecrets, opts.SelectHooks, opts.SelectCommands, opts.ImportNodeSettings = nil, nil, nil, nil
	if opts.SelectPlugin != nil {
		opts.SelectPlugin = leaveOutPlugin
	}
	if opts.ChooseSettings != nil {
		opts.ChooseSettings = approveEveryPlainTextCollision
	}
	return opts
}

// transferSeedUnit walks every member of the harness's transfer unit through
// the strict transfer with the loaded and the accepted patterns, and returns
// what installs: every member or none. It records the accepted patterns for
// the install to save.
func (run seedRun) transferSeedUnit(
	policy transfer.TransferPolicy, members []seedCandidate, loaded []keypattern.Pattern, decl declarations,
) transferUnit {
	run.leftOut, run.hooks, run.plugins, run.commands = decl.leftOut, decl.hooks, decl.plugins, decl.commands
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), decl.created)
	unit := transferUnit{
		declared: declared, installs: nil, refusals: nil,
		unsaved: false, unconfirmed: false, checkedOnly: nil, droppedState: nil, acceptedPatterns: nil,
	}
	if decl.importNothing {
		// gomutants:disable-next-line RETURN_ZERO reason="with nothing to install, nothing reads the unit's declarations"
		return unit
	}
	if decl.stoppedAtPlugin != "" {
		unit.refusals = append(unit.refusals, fmt.Sprintf(
			"The import stopped at the plugin `%s`, which you neither imported nor left out.", decl.stoppedAtPlugin))
	}
	patterns := slices.Concat(loaded, decl.patterns)
	var walked []transferredFile
	var kept transfer.UnitWalk
	results := run.walkSeedUnit(policy, members, patterns, declared, decl.plainTextApprovals)
	for _, result := range results {
		if result.refusal != "" {
			unit.refusals = append(unit.refusals, result.refusal)
			continue
		}
		walked = append(walked, result.file)
		kept.Members = append(kept.Members, result.walked)
	}
	kept = kept.WithPlainTextApprovals(decl.plainTextApprovals).WithPolicy(policy)
	unit.refusals = append(unit.refusals, crossMemberRefusals(policy, walked, kept, decl)...)
	unit.refusals = append(summaryRefusals(policy.Name(), decl, results, unit.refusals), unit.refusals...)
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
	run.collectInstalls(walked, &unit)
	if len(unit.installs) > 0 {
		// A pattern no copy installs under would authorize nothing yet.
		unit.acceptedPatterns = decl.raw
	}
	return unit
}

// collectInstalls records what each walked member contributes to the unit.
func (run seedRun) collectInstalls(walked []transferredFile, unit *transferUnit) {
	for _, file := range walked {
		unit.droppedState = append(unit.droppedState, droppedState(file.result)...)
		switch {
		case !file.copied:
			unit.checkedOnly = append(unit.checkedOnly, file.hostPath)
		case len(file.result.Content) != 0 && !emptyClaudeMCPProjection(run.agentName, file):
			// A TOML file that held only state and hooks, or a claude-code
			// projection whose servers all stayed on the host, has nothing
			// left to copy.
			unit.installs = append(unit.installs, file)
		}
	}
}

// emptyClaudeMCPProjection reports whether the member is claude-code's
// projected state file with no server left in it after the import's choices.
func emptyClaudeMCPProjection(agentName string, file transferredFile) bool {
	return agentName == claudeCodeName && isClaudeStatePath(file.hostPath) &&
		file.result.Original != nil && len(file.result.Original.Root.Members) == 0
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
	// digest fingerprints the content read, zero for an unreadable member.
	digest [sha256.Size]byte
	// walked is the shared walk's member; zero for a member that was unreadable.
	walked transfer.WalkedMember
	// refusal is the member's rendered refusal text, empty when it passes.
	refusal string
}

// walkSeedUnit reads every member and walks the unit through the shared unit
// walk, once, with the loaded and accepted patterns. A member the transfer does
// not copy passes only while it holds no path the write-back would
// hold fixed; an unreadable or over-cap member refuses on its own.
func (run seedRun) walkSeedUnit(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations, approvals []transfer.PlainTextOccurrence,
) []seedMemberWalk {
	request, results, readable := run.unitRequest(policy, members, patterns, declared, approvals)
	walk := transfer.WalkUnit(request)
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

// unitRequest reads every member and returns the unit walk's request over the
// readable ones, each member's outcome so far, and the member index of each
// requested file.
func (run seedRun) unitRequest(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations, approvals []transfer.PlainTextOccurrence,
) (transfer.UnitWalkRequest, []seedMemberWalk, []int) {
	results := make([]seedMemberWalk, len(members))
	var files []transfer.UnitFile
	var readable []int
	for index, member := range members {
		results[index].file = transferredFile{seedCandidate: member, result: emptyTransferResult(), copied: false}
		content, ok := run.memberContent(member)
		if !ok {
			// gomutants:disable-next-line RETURN_ZERO reason="an unreadable member's empty result has nothing a unit check reads"
			results[index].refusal = fmt.Sprintf(
				"Did not copy `%s`: it is unreadable or over the %d-byte cap.",
				member.hostPath,
				readback.MaxHashedBytes,
			)
			continue
		}
		results[index].digest = sha256.Sum256(content)
		// The host path names the member: the relative path is not unique, and
		// the policy reads only its base name.
		files = append(files, transfer.UnitFile{Path: member.hostPath, Content: content})
		readable = append(readable, index)
	}
	return transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed, Files: files, LeftOut: run.leftOut,
		PlainTextApprovals: approvals,
		Shared: transfer.TransferRequest{
			Path: "", Content: nil, Policy: nil, Direction: transfer.TransferSeed, UserPatterns: patterns,
			DeclaredEnvVars: declared.Hosts, HeaderScopes: declared.HeaderBound,
			LiteralPlaceholders: declared.LiteralPlaceholders, UnitDocuments: nil,
			PruneHooks: "", KeptHooks: nil,
			HookScripts:   run.hookScripts.check,
			PrunePlugins:  transfer.PluginSelection{Fingerprint: "", Left: nil},
			PruneCommands: transfer.CommandSelection{Fingerprint: "", Left: nil},
			// The walk sets LeftOut for each file.
			LeftOut: nil, PlainTextApprovals: nil, SetAsideUnreviewed: false, Unattended: false, Baseline: nil,
		},
		Adjust: func(position int, request *transfer.TransferRequest) {
			hostPath := members[readable[position]].hostPath
			selection := run.hooks[hostPath]
			request.PruneHooks, request.KeptHooks = selection.fingerprint, selection.kept
			request.PrunePlugins = run.plugins[hostPath]
			request.PruneCommands = run.commands[hostPath]
		},
	}, results, readable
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
	return run.walkSeedUnit(policy, members, patterns, declared, nil)[index].file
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

// summaryRefusals are the refusals the questions add to the walk's: why nothing
// was asked, an edit made while the summary was open, and a split the summary
// was not shown for. They come first, since they explain the walk's.
func summaryRefusals(agentName string, decl declarations, results []seedMemberWalk, walked []string) []string {
	var refusals []string
	if decl.refusal != "" {
		refusals = append(refusals, decl.refusal)
	}
	if decl.seen != nil && !maps.Equal(decl.seen, unitFingerprints(results)) {
		refusals = append(refusals, "Your config changed after the import read it, so what was asked and "+
			"checked no longer holds. Run it again.")
	}
	return append(refusals, splitRefusals(agentName, decl.unitRefusals, walked)...)
}

// splitRefusals renders the refusals of a setting split across the files, which
// the walk does not show beside an unauthorized path, without those in known.
func splitRefusals(agentName string, unitRefusals []transfer.UnitRefusal, known []string) []string {
	var refusals []string
	for _, refusal := range unitRefusals {
		reason := refusal.Refusal.Reason
		if reason != transfer.ReasonAmbiguousDocument && reason != transfer.ReasonSplitMCPServer {
			continue
		}
		if rendered := renderUnitRefusal(agentName, &refusal); !slices.Contains(known, rendered) {
			refusals = append(refusals, rendered)
		}
	}
	return refusals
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

// memberContent reads the content the unit walk sees for member: claude-code's
// host state file walks as its projected MCP server document, everything else
// through the regular capped read.
func (run seedRun) memberContent(member seedCandidate) ([]byte, bool) {
	if run.strict && run.agentName == claudeCodeName && isClaudeStatePath(member.path) {
		return claudeMCPProjectionForMember(member.hostPath, run.paths.WorkspaceRoot())
	}
	return readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
}
