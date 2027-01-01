package transfer

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// The handler types the review knows; command and prompt also name the key
// that holds what a handler of that type runs.
const (
	hookCommand = "command"
	hookPrompt  = "prompt"
	hookAgent   = "agent"
	hookTimeout = "timeout"
	hookType    = "type"
	// The optional handler settings. if and async change when or how a handler
	// runs, so the prompt names them; statusMessage is only a spinner label.
	hookCondition     = "if"
	hookAsync         = "async"
	hookStatusMessage = "statusMessage"
	// onFailure decides whether a failed handler blocks what it checks.
	hookOnFailure = "onFailure"
	failureBlocks = "block"
)

// hookDialect is how one agent defines and runs hooks.
type hookDialect struct {
	// name is the agent's name in a reason.
	name  string
	check hookcheck.Agent
	// handlerKeys are the keys of each handler type the review understands. A
	// handler with another key is not imported: the prompt would not show it.
	handlerKeys map[string][]string
	// skippedTypes are the handler types the agent reads but never runs.
	skippedTypes []string
	// shellReferences reports that ${NAME} in a command is only the shell's: the
	// config import resolves no reference in the agent's hooks.
	shellReferences bool
	// neverRuns returns why the agent does not run a handler the prompt can show,
	// or "".
	neverRuns func(event string, handler *configdecode.TransferValue) string
}

// webhookHosts are endpoints whose URL is itself the credential.
var webhookHosts = []string{"hooks.slack.com", "hooks.zapier.com", "/api/webhooks/", "api.telegram.org/bot"}

var (
	secretAssignment = regexp.MustCompile(
		`(?i)(password|passwd|token|secret|api_?key)[A-Z0-9_]*=(?:\$['"]|['"])?[^$'" ]`,
	)
	// secretExpansion matches literal text a shell parameter expansion yields for
	// a secret-named variable, or assigns to one. It captures that name, in one
	// of the first two groups, and the text.
	secretExpansion = regexp.MustCompile(`(?i)(?:\$\{([A-Z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Z0-9_]*)` +
		`|([A-Z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Z0-9_]*)=['"]?\$\{[A-Z0-9_]*)` +
		`:?[-=]['"]?([^$'"} \t\n][^'"} \t\n]*)`)
	// secretAlternate is its counterpart for + and :+, whose operand commonly is a
	// flag or a header built around a reference. It captures the whole operand.
	secretAlternate = regexp.MustCompile(`(?i)(?:\$\{[A-Z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Z0-9_]*` +
		`|[A-Z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Z0-9_]*=['"]?\$\{[A-Z0-9_]*)` +
		`:?\+([^\n]*)`)
	// tokenWord is a word long enough to be a token. References are not words:
	// their "$" and "{" end one.
	tokenWord = regexp.MustCompile(`\$\{?[A-Za-z0-9_]*|([A-Za-z0-9_+/=.-]{8,})`)
	// secretLiteral is its counterpart for python and node, where only a quoted
	// text is a literal: a variable, key, or argument set to one, directly or as
	// the fallback of a lookup.
	secretLiteral = regexp.MustCompile("(?i)(password|passwd|token|secret|api_?key)[A-Z0-9_]*['\"]?\\]?" +
		`([ \t]*:[ \t]*(Optional\[)?str(ing)?\b[^=,;\n]*)?\s*[=:]\s*` +
		`([^,;\n]*?(\|\||\?\?|\bget(env)?\([^,()\n]*,)\s*)?` +
		"[bfru]{0,2}['\"`][^'\"`${\\s]")
	// quotedOrReference matches a string or comment of python and node, as its
	// group, or a secret-named variable set to a name or lookup, which the shared
	// rules would take for a literal token.
	quotedOrReference = regexp.MustCompile(`(?i)((?s:""".*?"""|'''.*?'''|/\*.*?\*/)|(?:#|//)[^\n]*` +
		`|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'` + "|`[^`]*`)" +
		`|(?:password|passwd|token|secret|api_?key)\w*[ \t]*[=:][ \t]*` +
		`[a-z_]+(?:\.\w+)*[ \t\r]*(?m:[,;()\[\]}|?]|$)`)
	// opaqueURLPart is a long URL segment holding a digit, the shape of a token.
	opaqueURLPart = regexp.MustCompile(`https?://[^\s'"]*[/=?&:][A-Za-z_-]*[0-9][A-Za-z0-9_-]*`)
	urlSegment    = regexp.MustCompile(`[^/=?&:.]+`)
)

const minOpaqueSegment = 16

