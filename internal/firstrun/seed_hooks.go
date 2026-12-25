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
	// NeedsNode are the runnable hooks that need node, which the default image
	// lacks.
	NeedsNode []transfer.Hook
	// TurnedOffOnHost reports that the host turns some hook off, which the
	// import does not keep.
	TurnedOffOnHost bool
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
