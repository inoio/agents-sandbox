package firstrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// The files codex reads a user's hooks from, home-relative.
const (
	codexHooksPath  = ".codex/hooks.json"
	codexConfigPath = ".codex/config.toml"
)

// codexHooksFile returns the content of the host's hooks.json where the seed
// reviews codex's hooks.
func codexHooksFile(agentName, hostHome string, strictTransfer bool) ([]byte, bool) {
	if !transfer.SeparatesHooks(agentName, strictTransfer) {
		return nil, false
	}
	return readback.ReadCappedFile(filepath.Join(hostHome, codexHooksPath), readback.MaxHashedBytes)
}

// HookImport is the outcome of an import of hooks apart from the agent's config.
type HookImport struct {
	Imported int
	// Declined reports that hooks could have been imported and the user chose
	// none, or could not be asked.
	Declined bool
	// Problems say what else kept hooks out.
	Problems []string
}

// codexHookSources are the hooks of the host's codex config.
type codexHookSources struct {
	// document holds the hooks of all files, nil without any.
	document *configdecode.TransferDocument
	// paths are the files that define them.
	paths    []string
	problems []string
	// turnedOff reports that the host turns a hook off.
	turnedOff bool
}

// codexHookChoice is what the user agreed to import, to be installed once the
// seed holds its lock.
type codexHookChoice struct {
	outcome   HookImport
	selected  selectedHooks
	selection hookSelection
	// unconfirmed are the written files whose durability could not be
	// confirmed.
	unconfirmed []string
}

// readCodexHooks reads both files codex takes a user's hooks from, in the order
// codex runs them.
func readCodexHooks(hostHome string) codexHookSources {
	var sources codexHookSources
	var documents []*configdecode.TransferDocument
	add := func(path string, document *configdecode.TransferDocument, known bool) {
		if !known {
			sources.problems = append(sources.problems, fmt.Sprintf(
				"left out the hooks in %s: it has a form the import does not know", path))
			return
		}
		if transfer.DefinesHooks(document) {
			documents = append(documents, document)
			sources.paths = append(sources.paths, path)
		}
	}
	path := filepath.Join(hostHome, codexHooksPath)
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		// Content that cannot be read is empty, which is no valid file either.
		content, _ := readback.ReadCappedFile(path, readback.MaxHashedBytes)
		document, known := transfer.ParseCodexHooksFile(content)
		add(path, document, known)
	}
	path = filepath.Join(hostHome, codexConfigPath)
	content, _ := readback.ReadCappedFile(path, readback.MaxHashedBytes)
	// The config import reports a file that does not decode.
	if hooks, err := transfer.CodexConfigHooks(content); err == nil {
		sources.turnedOff = transfer.TurnsOffCodexHooks(hooks)
		document, known := transfer.ParseCodexHooksTable(hooks)
		add(path, document, known)
	}
	if len(documents) > 0 {
		sources.document = transfer.MergeCodexHooks(documents, hostHome)
	}
	return sources
}

// chooseCodexHooks offers the host's codex hooks that can run in the sandbox.
// It writes nothing.
func (run seedRun) chooseCodexHooks(hostHome string, opts SeedOptions) codexHookChoice {
	var choice codexHookChoice
	sources := readCodexHooks(hostHome)
	choice.outcome.Problems = sources.problems
	if sources.document == nil {
		return choice
	}
	if present := run.presentCodexHooks(); present != "" {
		choice.outcome.Problems = append(choice.outcome.Problems, keptCodexHooks(present))
		return choice
	}
	if unreadable := run.hookScripts.unreadableConfigs; len(unreadable) > 0 {
		choice.outcome.Problems = append(choice.outcome.Problems, unscreenedCodexHooks(unreadable))
		return choice
	}
	if opts.SelectHooks == nil {
		choice.outcome.Declined = true
		return choice
	}
	run.hookScripts.credentials = codexCredentials(hostHome)
	// A command or matcher is judged like a script.
	review, _ := transfer.ReviewCodexHooks(sources.document, run.hookScripts.check)
	review = review.Withholding(run.holdsCredential)
	if len(review.Runnable) == 0 {
		choice.selected.leftOut, choice.selected.report = review.Blocked, review.Blocked
		return choice
	}
	needs, groupOnly, err := run.hookNeeds(sources.document, review.Runnable)
	if err != nil {
		choice.outcome.Problems = append(choice.outcome.Problems, hookNeedsFailed(err))
		return choice
	}
	selected, accepted := run.selectHooks(HookOffer{
		Agent:              run.agentName,
		HostPath:           sources.paths[0],
		MoreHostPaths:      sources.paths[1:],
		Runnable:           review.Runnable,
		Blocked:            review.Blocked,
		Needs:              needs,
		GroupOnlyVariables: groupOnly,
		NeedsNode:          run.hookScripts.needingNode(review.Runnable),
		TurnedOffOnHost:    sources.turnedOff,
		Unsure:             unsureOfHooks(run.hookScripts, review.Runnable),
		DeclinedUnsure:     map[transfer.Hook]bool{},
	}, opts)
	if !accepted {
		choice.outcome.Declined = true
		choice.selected.leftOut, choice.selected.report = selected.leftOut, selected.report
		return choice
	}
	choice.selected, choice.selection = selected, selectionOf(review, selected.chosen)
	return choice
}

