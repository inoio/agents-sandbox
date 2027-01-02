package firstrun

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// SummaryOffer asks the user what an import of a config unit takes over,
// setting by setting.
type SummaryOffer struct {
	Agent string
	// HostPaths are the unit's files.
	HostPaths []string
	// Review lists the settings for the choice to leave out those at leftOut,
	// with the occurrences approved to copy as plain text.
	Review func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview
	// Hidden marks the settings the hook or plugin questions decided, which the
	// summary does not list.
	Hidden map[int]bool
	// Programs says, per setting that runs a program, what it needs.
	Programs map[int]ProgramCheck
	// ConfigDir is the per-slug agent config directory named in the hint for
	// settings left out because their value collides with a secret.
	//exhaustruct:optional
	ConfigDir string
	// NodeAddState reports whether the launcher can add node to the project
	// Dockerfile and where its question stands, which the summary's node need
	// note names.
	//exhaustruct:optional
	NodeAddState NodeAddState
}

// SummaryAnswer is the user's answer to a SummaryOffer.
type SummaryAnswer struct {
	// LeftOut are the settings to leave out, by their index in the review.
	LeftOut []int
	// Reasons says, per index of LeftOut, why the setting is left out.
	//exhaustruct:optional
	Reasons map[int]string
	// ImportNothing is true when the user wants no part of the config.
	ImportNothing bool
	// Refusal is why the summary could not be shown; the unit is not imported.
	Refusal string
	// PlainTextApprovals approve the exact occurrences to copy as plain text.
	//exhaustruct:optional
	PlainTextApprovals []transfer.PlainTextOccurrence
	// DeclinedPlainText is true when the user left out a setting whose value
	// collides with a credential.
	//exhaustruct:optional
	DeclinedPlainText bool
}

// takeEverySetting answers a SummaryOffer with the largest choice that can
// import: it leaves out only what cannot be taken over and what depends on it.
func takeEverySetting(offer SummaryOffer) SummaryAnswer {
	return SummaryAnswer{
		LeftOut: leavingOut(offer, nil, nil), ImportNothing: false, Refusal: "",
		PlainTextApprovals: nil, DeclinedPlainText: false,
	}
}

// leavingOut is leftOut together with what cannot be taken over and what
// cannot stay without what is left out.
func leavingOut(offer SummaryOffer, leftOut []int, approvals []transfer.PlainTextOccurrence) []int {
	for grown := true; grown; {
		grown = false
		for index, setting := range offer.Review(leftOut, approvals).Settings {
			if (len(setting.Missing) > 0 || setting.Invalid != nil) && !slices.Contains(leftOut, index) {
				leftOut = append(leftOut, index)
				grown = true
			}
		}
	}
	return leftOut
}

// offerSettings shows the import summary of the unit and records the answer.
// Without a terminal to ask on it records why the unit cannot be imported
// without the user.
func (run seedRun) offerSettings(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate,
	declared envsecret.TransferDeclarations, opts SeedOptions,
) {
	// The install refuses beside a managed copy whatever the user answers, also
	// one removed by then, since nothing was shown.
	if copies := run.existingCopies(policy); len(copies) > 0 {
		collected.existingCopy = copies[0]
		return
	}
	patterns := slices.Concat(opts.Patterns, collected.patterns)
	request, results, readable := run.unitRequest(policy, members, patterns, declared, nil)
	request.Shared.Unattended = opts.ChooseSettings == nil
	// Recorded also when nothing is asked: the lock must see the same files.
	collected.seen = unitFingerprints(results)
	if len(readable) != len(members) {
		return
	}
	projectionScopes := run.claudeMCPProjectionScopes()
	offer := SummaryOffer{
		Agent:     run.agentName,
		HostPaths: nil,
		Review: func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
			withApprovals := request
			withApprovals.PlainTextApprovals = approvals
			return annotateClaudeMCPScopes(transfer.ReviewImport(withApprovals, leftOut), projectionScopes)
		},
		Hidden:    nil,
		Programs:  nil,
		ConfigDir: run.targetDir,
	}
	for _, file := range request.Files {
		offer.HostPaths = append(offer.HostPaths, file.Path)
	}
	review := offer.Review(nil, nil)
	// A refused unit is the walk's to report, and there is nothing to ask about
	// without a setting.
	if len(review.Refusals) > 0 {
		collected.unitRefusals = review.Refusals
		return
	}
	collected.walkRefusals = walkRefusalTexts(review)
	offer.Hidden = coveredSettings(review, *collected)
	if len(offer.Hidden) == len(review.Settings) {
		return
	}
	offer.Programs = run.checkPrograms(review, offer.Hidden)
	if opts.ChooseSettings == nil {
		if len(review.PlainTextCollisions) > 0 {
			collected.refusal = plainTextCollisionRefusal(run.agentName, review.PlainTextCollisions[0])
			return
		}
		collected.refusal = run.refusalWithoutAsking(review, offer.Hidden)
		if collected.refusal == "" {
			collected.leaveOutNotRead(review)
		}
		return
	}
	if collected.unconsentedCommands {
		collected.refusal = run.refusalWithoutAsking(review, offer.Hidden)
		return
	}
	answer := opts.ChooseSettings(offer)
	switch {
	case answer.Refusal != "":
		collected.refusal = answer.Refusal
	case answer.ImportNothing:
		collected.importNothing = true
		collected.scripts = nil
	default:
		collected.leftOutReasons = answer.Reasons
		collected.record(
			offer, withNodeAccepted(offer, answer.LeftOut, answer.PlainTextApprovals, opts),
		)
		collected.plainTextApprovals = answer.PlainTextApprovals
		collected.plainTextDeclined = answer.DeclinedPlainText
	}
}

