package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|undecided)$ RETURN_ZERO reason="allow() is the zero Decision and undecided the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// localMCPDollarReferenceMeaning explains why a local MCP server environment
// entry refuses a ${NAME} value.
const localMCPDollarReferenceMeaning = "opencode2 sends `${NAME}` verbatim; write `{env:NAME}`"

// Command is one local MCP server command a host config offers to import. Shown
// is safe to print and Slot names the server entry. Position is the entry's
// place in the review.
type Command struct {
	Slot      string
	Shown     string
	Reason    string
	Command   string
	Program   string
	Position  int
	Disabled  bool
	NeedsNode bool
	// Detail names the admitted cwd and environment entries, empty when the
	// entry has neither.
	Detail string
	// argv are the command's raw words joined with NUL, which the credential
	// screen compares.
	argv string
	// values are the admitted cwd and environment values joined with NUL, which
	// the credential screen compares too.
	values string
}

// CommandReview is a config's local MCP server commands, split by whether they
// can run in the sandbox. Fingerprint identifies the mcp group reviewed.
type CommandReview struct {
	Runnable    []Command
	Blocked     []Command
	Fingerprint string
}

// CommandSelection names the commands to leave out of the mcp group a review saw.
type CommandSelection struct {
	Fingerprint string
	Left        []Command
}

// commandReviewer is the optional policy role of a harness with local MCP
// server commands.
type commandReviewer interface {
	reviewCommands(document *configdecode.TransferDocument) (CommandReview, bool)
}

// ReviewCommands reviews the local MCP server commands of document. ok is false
// when the document holds no reviewed local server. The review carries the mcp
// fingerprint in either case.
func ReviewCommands(policy TransferPolicy, document *configdecode.TransferDocument) (CommandReview, bool) {
	reviewer, ok := policy.(commandReviewer)
	if !ok {
		//exhaustruct:ignore // a zero review
		return CommandReview{}, false
	}
	return reviewer.reviewCommands(document)
}

func isLocalMCPServer(node *configdecode.TransferValue) bool {
	if node == nil || node.Kind != configdecode.TransferObject {
		return false
	}
	kind := lookupChild(node, "type")
	return kind != nil && kind.Kind == configdecode.TransferString && kind.Scalar == localServerType
}

func localMCPServerKeysAllowed(node *configdecode.TransferValue) bool {
	turnOff := 0
	for _, member := range node.Members {
		switch member.Key {
		case "type", keyCommand:
		case keyDisabled, keyEnabled:
			turnOff++
		case keyCwd, keyEnvironment:
		default:
			return false
		}
	}
	return turnOff <= 1
}

// localMCPServerEntry decides a local entry: the reviewed localshape admits it,
// an entry with another member falls to the user tier, and one without a
// command refuses because the reviewed shape requires the argv.
func localMCPServerEntry(node *configdecode.TransferValue) Decision {
	if lookupChild(node, keyCommand) == nil {
		return refuse(ReasonValueOutsideDomain)
	}
	if !localMCPServerKeysAllowed(node) {
		return unreviewed()
	}
	return allow()
}

// reviewedLocalMCPServer reports whether node is the reviewed local shape:
// exactly type local, a non-empty argv of plain strings, and at most one
// turn-off boolean.
func reviewedLocalMCPServer(node *configdecode.TransferValue) bool {
	if !isLocalMCPServer(node) || !localMCPServerKeysAllowed(node) {
		return false
	}
	command := lookupChild(node, keyCommand)
	if command == nil || command.Kind != configdecode.TransferArray || len(command.Elements) == 0 {
		return false
	}
	for _, element := range command.Elements {
		if element.Kind != configdecode.TransferString || holdsReference(element.Scalar) {
			return false
		}
	}
	for _, key := range []string{keyDisabled, keyEnabled} {
		if child := lookupChild(node, key); child != nil && child.Kind != configdecode.TransferBool {
			return false
		}
	}
	if cwd := lookupChild(node, keyCwd); cwd != nil && cwd.Kind != configdecode.TransferString {
		return false
	}
	return localMCPServerEnvironmentValid(node)
}