// installCodexHooks writes the chosen hooks and their scripts to the managed
// scope, unless the host's hooks changed since the question. It returns the
// choice as it took effect.
func (run seedRun) installCodexHooks(
	hostHome string, policy transfer.TransferPolicy, choice codexHookChoice,
) codexHookChoice {
	if len(choice.selected.chosen) == 0 {
		return choice
	}
	refused := func(problem string) codexHookChoice {
		choice.outcome.Problems = append(choice.outcome.Problems, problem)
		//exhaustruct:ignore // only what stays on the host remains to report
		choice.selected = selectedHooks{report: run.refusedReport(choice.selected)}
		return choice
	}
	if present := run.presentCodexHooks(); present != "" {
		return refused(keptCodexHooks(present))
	}
	document := readCodexHooks(hostHome).document
	// The config may have named a new credential or variable since the question.
	run.rescreen(hostHome, policy)
	if unreadable := run.hookScripts.unreadableConfigs; len(unreadable) > 0 {
		return refused(unscreenedCodexHooks(unreadable))
	}
	run.hookScripts.credentials = codexCredentials(hostHome)
	review, _ := transfer.ReviewCodexHooks(document, run.hookScripts.check)
	content, runnable := transfer.CodexHooksFile(document, run.hookScripts.check, choice.selection.kept)
	// The file also holds what no prompt shows, such as a status message.
	if run.holdsDecodedCredential(content) || run.hookScripts.anyHoldsCredential(choice.selected.scripts) {
		return refused("left out the codex hooks: a hook or its script holds a credential of your config, " +
			"which would reach the sandbox with it; remove it, delete the codex config this import wrote " +
			"and run with --setup.")
	}
	if review.Fingerprint != choice.selection.fingerprint || !runnable {
		return refused("left out the codex hooks: they, or a script they call, changed while you were choosing. " +
			"To choose again, delete the codex config this import wrote and run with --setup.")
	}
	target := filepath.Join(run.targetDir, filepath.Base(codexHooksPath))
	unconfirmed, err := run.writeCodexHooks(choice.selected.scripts, target, content)
	if err != nil {
		return refused(fmt.Sprintf("left out the codex hooks: %v", err))
	}
	choice.outcome.Imported = len(choice.selected.chosen)
	choice.unconfirmed = unconfirmed
	return choice
}

// refusedReport is every hook of a refused install, screened again because the
// config may have named a credential since the question.
func (run seedRun) refusedReport(selected selectedHooks) []transfer.Hook {
	report := slices.Clone(selected.report)
	for _, hook := range selected.chosen {
		hook.Reason = notInstalledReason
		report = append(report, hook)
	}
	//exhaustruct:ignore // only the blocked hooks are wanted
	return transfer.HookReview{Blocked: report}.Withholding(run.holdsCredential).Blocked
}

// writeCodexHooks writes the scripts before the hooks.json that calls them, and
// removes what it wrote when one of the writes fails. It returns the written
// files whose durability could not be confirmed.
func (run seedRun) writeCodexHooks(scripts []string, target string, content []byte) ([]string, error) {
	var outcome installOutcome
	written, err := run.installScripts(scripts, &outcome)
	if err == nil && !outcome.installed(target, writeManagedCopy(target, content, managedConfigMode)) {
		err = fmt.Errorf("could not write %s", target)
	}
	if err == nil {
		return outcome.unconfirmed, nil
	}
	rolledBack := run.rollBack(written, nil)
	if left := slices.Concat(rolledBack.leftoverCopies, rolledBack.preservedCopies); len(left) > 0 {
		// gomutants:disable-next-line ERRORF_WRAP reason="the caller only prints the cause"
		return nil, fmt.Errorf("%w; delete %s yourself", err, strings.Join(left, ", "))
	}
	return nil, err
}

// codexCredentials are the credentials of the host's codex config, which no
// codex hook may hold.
func codexCredentials(hostHome string) []string {
	// A config that cannot be read names none.
	content, _ := readback.ReadCappedFile(filepath.Join(hostHome, codexConfigPath), readback.MaxHashedBytes)
	return transfer.CodexCredentials(content)
}

func (run seedRun) holdsCredential(text string) bool {
	return run.hookScripts.holdsCredential([]byte(text))
}

// holdsDecodedCredential reports whether a string of the JSON content holds a
// credential, which the encoded text may spell with escapes.
func (run seedRun) holdsDecodedCredential(content []byte) bool {
	// No content, of hooks that can no longer run, holds nothing.
	var document any
	_ = json.Unmarshal(content, &document)
	return slices.ContainsFunc(stringsOf(document), run.holdsCredential)
}

// stringsOf are the strings of a decoded JSON value, object keys included.
func stringsOf(node any) []string {
	var found []string
	switch typed := node.(type) {
	case map[string]any:
		for key, child := range typed {
			found = append(append(found, key), stringsOf(child)...)
		}
	case []any:
		for _, child := range typed {
			found = append(found, stringsOf(child)...)
		}
	case string:
		found = []string{typed}
	}
	return found
}

// presentCodexHooks returns a hooks.json the launcher already provides to codex,
// in any scope, or "".
func (run seedRun) presentCodexHooks() string {
	for _, scope := range configpaths.ConfigScopes(run.paths, run.slug) {
		path := filepath.Join(scope.AgentConfigDir(run.profile.ConfigDirName()), filepath.Base(codexHooksPath))
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return path
		}
	}
	return ""
}

func unscreenedCodexHooks(unreadableConfigs []string) string {
	return fmt.Sprintf("left out the codex hooks: %s could not be read, so its secrets cannot be screened for",
		strings.Join(unreadableConfigs, ", "))
}

func hookNeedsFailed(err error) string {
	return fmt.Sprintf("left out the codex hooks: could not read the configured env and secret files: %v", err)
}

func keptCodexHooks(path string) string {
	return fmt.Sprintf("kept %s; the codex hooks of your host were not imported", path)
}
