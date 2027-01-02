package firstrun

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// managedConfigMode is the mode of a seeded managed config file: it holds
// placeholders, not credentials, so it is ordinary configuration.
const managedConfigMode = 0o644

// SeedFromHost writes the host config into the per-slug user scope: each static
// credential value becomes a placeholder in the copied config and its value goes
// to env.secret.yaml; each login entry is dropped. It reads every value in
// memory only, threading it straight to the secret writer; the raw value never
// reaches the managed config. It returns the number of static secrets migrated.
//
// Reporting is split by kind. An expected skip is silent: a file that is not a
// config format (provision rules select broadly, so a README or a script in the
// tree is not a failure), a value store (the dotenv, or a login store), or a
// config file holding no credential and no secret-shaped value — the last is
// copied whole. A file that is credential-bearing but cannot be sanitized —
// unreadable or over the read-back cap, a known format that does not decode, a
// credential with no env-var name or no host, a value that survives
// substitution, or a non-reference string under a secret-shaped key the
// credential walk did not name — is left unseeded, never copied raw or truncated,
// and named in the returned error while the readable files are still seeded. A
// config file the agent's merge never reads — its name is not matched by the
// agent's snippet pattern, so a managed copy would take no effect — is likewise
// skipped and named.
//
// It then plans the agent's instruction files from the host again and copies
// them verbatim to the same relative path under the managed agent config dir,
// which the config-dir mirror carries into the VM (see seedInstructions). An
// instruction file with a secret-shaped line, a skill with a non-Markdown file
// the user did not accept, a symlink leaving the home, and the files past the seed cap are skipped and
// reported. A nil error therefore means every candidate was seeded or silently
// skipped.
//
// A claude-code import without the strict switch names the user-scope and
// this-checkout local-scope MCP servers of its host state file `~/.claude.json`
// (under the host's CLAUDE_CONFIG_DIR when the host sets it) as not imported,
// reading only their names. With the strict switch the state-file servers are
// imported; an unreadable, over-bound or non-JSON file imports no server and
// adds only the could-not-be-read note. An import that returns an error reports
// no state-file note, since it names its own outcome.
func SeedFromHost(f Facts, paths configpaths.ConfigPaths, hostHome string, opts SeedOptions) (SeedResult, error) {
	result, err := seedFromHost(f, paths, hostHome, opts)
	if f.Agent == claudeCodeName && err == nil {
		configDir := claudeConfigDirFromHost(opts.LookupEnv)
		if _, strict := strictTransferPolicy(f.Agent, f.StrictTransfer); strict {
			hostPath := claudeStateHostPath(hostHome, configDir)
			if readClaudeMCPProjection(hostPath, paths.WorkspaceRoot()).unreadable {
				result.NotImported = append(result.NotImported, claudeStateNote(hostPath))
			}
		} else {
			result.NotImported = append(result.NotImported,
				claudeMCPNote(hostHome, configDir, paths.WorkspaceRoot())...)
		}
	}
	return result, err
}

// seedFromHost is SeedFromHost's import itself; the exported entry appends
// claude-code's state-file note while the import reports no error.
func seedFromHost(f Facts, paths configpaths.ConfigPaths, hostHome string, opts SeedOptions) (SeedResult, error) {
	profile, dirNames, targetScope, err := resolveSeedTarget(f, paths)
	if err != nil {
		return SeedResult{}, err
	}
	targetDir := targetScope.AgentConfigDir(dirNames[0])
	policy, strict := strictTransferPolicy(f.Agent, f.StrictTransfer)
	withClaudeMCPMembersForSeed(&f, hostHome, paths, opts, strict)
	candidates, unmergeable := seedCandidates(f, hostHome)
	scopes := configpaths.ConfigScopes(paths, f.Slug)
	checkScopes := configpaths.ConfigScopesWithGroups(paths, f.Slug)
	run := seedRun{
		agentName: f.Agent,
		profile:   profile,
		paths:     paths,
		hostHome:  hostHome,
		slug:      f.Slug,
		strict:    strict,
		scopeDir:  targetScope.Dir,
		targetDir: targetDir,
		// The conflicts are computed from the prepared files below.
		conflicted:     nil,
		reopenSetup:    f.reopenSetup,
		managedCopyOf:  managedInstructionCopy(targetDir, dirNames, scopes),
		plannedSources: nil,
		skillAnswers:   nil,
		setupSnippets:  nil,
		leftOut:        nil,
		hooks:          nil,
		plugins:        nil,
		commands:       nil,
		hookScripts:    newRunHookScripts(hookcheckAgent(f.Agent), hostHome, targetDir, scopes, opts),
		lookupEnv:      opts.LookupEnv,
	}
	// A setup that already found a config conflict asks nothing about the config.
	importsConfig := f.seedConflict == nil
	var (
		codexHooks codexHookChoice
		decl       declarations
	)
	if importsConfig {
		codexHooks = run.screenAndChooseHooks(f, hostHome, opts)
	}
	if importsConfig && strict {
		// The saved pattern only lets the write-back hold what was imported.
		opts.Patterns = slices.DeleteFunc(slices.Clone(opts.Patterns), func(pattern keypattern.Pattern) bool {
			return transfer.ConsentedPerImport(pattern.Path())
		})
		// The offers prompt, so they run before the lock; the seed revalidates
		// what they accepted under it.
		members, _, _ := unitMembers(policy, run.agentName, hostHome, candidates, unmergeable)
		decl = run.collectDeclarations(policy, members, opts)
	}
	run.askForSkills(hostHome, opts)
	release, err := acquireSeedLock(f.Slug, secretbinding.LockName, opts.OnLockWait)
	if err != nil {
		return SeedResult{}, fmt.Errorf("firstrun: %w", err)
	}
	defer release()
	if err = symlinkedDestination(profile, targetScope); err != nil {
		return SeedResult{}, err
	}
	if f.reopenSetup {
		conflict := run.joinSetupSnippets(f, checkScopes, policy)
		if conflict != nil || len(f.HostFiles) == 0 {
			return run.seedInstructionsOnly(hostHome, checkScopes, conflict)
		}
	}
	// The names the seed adds to the per-slug scope are new bindings. A file
	// that cannot be listed fails the seed's own write.
	declaredBefore, _ := envsecret.SecretSpecNames(run.scopeDir)
	var (
		result SeedResult
		skips  seedSkips
	)
	if strict {
		// A unit member created while the offer was open must still refuse the
		// unit, so the members are discovered again under the lock.
		f.HostFiles = refreshUnitMembers(f.HostFiles, profile, hostHome)
		withClaudeMCPMembersForSeed(&f, hostHome, paths, opts, true)
		candidates, unmergeable = seedCandidates(f, hostHome)
		result, skips, err = run.seedStrict(policy, hostHome, candidates, unmergeable, opts.Patterns, decl)
		if err != nil {
			// Only a reopened setup's conflict with an existing snippet ends it.
			return run.seedInstructionsOnly(hostHome, checkScopes, err)
		}
	} else {
		result, skips = run.seedHeuristic(hostHome, candidates, unmergeable)
	}
	// The strict seed removes a new agent directory it leaves empty, so the
	// hooks are written after it.
	codexHooks = run.installCodexHooks(hostHome, policy, codexHooks)
	result.ProjectReferenceWarnings = run.projectReferenceWarnings(declaredBefore)
	run.addCodexHooks(&result, codexHooks)
	skips.unconfirmedWrites = append(skips.unconfirmedWrites, codexHooks.unconfirmed...)
	return result, skips.err()
}