// withNodeAccepted is the choice that leaves out leftOut. Settings that need
// node are asked about, and left out too when node is turned down.
func withNodeAccepted(
	offer SummaryOffer, leftOut []int, approvals []transfer.PlainTextOccurrence, opts SeedOptions,
) transfer.ImportReview {
	review := offer.Review(leftOut, approvals)
	needing, named := nodeSettings(offer, review)
	if len(needing) == 0 || opts.ImportNodeSettings == nil || opts.ImportNodeSettings(named) {
		return review
	}
	return offer.Review(leavingOut(offer, slices.Concat(leftOut, needing), approvals), approvals)
}

// coveredSettings marks the settings the hook and plugin questions decided: the
// hook tables asked about, the plugin lists asked about, and the plugin lists
// the policy admits without a question.
func coveredSettings(review transfer.ImportReview, collected declarations) map[int]bool {
	covered := map[int]bool{}
	for index, setting := range review.Settings {
		key := setting.Paths[0][0]
		admittedPlugins := (key == keyPlugin || key == keyPlugins) && len(setting.Consent) == 0 &&
			setting.Refusal == nil
		askedCommand := slices.ContainsFunc(collected.askedCommands[setting.File], func(path []string) bool {
			return slices.Equal(path, setting.Paths[0])
		})
		if key == keyHooks && collected.hooks[setting.File].fingerprint != "" ||
			slices.Contains(collected.askedPlugins[setting.File], key) || admittedPlugins || askedCommand {
			covered[index] = true
		}
	}
	return covered
}

// record takes over from review what is not left out: the unreviewed paths the
// settings need authorized and the secrets they store.
func (collected *declarations) record(offer SummaryOffer, review transfer.ImportReview) {
	collected.leftOut = review.LeftOutPaths
	_, summaryNodeSettings := nodeSettings(offer, review)
	collected.nodeSettings = append(collected.nodeSettings, summaryNodeSettings...)
	for index, setting := range review.Settings {
		if offer.Hidden[index] {
			continue
		}
		if leftOutOf(review, setting) {
			collected.leftOutNames = append(collected.leftOutNames, setting.Name)
			reason := collected.leftOutReasons[index]
			if reason == "" && setting.Refusal != nil {
				reason = setting.Refusal.Explanation()
			}
			// A setting recomputed beside what remains has lost the refusal its own
			// pass had. One that had none was held out because node was declined.
			collected.leftOutSettings = append(collected.leftOutSettings, NotImported{
				Item: setting.Name, Reason: cmp.Or(reason, collected.walkRefusals[index], needsNodeReason),
				File: setting.File,
			})
			continue
		}
		collected.scripts = append(collected.scripts, offer.Programs[index].Scripts...)
		collected.headerSecrets = append(collected.headerSecrets, setting.Secrets...)
		for _, consent := range setting.Consent {
			collected.authorize(consentPattern(consent))
		}
	}
}