const (
	keyHooks         = "hooks"
	hiddenHook       = "not shown"
	hiddenHookReason = "cannot be shown for review (too long, or it may hold a secret)"
	maxShownHookRune = 200
)

// HookScripts returns why the script a hook calls cannot go into the sandbox,
// or "" when it goes there with the hook. nil means no script does.
type HookScripts func(call hookcheck.ScriptCall) string

// Hook is one hook handler of an agent's config. Shown is what a
// prompt may print of it, and Reason why it cannot run in the sandbox, "" when
// it can. Script is the script below the agent's
// hookcheck.Agent.ScriptsDir it needs, "" when it needs none. Command is the command a shell reads — the program alone for the exec form — and "" for hooks that run no command. Background marks a command that runs in the
// background, where it blocks nothing, BlocksOnFailure one whose failure blocks
// what it checks. Position is the handler's place among
// all handlers of the table, which tells two that read the same apart.
type Hook struct {
	Event           string
	Matcher         string
	Shown           string
	Reason          string
	Script          string
	Command         string
	Background      bool
	BlocksOnFailure bool
	Position        int
	// StatusMessage is the handler's status text, which no prompt prints.
	StatusMessage string
}

// HookReview is a settings file's hooks, split by whether they can run in the
// sandbox. Fingerprint identifies the hooks reviewed.
type HookReview struct {
	Runnable    []Hook
	Blocked     []Hook
	Fingerprint string
}

// review reviews the hooks of a document. ok is false when there is no handler
// or the table has a shape the review does not know, so nothing of it is split.
func (dialect hookDialect) review(document *configdecode.TransferDocument, scripts HookScripts) (HookReview, bool) {
	review := HookReview{Runnable: nil, Blocked: nil, Fingerprint: EntryFingerprint(document, []string{keyHooks})}
	known := walkHooks(document, func(event, matcher string, handler *configdecode.TransferValue) bool {
		hook := dialect.reviewHandler(event, matcher, handler, scripts)
		hook.Position = len(review.Runnable) + len(review.Blocked)
		if hook.Reason == "" {
			review.Runnable = append(review.Runnable, hook)
		} else {
			review.Blocked = append(review.Blocked, hook)
		}
		return true
	})
	return review, known && len(review.Runnable)+len(review.Blocked) > 0
}

// Withholding blocks, without showing them, the hooks whose shown command,
// matcher or status message holds reports a credential in.
func (review HookReview) Withholding(holds func(text string) bool) HookReview {
	withheld := HookReview{Runnable: nil, Blocked: nil, Fingerprint: review.Fingerprint}
	for _, hook := range slices.Concat(review.Runnable, review.Blocked) {
		switch {
		case holds(hook.Matcher) || holds(hook.Shown) || holds(hook.StatusMessage):
			hook.Shown, hook.Reason = hiddenHook, "holds a credential of your config"
			hook.StatusMessage = ""
			if holds(hook.Matcher) {
				hook.Matcher = hiddenHook
			}
			withheld.Blocked = append(withheld.Blocked, hook)
		case hook.Reason == "":
			withheld.Runnable = append(withheld.Runnable, hook)
		default:
			withheld.Blocked = append(withheld.Blocked, hook)
		}
	}
	slices.SortFunc(withheld.Blocked, func(a, b Hook) int { return cmp.Compare(a.Position, b.Position) })
	return withheld
}

// prune removes every handler whose position is not among kept, then every
// group, event and table left empty. It reports false, leaving the table as it
// is, when a kept handler cannot run or the table has an unknown shape.
func (dialect hookDialect) prune(
	document *configdecode.TransferDocument, scripts HookScripts, kept []int,
) bool {
	review, ok := dialect.review(document, scripts)
	if !ok || slices.ContainsFunc(review.Blocked, func(hook Hook) bool {
		return slices.Contains(kept, hook.Position)
	}) {
		return false
	}
	table := lookupChildValue(document.Root, keyHooks)
	position := -1
	for eventIndex := range table.Members {
		event := table.Members[eventIndex]
		for _, group := range event.Value.Elements {
			handlers := lookupChildValue(group, keyHooks)
			handlers.Elements = slices.DeleteFunc(handlers.Elements, func(*configdecode.TransferValue) bool {
				position++
				return !slices.Contains(kept, position)
			})
		}
		event.Value.Elements = slices.DeleteFunc(event.Value.Elements, func(group *configdecode.TransferValue) bool {
			return len(lookupChildValue(group, keyHooks).Elements) == 0
		})
	}
	table.Members = slices.DeleteFunc(table.Members, func(event configdecode.TransferMember) bool {
		return len(event.Value.Elements) == 0
	})
	if len(table.Members) == 0 {
		document.Root.Members = slices.DeleteFunc(document.Root.Members, func(member configdecode.TransferMember) bool {
			return member.Key == keyHooks
		})
	}
	return true
}

