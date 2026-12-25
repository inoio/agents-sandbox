package transfer

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

const (
	keyHookState    = "state"
	codexConfigName = "config.toml"
)

// codexHooks are codex's hooks, read in its source at rust-v0.180.0
// (protocol/src/hooks.rs, hooks/src/engine/discovery.rs).
var codexHooks = hookDialect{
	name:  "codex",
	check: hookcheck.Codex,
	handlerKeys: map[string][]string{
		hookCommand: {hookType, hookCommand, hookTimeout, hookStatusMessage, hookAsync, hookOnFailure},
	},
	skippedTypes:    []string{hookPrompt, hookAgent},
	shellReferences: true,
	neverRuns:       codexNeverRuns,
}

// codexEvents are the events codex has; it ignores any other silently.
var codexEvents = []string{
	"PreModelRequest", "PostModelRequest", "PreToolUse", "PermissionRequest", "PostToolUse", "PreCompact",
	"PostCompact", "SessionStart", "SessionEnd", "UserPromptSubmit", "SubagentStart", "SubagentStop", "Stop",
	"Interrupt",
}

// codexUnblockableEvents are those on which codex drops a handler whose failure
// is to block.
var codexUnblockableEvents = []string{"SessionEnd", "PreModelRequest", "PostModelRequest"}

// codexSeconds is a timeout codex reads; any other number fails its whole file.
var codexSeconds = regexp.MustCompile(`^[0-9]{1,18}$`)

func codexNeverRuns(event string, handler *configdecode.TransferValue) string {
	timeout := lookupChildValue(handler, hookTimeout)
	switch {
	case !slices.Contains(codexEvents, event):
		return "codex has no event of this name"
	case timeout != nil && !codexSeconds.MatchString(timeout.Scalar):
		return "codex accepts only whole seconds as a timeout"
	case scalarOf(handler, hookOnFailure) == failureBlocks &&
		(runsInBackground(handler) || slices.Contains(codexUnblockableEvents, event)):
		return "codex does not run it: a failure of this hook cannot block"
	}
	return ""
}

// SeparatesHooks reports whether the agent's hooks travel apart from its config:
// the first-run import reviews them on their own, and no managed config copy
// takes them, nor the trust codex keeps beside them.
func SeparatesHooks(agentName string, strictTransfer bool) bool {
	return strictTransfer && agentName == codexHooks.name
}

// SplitCodexConfig separates the hooks setting of a codex config.toml, with the
// trust codex keeps in it, from the rest. Without the setting rest is content
// itself; otherwise it is encoded again, without comments, and nil when nothing
// else is there.
func SplitCodexConfig(content []byte) ([]byte, any, error) {
	settings, err := configdecode.Decode(configdecode.FormatTOML, content)
	if err != nil {
		return nil, nil, err
	}
	hooks, found := settings[keyHooks]
	if !found {
		return content, nil, nil
	}
	delete(settings, keyHooks)
	if len(settings) == 0 {
		return nil, hooks, nil
	}
	rest, err := toml.Marshal(settings)
	// gomutants:disable-next-line RETURN_ERROR_NIL reason="what the decoder or parser returned always encodes"
	return rest, hooks, err
}

// WithHooksOf returns the session's codex config.toml with the hooks setting of
// the managed one in place of its own. It reports false when the two differ in
// nothing else.
func WithHooksOf(session, managed []byte) ([]byte, bool, error) {
	settings, err := configdecode.Decode(configdecode.FormatTOML, session)
	if err != nil {
		return nil, false, err
	}
	managedSettings, err := configdecode.Decode(configdecode.FormatTOML, managed)
	if err != nil {
		return nil, false, err
	}
	_, sessionHooks := settings[keyHooks]
	hooks, managedHooks := managedSettings[keyHooks]
	delete(settings, keyHooks)
	delete(managedSettings, keyHooks)
	if len(settings) == 0 || reflect.DeepEqual(settings, managedSettings) {
		return nil, false, nil
	}
	if !sessionHooks && !managedHooks {
		return session, true, nil
	}
	if managedHooks {
		settings[keyHooks] = hooks
	}
	merged, err := toml.Marshal(settings)
	// gomutants:disable-next-line RETURN_TRUE,RETURN_ERROR_NIL reason="what the decoder or parser returned always encodes"
	return merged, err == nil, err
}

// minSearchedSecretRunes keeps a short setting of a secret-by-default table
// ("dev") from matching hooks that merely use the word.
const minSearchedSecretRunes = 8