// localMCPServerEnvironmentValid reports whether the entry's optional
// environment table holds only entries the env-table rule clears.
func localMCPServerEnvironmentValid(node *configdecode.TransferValue) bool {
	environment := lookupChild(node, keyEnvironment)
	if environment == nil {
		return true
	}
	if environment.Kind != configdecode.TransferObject {
		return false
	}
	for _, entry := range environment.Members {
		if entry.Value.Kind != configdecode.TransferString ||
			!localMCPEnvironmentEntryAllowed(entry.Key, entry.Value.Scalar) {
			return false
		}
	}
	return true
}

// localMCPEnvironmentReference reports whether value is a whole {env:NAME}
// reference, the only reference form opencode2 expands in a server's
// environment.
func localMCPEnvironmentReference(value string) bool {
	form, _, isReference := authorizableReference(value)
	return isReference && form == ReferenceEnv
}

// localMCPEnvironmentEntryAllowed reports whether an environment entry is
// admitted: the env-table rule clears it, and a reference is a whole
// {env:NAME} value.
func localMCPEnvironmentEntryAllowed(key, value string) bool {
	if !secretshape.IsConfigEnvEntry(key, value) {
		return false
	}
	if !holdsReference(value) {
		return true
	}
	return localMCPEnvironmentReference(value)
}

func localMCPServerDisabled(node *configdecode.TransferValue) bool {
	if disabled := lookupChild(node, keyDisabled); disabled != nil &&
		disabled.Kind == configdecode.TransferBool && disabled.Scalar == jsonTrue {
		return true
	}
	if enabled := lookupChild(node, keyEnabled); enabled != nil &&
		enabled.Kind == configdecode.TransferBool && enabled.Scalar == jsonFalse {
		return true
	}
	return false
}

// localMCPServerCwdOutside reports whether cwd leaves the workspace: a home
// or reference path, an absolute path outside /workspace, or any parent
// segment.
func localMCPServerCwdOutside(cwd string) bool {
	if holdsReference(cwd) || strings.Contains(cwd, "$HOME") || strings.HasPrefix(cwd, "~") ||
		slices.Contains(strings.Split(cwd, "/"), "~") {
		return true
	}
	if slices.Contains(strings.Split(cwd, "/"), "..") {
		return true
	}
	if strings.HasPrefix(cwd, "/") {
		cleaned := path.Clean(cwd)
		return cleaned != "/workspace" && !strings.HasPrefix(cleaned, "/workspace/")
	}
	return false
}

// localMCPServerDetail returns the entry's admitted cwd and environment
// entries for display: cwd, whether it was set, the environment lines and raw
// values, and ok false when a member is not admitted.
func localMCPServerDetail(node *configdecode.TransferValue) (string, bool, []string, []string, bool) {
	var cwd string
	var cwdSet bool
	var environment, values []string
	if cwdNode := lookupChild(node, keyCwd); cwdNode != nil {
		if cwdNode.Kind != configdecode.TransferString || localMCPServerCwdOutside(cwdNode.Scalar) {
			return "", false, nil, nil, false
		}
		cwd, cwdSet = cwdNode.Scalar, true
		values = append(values, cwd)
	}
	environmentNode := lookupChild(node, keyEnvironment)
	if environmentNode != nil {
		if environmentNode.Kind != configdecode.TransferObject {
			return "", false, nil, nil, false
		}
		for _, entry := range environmentNode.Members {
			if entry.Value.Kind != configdecode.TransferString ||
				!localMCPEnvironmentEntryAllowed(entry.Key, entry.Value.Scalar) {
				return "", false, nil, nil, false
			}
			line := entry.Key + "=" + entry.Value.Scalar
			if localMCPEnvironmentReference(entry.Value.Scalar) {
				line = entry.Key + " from " + entry.Value.Scalar
			}
			environment = append(environment, line)
			values = append(values, entry.Value.Scalar)
		}
	}
	return cwd, cwdSet, environment, values, true
}