// resolveSeedTarget validates the slug and agent and resolves the per-slug
// user scope directory the seed writes into, refusing a symlinked destination.
func resolveSeedTarget(
	f Facts, paths configpaths.ConfigPaths,
) (agent.Agent, []string, configpaths.ConfigScope, error) {
	if f.Slug == "" {
		return nil, nil, configpaths.ConfigScope{},
			errors.New("firstrun: seed needs a repo slug for the per-slug scope")
	}
	profile, ok := agent.Lookup(f.Agent)
	if !ok {
		return nil, nil, configpaths.ConfigScope{},
			fmt.Errorf("firstrun: unknown agent %q", f.Agent)
	}
	dirNames, err := agent.ConfigDirNames(profile)
	if err != nil {
		return nil, nil, configpaths.ConfigScope{},
			fmt.Errorf("firstrun: agent %s config dir names: %w", f.Agent, err)
	}
	targetScope := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser,
		Dir:  paths.UserSlugConfigDir(f.Slug),
	}
	if err = symlinkedDestination(profile, targetScope); err != nil {
		return nil, nil, configpaths.ConfigScope{}, err
	}
	return profile, dirNames, targetScope, nil
}

// withClaudeMCPMembersForSeed adds claude-code's host state file to the seed's
// candidates when its current projection holds servers to import.
func withClaudeMCPMembersForSeed(
	f *Facts, hostHome string, paths configpaths.ConfigPaths, opts SeedOptions, strict bool,
) {
	if strict && f.Agent == claudeCodeName {
		f.HostFiles = withClaudeMCPMember(f.HostFiles, hostHome, paths, opts.LookupEnv)
	}
}

// addCodexHooks records the import of the hooks codex keeps apart from its
// config.
func (run seedRun) addCodexHooks(result *SeedResult, hooks codexHookChoice) {
	result.CodexHooks = hooks.outcome
	result.LeftOutHooks = append(result.LeftOutHooks, hooks.selected.leftOut...)
	result.NodeHooks = append(result.NodeHooks, hooks.selected.nodeHooks...)
	result.NotImported = append(result.NotImported, inManagedDir(
		run.targetDir, notImportedHooks(hooks.selected.report, codexHooksPath),
	)...)
}

// joinSetupSnippets reads, for a reopened setup with a config to import, the
// snippets it joins, and returns the conflict that keeps it from importing.
func (run *seedRun) joinSetupSnippets(
	f Facts, scopes []configpaths.ConfigScope, policy transfer.TransferPolicy,
) error {
	if !f.canImportConfig() {
		return f.seedConflict
	}
	var err error
	run.setupSnippets, err = setupSeedSnippets(run.profile, scopes, policy)
	return err
}

// seedInstructionsOnly is a reopened setup that imports no config, because the
// host has none or because of conflict: it copies the instruction files where
// that is safe. Its error names the conflict and what it left uncopied.
func (run seedRun) seedInstructionsOnly(
	hostHome string, scopes []configpaths.ConfigScope, conflict error,
) (SeedResult, error) {
	if blocker := setupInstructionConflict(run.profile, scopes); blocker != nil {
		return SeedResult{}, cmp.Or(conflict, blocker)
	}
	instructions := run.copyInstructions(hostHome)
	var skips seedSkips
	skips.addInstructions(instructions)
	//exhaustruct:ignore // no config is imported
	return SeedResult{
		InstructionFiles:       instructions.copied,
		InstructionDir:         run.targetDir,
		UnreviewedInstructions: instructions.unreviewed,
		KeptInstructions:       instructions.kept,
		SymlinkedInstructions:  instructions.symlinked,
		DeclinedSkills:         instructions.declinedSkills,
	}, errors.Join(conflict, skips.err())
}

// hookcheckAgent is the profile's hookcheck agent: opencode2 has no script
// directory or variables of its own, codex sets no variable for a user hook,
// and claude-code keeps its script directory and variables.
func hookcheckAgent(agentName string) hookcheck.Agent {
	switch agentName {
	case "opencode2":
		// gomutants:disable-next-line RETURN_ZERO reason="OpenCode2 is the zero Agent, so *new(hookcheck.Agent) is the same value"
		return hookcheck.OpenCode2
	case "codex":
		return hookcheck.Codex
	default:
		return hookcheck.ClaudeCode
	}
}

// screenAndChooseHooks sets what no copied file may carry, from the config
// unit, and offers the hooks an agent keeps apart from its config.
func (run *seedRun) screenAndChooseHooks(
	f Facts, hostHome string, opts SeedOptions,
) codexHookChoice {
	separatesHooks := transfer.SeparatesHooks(f.Agent, f.StrictTransfer)
	// The heuristic seed imports no hooks to screen.
	if policy, strict := strictTransferPolicy(f.Agent, f.StrictTransfer); strict {
		run.rescreen(hostHome, policy)
	}
	if !separatesHooks {
		return codexHookChoice{} //exhaustruct:ignore // no hooks, so no choice
	}
	return run.chooseCodexHooks(hostHome, opts)
}