// CodexCredentials are the values of a codex config.toml that no hook may carry
// into the sandbox: the credentials the import classifies, and the literal
// secrets of the settings (secretshape.SearchedValues), these without a scheme word.
func CodexCredentials(content []byte) []string {
	var values []string
	for _, credential := range readback.InlineCredentialsIn(codexConfigName, content) {
		values = append(values, credential.Value)
	}
	// A config that does not decode holds nothing that can be told apart.
	settings, _ := configdecode.Decode(configdecode.FormatTOML, content)
	delete(settings, keyHooks)
	for _, value := range secretshape.SearchedValues(settings) {
		_, credential := mcpSplitScheme(value)
		if utf8.RuneCountInString(credential) >= minSearchedSecretRunes {
			values = append(values, credential)
		}
	}
	slices.Sort(values)
	return slices.DeleteFunc(slices.Compact(values), func(value string) bool { return value == "" })
}

// TurnsOffCodexHooks reports whether the trust codex keeps in the hooks setting
// turns a hook off.
func TurnsOffCodexHooks(hooks any) bool {
	table, _ := hooks.(map[string]any)
	states, _ := table[keyHookState].(map[string]any)
	for _, state := range states {
		if entry, _ := state.(map[string]any); entry["enabled"] == false {
			return true
		}
	}
	return false
}

// ParseCodexHooksFile parses a codex hooks.json. ok is false for one codex does
// not accept or whose hooks have a shape the review does not know.
func ParseCodexHooksFile(content []byte) (*configdecode.TransferDocument, bool) {
	// codex reads strict JSON, the transfer parser also takes comments.
	if !json.Valid(content) {
		return nil, false
	}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, content, readback.MaxHashedBytes)
	if err != nil || !onlyKeys(document.Root, []string{"description", keyHooks}) {
		return nil, false
	}
	return document, knownHooks(document)
}

// ParseCodexHooksTable is ParseCodexHooksFile for the hooks setting of a
// config.toml, as SplitCodexConfig returns it.
func ParseCodexHooksTable(hooks any) (*configdecode.TransferDocument, bool) {
	table, isTable := hooks.(map[string]any)
	if hooks != nil && !isTable {
		return nil, false
	}
	events := map[string]any{}
	for name, groups := range table {
		if name != keyHookState {
			events[name] = groups
		}
	}
	// A value JSON cannot hold (nan) leaves no content, which is no valid file.
	content, _ := json.Marshal(map[string]any{keyHooks: events})
	return ParseCodexHooksFile(content)
}

// knownHooks reports whether the document defines no hooks or has a table of
// the shape the review knows.
func knownHooks(document *configdecode.TransferDocument) bool {
	return document.Root.Kind == configdecode.TransferObject && (lookupChildValue(document.Root, keyHooks) == nil ||
		walkHooks(document, func(string, string, *configdecode.TransferValue) bool { return true }))
}

// DefinesHooks reports whether the document defines a hook event.
func DefinesHooks(document *configdecode.TransferDocument) bool {
	hooks := lookupChildValue(document.Root, keyHooks)
	return hooks != nil && len(hooks.Members) > 0
}

// MergeCodexHooks returns one document with the hooks of all documents, which
// codex runs in this order. A command that calls a script of hostHome by its
// absolute path calls it from $HOME instead.
func MergeCodexHooks(documents []*configdecode.TransferDocument, hostHome string) *configdecode.TransferDocument {
	// The literal parses.
	merged, _ := configdecode.ParseTransfer(
		configdecode.FormatJSON, []byte(`{"hooks":{}}`), readback.MaxHashedBytes)
	table := lookupChildValue(merged.Root, keyHooks)
	for _, document := range documents {
		hooks := lookupChildValue(document.Root, keyHooks)
		if hooks == nil {
			continue
		}
		for _, event := range hooks.Members {
			if present := lookupChildValue(table, event.Key); present != nil {
				present.Elements = append(present.Elements, event.Value.Elements...)
			} else {
				table.Members = append(table.Members, event)
			}
		}
	}
	walkHooks(merged, func(_, _ string, handler *configdecode.TransferValue) bool {
		if command := lookupChildValue(handler, hookCommand); command != nil {
			command.Scalar = hookcheck.Codex.FromHome(command.Scalar, hostHome)
		}
		return true
	})
	return merged
}

// ReviewCodexHooks is ReviewHooks for merged codex hooks.
func ReviewCodexHooks(document *configdecode.TransferDocument, scripts HookScripts) (HookReview, bool) {
	return codexHooks.review(document, scripts)
}

// CodexHooksFile returns the hooks.json that holds only the handlers at the kept
// positions. It reports false when one of them can no longer run.
func CodexHooksFile(document *configdecode.TransferDocument, scripts HookScripts, kept []int) ([]byte, bool) {
	if !codexHooks.prune(document, scripts, kept) {
		return nil, false
	}
	content, err := configdecode.Encode(document)
	// gomutants:disable-next-line RETURN_TRUE reason="what the decoder or parser returned always encodes"
	return content, err == nil
}
