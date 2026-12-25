package firstrun

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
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

// headerSecrets walks every member with patterns, so a token a pattern covers in
// a later member is named too.
func (run seedRun) headerSecrets(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations,
) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, member := range members {
		file := run.transferMember(policy, members, member, patterns, declared)
		secrets = append(secrets, headerSecretsOf(file)...)
	}
	return secrets
}

// headerSecretsOfAdmitted returns the header tokens an install of admitted stores.
func headerSecretsOfAdmitted(admitted []admittedTransfer) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, file := range admitted {
		secrets = append(secrets, headerSecretsOf(file.transferredFile)...)
	}
	return secrets
}

// headerSecretsOf returns the header tokens a transfer of files stores.
func headerSecretsOf(files ...transferredFile) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, file := range files {
		for _, credential := range file.result.Credentials {
			if credential.Field != "" {
				secrets = append(secrets, transfer.HeaderSecret{Path: credential.Path, Host: credential.Hosts[0]})
			}
		}
	}
	return secrets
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

// OmitOffer asks the user to import a host file without the whole entries that
// refuse it, each named by its location and the reason it refuses. The entries
// stay in the host config; only the managed copy lacks them.
type OmitOffer struct {
	Agent    string
	HostPath string
	Entries  []OmittedEntry
}

// OmittedEntry is one entry an OmitOffer would leave out: the rendered location
// of its path (its id shows only when it fits a reviewed grammar) and why it
// refuses.
type OmittedEntry struct {
	Location []string
	Reason   string
}

// HookOffer asks the user to import the hooks of a host file that can run in
// the sandbox. Runnable may be empty: accepting then imports the file without
// its hooks. Each hook's Shown is safe to print.
type HookOffer struct {
	Agent    string
	HostPath string
	// MoreHostPaths are further files the hooks come from.
	MoreHostPaths []string
	Runnable      []transfer.Hook
	Blocked       []transfer.Hook
	// Needs names, per runnable hook, what it uses that the sandbox will not
	// have. A hook without an entry is not thereby known to work.
	Needs map[transfer.Hook]hookcheck.Needs
	// NeedsNode are the runnable hooks that need node, which the default image
	// lacks.
	NeedsNode []transfer.Hook
	// TurnedOffOnHost reports that the host turns some hook off, which the
	// import does not keep.
	TurnedOffOnHost bool
}

// SecretOffer asks the user to create secrets the host config references by
// {env:NAME} and nothing declares: each is named with the host it would be sent
// to and the one header it is limited to. Values are never part of the offer.
type SecretOffer struct {
	Agent   string
	Secrets []transfer.MissingSecret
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

// offerHooks offers, per member whose hooks no saved pattern authorizes, to
// import the ones that can run in the sandbox. The offer is made only when the
// file would then import, so a user never consents to hooks a later refusal
// makes useless.
func (run seedRun) offerHooks(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) {
	collected.hooks, collected.declinedHooks = map[string]hookSelection{}, map[string]bool{}
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), collected.created)
	patterns := slices.Concat(opts.Patterns, collected.patterns)
	for _, member := range members {
		run.offerMemberHooks(collected, policy, members, member, patterns, declared, opts)
	}
}

func (run seedRun) offerMemberHooks(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, member seedCandidate,
	patterns []keypattern.Pattern, declared envsecret.TransferDeclarations, opts SeedOptions,
) {
	base := run.transferMember(policy, members, member, patterns, declared)
	review, ok := transfer.ReviewHooks(base.result.Original, run.hookScripts.check)
	if !ok {
		return
	}
	// The unit has to install with all hooks that can run; leaving some of them
	// out refuses nothing more.
	hooks := map[string]hookSelection{member.hostPath: selectionOf(review, review.Runnable)}
	offeredRaw, _ := hookAuthorization(review.Runnable)
	admitted, importable := run.dryRunWithHooks(*collected, policy, members, hooks, offeredRaw, opts)
	if !importable {
		return
	}
	// Only an admitted unit names its credentials, so the scripts are judged again.
	run.hookScripts.credentials = credentialValues(admitted)
	review, _ = transfer.ReviewHooks(base.result.Original, run.hookScripts.check)
	offer := HookOffer{
		Agent:           run.agentName,
		HostPath:        member.hostPath,
		MoreHostPaths:   nil,
		Runnable:        review.Runnable,
		Blocked:         review.Blocked,
		Needs:           run.hookNeeds(base.result.Original, review.Runnable),
		NeedsNode:       run.hookScripts.needingNode(review.Runnable),
		TurnedOffOnHost: false,
	}
	selected, accepted := run.selectHooks(offer, opts)
	if !accepted {
		collected.declinedHooks[member.hostPath] = true
		return
	}
	collected.hooks[member.hostPath] = selectionOf(review, selected.chosen)
	collected.nodeHooks = selected.nodeHooks
	collected.leftOutHooks = append(collected.leftOutHooks, selected.leftOut...)
	collected.scripts = append(collected.scripts, selected.scripts...)
	raw, patterns := hookAuthorization(selected.chosen)
	collected.raw = append(collected.raw, raw...)
	collected.patterns = append(collected.patterns, patterns...)
}