// seedHeuristic seeds an agent without a reviewed transfer policy: each config
// file on its own.
func (run seedRun) seedHeuristic(
	hostHome string, candidates []seedCandidate, unmergeable []string,
) (SeedResult, seedSkips) {
	var unseedable []string
	var prepared []preparedFile
	for _, candidate := range candidates {
		file, err := run.prepareHostFile(candidate)
		if err != nil {
			unseedable = append(unseedable, candidate.hostPath)
			continue
		}
		prepared = append(prepared, file)
	}
	var claimed []readback.Credential
	for _, file := range prepared {
		claimed = append(claimed, file.credentials...)
	}
	run.conflicted = conflictedSeedEnvVars(claimed)
	admitted, unbound := run.admit(prepared)
	outcome, failed, existing := run.installAdmitted(admitted)
	unseedable = append(unseedable, failed...)
	instructions := run.copyInstructions(hostHome)
	//exhaustruct:ignore // the rest stays empty on this path or comes from addInstructions
	skips := seedSkips{
		unseedable: unseedable, unbound: unbound, unmergeable: unmergeable, existing: existing,
	}
	skips.addInstall(outcome)
	skips.addInstructions(instructions)
	result := SeedResult{
		Secrets:                outcome.migrated,
		HeaderSecrets:          nil,
		LeftOutSettings:        nil,
		PlainTextProviders:     nil,
		PlainTextLeftOutHint:   "",
		ImportDeclined:         false,
		DroppedState:           nil,
		LeftOutHooks:           nil,
		CodexHooks:             HookImport{}, //exhaustruct:ignore // the caller adds the import
		LeftOutPlugins:         nil,
		NotImported:            nil,
		NodeHooks:              nil,
		NodeSettings:           nil,
		CreatedSecrets:         nil,
		InstructionFiles:       instructions.copied,
		InstructionDir:         run.targetDir,
		UnreviewedInstructions: instructions.unreviewed,
		KeptInstructions:       instructions.kept,
		SymlinkedInstructions:  instructions.symlinked,
		DeclinedSkills:         instructions.declinedSkills,
		// The caller adds them once every write is done.
		ProjectReferenceWarnings: nil,
	}
	return result, skips
}

// seedStrict seeds a harness with a reviewed transfer policy: its transfer
// unit installs whole or not at all, a unit member the transfer never copies
// is checked but not installed, and every other config file is reported as
// not transferred.
func (run seedRun) seedStrict(
	policy transfer.TransferPolicy, hostHome string,
	candidates []seedCandidate, unmergeable []string, loaded []keypattern.Pattern, decl declarations,
) (SeedResult, seedSkips, error) {
	var skips seedSkips
	members, refused, unmerged := unitMembers(policy, run.agentName, hostHome, candidates, unmergeable)
	skips.refused, skips.unmergeable = refused, unmerged
	// The config may name another variable than it did at the offers.
	run.rescreen(hostHome, policy)
	unit := run.transferSeedUnit(policy, members, loaded, decl)
	if err := setupSnippetConflict(policy, run.setupSnippets, installedDocuments(unit.installs)); err != nil {
		//exhaustruct:ignore // an aborted seed reports only its error
		return SeedResult{}, seedSkips{}, err
	}
	skips.refused = append(skips.refused, unit.refusals...)
	skips.unmergeable = append(skips.unmergeable, unit.checkedOnly...)
	migrated := 0
	var leftOutSettings, plainTextProviders []string
	var plainTextLeftOutHint string
	var droppedState []string
	var leftOutHooks, nodeHooks []transfer.Hook
	var leftOutPlugins, nodeSettings []string
	var notImported []NotImported
	var created []string
	var headerSecrets []transfer.HeaderSecret
	installFailed := false
	// The primary agent directory displaces the legacy one by existing, so a
	// seed that leaves it empty must not leave it behind.
	_, statErr := os.Lstat(run.targetDir)
	createsTargetDir := errors.Is(statErr, os.ErrNotExist)
	admitted, unboundFile := run.admitTransferred(unit.installs, unit.declared)
	createdNames, secretRefusal := run.admitSecrets(decl, admitted, unit.declared)
	refusal := run.transferUnitRefusal(admitted, decl, policy)
	switch {
	case unboundFile != "":
		skips.unbound = append(skips.unbound, unboundFile)
	case secretRefusal != "":
		skips.refused = append(skips.refused, secretRefusal)
	case refusal != "":
		skips.refused = append(skips.refused, refusal)
	default:
		outcome, err := run.installTransferred(admitted, &unit, decl.scripts)
		skips.addInstall(outcome)
		if err != nil {
			installFailed = true
			if errors.Is(err, errHookScript) {
				skips.refused = append(skips.refused, fmt.Sprintf("Did not copy the transfer unit: %v.", err))
			}
			for _, file := range admitted {
				skips.unseedable = append(skips.unseedable, file.hostPath)
			}
		} else {
			migrated = outcome.migrated
			// A refused member leaves nothing admitted, so nothing was left out of
			// an import.
			if len(admitted) > 0 {
				leftOutSettings = decl.leftOutNames
				plainTextProviders = plainTextProvidersOf(admitted)
				plainTextLeftOutHint = plainTextLeftOutHintOf(decl, run.targetDir)
			}
			droppedState = unit.droppedState
			leftOutHooks = decl.leftOutHooks
			leftOutPlugins = decl.leftOutPlugins
			// A refused member leaves nothing admitted, so no hook was imported.
			if len(admitted) > 0 {
				nodeHooks, nodeSettings = decl.nodeHooks, decl.nodeSettings
			}
			notImported = run.notImportedParts(unit, decl)
			created = createdNames
			headerSecrets = headerSecretsOfAdmitted(admitted)
		}
	}
	skips.unsavedPatterns = unit.unsaved
	skips.unconfirmedPatterns = unit.unconfirmed
	instructions := run.seedStrictInstructions(&skips, hostHome, installFailed, createsTargetDir)
	result := SeedResult{
		Secrets:                migrated,
		HeaderSecrets:          headerSecrets,
		LeftOutSettings:        leftOutSettings,
		PlainTextProviders:     plainTextProviders,
		PlainTextLeftOutHint:   plainTextLeftOutHint,
		ImportDeclined:         decl.importNothing,
		DroppedState:           droppedState,
		CreatedSecrets:         created,
		LeftOutHooks:           leftOutHooks,
		CodexHooks:             HookImport{}, //exhaustruct:ignore // the caller adds the import
		LeftOutPlugins:         leftOutPlugins,
		NotImported:            notImported,
		NodeHooks:              nodeHooks,
		NodeSettings:           nodeSettings,
		InstructionFiles:       instructions.copied,
		InstructionDir:         run.targetDir,
		UnreviewedInstructions: instructions.unreviewed,
		KeptInstructions:       instructions.kept,
		SymlinkedInstructions:  instructions.symlinked,
		DeclinedSkills:         instructions.declinedSkills,
		// The caller adds them once every write is done.
		ProjectReferenceWarnings: nil,
	}
	return result, skips, nil
}

