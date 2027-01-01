package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|undecided)$ RETURN_ZERO reason="allow() is the zero Decision and undecided the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"cmp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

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
	// argv are the command's raw words joined with NUL, which the credential
	// screen compares.
	argv string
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
	return true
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
	if shown == hiddenHook {
		if reason != "" {
			reason = "cannot run in the sandbox"
		} else {
			reason = "cannot be shown for review (too long, or it may hold a secret)"
		}
	}
	return Command{
		Slot: strings.Join(entry.path, "."), Shown: shown, Reason: reason, Command: localMCPServerCommand(argv),
		Program: argv[0], Position: position,
		Disabled: localMCPServerDisabled(entry.node), NeedsNode: needsNode && reason == "",
		argv: strings.Join(argv, "\x00"),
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

// holdsRawWord reports whether any raw argv word passes holds.
func (command Command) holdsRawWord(holds func(string) bool) bool {
	if command.argv == "" {
		return false
	}
	return slices.ContainsFunc(strings.Split(command.argv, "\x00"), holds)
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
