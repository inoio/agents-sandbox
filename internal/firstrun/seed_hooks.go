package firstrun

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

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
	// GroupOnlyVariables name, per runnable hook, the variables only an
	// approved project group supplies, which the shared per-slug hooks do not
	// see outside that group. Sorted; a hook reading none has no entry.
	GroupOnlyVariables map[transfer.Hook][]string
	// NeedsNode are the runnable hooks that need node, which the default image
	// lacks.
	NeedsNode []transfer.Hook
	// NodeAddState reports whether the launcher can add node to the project
	// Dockerfile and where its question stands, which the hooks prompt names.
	//exhaustruct:optional
	NodeAddState NodeAddState
	// TurnedOffOnHost reports that the host turns some hook off, which the
	// import does not keep.
	TurnedOffOnHost bool
	// Unsure names, per hook whose script the screen is unsure about, the find
	// the question decides: the script copies when the answer says so.
	Unsure map[transfer.Hook]UnsureSecret
	// DeclinedUnsure records the hooks whose unsure script the question offered
	// and the user chose not to copy. SelectHooks fills it; a hook merely left
	// unselected is absent.
	DeclinedUnsure map[transfer.Hook]bool
}

// UnsureSecret is the find a hook's script holds that may be a secret. Line is
// the 1-based line it is on, Text that line, shown only on request, and
// Variable the key-like variable to name the value by in `env.secret.yaml`.
type UnsureSecret struct {
	Line     int
	Text     string
	Variable string
}

// needsNodeHooks are hooks that need node and whose image does not already
// carry it. A profile whose package is an npm node bundle, such as pi's, runs
// its node hooks on its own node, so only the other profiles are asked to add
// node to the project Dockerfile.
func (run seedRun) needsNodeHooks(hooks []transfer.Hook) []transfer.Hook {
	if run.profile.ImageSpec().RequiresNode {
		return nil
	}
	return run.hookScripts.needingNode(hooks)
}

// offerHooks offers, per member whose hooks no saved pattern authorizes, to
// import the ones that can run in the sandbox. The offer is made only when the
// file would then import, so a user never consents to hooks a later refusal
// makes useless.
func (run seedRun) offerHooks(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) {
	collected.hooks = map[string]hookSelection{}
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
	offeredRaw := hookAuthorization(review.Runnable)
	admitted, importable := run.dryRunWithHooks(*collected, policy, members, hooks, offeredRaw, opts)
	if !importable {
		return
	}
	// Only an admitted unit names its credentials, so the scripts are judged again.
	run.hookScripts.credentials = credentialValues(admitted)
	review, _ = transfer.ReviewHooks(base.result.Original, run.hookScripts.check)
	review = review.Withholding(run.holdsCredential)
	// The dry run proved the secret files parse, so the load error hookNeeds
	// reports for an invalid file cannot occur here.
	needs, groupOnly, _ := run.hookNeeds(base.result.Original, review.Runnable)
	offer := HookOffer{
		Agent:              run.agentName,
		HostPath:           member.hostPath,
		MoreHostPaths:      nil,
		Runnable:           review.Runnable,
		Blocked:            review.Blocked,
		Needs:              needs,
		GroupOnlyVariables: groupOnly,
		NeedsNode:          run.needsNodeHooks(review.Runnable),
		TurnedOffOnHost:    false,
		Unsure:             unsureOfHooks(run.hookScripts, review.Runnable),
		DeclinedUnsure:     map[transfer.Hook]bool{},
	}
	selected, accepted := run.selectHooks(offer, opts)
	if !accepted {
		if len(review.Runnable) == 0 {
			// The question was whether to import the file without them.
			collected.importNothing = true
			return
		}
		// Declined hooks stay on the host: no summary may take them over.
		collected.hooks[member.hostPath] = selectionOf(review, nil)
		collected.leftOutNames = append(collected.leftOutNames, keyHooks)
		collected.leftOutHooks = append(collected.leftOutHooks, selected.leftOut...)
		collected.reportHooks(selected.report, member.hostPath)
		return
	}
	collected.hooks[member.hostPath] = selectionOf(review, selected.chosen)
	collected.nodeHooks = selected.nodeHooks
	collected.leftOutHooks = append(collected.leftOutHooks, selected.leftOut...)
	collected.reportHooks(selected.report, member.hostPath)
	collected.scripts = append(collected.scripts, selected.scripts...)
	collected.authorize(hookAuthorization(selected.chosen)...)
}

func (collected *declarations) reportHooks(hooks []transfer.Hook, hostPath string) {
	collected.leftOutHookParts = append(collected.leftOutHookParts, notImportedHooks(hooks, hostPath)...)
}

// selectedHooks is the user's answer to a hook offer: the hooks to import, the
// scripts they call, those among them that need node, and the hooks that stay
// out because they cannot run.
type selectedHooks struct {
	chosen  []transfer.Hook
	leftOut []transfer.Hook
	// report is every hook that stays on the host, also one the user did not
	// choose, each with its reason.
	report    []transfer.Hook
	scripts   []string
	nodeHooks []transfer.Hook
}