// notImportedParts are the parts of the config unit its import leaves out. A
// refused or declined unit has none, as nothing of it was imported; an imported
// one can install no file, when nothing of it remains.
func (run seedRun) notImportedParts(unit transferUnit, decl declarations) []NotImported {
	if len(unit.refusals) > 0 || decl.importNothing {
		return nil
	}
	return inManagedDir(run.targetDir, decl.leftOutSettings, decl.leftOutCommands,
		decl.leftOutHookParts, decl.leftOutPluginParts)
}

// transferUnitRefusal returns why the strict transfer unit must be refused
// before its install, empty when it may install.
func (run seedRun) transferUnitRefusal(
	admitted []admittedTransfer, decl declarations, policy transfer.TransferPolicy,
) string {
	if violation := projectguard.Violation(); violation != nil {
		// A guarded read already refused changed bytes; a session would refuse
		// to start, so do not persist managed config for it.
		return fmt.Sprintf("Did not copy the transfer unit: %v; fix it and run again.", violation)
	}
	invalidSecretFile := envsecret.ValidateSecretFiles(configpaths.ConfigScopesWithGroups(run.paths, run.slug))
	if invalidSecretFile != nil {
		// A session refuses to start on it, and which declaration wins is
		// unknown until it is fixed.
		return fmt.Sprintf("Did not copy the transfer unit: %v; fix it and run again.", invalidSecretFile)
	}
	existingCopy := decl.existingCopy
	if copies := run.existingCopies(policy); len(copies) > 0 {
		existingCopy = copies[0]
	}
	if existingCopy != "" {
		return fmt.Sprintf("Did not copy the transfer unit: the managed config `%s` already exists.", existingCopy)
	}
	if writesSecrets(admitted) && run.secretFileIsLink() {
		return fmt.Sprintf(
			"Did not copy the transfer unit: the secret file `%s` is a symbolic link, which other repositories "+
				"may share, so a failed install could not be undone safely; replace it with a regular file or "+
				"declare the secrets yourself.", run.secretFile())
	}
	return ""
}

// seedStrictInstructions copies the instruction files after the unit's install,
// unless a failed install of a new agent directory must not leave one behind,
// and removes that directory when it ended up empty.
func (run seedRun) seedStrictInstructions(
	skips *seedSkips, hostHome string, installFailed, createsTargetDir bool,
) instructionSeedOutcome {
	var instructions instructionSeedOutcome
	if installFailed && createsTargetDir {
		// Copying them would create the directory the rollback is to remove.
		withheld := run.withheldInstructions(hostHome)
		skips.addInstructions(withheld)
		skips.withheld, skips.instructionDir = withheld.admitted, run.targetDir
	} else {
		instructions = run.copyInstructions(hostHome)
		skips.addInstructions(instructions)
	}
	if createsTargetDir {
		if err := removeEmptyDirectories(run.targetDir); err != nil {
			skips.refused = append(skips.refused, fmt.Sprintf(
				"Could not remove the new, empty agent config directory: %v", err))
		}
	}
	return instructions
}

// plainTextProvidersOf names the providers whose key equals the provider name,
// in the admitted members' order without duplicates.
func plainTextProvidersOf(admitted []admittedTransfer) []string {
	var providers []string
	for _, file := range admitted {
		for _, provider := range file.result.PlainTextProviders {
			if !slices.Contains(providers, provider) {
				providers = append(providers, provider)
			}
		}
	}
	return providers
}

// installedDocuments returns the documents the unit's members install.
func installedDocuments(installs []transferredFile) []*configdecode.TransferDocument {
	documents := make([]*configdecode.TransferDocument, 0, len(installs))
	for _, file := range installs {
		documents = append(documents, file.result.Installed)
	}
	return documents
}

// withheldInstructions lists the host instruction files the seed would copy,
// applying every refusal of a real copy without writing anything.
func (run seedRun) withheldInstructions(hostHome string) instructionSeedOutcome {
	return run.screenedInstructionSeed(hostHome, run.answerFor, writeNothing)
}

// writeNothing stands for the copy where the seed only checks what it would do.
func writeNothing(string, []byte, os.FileMode) error { return nil }

func (run seedRun) copyInstructions(hostHome string) instructionSeedOutcome {
	return run.screenedInstructionSeed(hostHome, run.answerFor, atomicwrite.WriteFileMode)
}

// screenedInstructionSeed copies the instruction files through write, or none
// beside a config the screen could not read. An agent without a reviewed
// transfer policy is not screened.
func (run seedRun) screenedInstructionSeed(
	hostHome string, answerFor func(instructionUnit) skillAnswer, write func(string, []byte, os.FileMode) error,
) instructionSeedOutcome {
	if policy, reviewed := transfer.PolicyFor(run.agentName); reviewed {
		run.rescreen(hostHome, policy)
	}
	if unreadable := run.hookScripts.unreadableConfigs; len(unreadable) > 0 {
		//exhaustruct:ignore // nothing is read or copied
		return instructionSeedOutcome{
			unscreened:        HostInstructionFiles(run.profile, hostHome),
			unreadableConfigs: unreadable,
		}
	}
	return run.seedInstructions(hostHome, answerFor, write)
}

// refreshUnitMembers replaces the transfer-unit members among hostFiles with
// the ones the host holds now, keeping every other file. Only the strict seed
// calls it.
func refreshUnitMembers(hostFiles []string, profile agent.Agent, hostHome string) []string {
	isMember := func(hostPath string) bool {
		return transferUnitMember(profile.Name(), hostRelativePath(hostHome, hostPath), true)
	}
	current, _ := HostFiles(profile, hostHome, true)
	refreshed := slices.DeleteFunc(slices.Clone(hostFiles), isMember)
	for _, hostPath := range current {
		if isMember(hostPath) {
			refreshed = append(refreshed, hostPath)
		}
	}
	return refreshed
}

// unitMembers splits the strict seed's host files into the transfer unit's
// members, the refusal text of each config file outside the unit, and the
// unmergeable files outside it.
func unitMembers(
	policy transfer.TransferPolicy, agentName, hostHome string, candidates []seedCandidate, unmergeable []string,
) ([]seedCandidate, []string, []string) {
	var members []seedCandidate
	var refused, unmerged []string
	for _, candidate := range candidates {
		if policy.UnitMember(candidate.path) {
			members = append(members, candidate)
		} else {
			refused = append(refused, transfer.Render(candidate.hostPath, agentName, transfer.TransferSeed,
				[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonUnsupportedFile)}))
		}
	}
	for _, hostPath := range unmergeable {
		path := hostRelativePath(hostHome, hostPath)
		if policy.UnitMember(path) {
			members = append(members, seedCandidate{hostPath: hostPath, path: path})
		} else {
			unmerged = append(unmerged, hostPath)
		}
	}
	return members, refused, unmerged
}