// selectedHooks is the user's answer to a hook offer: the hooks to import, the
// scripts they call, those among them that need node, and the hooks that stay
// out because they cannot run.
type selectedHooks struct {
	chosen    []transfer.Hook
	leftOut   []transfer.Hook
	scripts   []string
	nodeHooks []transfer.Hook
}

// selectHooks asks which hooks of the offer to import and, for those that need
// it, whether to import them without node in the default image. It reports
// false when the user imports none although some can run.
func (run seedRun) selectHooks(offer HookOffer, opts SeedOptions) (selectedHooks, bool) {
	//exhaustruct:ignore // the zero selection imports nothing
	none := selectedHooks{}
	chosen, accepted := opts.SelectHooks(offer)
	if !accepted {
		// gomutants:disable-next-line RETURN_ZERO reason="none is the zero value"
		return none, false
	}
	leftOut := slices.Clone(offer.Blocked)
	nodeHooks := run.hookScripts.needingNode(chosen)
	if len(nodeHooks) > 0 && opts.ImportNodeHooks != nil && !opts.ImportNodeHooks(nodeHooks) {
		chosen = withoutHooks(chosen, nodeHooks)
		for _, hook := range nodeHooks {
			hook.Reason = needsNodeReason
			leftOut = append(leftOut, hook)
		}
		nodeHooks = nil
	}
	if len(chosen) == 0 && len(offer.Runnable) > 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="none is the zero value"
		return none, false
	}
	var scripts []string
	for _, hook := range chosen {
		if hook.Script != "" {
			scripts = append(scripts, hook.Script)
		}
	}
	return selectedHooks{chosen: chosen, leftOut: leftOut, scripts: scripts, nodeHooks: nodeHooks}, true
}

// hookSelection is what the user agreed to import of one hooks table.
type hookSelection struct {
	// fingerprint is that of the reviewed table.
	fingerprint string
	// kept are the positions of the selected handlers.
	kept []int
}

func selectionOf(review transfer.HookReview, chosen []transfer.Hook) hookSelection {
	var kept []int
	for _, hook := range chosen {
		kept = append(kept, hook.Position)
	}
	return hookSelection{fingerprint: review.Fingerprint, kept: kept}
}

// withoutHooks are those of hooks that are not in others.
func withoutHooks(hooks, others []transfer.Hook) []transfer.Hook {
	return slices.DeleteFunc(slices.Clone(hooks), func(hook transfer.Hook) bool {
		return slices.Contains(others, hook)
	})
}

// hookAuthorization is what accepting chosen authorizes: the write-back needs
// the saved pattern only for hooks that are installed.
func hookAuthorization(chosen []transfer.Hook) ([]string, []keypattern.Pattern) {
	if len(chosen) == 0 {
		return nil, nil
	}
	// The literal is a valid pattern.
	compiled, _ := keypattern.Compile(hooksPattern)
	return []string{hooksPattern}, []keypattern.Pattern{compiled}
}

// hooksPattern authorizes the hooks table.
const hooksPattern = "hooks.**"

// underHooks reports whether path lies in the hooks table.
func underHooks(path []string) bool { return slices.Index(path, "hooks") == 0 }

// declaresHooks reports whether declaring file's unreviewed paths would
// authorize hooks.
func declaresHooks(file transferredFile) bool {
	return slices.ContainsFunc(file.result.Declarable, func(refused transfer.DeclarablePath) bool {
		return underHooks(refused.Path)
	})
}