// unchosenHooks are the runnable hooks the user did not choose, apart from
// those whose script copy they declined.
func unchosenHooks(offer HookOffer, chosen []transfer.Hook, accepted bool) []transfer.Hook {
	var unchosen []transfer.Hook
	for _, hook := range offer.Runnable {
		if accepted && slices.Contains(chosen, hook) || offer.DeclinedUnsure[hook] {
			continue
		}
		hook.Reason = notSelectedReason
		unchosen = append(unchosen, hook)
	}
	return unchosen
}

// selectHooks asks which hooks of the offer to import and, for those that need
// it, whether to import them without node in the default image. It reports
// false when the user imports none although some can run, and then still names
// the hooks that stay out.
func (run seedRun) selectHooks(offer HookOffer, opts SeedOptions) (selectedHooks, bool) {
	chosen, accepted := opts.SelectHooks(offer)
	// The question decided about every unsure script: from here on, a script
	// without its answer stays out, whatever a later step reads.
	run.hookScripts.answered = true
	var declined []transfer.Hook
	for _, hook := range offer.Runnable {
		secret, unsure := offer.Unsure[hook]
		if !unsure {
			continue
		}
		// The question copied this hook's script only where it answered yes:
		// a chosen hook stays, a declined one names its script's line and keeps
		// the script out for every referrer.
		if accepted && slices.Contains(chosen, hook) {
			run.hookScripts.approveUnsure(hook.Script)
			continue
		}
		if !offer.DeclinedUnsure[hook] {
			continue
		}
		run.hookScripts.declineUnsure(hook.Script)
		hook.Reason = declinedSecretRefusal(secret.Line)
		declined = append(declined, hook)
	}
	unchosen := unchosenHooks(offer, chosen, accepted)
	if !accepted {
		report := slices.Concat(offer.Blocked, declined, unchosen)
		return selectedHooks{chosen: nil, report: report, leftOut: declined, scripts: nil, nodeHooks: nil}, false
	}
	leftOut := append(slices.Clone(offer.Blocked), declined...)
	nodeHooks := run.needsNodeHooks(chosen)
	if len(nodeHooks) > 0 && opts.ImportNodeHooks != nil && !opts.ImportNodeHooks(nodeHooks) {
		chosen = withoutHooks(chosen, nodeHooks)
		for _, hook := range nodeHooks {
			hook.Reason = needsNodeReason
			leftOut = append(leftOut, hook)
		}
		nodeHooks = nil
	}
	if len(chosen) == 0 && len(offer.Runnable) > 0 {
		// Nothing remains to import: the hooks that stay out are still reported.
		report := slices.Concat(leftOut, unchosen)
		return selectedHooks{chosen: nil, report: report, leftOut: leftOut, scripts: nil, nodeHooks: nil}, false
	}
	var scripts []string
	for _, hook := range chosen {
		if hook.Script != "" {
			scripts = append(scripts, hook.Script)
		}
	}
	report := slices.Concat(leftOut, unchosen)
	return selectedHooks{chosen: chosen, report: report, leftOut: leftOut, scripts: scripts, nodeHooks: nodeHooks}, true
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
func hookAuthorization(chosen []transfer.Hook) []string {
	if len(chosen) == 0 {
		return nil
	}
	return []string{hooksPattern}
}

// keyHooks is the config key of the hooks table.
const (
	keyHooks = "hooks"
	// keyPlugin and keyPlugins are opencode2's plugin lists.
	keyPlugin  = "plugin"
	keyPlugins = "plugins"
)

// hooksPattern authorizes the hooks table.
const hooksPattern = keyHooks + ".**"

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

// unsureOfHooks names, per hook that calls a script, the find the script's
// screen is unsure about, or none.
func unsureOfHooks(scripts *hookScripts, hooks []transfer.Hook) map[transfer.Hook]UnsureSecret {
	var unsure map[transfer.Hook]UnsureSecret
	for _, hook := range hooks {
		call, _ := scripts.agent.Script(hook.Command)
		script := scripts.load(call.Path)
		secret := transfer.ScriptSecretOf(script.content, call.Shell(script.content))
		if secret.Certainty != transfer.SecretUnsure {
			continue
		}
		if unsure == nil {
			unsure = map[transfer.Hook]UnsureSecret{}
		}
		unsure[hook] = UnsureSecret{Line: secret.Line, Text: secret.Text, Variable: secret.Variable}
	}
	return unsure
}

// dryRunWithHooks dry-runs the install as a user who accepts the hook
// selection and every later offer would get it.
func (run seedRun) dryRunWithHooks(
	collected declarations, policy transfer.TransferPolicy, members []seedCandidate, hooks map[string]hookSelection,
	raw []string, opts SeedOptions,
) ([]admittedTransfer, bool) {
	var decl declarations
	decl.created, decl.hooks = collected.created, hooks
	decl.authorize(raw...)
	return run.dryRunInstall(policy, members, decl, opts)
}