// localMCPServerDetailText renders the admitted cwd and environment entries
// for the offer, the summary line and the write-back consent.
func localMCPServerDetailText(cwd string, cwdSet bool, environment []string) string {
	var parts []string
	if cwdSet {
		parts = append(parts, "cwd: "+cwd)
	}
	if len(environment) > 0 {
		parts = append(parts, "environment: "+strings.Join(environment, ", "))
	}
	return strings.Join(parts, "; ")
}

// localMCPServerDisplayDetail is localMCPServerDetailText for a local server
// entry; ok is false for an entry holding a member the detail cannot show.
func localMCPServerDisplayDetail(node *configdecode.TransferValue) (string, bool) {
	if !isLocalMCPServer(node) {
		return "", true
	}
	cwd, cwdSet, environment, _, ok := localMCPServerDetail(node)
	if !ok {
		return "", false
	}
	return localMCPServerDetailText(cwd, cwdSet, environment), true
}

func localMCPServerCommand(src []string) string {
	line, _ := hookcheck.ExecText(src[0], src[1:])
	return line
}

func localMCPServerArgv(node *configdecode.TransferValue) []string {
	command := lookupChild(node, keyCommand)
	argv := make([]string, len(command.Elements))
	for index, element := range command.Elements {
		argv[index] = element.Scalar
	}
	return argv
}

func shownArgv(argv []string) string {
	quoted := make([]string, 0, len(argv))
	for _, word := range argv {
		quoted = append(quoted, quoteArgument(word))
	}
	return shownText(strings.Join(quoted, " "))
}

type mcpServerEntry struct {
	path []string
	node *configdecode.TransferValue
}

func mcpServerEntries(document *configdecode.TransferDocument) []mcpServerEntry {
	mcp := lookupMember(document, keyMCP)
	if mcp == nil || mcp.Kind != configdecode.TransferObject {
		return nil
	}
	var entries []mcpServerEntry
	for _, member := range mcp.Members {
		if member.Key == keyMCPServers {
			if member.Value.Kind != configdecode.TransferObject {
				continue
			}
			for _, server := range member.Value.Members {
				entries = append(entries, mcpServerEntry{
					path: []string{keyMCP, keyMCPServers, server.Key}, node: server.Value,
				})
			}
			continue
		}
		entries = append(entries, mcpServerEntry{path: []string{keyMCP, member.Key}, node: member.Value})
	}
	return entries
}

func reviewCommandEntry(entry mcpServerEntry, position int) Command {
	argv := localMCPServerArgv(entry.node)
	reason, needsNode := hookcheck.ExecCommand(argv[0], argv[1:])
	shown := shownArgv(argv)
	cwd, cwdSet, environment, values, detailOK := localMCPServerDetail(entry.node)
	detail := ""
	if !detailOK {
		reason = hookcheck.OutsideReason
		needsNode = false
	}
	if reason == "" {
		detail = localMCPServerDetailText(cwd, cwdSet, environment)
		if detail != "" {
			detail = shownText(detail)
			if detail == hiddenHook {
				reason = hiddenHookReason
			}
		}
	}
	if shown == hiddenHook {
		if reason != "" {
			reason = "cannot run in the sandbox"
		} else {
			reason = hiddenHookReason
		}
	}
	if reason != "" {
		detail = ""
	}
	return Command{
		Slot: strings.Join(entry.path, "."), Shown: shown, Reason: reason, Command: localMCPServerCommand(argv),
		Program: argv[0], Position: position,
		Disabled: localMCPServerDisabled(entry.node), NeedsNode: needsNode && reason == "",
		Detail: detail, argv: strings.Join(argv, "\x00"), values: strings.Join(values, "\x00"),
	}
}

func (opencode2Policy) reviewCommands(document *configdecode.TransferDocument) (CommandReview, bool) {
	review := CommandReview{
		Runnable: nil, Blocked: nil, Fingerprint: EntryFingerprint(document, []string{keyMCP}),
	}
	for _, entry := range mcpServerEntries(document) {
		if !opencode2MCPName.MatchString(entry.path[len(entry.path)-1]) || !reviewedLocalMCPServer(entry.node) {
			continue
		}
		command := reviewCommandEntry(entry, len(review.Runnable)+len(review.Blocked))
		if command.Reason == "" {
			review.Runnable = append(review.Runnable, command)
		} else {
			review.Blocked = append(review.Blocked, command)
		}
	}
	return review, len(review.Runnable)+len(review.Blocked) > 0
}