// walkRefusalTexts says per setting what the review's own pass refused and
// what it left invalid beside the forced left-out set: the refusal that held it
// out, else the invalidity of what remained, else empty. The summary
// recomputes a left-out setting beside what remains, which drops both, so the
// record keeps this pass's reason for the left-out line.
func walkRefusalTexts(review transfer.ImportReview) []string {
	texts := make([]string, len(review.Settings))
	for index, setting := range review.Settings {
		switch {
		case setting.Refusal != nil:
			texts[index] = setting.Refusal.Explanation()
		case setting.Invalid != nil:
			texts[index] = setting.Invalid.Explanation()
		}
	}
	return texts
}

// leaveOutNotRead leaves out, without asking, the entries the harness does not
// read, when they are all the review refuses; any other refusal keeps the unit
// refused.
func (collected *declarations) leaveOutNotRead(review transfer.ImportReview) {
	var names []string
	var entries []NotImported
	for _, setting := range review.Settings {
		if setting.Refusal == nil {
			continue
		}
		if !setting.Refusal.NotRead() {
			return
		}
		names = append(names, setting.Name)
		entries = append(entries, NotImported{
			Item: setting.Name, Reason: setting.Refusal.Explanation(), File: setting.File,
		})
	}
	collected.leftOut = review.LeftOutPaths
	collected.leftOutNames = append(collected.leftOutNames, names...)
	collected.leftOutSettings = append(collected.leftOutSettings, entries...)
}

// leftOutOf reports whether review removes setting.
func leftOutOf(review transfer.ImportReview, setting transfer.ImportSetting) bool {
	return slices.ContainsFunc(review.LeftOutPaths[setting.File], func(path []string) bool {
		return slices.Equal(path, setting.Paths[0])
	})
}

// consentPattern is the pattern that authorizes path; a container's also names
// what is below it. The review refuses a setting with a path no pattern names.
func consentPattern(path transfer.DeclarablePath) string {
	pattern := strings.Join(path.Path, ".")
	if path.Container {
		pattern += ".**"
	}
	return pattern
}

// refusalWithoutAsking names the settings an import does not take over without
// the user, empty when every one is recommended.
func (run seedRun) refusalWithoutAsking(review transfer.ImportReview, hidden map[int]bool) string {
	var names []string
	for index, setting := range review.Settings {
		if !hidden[index] && setting.Refusal == nil && setting.Advice != transfer.AdviseTakeOver {
			names = append(names, setting.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("Did not copy the transfer unit: your decision is needed on %s, and without a terminal "+
		"nothing is asked. Run `agents-sandbox run --agent %s --setup` in one to choose setting by setting.",
		truncatedList(names), run.agentName)
}

// unitFingerprints fingerprints the content of each member.
func unitFingerprints(results []seedMemberWalk) map[string][sha256.Size]byte {
	fingerprints := make(map[string][sha256.Size]byte, len(results))
	for _, result := range results {
		fingerprints[result.file.hostPath] = result.digest
	}
	return fingerprints
}

// claudeMCPProjectionScopes reads the server scopes of the current claude-code
// MCP projection for the summary's server lines.
func (run seedRun) claudeMCPProjectionScopes() map[string]string {
	if run.agentName != claudeCodeName || !run.strict || run.paths == nil || run.hostHome == "" {
		return nil
	}
	statePath := claudeStateHostPath(run.hostHome, claudeConfigDirFromHost(run.lookupEnv))
	projection := readClaudeMCPProjection(statePath, run.paths.WorkspaceRoot())
	if len(projection.scopes) == 0 {
		return nil
	}
	return projection.scopes
}

// annotateClaudeMCPScopes names each projected MCP server's scope on its
// summary line and in the refusal shown for a left-out server.
func annotateClaudeMCPScopes(review transfer.ImportReview, scopes map[string]string) transfer.ImportReview {
	settings := slices.Clone(review.Settings)
	for index := range settings {
		setting := &settings[index]
		if !isClaudeStatePath(setting.File) || len(setting.Paths) == 0 || len(setting.Paths[0]) < 2 ||
			setting.Paths[0][0] != claudeMCPServersKey {
			continue
		}
		scope := scopes[setting.Paths[0][1]]
		if scope == "" {
			continue
		}
		if setting.Shown == "" {
			setting.Shown = scope + " scope"
		} else {
			setting.Shown += " (" + scope + " scope)"
		}
		if setting.Refusal != nil && !setting.Refusal.NotRead() {
			refusal := *setting.Refusal
			if refusal.Meaning == "" {
				refusal.Meaning = scope + " scope"
			} else {
				refusal.Meaning += " (" + scope + " scope)"
			}
			setting.Refusal = &refusal
		}
	}
	review.Settings = settings
	return review
}