// walkHooks visits each handler of the hooks table and reports whether the
// table has the documented shape.
func walkHooks(
	document *configdecode.TransferDocument,
	visit func(event, matcher string, handler *configdecode.TransferValue) bool,
) bool {
	if document == nil {
		return false // gomutants:disable RETURN_TRUE reason="no handler was visited, so the review reports not ok either way"
	}
	table := lookupChildValue(document.Root, keyHooks)
	if table == nil {
		return false // gomutants:disable RETURN_TRUE reason="no handler was visited, so the review reports not ok either way"
	}
	for _, event := range table.Members {
		if !SafeEntryName(event.Key) || event.Value.Kind != configdecode.TransferArray {
			return false
		}
		for _, group := range event.Value.Elements {
			if !knownGroup(group) || !walkHookGroup(event.Key, group, visit) {
				return false
			}
		}
	}
	return true
}

// knownGroup admits a matcher group holding nothing but its matcher and hooks.
func knownGroup(group *configdecode.TransferValue) bool {
	return !slices.ContainsFunc(group.Members, func(member configdecode.TransferMember) bool {
		return member.Key != keyHooks &&
			(member.Key != "matcher" || member.Value.Kind != configdecode.TransferString)
	})
}

func walkHookGroup(
	event string, group *configdecode.TransferValue,
	visit func(event, matcher string, handler *configdecode.TransferValue) bool,
) bool {
	handlers := lookupChildValue(group, keyHooks)
	if handlers == nil || handlers.Kind != configdecode.TransferArray {
		return false
	}
	matcher := scalarOf(group, "matcher")
	for _, handler := range handlers.Elements {
		if handler.Kind != configdecode.TransferObject || !visit(event, matcher, handler) {
			return false
		}
	}
	return true
}

func scalarOf(node *configdecode.TransferValue, name string) string {
	child := lookupChildValue(node, name)
	if child == nil || child.Kind != configdecode.TransferString {
		return ""
	}
	return child.Scalar
}

// reviewHandler decides one handler. A handler whose text cannot be shown for
// review never runs: the user could not judge it.
func (dialect hookDialect) reviewHandler(
	event, matcher string, handler *configdecode.TransferValue, scripts HookScripts,
) Hook {
	hook := Hook{
		Event:           event,
		Matcher:         "",
		Shown:           "",
		Reason:          "",
		Script:          "",
		Command:         "",
		Background:      false,
		BlocksOnFailure: false,
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the review sets it for every handler"
		Position:      0,
		StatusMessage: scalarOf(handler, hookStatusMessage),
	}
	if matcher != "" {
		hook.Matcher = shownText(matcher)
	}
	kind := scalarOf(handler, hookType)
	if slices.Contains(dialect.skippedTypes, kind) {
		hook.Shown, hook.Reason = kind+" handler", dialect.name+" does not run hooks of this type"
		return hook
	}
	if keys, known := dialect.handlerKeys[kind]; known && (!onlyKeys(handler, keys) || !knownSettingTypes(handler)) {
		hook.Shown, hook.Reason = hiddenHook, "has settings the prompt cannot show"
		return hook
	}
	// What runs is named by the key of the handler's type; without it as a text
	// there is nothing a prompt could show.
	if (kind == hookCommand && scalarOf(handler, hookCommand) == "") ||
		((kind == hookPrompt || kind == hookAgent) && scalarOf(handler, hookPrompt) == "") {
		hook.Shown, hook.Reason = hiddenHook, "has no text the prompt could show"
		return hook
	}
	switch kind {
	case hookCommand:
		hook.Background = runsInBackground(handler)
		hook.BlocksOnFailure = scalarOf(handler, hookOnFailure) == failureBlocks
		dialect.reviewCommand(&hook, handler, scripts)
	case hookPrompt, hookAgent:
		hook.Shown = shownText(kind + ": " + scalarOf(handler, hookPrompt))
	case "http", "mcp_tool":
		hook.Shown, hook.Reason = kind+" handler", "needs a server the sandbox may not reach"
	default:
		hook.Shown, hook.Reason = hiddenHook, "has a type that is not known"
	}
	suffix, never := settingsSuffix(handler), dialect.neverRuns(event, handler)
	switch {
	case hook.Reason == "" && (hook.Shown == hiddenHook || hook.Matcher == hiddenHook || suffix == hiddenHook):
		hook.Reason = hiddenHookReason
	case hook.Reason == "" && never != "":
		hook.Reason = never
	case hook.Reason == "":
		refusal, refused := dialect.importRefusal(event, matcher, handler)
		if !refused {
			break
		}
		hook.Reason = "the import refuses it: " + ReasonMeaning(refusal.Reason)
		// What the import takes for a credential is not printed either.
		if refusal.Reason == ReasonExcludedPath {
			hook.Shown = hiddenHook
		}
	}
	if hook.Reason == "" {
		hook.Shown += suffix
	}
	return hook
}