// acquireSeedLock takes the per-slug lock the learn applier takes too, so the
// seed decides and writes its bindings while no cooperating launcher changes
// them. It is a seam so a test can observe or fail it.
var acquireSeedLock = state.AcquireSlugLock

// seedCandidate is one host config file the seed tries to copy: its host path
// and its home-relative path the classifier reads.
type seedCandidate struct {
	hostPath string
	path     string
}

// seedCandidates returns the host config files the seed tries to copy, and the
// config files it skips because the agent's merge never reads their name.
func seedCandidates(f Facts, hostHome string) ([]seedCandidate, []string) {
	var candidates []seedCandidate
	var unmergeable []string
	for _, hostPath := range f.HostFiles {
		path := hostRelativePath(hostHome, hostPath)
		// A member of the strict transfer's reviewed unit is judged by the
		// policy, even where the heuristic seed withholds the file.
		reviewedUnitFile := transferUnitMember(f.Agent, path, f.StrictTransfer) && isUnitHomePath(f.Agent, path)
		if readback.SkipsInlineCredentials(hostPath) && !reviewedUnitFile {
			// The dotenv and the login stores are value stores: they are never
			// copied, so their raw values cannot reach the managed scope.
			continue
		}
		if f.StrictTransfer && f.Agent == claudeCodeName && isClaudeStatePath(path) {
			// The state file is walked as the projected MCP server document;
			// the rest of it never leaves the host.
			candidates = append(candidates, seedCandidate{hostPath: hostPath, path: path})
			continue
		}
		if path == codexHooksPath {
			// The hooks are reviewed apart from the config.
			continue
		}
		if _, known := configdecode.FormatFor(path); !known {
			// Not a config format: an expected skip, not a failure.
			continue
		}
		if !agent.MergesSnippetName(f.Agent, filepath.Base(hostPath)) {
			// The agent's merge never reads this snippet name, so a managed copy
			// of it would take no effect; skip and report it.
			unmergeable = append(unmergeable, hostPath)
			continue
		}
		candidates = append(candidates, seedCandidate{hostPath: hostPath, path: path})
	}
	return candidates, unmergeable
}

// conflictedSeedEnvVars returns names claimed by host credentials with different
// values, host scopes, or header scopes. Every file claiming one is refused,
// whatever its order.
func conflictedSeedEnvVars(credentials []readback.Credential) map[string]bool {
	claims := map[string][]envsecret.SecretSpec{}
	for _, credential := range credentials {
		claims[credential.EnvVar] = append(claims[credential.EnvVar], seedSecretSpec(credential))
	}
	conflicted := map[string]bool{}
	for envVar, specs := range claims {
		conflicted[envVar] = slices.ContainsFunc(specs, func(spec envsecret.SecretSpec) bool {
			return !envsecret.SpecsCompatible(spec, specs[0])
		})
	}
	return conflicted
}

// seedRun is what seeding one host file needs from the whole seed: where it
// writes, and the bindings the other candidates and the user's state impose.
type seedRun struct {
	agentName   string
	profile     agent.Agent
	paths       configpaths.ConfigPaths
	hostHome    string
	slug        string
	strict      bool
	scopeDir    string
	targetDir   string
	conflicted  map[string]bool
	reopenSetup bool
	// managedCopyOf reports an existing managed copy or a destination path that
	// passes through a symlink.
	managedCopyOf func(unitName string) instructionDestination
	// plannedSources are the instruction units as they were at the questions, by
	// name.
	plannedSources map[string][]instructionSource
	// skillAnswers are the answers to the scripted skills, by unit name.
	skillAnswers  map[string]skillAnswer
	setupSnippets []string
	// leftOut are the settings this walk leaves out, per host file.
	leftOut map[string][][]string
	// hooks are the selections from the hooks tables this walk prunes, per host file.
	hooks map[string]hookSelection
	// plugins are the plugin entries this walk leaves out, per host file.
	plugins map[string]transfer.PluginSelection
	// commands are the MCP command entries this walk leaves out, per host file.
	commands map[string]transfer.CommandSelection
	// hookScripts reads the scripts the pruned hooks call.
	hookScripts *hookScripts
	lookupEnv   func(name string) (string, bool)
}

// hostVariable reads a host environment variable through the seam, else the
// process environment.
func (run seedRun) hostVariable(name string) string {
	lookup := os.LookupEnv
	if run.lookupEnv != nil {
		lookup = run.lookupEnv
	}
	if value, set := lookup(name); set {
		return value
	}
	return ""
}

// SeedResult is what SeedFromHost wrote: the number of static secrets it
// migrated to env.secret.yaml, and the number of instruction files it copied
// into InstructionDir, the per-slug managed agent config dir. HeaderSecrets are
// the config header tokens among the secrets.
type SeedResult struct {
	// NodeHooks are the imported hooks that need node.
	NodeHooks []transfer.Hook
	// NodeSettings names the imported settings that need node, with their
	// commands.
	NodeSettings []string
	// LeftOutSettings names the settings the import summary left out.
	LeftOutSettings []string
	// PlainTextProviders names the providers whose key equals the provider name
	// and therefore stands in the imported config in clear text.
	PlainTextProviders []string
	// PlainTextLeftOutHint names where settings left out because their value
	// collides with a credential can be configured by hand, empty when none was.
	PlainTextLeftOutHint string
	// ImportDeclined is true when the user chose to import nothing of the config.
	ImportDeclined bool
	// DroppedState names the settings the import left out because the agent
	// records its own use in them.
	DroppedState []string
	// LeftOutHooks are the hooks the import left out because they cannot run in
	// the sandbox, as the user accepted.
	LeftOutHooks []transfer.Hook
	// CodexHooks is the import of codex's hooks beside its config.
	CodexHooks HookImport
	// LeftOutPlugins are the plugins the user left out of the import.
	LeftOutPlugins []string
	// NotImported is everything of the imported config files that stays on the
	// host, plus claude-code's state-file MCP servers, in the order the report
	// lists it.
	NotImported []NotImported
	// CreatedSecrets names the secrets the seed created from host environment
	// variables the user accepted.
	CreatedSecrets   []string
	Secrets          int
	HeaderSecrets    []transfer.HeaderSecret
	InstructionFiles int
	InstructionDir   string
	// UnreviewedInstructions are the copied instruction files whose frontmatter
	// declares what no one reviewed.
	UnreviewedInstructions []UnreviewedInstruction
	// KeptInstructions are the managed instruction files and skills the seed left
	// in place of the host copy.
	KeptInstructions []string
	// SymlinkedInstructions are managed destinations for host instruction files
	// and skills whose paths pass through a symlink.
	SymlinkedInstructions []string
	// DeclinedSkills are the skills with scripts the user chose not to copy.
	DeclinedSkills []string
	// ProjectReferenceWarnings name the project config files that already
	// mention a secret the seed created, see secretbinding.ProjectWarning.
	ProjectReferenceWarnings []string
}