// credentialValues are the values of the credentials the admitted files hold.
func credentialValues(admitted []admittedTransfer) []string {
	var values []string
	for _, file := range admitted {
		for _, credential := range file.result.Credentials {
			values = append(values, credential.Value)
		}
	}
	return values
}

// dryRunWithHooks dry-runs the install as a user who accepts the hook
// selection and every later offer would get it.
func (run seedRun) dryRunWithHooks(
	collected declarations, policy transfer.TransferPolicy, members []seedCandidate, hooks map[string]hookSelection,
	raw []string, opts SeedOptions,
) ([]admittedTransfer, bool) {
	var decl declarations
	decl.created, decl.hooks, decl.raw = collected.created, hooks, raw
	for _, pattern := range raw {
		compiled, _ := keypattern.Compile(pattern)
		decl.patterns = append(decl.patterns, compiled)
	}
	return run.dryRunInstall(policy, members, decl, opts)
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

// offerMissingSecrets offers to create the secrets the members' {env:NAME}
// references lack, under the patterns accepted so far. A variable the host does
// not set, and a name two references scope differently, are not offered: their
// references keep refusing.
func (run seedRun) offerMissingSecrets(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations, opts SeedOptions,
) []transfer.MissingSecret {
	var missing []transfer.MissingSecret
	for _, member := range members {
		file := run.transferMember(policy, members, member, patterns, declared)
		missing = append(missing, file.result.Missing...)
	}
	offerable := run.offerableSecrets(missing, declared)
	if len(offerable) == 0 {
		return nil
	}
	offerable, installable := run.installableWith(policy, members, offerable, opts)
	if !installable || len(offerable) == 0 {
		return nil
	}
	if !opts.CreateSecrets(SecretOffer{Agent: run.agentName, Secrets: offerable}) {
		return nil
	}
	return offerable
}

// installableWith dry-runs the install with offerable created. It returns the
// offered secrets the unit still references, and false when the unit would be
// refused.
// A secret is offered only then, so a user never consents to one a later
// refusal makes useless, and a refusal rule added to the install is honoured
// here by construction.
func (run seedRun) installableWith(
	policy transfer.TransferPolicy, members []seedCandidate, offerable []transfer.MissingSecret, opts SeedOptions,
) ([]transfer.MissingSecret, bool) {
	// Each pass either settles or drops at least one secret, so the loop ends.
	for len(offerable) > 0 {
		var decl declarations
		decl.created = offerable
		admitted, ok := run.dryRunInstall(policy, members, decl, opts)
		if !ok {
			return nil, false
		}
		referenced := slices.DeleteFunc(slices.Clone(offerable), func(secret transfer.MissingSecret) bool {
			return !slices.ContainsFunc(admitted, func(file admittedTransfer) bool {
				return slices.Contains(file.result.Dependencies, secret.EnvVar)
			})
		})
		if len(referenced) == len(offerable) {
			return offerable, true
		}
		// An omission left a secret unreferenced: judge the unit on the rest.
		offerable = referenced
	}
	return nil, false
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

// installPreconditionsHold repeats the read-only refusals the install makes
// before its first write: a managed copy already in place, an invalid secret
// file, or a secret file the install would have to write through a link.
func (run seedRun) installPreconditionsHold(policy transfer.TransferPolicy, admitted []admittedTransfer) bool {
	return envsecret.ValidateSecretFiles(configpaths.ConfigScopes(run.paths, run.slug)) == nil &&
		len(run.existingCopies(policy)) == 0 && (!writesSecrets(admitted) || !run.secretFileIsLink())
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

// offerableSecrets keeps one entry per secret name whose host variable is set
// and whose references agree on host and header.
func (run seedRun) offerableSecrets(
	missing []transfer.MissingSecret, declared envsecret.TransferDeclarations,
) []transfer.MissingSecret {
	var offerable []transfer.MissingSecret
	first := map[string]transfer.MissingSecret{}
	disagreeing := map[string]bool{}
	for _, secret := range missing {
		if earlier, seen := first[secret.EnvVar]; seen {
			if earlier.Host != secret.Host || earlier.HeaderField != secret.HeaderField {
				disagreeing[secret.EnvVar] = true
			}
			continue
		}
		first[secret.EnvVar] = secret
		// The project's declaration wins at run time, so a per-slug secret would
		// be dead; a name declared header-bound refuses a differently scoped reference.
		_, headerBound := declared.HeaderBound[secret.EnvVar]
		_, projectOwned := declared.ProjectOwned[secret.EnvVar]
		if headerBound || projectOwned || declared.AnyHost[secret.EnvVar] {
			continue
		}
		value := run.hostVariable(secret.EnvVar)
		if usableSecretValue(value) && run.bindable(secret, value) {
			offerable = append(offerable, secret)
		}
	}
	return slices.DeleteFunc(offerable, func(secret transfer.MissingSecret) bool { return disagreeing[secret.EnvVar] })
}

// bindable reports whether the secret binding would not conflict now: a name an
// older agent config already references without a declaration would be
// refused under the lock, after the user consented.
func (run seedRun) bindable(secret transfer.MissingSecret, value string) bool {
	_, err := run.bindings([]readback.Credential{createdCredential(secret, value)})
	return err == nil
}

// createdCredential is the secret a created offer stores for secret.
func createdCredential(secret transfer.MissingSecret, value string) readback.Credential {
	return readback.Credential{
		Kind: readback.CredentialStatic, Source: "", Provider: "", EnvVar: secret.EnvVar, Field: secret.HeaderField,
		Hosts: []string{secret.Host}, Value: value, Path: secret.Path,
	}
}

// admitSecrets queues the created secrets and then refuses a unit whose hook
// scripts would carry one of its credentials into the sandbox: the settings may
// have named a new one since the offer.
func (run seedRun) admitSecrets(
	decl declarations, admitted []admittedTransfer, declared envsecret.TransferDeclarations,
) ([]string, string) {
	names, refusal := run.addCreatedSecrets(decl.created, admitted, declared)
	run.hookScripts.credentials = credentialValues(admitted)
	if run.hookScripts.anyHoldsCredential(decl.scripts) {
		refusal = "Did not copy the transfer unit: a hook script holds a credential of your settings, " +
			"which would reach the sandbox with it; remove it from the script and run again."
	}
	return names, refusal
}

// addCreatedSecrets queues the offered secrets some admitted member still
// references, with their values read from the host environment now, on the
// first admitted member's writes so the install rolls them back with it. It
// returns their names, or a refusal when a variable is no longer usable or a
// binding conflicts.
func (run seedRun) addCreatedSecrets(
	created []transfer.MissingSecret, admitted []admittedTransfer, declared envsecret.TransferDeclarations,
) ([]string, string) {
	if len(admitted) == 0 {
		return nil, ""
	}
	var credentials []readback.Credential
	var claimedNames []string
	for _, secret := range created {
		referenced := slices.ContainsFunc(admitted, func(file admittedTransfer) bool {
			return slices.Contains(file.result.Dependencies, secret.EnvVar)
		})
		if !referenced {
			continue
		}
		if _, projectOwned := declared.ProjectOwned[secret.EnvVar]; projectOwned {
			return nil, "Did not copy the transfer unit: " + secret.EnvVar +
				" is declared in the project's env.secret.yaml, which overrides a created secret; declare it for" +
				" this host there or remove it from the project file."
		}
		value := run.hostVariable(secret.EnvVar)
		if !usableSecretValue(value) {
			return nil, "Did not copy the transfer unit: the host variable " + secret.EnvVar +
				" is no longer set to a usable value, so its secret was not created; set it and run again."
		}
		credential := createdCredential(secret, value)
		pending, claimed := pendingBinding(admitted, secret.EnvVar)
		if claimed && !envsecret.SpecsCompatible(seedSecretSpec(pending), seedSecretSpec(credential)) {
			return nil, "Did not copy the transfer unit: " + secret.EnvVar +
				" is also claimed by a credential in the config with a different value or host scope; remove" +
				" one of the two."
		}
		if residue := admittedResidue(admitted, value); residue != "" {
			return nil, residue
		}
		if !claimed {
			credentials = append(credentials, credential)
		}
		if claimed {
			claimedNames = append(claimedNames, secret.EnvVar)
		}
	}
	bindings, err := run.bindings(credentials)
	if err != nil {
		return nil, "Did not copy the transfer unit: " + err.Error() + "."
	}
	admitted[0].newBindings = append(admitted[0].newBindings, bindings...)
	// A secret the install writes, or a pending binding of the unit it shares,
	// counts as created; one a user scope already declares compatibly is reused.
	for _, binding := range bindings {
		claimedNames = append(claimedNames, binding.EnvVar)
	}
	return claimedNames, ""
}

// admittedResidue refuses a created secret whose value an admitted member's
// installed document still holds, the way walked credentials are checked.
func admittedResidue(admitted []admittedTransfer, value string) string {
	for _, file := range admitted {
		if transfer.DocumentContains(file.result.Installed, value) {
			return transfer.Render(file.hostPath, "", transfer.TransferSeed,
				[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonExcludedPath)})
		}
	}
	return ""
}

// pendingBinding returns the secret an admitted member already queues under
// envVar, so a created secret never writes the same name twice.
func pendingBinding(admitted []admittedTransfer, envVar string) (readback.Credential, bool) {
	for _, file := range admitted {
		for _, binding := range file.newBindings {
			if binding.EnvVar == envVar {
				return binding, true
			}
		}
	}
	return readback.Credential{}, false
}

// minimumSecretLength is the shortest host value worth storing as a secret: a
// shorter one ("1", "true") is no credential, and the install's residue check,
// which looks for the value inside the installed config, would refuse the file.
const minimumSecretLength = 8

// maximumSecretLength bounds a stored value: a credential is a few hundred bytes.
const maximumSecretLength = 8192

// usableSecretValue reports whether a host variable's value can be stored as a
// secret: valid UTF-8 of at least minimumSecretLength bytes on one line, without
// surrounding whitespace, control, format, or line-separator characters, which a
// header or key would carry into every request or a YAML writer would rewrite.
func usableSecretValue(value string) bool {
	return len(value) >= minimumSecretLength && len(value) <= maximumSecretLength && utf8.ValidString(value) &&
		strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, func(character rune) bool {
			return unicode.IsControl(character) || unicode.In(character, unicode.Cf, unicode.Zl, unicode.Zp)
		})
}

// withCreatedSecrets adds the secrets the seed creates to what the walk sees as
// declared, scoped as the offer named them.
func withCreatedSecrets(
	declared envsecret.TransferDeclarations,
	created []transfer.MissingSecret,
) envsecret.TransferDeclarations {
	declared.Hosts = maps.Clone(declared.Hosts)
	declared.HeaderBound = maps.Clone(declared.HeaderBound)
	for _, secret := range created {
		if secret.HeaderField != "" {
			declared.HeaderBound[secret.EnvVar] = envsecret.HeaderScope{
				Hosts: []string{secret.Host}, Fields: []string{secret.HeaderField},
			}
			continue
		}
		declared.Hosts[secret.EnvVar] = []string{secret.Host}
	}
	return declared
}

// omittedEntry is one entry an accepted offer leaves out of a host file.
type omittedEntry struct {
	path     []string
	location []string
}

// offerOmissions offers, per member that refuses, to leave out the whole
// entries (see transfer.OmittableEntries) whose omission lets the member import, and returns the
// accepted entries per host file. A member the omission would not fix, or one
// a remaining setting refers to a dropped entry of, is not offered.
func (run seedRun) offerOmissions(
	policy transfer.TransferPolicy, members []seedCandidate, declared envsecret.TransferDeclarations, opts SeedOptions,
) (map[string][]transfer.OmitEntry, []omittedEntry) {
	omit := map[string][]transfer.OmitEntry{}
	var omitted []omittedEntry
	for _, member := range members {
		base := run.transferMember(policy, members, member, opts.Patterns, declared)
		culprits := run.refusingEntries(policy, members, member, base, opts.Patterns, declared)
		if len(culprits) == 0 {
			continue
		}
		fixed := run
		fixed.omit = map[string][]transfer.OmitEntry{member.hostPath: entriesOf(culprits)}
		after := fixed.transferMember(policy, members, member, opts.Patterns, declared)
		if undeclarable(after) > 0 || run.unitRefersToOmitted(members, member, fixed) {
			continue
		}
		offer := OmitOffer{Agent: run.agentName, HostPath: member.hostPath, Entries: nil}
		for _, culprit := range culprits {
			offer.Entries = append(offer.Entries, OmittedEntry{Location: culprit.location, Reason: culprit.reason})
		}
		if !opts.OmitEntries(offer) {
			continue
		}
		for _, culprit := range culprits {
			omit[member.hostPath] = append(omit[member.hostPath], culprit.entry)
			omitted = append(
				omitted,
				omittedEntry{path: culprit.entry.Path, location: culprit.location},
			)
		}
	}
	return omit, omitted
}

// undeclarable counts the refusals no user-tier pattern could clear: an entry
// the seed would leave out is one whose omission reduces them, and a path the
// user may still authorize is the declare offer's, not the omission's.
func undeclarable(file transferredFile) int {
	return len(file.result.Refusals) - len(file.result.Declarable)
}

// unitRefersToOmitted reports whether a member other than omitting holds a
// setting that refers to an entry fixed leaves out: whatever else it refuses
// for, the import would still refuse after the omission.
func (run seedRun) unitRefersToOmitted(members []seedCandidate, omitting seedCandidate, fixed seedRun) bool {
	omitted := omittedPaths(fixed.omit)
	for _, other := range members {
		if other.hostPath == omitting.hostPath {
			continue
		}
		if run.memberRefersTo(other, omitted) {
			return true
		}
	}
	return false
}

// memberRefersTo reports whether a unit member, copied or not, holds a setting
// that refers to an entry at one of the omitted paths.
func (run seedRun) memberRefersTo(member seedCandidate, omitted [][]string) bool {
	content, _ := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
	format, _ := configdecode.FormatFor(member.path)
	document, _ := configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
	return transfer.ReferencesOmittedEntry(document, omitted)
}

// refusingEntry is a whole entry whose omission removes refusals.
type refusingEntry struct {
	entry    transfer.OmitEntry
	location []string
	reason   string
}

// omittedPaths returns the path of every entry left out, over all members.
func omittedPaths(omit map[string][]transfer.OmitEntry) [][]string {
	var paths [][]string
	for _, entries := range omit {
		for _, entry := range entries {
			paths = append(paths, entry.Path)
		}
	}
	return paths
}

func entriesOf(entries []refusingEntry) []transfer.OmitEntry {
	omit := make([]transfer.OmitEntry, 0, len(entries))
	for _, entry := range entries {
		omit = append(omit, entry.entry)
	}
	return omit
}

// refusingEntries returns the omittable entries of a refused member whose
// omission alone removes at least one refusal.
func (run seedRun) refusingEntries(
	policy transfer.TransferPolicy, members []seedCandidate, member seedCandidate, base transferredFile,
	patterns []keypattern.Pattern, declared envsecret.TransferDeclarations,
) []refusingEntry {
	var entries []refusingEntry
	if len(base.result.Refusals) == 0 {
		return entries
	}
	unnamed := 0
	for _, path := range transfer.OmittableEntries(policy, base.result.Original) {
		// Selected hooks stay, and their pruned table has no fingerprint of the host's.
		if run.hooks[member.hostPath].fingerprint != "" && underHooks(path) {
			continue
		}
		entry := transfer.OmitEntry{Path: path, Fingerprint: transfer.EntryFingerprint(base.result.Original, path)}
		trial := run
		trial.omit = map[string][]transfer.OmitEntry{member.hostPath: {entry}}
		after := trial.transferMember(policy, members, member, patterns, declared)
		removed := removedRefusals(base.result.Refusals, after.result.Refusals)
		if len(removed) == 0 {
			continue
		}
		highest, _ := transfer.Highest(removed)
		entries = append(entries, refusingEntry{
			entry: entry, location: entryLocation(path, &unnamed), reason: transfer.ReasonMeaning(highest.Reason),
		})
	}
	return entries
}

// removedRefusals returns the refusals of before that omitting an entry cleared:
// none when the omission left a setting referring to the entry, whose refusal
// stands in for the whole walk and clears nothing.
func removedRefusals(before, after []transfer.TransferRefusal) []transfer.TransferRefusal {
	if slices.ContainsFunc(after, func(refusal transfer.TransferRefusal) bool {
		return refusal.Reason == transfer.ReasonOmittedEntryReferenced
	}) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(before), func(refusal transfer.TransferRefusal) bool {
		return slices.ContainsFunc(after, func(remaining transfer.TransferRefusal) bool {
			return remaining.Reason == refusal.Reason && remaining.Offset == refusal.Offset
		})
	})
}