// Withholding blocks, without showing them, the commands whose raw argv holds a
// credential of the config.
func (review CommandReview) Withholding(holds func(string) bool) CommandReview {
	withheld := CommandReview{Runnable: nil, Blocked: nil, Fingerprint: review.Fingerprint}
	for _, command := range slices.Concat(review.Runnable, review.Blocked) {
		switch {
		case command.holdsRawWord(holds):
			command.Shown = hiddenHook
			command.Reason = "holds a credential of your config"
			command.NeedsNode = false
			command.Detail = ""
			withheld.Blocked = append(withheld.Blocked, command)
		case command.Reason == "":
			withheld.Runnable = append(withheld.Runnable, command)
		default:
			withheld.Blocked = append(withheld.Blocked, command)
		}
	}
	slices.SortFunc(withheld.Blocked, func(a, b Command) int { return cmp.Compare(a.Position, b.Position) })
	return withheld
}

// holdsRawWord reports whether any raw argv, cwd, or environment value passes
// holds.
func (command Command) holdsRawWord(holds func(string) bool) bool {
	for _, field := range []string{command.argv, command.values} {
		if field != "" && slices.ContainsFunc(strings.Split(field, "\x00"), holds) {
			return true
		}
	}
	return false
}

// mcpCommandsReviewable reports whether every local command in the mcp group
// can be shown whole and holds no withheld credential in a raw argv word.
func mcpCommandsReviewable(node *configdecode.TransferValue, holds func(string) bool) bool {
	for _, member := range reviewedMCPMembers(node) {
		if !reviewedLocalMCPServer(member.Value) {
			continue
		}
		argv := localMCPServerArgv(member.Value)
		if shownArgv(argv) == hiddenHook || slices.ContainsFunc(argv, holds) {
			return false
		}
		cwd, cwdSet, environment, values, detailOK := localMCPServerDetail(member.Value)
		if !detailOK || slices.ContainsFunc(values, holds) {
			return false
		}
		if detail := localMCPServerDetailText(cwd, cwdSet, environment); detail != "" &&
			shownText(detail) == hiddenHook {
			return false
		}
	}
	return true
}

func pruneCommands(document *configdecode.TransferDocument, left []Command) {
	var paths [][]string
	for _, command := range left {
		path := strings.Split(command.Slot, ".")
		if len(path) < 2 || path[0] != keyMCP {
			continue
		}
		paths = append(paths, path)
	}
	removeSettings(document, paths)
}

func mcpServerEntryDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if decision := mcpNameDecision(keyPath, node, ctx); decision.Disposition == Refuse {
		return decision
	}
	if isLocalMCPServer(node) {
		return localMCPServerEntry(node)
	}
	return unreviewed()
}

func reviewedOrLocalEntryDecision(reviewed reviewedServer) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		if isLocalMCPServer(node) {
			return localMCPServerEntry(node)
		}
		return reviewed.decision(node)
	})
}

func reviewedOrLocalTypeDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferString &&
		(node.Scalar == remoteServerType || node.Scalar == localServerType) {
		return allow()
	}
	return unreviewed()
}

func localMCPServerForMember(
	ctx *PolicyContext, keyPath []string,
) *configdecode.TransferValue {
	if ctx == nil || len(keyPath) < 2 {
		return nil
	}
	entry := lookupMember(ctx.Document, keyPath[:len(keyPath)-1]...)
	if !isLocalMCPServer(entry) {
		return nil
	}
	return entry
}

func localMCPServerMemberTypeDecision(keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if localMCPServerForMember(ctx, keyPath) == nil {
		return unreviewed()
	}
	return allow()
}

func localMCPServerCommandEffect(
	keyPath []string, _ *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if len(keyPath) >= 2 && isLocalMCPServer(lookupMember(document, keyPath[:len(keyPath)-1]...)) {
		return runsProgram("runs a program")
	}
	return undecided
}

func localMCPServerCommandDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if localMCPServerForMember(ctx, keyPath) == nil {
		return unreviewed()
	}
	if node != lookupMember(ctx.Document, keyPath...) {
		if node.Kind != configdecode.TransferString {
			return refuse(ReasonValueOutsideDomain)
		}
		if holdsReference(node.Scalar) {
			return refuse(ReasonUnauthorizedReference)
		}
		return allow()
	}
	if node.Kind != configdecode.TransferArray || len(node.Elements) == 0 {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}

func localMCPServerBoolDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if localMCPServerForMember(ctx, keyPath) == nil {
		return unreviewed()
	}
	return boolOnly(node)
}

// localMCPServerEnvironmentDecision admits a local server's environment table
// as a container whose entries the rows below decide.
func localMCPServerEnvironmentDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if localMCPServerAncestor(ctx, keyPath) == nil {
		return unsupportedSetting(keyPath, node, ctx)
	}
	if node.Kind != configdecode.TransferObject {
		return refuse(ReasonValueOutsideDomain)
	}
	decision := allow()
	decision.ChildrenDecided = true
	return decision
}

// localMCPServerEnvironmentEntryDecision decides one environment entry by the
// env-table rule; a whole {env:NAME} value imports as written, and a whole
// ${NAME} refuses because opencode2 sends it verbatim.
func localMCPServerEnvironmentEntryDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if localMCPServerAncestor(ctx, keyPath) == nil {
		return unsupportedSetting(keyPath, node, ctx)
	}
	if node.Kind != configdecode.TransferString {
		if secretshape.EntryLeaksValue(keyPath[len(keyPath)-1], transferToAny(node)) {
			return refuse(ReasonExcludedPath)
		}
		return refuse(ReasonValueOutsideDomain)
	}
	if !secretshape.IsConfigEnvEntry(keyPath[len(keyPath)-1], node.Scalar) {
		return refuse(ReasonExcludedPath)
	}
	if holdsReference(node.Scalar) {
		if localMCPEnvironmentReference(node.Scalar) {
			decision := allow()
			decision.ChildrenDecided = true
			return decision
		}
		if form, _, isReference := authorizableReference(node.Scalar); isReference && form == ReferenceDollar {
			decision := refuse(ReasonUnauthorizedReference)
			decision.Meaning = localMCPDollarReferenceMeaning
			return decision
		}
	}
	return allow()
}

// localMCPServerCwdDecision admits a cwd that stays in the workspace. A
// non-local entry keeps today's user tier.
func localMCPServerCwdDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if localMCPServerAncestor(ctx, keyPath) == nil {
		return unreviewed()
	}
	if node.Kind != configdecode.TransferString {
		return refuse(ReasonValueOutsideDomain)
	}
	if localMCPServerCwdOutside(node.Scalar) {
		decision := refuse(ReasonValueOutsideDomain)
		decision.Meaning = hookcheck.OutsideReason
		return decision
	}
	return allow()
}

// localMCPServerAncestor returns the local MCP server entry keyPath is below,
// or nil when it is under no local server entry.
func localMCPServerAncestor(ctx *PolicyContext, keyPath []string) *configdecode.TransferValue {
	if ctx == nil {
		return nil
	}
	return localMCPServerAncestorNode(ctx.Document, keyPath)
}

func localMCPServerAncestorNode(
	document *configdecode.TransferDocument, keyPath []string,
) *configdecode.TransferValue {
	if document == nil {
		return nil
	}
	for end := len(keyPath) - 1; end >= 2; end-- {
		entry := lookupMember(document, keyPath[:end]...)
		if isLocalMCPServer(entry) {
			return entry
		}
	}
	return nil
}

func localMCPServerEnvironmentEffect(
	keyPath []string, _ *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if localMCPServerAncestorNode(document, keyPath) == nil {
		return undecided
	}
	return runsProgram("changes what the server runs")
}

func localMCPServerCwdEffect(
	keyPath []string, _ *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if localMCPServerAncestorNode(document, keyPath) == nil {
		return undecided
	}
	return runsProgram("runs the server in another directory")
}