// seedSkips are the host files the seed left uncopied, by reason.
type seedSkips struct {
	// refused holds the strict transfer's rendered refusals, one per file.
	refused []string
	// unsavedPatterns is true when accepted patterns could not be written.
	unsavedPatterns bool
	// unconfirmedPatterns is true when accepted patterns were written but the
	// write could not be confirmed durable.
	unconfirmedPatterns bool
	// partial holds the managed copies a failed install's rollback left in
	// place.
	partial []string
	// preservedCopies are copies a failed install kept because they changed.
	preservedCopies []string
	// withheld are the instruction files a failed install did not copy into
	// instructionDir.
	withheld       []string
	instructionDir string
	// unrestoredSecretFile is the secret file a failed install's rollback could
	// not restore.
	unrestoredSecretFile string
	// changedSecretFile is the secret file a failed install left as it is,
	// because someone else changed it.
	changedSecretFile string
	// secretWriteConflict is true when changedSecretFile was left because a
	// secret write conflicted with a competing edit.
	secretWriteConflict bool
	// removedSecretFile is the secret file that was removed during a failed
	// install and left removed.
	removedSecretFile string
	// writtenSecrets names the secrets the failed install wrote and did not
	// undo.
	writtenSecrets []string
	// unconfirmedWrites are the files the install wrote whose durability could
	// not be confirmed.
	unconfirmedWrites []string
	unseedable        []string
	// existing holds the managed copies already in place, which the seed
	// does not replace.
	existing                []string
	unbound                 []string
	unmergeable             []string
	secretShapedInstruction []string
	screenedInstructions    []string
	// unscreenedInstructions are left uncopied because of unreadableConfigs.
	unscreenedInstructions []string
	unreadableConfigs      []string
	scriptedSkills         []string
	unofferedSkills        []string
	changedInstructions    []string
	escapingLinks          []string
	overCapInstructions    int
}

// addInstall records what an install left behind.
func (s *seedSkips) addInstall(outcome installOutcome) {
	s.partial = outcome.leftoverCopies
	s.preservedCopies = outcome.preservedCopies
	s.unrestoredSecretFile = outcome.unrestoredSecretFile
	s.changedSecretFile = outcome.changedSecretFile
	s.secretWriteConflict = outcome.secretWriteConflict
	s.removedSecretFile = outcome.removedSecretFile
	s.writtenSecrets = outcome.writtenSecrets
	s.unconfirmedWrites = outcome.unconfirmed
}

// err names what the seed left uncopied: the host files it could not sanitize,
// read, or write, the config files the agent's merge would never read, the
// instruction files that look like they hold a secret, the skills with
// non-Markdown files no one accepted, the symlinks leaving the home, and the number of
// instruction files past the seed cap. It is the one reporting point, so the
// caller's warning covers every reason; nil when nothing was skipped.
// addInstructions records the instruction files the seed skipped.
func (s *seedSkips) addInstructions(instructions instructionSeedOutcome) {
	s.unseedable = append(s.unseedable, instructions.unseedable...)
	s.secretShapedInstruction = instructions.secretShaped
	s.screenedInstructions = instructions.screened
	s.unscreenedInstructions = instructions.unscreened
	s.unreadableConfigs = instructions.unreadableConfigs
	s.scriptedSkills = instructions.scriptedSkills
	s.unofferedSkills = instructions.unofferedSkills
	s.changedInstructions = instructions.changed
	s.escapingLinks = instructions.escapingLinks
	s.overCapInstructions = instructions.overCap
}

func (s seedSkips) err() error {
	var clauses []string
	addList := func(format string, paths []string) {
		if len(paths) > 0 {
			clauses = append(clauses, fmt.Sprintf(format, len(paths), truncatedList(paths)))
		}
	}
	clauses = append(clauses, s.refused...)
	if s.unsavedPatterns {
		clauses = append(clauses, "the accepted paths could not be saved to learn.safe-key-patterns")
	}
	if s.unconfirmedPatterns {
		clauses = append(clauses, "the accepted paths were saved to learn.safe-key-patterns, but the save could "+
			"not be confirmed durable; check the per-repository config")
	}
	addList("left %d managed config file(s) from a failed install in place; remove them before you retry: %s",
		s.partial)
	addList("kept %d managed config file(s) that changed during a failed install; a secret they name may "+
		"no longer be declared, so delete them before you retry: %s", s.preservedCopies)
	if len(s.withheld) > 0 {
		clauses = append(clauses, fmt.Sprintf(
			"did not copy %d instruction file(s), because the config install failed: %s (copying them into %s "+
				"yourself replaces a legacy config of this agent in other checkouts)",
			len(s.withheld), strings.Join(s.withheld, ", "), s.instructionDir))
	}
	addList("wrote %d file(s) whose durability could not be confirmed; check them after a crash or power loss: %s",
		s.unconfirmedWrites)
	declared := fmt.Sprintf("the install wrote %s there, and each of these it still holds stays declared and is "+
		"bound to sessions, including this run, until you delete its entry", strings.Join(s.writtenSecrets, ", "))
	if s.unrestoredSecretFile != "" {
		clauses = append(clauses, fmt.Sprintf("could not restore %s after a failed install. Note that %s, so "+
			"restore or reconcile it before you retry", s.unrestoredSecretFile, declared))
	}
	if s.changedSecretFile != "" {
		reason := "because it changed during a failed install"
		if s.secretWriteConflict {
			reason += ": a secret write conflicted with another writer's edit"
		}
		clause := fmt.Sprintf("left %s as it is, %s", s.changedSecretFile, reason)
		if len(s.writtenSecrets) > 0 {
			clause += fmt.Sprintf(". Note that %s, so reconcile it before you retry", declared)
		} else {
			clause += "; reconcile it before you retry"
		}
		clauses = append(clauses, clause)
	}
	if s.removedSecretFile != "" {
		clauses = append(clauses, fmt.Sprintf("%s was removed during a failed install and was not restored, so "+
			"restore any declarations you still need before you retry", s.removedSecretFile))
	}
	addList("skipped %d host file(s) that could not be seeded: %s", s.unseedable)
	addList("kept %d managed config file(s) that already exist instead of the host copy: %s", s.existing)
	addList("skipped %d host config file(s) whose secret could not be bound: %s", s.unbound)
	addList("skipped %d host config file(s) the agent merges no snippet for: %s", s.unmergeable)
	addList("skipped %d instruction file(s) that look like they hold a secret: %s", s.secretShapedInstruction)
	addList("skipped %d instruction file(s) that hold the value of a variable or credential your config names; "+
		"remove it, then copy them yourself: %s", s.screenedInstructions)
	if len(s.unscreenedInstructions) > 0 {
		clauses = append(clauses, fmt.Sprintf(
			"did not copy %d instruction file(s), because these config files could not be read, so their secrets "+
				"cannot be screened for: %s; files left uncopied: %s", len(s.unscreenedInstructions),
			strings.Join(s.unreadableConfigs, ", "), truncatedList(s.unscreenedInstructions)))
	}
	addList("skipped %d skill(s) with non-Markdown files, which are copied only after a yes; run the setup in a "+
		"terminal or copy them yourself: %s", s.scriptedSkills)
	addList(
		"skipped %d skill(s) with non-Markdown files and a symlink or dotfile inside; copy them yourself: %s",
		s.unofferedSkills,
	)
	addList("skipped %d instruction file(s) or skill(s) that changed while setup asked; run the setup again: %s",
		s.changedInstructions)
	addList("skipped %d symlink(s) that resolve outside your home: %s", s.escapingLinks)
	if s.overCapInstructions > 0 {
		clauses = append(clauses, fmt.Sprintf(
			"skipped %d instruction file(s) over the seed cap of %d files and %d bytes",
			s.overCapInstructions,
			maxSeedInstructionFiles,
			maxSeedInstructionBytes,
		))
	}
	if len(clauses) == 0 {
		return nil
	}
	return fmt.Errorf("firstrun: %s", strings.Join(clauses, "; "))
}