// entryLocation renders an entry's path for a prompt: a segment shows when it
// is a plain name and renders as "<key N>" otherwise.
func entryLocation(path []string, unnamed *int) []string {
	location := make([]string, 0, len(path))
	for _, segment := range path {
		if transfer.SafeEntryName(segment) {
			location = append(location, segment)
			continue
		}
		*unnamed++
		location = append(location, "<key "+strconv.Itoa(*unnamed)+">")
	}
	return location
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
		unsaved: false, unconfirmed: false, checkedOnly: nil, acceptedPatterns: nil,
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

// changedSinceQuestions reports whether a member refuses because a setting the
// questions covered changed after them.
func changedSinceQuestions(results []seedMemberWalk) bool {
	return slices.ContainsFunc(results, func(result seedMemberWalk) bool {
		return slices.ContainsFunc(result.file.result.Refusals, func(refusal transfer.TransferRefusal) bool {
			return refusal.Reason == transfer.ReasonOmittedEntryChanged
		})
	})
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
		refusals = append(refusals, renderUnitRefusal(split))
	}
	if _, refusal := transfer.MergeUnit(policy, kept.Originals()); refusal != nil {
		// The merge repeats a split the first check already named, possibly
		// against another member.
		if split == nil || split.Refusal.Reason != refusal.Refusal.Reason {
			refusals = append(refusals, renderUnitRefusal(refusal))
		}
	}
	return refusals
}