// knownSettingTypes reports whether the optional settings hold the documented
// types, so the prompt says what the agent would do with them.
func knownSettingTypes(handler *configdecode.TransferValue) bool {
	return !slices.ContainsFunc(handler.Members, func(member configdecode.TransferMember) bool {
		switch member.Key {
		case hookCondition, hookStatusMessage:
			return member.Value.Kind != configdecode.TransferString
		case hookOnFailure:
			return !slices.Contains([]string{"continue", failureBlocks}, member.Value.Scalar)
		case hookAsync:
			return member.Value.Kind != configdecode.TransferBool
		case hookTimeout:
			return member.Value.Kind != configdecode.TransferNumber
		}
		return false
	})
}

// settingsSuffix is what the prompt adds for a handler's condition, background
// run and failure policy, and hiddenHook when one of its texts may not be printed. The
// status message is not printed, but must be free of secrets like the rest.
func settingsSuffix(handler *configdecode.TransferValue) string {
	if shownText(scalarOf(handler, hookStatusMessage)) == hiddenHook {
		return hiddenHook
	}
	suffix := ""
	if condition := scalarOf(handler, hookCondition); condition != "" {
		shown := shownText(condition)
		if shown == hiddenHook {
			return hiddenHook
		}
		suffix = " (only if " + shown + ")"
	}
	if timeout := lookupChildValue(handler, hookTimeout); timeout != nil {
		suffix += " (times out after " + timeout.Scalar + "s)"
	}
	if runsInBackground(handler) {
		suffix += " (in the background, cannot block)"
	}
	if scalarOf(handler, hookOnFailure) == failureBlocks {
		// gomutants:disable-next-line REMOVE_SELF_ASSIGNMENTS reason="a background handler that is to block never runs, so its suffix is not shown"
		suffix += " (blocks when it fails)"
	}
	return suffix
}

// runsInBackground reports whether the agent runs the handler without
// waiting for it.
func runsInBackground(handler *configdecode.TransferValue) bool {
	async := lookupChildValue(handler, hookAsync)
	return async != nil && async.Scalar == "true"
}

// expansionWithOperand is a shell parameter expansion that carries text of its
// own, which may be a literal secret.
var expansionWithOperand = regexp.MustCompile(`\$\{[A-Za-z0-9_]+:?[-=+?]`)

// importRefusal is the refusal the import would give the handler: it walks a
// claude-code settings file holding only this handler, so no rule of the walk
// (references, credential shapes) can later refuse the whole file for one
// selected hook. The rules for a user-authorized path do not depend on the agent.
func (dialect hookDialect) importRefusal(
	event, matcher string, handler *configdecode.TransferValue,
) (TransferRefusal, bool) {
	// Strings, numbers, booleans and containers of them always marshal.
	content, _ := json.Marshal(map[string]any{keyHooks: map[string]any{event: []any{map[string]any{
		"matcher": matcher, keyHooks: []any{transferToAny(handler)},
	}}}})
	// The literal is a valid pattern.
	allowHooks, _ := keypattern.Compile(keyHooks + ".**")
	//exhaustruct:ignore // No secret is declared for this walk: only the handler is judged.
	result := Transfer(TransferRequest{
		Path:         claudeCodeConfigUnit().HomePaths()[0],
		Content:      content,
		Policy:       claudeCodePolicy{},
		Direction:    TransferSeed,
		UserPatterns: []keypattern.Pattern{allowHooks},
	})
	return Highest(slices.DeleteFunc(result.Refusals, func(refusal TransferRefusal) bool {
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="shownText already hides the credentials the walk refuses in a plain command; the walk is a second net"
		return dialect.shellReferences && refusal.Reason == ReasonUnauthorizedReference &&
			!expansionWithOperand.MatchString(scalarOf(handler, hookCommand))
	}))
}

func onlyKeys(handler *configdecode.TransferValue, keys []string) bool {
	return !slices.ContainsFunc(handler.Members, func(member configdecode.TransferMember) bool {
		return !slices.Contains(keys, member.Key)
	})
}