// maxListedSkips is how many paths one skip clause names before it only counts
// the rest, so a large refused tree does not flood the warning.
const maxListedSkips = 10

// truncatedList joins paths, naming at most maxListedSkips and counting the
// rest ("and N more").
func truncatedList(paths []string) string {
	if len(paths) <= maxListedSkips {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s, and %d more",
		strings.Join(paths[:maxListedSkips], ", "), len(paths)-maxListedSkips)
}

// preparedFile is a host config file the seed can sanitize: its credentials,
// held in memory only, and the placeholdered content of its managed copy.
type preparedFile struct {
	seedCandidate

	credentials   []readback.Credential
	placeholdered string
}

// admittedFile is a prepared file whose bindings all hold, with the secrets the
// seed writes for it (a reused declaration is not rewritten).
type admittedFile struct {
	preparedFile

	newBindings []readback.Credential
}

// prepareHostFile reads one host config file under the read-back cap,
// classifies it, and substitutes every classified value, refusing — with an
// error — a file it cannot sanitize, so a raw value never reaches the managed
// scope. It writes nothing.
func (run seedRun) prepareHostFile(candidate seedCandidate) (preparedFile, error) {
	content, ok := readback.ReadCappedFile(candidate.hostPath, readback.MaxHashedBytes)
	if !ok {
		return preparedFile{}, fmt.Errorf("unreadable or over the %d-byte cap", readback.MaxHashedBytes)
	}
	// gomutants:disable-next-line BRANCH_IF reason="a known-format decode failure is refused identically downstream: SanitizeConfig retains the value and leaves the file unseeded either way"
	if _, _, err := readback.ClassifyConfigContent(candidate.path, content, run.agentName); err != nil {
		return preparedFile{}, err
	}
	// The classification carries no value, so re-read the credentials to
	// substitute them in memory.
	credentials := readback.InlineCredentialsIn(candidate.path, content)
	placeholdered, ok := placeholderStaticValues(
		candidate.path, content, credentials, agent.NativeEnvIndirectionKey(run.agentName))
	if !ok {
		return preparedFile{}, errors.New("a credential could not be replaced by a placeholder")
	}
	return preparedFile{seedCandidate: candidate, credentials: credentials, placeholdered: placeholdered}, nil
}

// admit decides every prepared file's bindings before the seed writes
// anything, and returns the files it may install and the refused ones with
// their reason.
func (run seedRun) admit(prepared []preparedFile) ([]admittedFile, []string) {
	var admitted []admittedFile
	var refused []string
	for _, file := range prepared {
		newBindings, err := run.bindings(file.credentials)
		if err != nil {
			refused = append(refused, file.hostPath+" ("+err.Error()+")")
			continue
		}
		admitted = append(admitted, admittedFile{preparedFile: file, newBindings: newBindings})
	}
	return admitted, refused
}

// managedCopy is the path of candidate's managed copy.
func (run seedRun) managedCopy(candidate seedCandidate) string {
	return filepath.Join(run.targetDir, filepath.Base(candidate.hostPath))
}

// installAdmitted installs each admitted file and returns what the installs
// left, the host files they could not install, and the managed copies they
// kept. A managed copy already in place, such as one a learn review saved
// while the seed waited for the lock, is the user's newer choice: the host
// copy does not replace it. A secret-file conflict stops the installs and
// leaves the competing edit untouched, reporting the remaining host files as
// unseedable too.
func (run seedRun) installAdmitted(admitted []admittedFile) (installOutcome, []string, []string) {
	var outcome installOutcome
	var failed, existing []string
	for index, file := range admitted {
		managedCopy := run.managedCopy(file.seedCandidate)
		if _, err := os.Lstat(managedCopy); err == nil {
			existing = append(existing, managedCopy)
			continue
		}
		installed, err := run.installHostFile(file)
		outcome.migrated += installed.migrated
		outcome.writtenSecrets = append(outcome.writtenSecrets, installed.writtenSecrets...)
		if installed.changedSecretFile != "" {
			outcome.changedSecretFile = installed.changedSecretFile
			outcome.secretWriteConflict = installed.secretWriteConflict
		}
		if err == nil {
			continue
		}
		failed = append(failed, file.hostPath)
		if errors.Is(err, envsecret.ErrSecretFileChanged) {
			for _, remaining := range admitted[index+1:] {
				failed = append(failed, remaining.hostPath)
			}
			break
		}
	}
	return outcome, failed, existing
}