func renderUnitRefusal(refusal *transfer.UnitRefusal) string {
	return transfer.Render(
		refusal.File,
		"",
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
		residue = renderUnitRefusal(refusal)
	}
	for _, refusal := range []string{unofferedHeaderSecretRefusal(walked, decl), residue} {
		if refusal != "" {
			refusals = append(refusals, refusal)
		}
	}
	return refusals
}

// unofferedHeaderSecretRefusal refuses the unit when a header token under a
// pattern accepted in this run is not one the offer named: the host config
// changed while the dialog was open, and the token would be stored for a host
// or header the user did not see.
func unofferedHeaderSecretRefusal(walked []transferredFile, decl declarations) string {
	accepted := keypattern.NewSet(decl.patterns)
	for _, file := range walked {
		for _, secret := range headerSecretsOf(file) {
			offered := slices.ContainsFunc(decl.headerSecrets, func(named transfer.HeaderSecret) bool {
				return named.Host == secret.Host && slices.Equal(named.Path, secret.Path)
			})
			if accepted.Match(secret.Path, false) && !offered {
				return "Did not copy `" + file.hostPath + "`: a header token would be stored for a host or header " +
					"the import dialog did not name, because the config changed while it was open. Run it again."
			}
		}
	}
	return ""
}

// admitTransferred decides every installing member's bindings before the seed
// writes anything: a credential another member claims differently, one a user
// scope declares differently, or one whose name the project scope declares
// refuses the whole unit, and so does a dependency neither introduced nor
// declared.
func (run seedRun) admitTransferred(
	installs []transferredFile,
	declared envsecret.TransferDeclarations,
) ([]admittedTransfer, string) {
	var claimed []readback.Credential
	for _, file := range installs {
		claimed = append(claimed, file.result.Credentials...)
	}
	run.conflicted = conflictedSeedEnvVars(claimed)
	var admitted []admittedTransfer
	for _, file := range installs {
		introduced := map[string]bool{}
		for _, credential := range file.result.Credentials {
			if declared.ProjectOwned[credential.EnvVar] {
				return nil, file.hostPath + " (" + credential.EnvVar + " is declared in the project's env.secret.yaml, which overrides the seed's secret)"
			}
			introduced[credential.EnvVar] = true
		}
		for _, name := range file.result.Dependencies {
			// The walk already held a header-limited secret to its header.
			_, bound := declared.HeaderBound[name]
			if _, ok := declared.Hosts[name]; !ok && !bound && !introduced[name] {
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
func (run seedRun) existingCopies(policy transfer.TransferPolicy) []string {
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
	// preservedCopies are copies that changed after the install wrote them.
	preservedCopies []string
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

// errHookScript marks an install that failed on a script its hooks call.
var errHookScript = errors.New("could not write the hook script")

// installTransferred writes the scripts the unit's hooks call, so no hook is
// ever installed without its script, then every admitted member's new secrets,
// every managed copy, and the unit's accepted patterns. It snapshots the secret
// file, under the config read bound, only when it writes a secret. A failure removes the copies this call wrote
// and restores the secret file as it was, so the unit installs whole or not at
// all and a failed seed leaves no declaration behind; the outcome names what
// that rollback could not undo.
func (run seedRun) installTransferred(
	admitted []admittedTransfer, unit *transferUnit, scripts []string,
) (installOutcome, error) {
	var outcome installOutcome
	var secrets *fileSnapshot
	if writesSecrets(admitted) {
		snapshot, err := snapshotFile(run.secretFile())
		if err != nil {
			return installOutcome{}, err
		}
		secrets = snapshot
	}
	var written []managedCopy
	rollBack := func(cause error) (installOutcome, error) {
		// A rolled-back write is no longer in place, so none is unconfirmed.
		return run.rollBack(written, secrets), cause
	}
	if len(admitted) == 0 {
		// A refused unit installs no hook that would call one.
		scripts = nil
	}
	written, err := run.installScripts(scripts, &outcome)
	if err != nil {
		return rollBack(err)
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
		written = append(written, managedCopy{path: target, content: file.result.Content})
	}
	if !run.saveAcceptedPatterns(unit) {
		return rollBack(errPatternsUnsaved)
	}
	return outcome, nil
}

// installScripts copies the hook scripts at paths, stopping at the first that
// fails, and returns the copies it created.
func (run seedRun) installScripts(paths []string, outcome *installOutcome) ([]managedCopy, error) {
	var written []managedCopy
	for _, path := range paths {
		target := run.hookScripts.target(path)
		created, err := run.hookScripts.install(path)
		if !outcome.installed(target, err) {
			// gomutants:disable-next-line ERRORF_WRAP reason="the caller only prints the cause"
			return written, fmt.Errorf("%w `%s`: %w", errHookScript, target, err)
		}
		if created {
			written = append(written, managedCopy{path: target, content: run.hookScripts.load(path).content})
		}
	}
	return written, nil
}

// managedCopy is a copy this install wrote.
type managedCopy struct {
	path    string
	content []byte
}

// changed reports whether the path no longer holds the regular file the install
// wrote. A path that is gone has not changed: there is nothing left to keep.
func (c managedCopy) changed() bool {
	info, err := os.Lstat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	// Only a regular file is read: a FIFO would block, and a link is not the copy.
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	current, err := configread.ReadFile(c.path)
	return err != nil || !bytes.Equal(current, c.content)
}

// rollBack removes the copies a failed install wrote and, when the install
// writes secrets, restores the secret file from its snapshot. A copy that
// changed in between is kept. The outcome names what was kept, what could not
// be removed, and the secret file it could not restore, which may hold the
// user's own declarations and is never offered for removal.
func (run seedRun) rollBack(written []managedCopy, secrets *fileSnapshot) installOutcome {
	var outcome installOutcome
	for _, managed := range written {
		if managed.changed() {
			outcome.preservedCopies = append(outcome.preservedCopies, managed.path)
		} else if ignoreError(removeManagedCopy(managed.path), os.ErrNotExist) != nil {
			outcome.leftoverCopies = append(outcome.leftoverCopies, managed.path)
		}
	}
	if secrets != nil && secrets.restore() != nil {
		outcome.unrestoredSecretFile = secrets.path
	}
	return outcome
}

// removeDirectory is a seam so a test can fail a directory removal.
var removeDirectory = syscall.Rmdir

// removeEmptyDirectories removes root and the directories below it, deepest
// first, keeping every one that holds something.
func removeEmptyDirectories(root string) error {
	var directories []string
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			directories = append(directories, path)
		}
		return err
	})
	for _, directory := range slices.Backward(directories) {
		err := removeDirectory(directory)
		if err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, os.ErrNotExist) {
			// Rmdir reports a bare errno, which names no directory.
			return fmt.Errorf("remove %s: %w", directory, err)
		}
	}
	return ignoreError(walkErr, os.ErrNotExist)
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
func emptyTransferResult() transfer.TransferResult {
	//exhaustruct:ignore // no walk ran, so every field is empty
	return transfer.TransferResult{}
}

// installedOmissions returns the rendered locations of the offered entries an
// admitted member's locked walk actually left out.
func installedOmissions(offered []omittedEntry, admitted []admittedTransfer) [][]string {
	var locations [][]string
	for _, entry := range offered {
		installed := slices.ContainsFunc(admitted, func(file admittedTransfer) bool {
			return slices.ContainsFunc(file.result.Omitted, func(path []string) bool {
				return slices.Equal(path, entry.path)
			})
		})
		if installed {
			locations = append(locations, entry.location)
		}
	}
	return locations
}