func (dialect hookDialect) reviewCommand(hook *Hook, handler *configdecode.TransferValue, scripts HookScripts) {
	command := scalarOf(handler, hookCommand)
	words := []string{command}
	arguments := lookupChildValue(handler, "args")
	if arguments != nil {
		if arguments.Kind != configdecode.TransferArray || slices.ContainsFunc(
			arguments.Elements,
			func(argument *configdecode.TransferValue) bool { return argument.Kind != configdecode.TransferString },
		) {
			hook.Shown, hook.Reason = hiddenHook, "has settings the prompt cannot show"
			return
		}
		for _, argument := range arguments.Elements {
			words = append(words, argument.Scalar)
		}
		// The node question reads Command, so the exec form keeps its program.
		hook.Command = command
		hook.Reason = hookcheck.Exec(command, words[1:])
	} else {
		hook.Command = command
		if call, isScript := dialect.check.Script(command); isScript && scripts != nil {
			hook.Script, hook.Reason = call.Path, scripts(call)
		} else {
			hook.Reason = hookcheck.Command(command)
		}
	}
	hook.Shown = shownText(strings.Join(words, " "))
	if hook.Shown == hiddenHook && hook.Reason != "" {
		// The reason could repeat what the text is hidden for.
		hook.Reason = "cannot run in the sandbox"
	}
}

// shownText is text when a prompt may print all of it, and hiddenHook when it
// is too long to judge, holds control characters, or may hold a secret. It is
// never shortened: the part cut off would be consented to unseen.
func shownText(text string) string {
	if utf8.RuneCountInString(text) > maxShownHookRune || claudeSecretRun.MatchString(text) ||
		secretshape.TextLeaksSecret([]byte(text)) || holdsCredential(text) ||
		strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) && r != '\n' }) {
		return hiddenHook
	}
	return strings.ReplaceAll(text, "\n", `\n`)
}

// ScriptLeaksSecret reports whether a hook script may hold a secret, by the
// rules that keep a hook's command from being shown.
func ScriptLeaksSecret(content []byte) bool {
	return secretshape.TextLeaksSecret(content) || holdsCredential(string(content))
}

// CodeLeaksSecret is ScriptLeaksSecret for a python or node script, whose
// assignments read differently.
func CodeLeaksSecret(content []byte) bool {
	withoutReferences := quotedOrReference.ReplaceAll(content, []byte("${1}"))
	return secretshape.TextLeaksSecret(withoutReferences) || secretLiteral.Match(content) ||
		holdsWebhook(string(content))
}

// holdsCredential covers the shapes notification hooks carry that the shared
// secret rules miss: webhook URLs, opaque URL parts, and password assignments.
func holdsCredential(text string) bool {
	return secretAssignment.MatchString(text) || holdsExpansionSecret(text) || holdsAlternateSecret(text) ||
		holdsWebhook(text)
}

// holdsAlternateSecret reports whether a + or :+ operand of a secret holds what
// looks like a literal token: a long word with a letter and a digit.
func holdsAlternateSecret(text string) bool {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
	return slices.ContainsFunc(secretAlternate.FindAllStringSubmatch(text, -1), func(operand []string) bool {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
		return slices.ContainsFunc(tokenWord.FindAllStringSubmatch(operand[1], -1), func(word []string) bool {
			token := word[1]
			return strings.ContainsFunc(token, unicode.IsDigit) && strings.ContainsFunc(token, unicode.IsLetter)
		})
	})
}

// holdsExpansionSecret reports whether an expansion holds a literal secret. A
// number or switch under a name that counts tokens (${MAX_TOKENS:-4096}) is none.
func holdsExpansionSecret(text string) bool {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
	return slices.ContainsFunc(secretExpansion.FindAllStringSubmatch(text, -1), func(match []string) bool {
		name, literal := match[1]+match[2], match[3]
		return secretshape.NamesAStoredSecret(name) || !secretshape.IsNonSecretScalar(literal)
	})
}

func holdsWebhook(text string) bool {
	if slices.ContainsFunc(webhookHosts, func(host string) bool { return strings.Contains(text, host) }) {
		return true
	}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
	return slices.ContainsFunc(opaqueURLPart.FindAllString(text, -1), func(url string) bool {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
		return slices.ContainsFunc(urlSegment.FindAllString(url, -1), func(segment string) bool {
			return len(segment) >= minOpaqueSegment && strings.ContainsAny(segment, "0123456789")
		})
	})
}