// installHostFile writes an admitted file's new secrets, then its managed copy,
// and returns what the install left. A secret left by a failed copy write
// activates nothing: admit found no reference to its name. On a conflict no
// managed copy is written and the competing edit stays as it is.
func (run seedRun) installHostFile(file admittedFile) (installOutcome, error) {
	var outcome installOutcome
	written, err := writeSeedSecrets(run.scopeDir, file.newBindings)
	outcome.writtenSecrets = written
	if err != nil {
		if errors.Is(err, envsecret.ErrSecretFileChanged) {
			outcome.changedSecretFile = run.secretFile()
			outcome.secretWriteConflict = true
		}
		return outcome, err
	}
	if err := atomicwrite.WriteFileMode(
		run.managedCopy(file.seedCandidate), []byte(file.placeholdered), managedConfigMode,
	); err != nil {
		return outcome, fmt.Errorf("write managed config %s: %w", file.path, err)
	}
	outcome.migrated = len(file.credentials)
	return outcome, nil
}

// isUnitHomePath reports whether rel is, by its whole home-relative path, a file
// of the agent's config unit; a file that only shares a member's base name is not.
func isUnitHomePath(agentName, rel string) bool {
	profile, _ := agent.Lookup(agentName)
	// An agent without a unit has no home paths.
	unit, _ := agent.ConfigUnitOf(profile)
	return slices.Contains(unit.HomePaths(), rel)
}

// hostRelativePath returns hostPath's path relative to hostHome, or its base
// name when it is not under hostHome. The classifier reads a home-relative path
// so a login store is recognized by its trailing elements.
func hostRelativePath(hostHome, hostPath string) string {
	rel, err := filepath.Rel(hostHome, hostPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Base(hostPath)
	}
	return filepath.ToSlash(rel)
}

// bindings returns the credentials whose secret the seed writes: a credential
// another host file claims differently, one a project or user scope declares
// differently, or one whose new secret would activate an older agent config's
// reference refuses the file. A project declaration blocks the name before a
// matching user binding can be reused; otherwise a compatible user binding is
// reused, not rewritten. Its errors name a binding and a path, never a value.
func (run seedRun) bindings(credentials []readback.Credential) ([]readback.Credential, error) {
	var newBindings []readback.Credential
	for _, credential := range credentials {
		if run.conflicted[credential.EnvVar] {
			return nil, fmt.Errorf("%s is claimed with a different value or host scope by another host config",
				credential.EnvVar)
		}
		projectFile, err := secretbinding.ProjectDeclaration(run.paths, credential.EnvVar)
		if err != nil {
			return nil, err
		}
		if projectFile != "" {
			return nil, fmt.Errorf(
				"%s is declared by the project in %s; a per-slug binding would send it to every clone",
				credential.EnvVar,
				projectFile,
			)
		}
		decision, err := secretbinding.Decide(secretbinding.Request{
			Paths:            run.paths,
			Slug:             run.slug,
			EnvVar:           credential.EnvVar,
			Spec:             seedSecretSpec(credential),
			Provider:         credential.Provider,
			MovedHomeTargets: nil,
		})
		if err != nil {
			return nil, err
		}
		switch decision.Outcome {
		case secretbinding.Conflict:
			return nil, errors.New(decision.Reason)
		case secretbinding.Write:
			newBindings = append(newBindings, credential)
		case secretbinding.Reuse:
		}
	}
	return newBindings, nil
}

// seedSecretSpec is the declaration the seed writes for credential.
func seedSecretSpec(credential readback.Credential) envsecret.SecretSpec {
	spec := envsecret.SecretSpec{
		Value:       credential.Value,
		Hosts:       credential.Hosts,
		Placeholder: envsecret.PlaceholderFor(credential.EnvVar),
	}
	// An imported credential names its headers; a dotenv key's field is a hint
	// and narrows nothing.
	spec.HeaderFields = credential.HeaderFields
	return spec
}

// writeSeedSecrets writes each static credential to the per-slug secret file,
// returning the names it installed before any failure.
func writeSeedSecrets(dir string, credentials []readback.Credential) ([]string, error) {
	var written []string
	for _, credential := range credentials {
		_, err := writeTransferSecret(dir, credential)
		if err == nil || errors.Is(err, atomicwrite.ErrInstalled) {
			written = append(written, credential.EnvVar)
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// writeSeedSecret writes a static credential to the per-slug secret file
// through the shared secret writer, so the value lands exactly where the VM
// build reads it. The value is never logged; only env.secret.yaml holds it.
func writeSeedSecret(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
	edit, err := envsecret.EditSecretSpec(dir, credential.EnvVar, seedSecretSpec(credential))
	if err != nil {
		err = fmt.Errorf("firstrun: write secret %s: %w", credential.EnvVar, err)
	}
	return edit, err
}

// placeholderStaticValues replaces every static credential value in content with
// its ${ENVVAR} placeholder through the shared readback sanitizer, with the
// host-seed guard on: a non-reference string under a secret-shaped key the walk
// did not name (e.g. an MCP Authorization header, or an options.accessToken)
// refuses the file rather than let a raw value through. ok is false when a
// credential cannot be migrated — it has no value, or no host to scope it; an
// absent env-var name is refused identically by the sanitizer downstream — or
// when the sanitizer refuses the content, so the caller leaves the file unseeded
// rather than copy a raw value or an orphan placeholder.
func placeholderStaticValues(
	path string,
	content []byte,
	credentials []readback.Credential,
	indirectionKey string,
) (string, bool) {
	for _, credential := range credentials {
		if credential.Value == "" || len(credential.Hosts) == 0 {
			return "", false
		}
	}
	return transfer.SanitizeConfig(content, transfer.SanitizeParams{
		Path:                       path,
		Credentials:                credentials,
		AllCredentials:             credentials,
		AllowedEnvVars:             nil,
		IndirectionKey:             indirectionKey,
		RefuseUndeclaredSecretKeys: true,
	})
}

// projectReferenceWarnings returns what to tell the user about each secret the
// per-slug scope declares now and did not in declaredBefore.
func (run seedRun) projectReferenceWarnings(declaredBefore map[string]bool) []string {
	declared, _ := envsecret.SecretSpecNames(run.scopeDir)
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if declaredBefore[name] {
			continue
		}
		if warning := secretbinding.ProjectWarning(run.paths, run.slug, name); warning != "" {
			warnings = append(warnings, warning)
		}
	}
	return warnings
}
