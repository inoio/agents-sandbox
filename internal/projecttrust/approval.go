package projecttrust

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ErrDeclined reports that the user declined a project config approval; it is a
// termio.ErrCancelled.
var ErrDeclined = fmt.Errorf("%w: project config not approved", termio.ErrCancelled)

// ErrApprovalRequired reports that a project config needs approval but the run
// cannot ask for it.
var ErrApprovalRequired = errors.New("project config requires approval")

// ErrGroupDeclined reports that the user declined a project-group config
// approval; it is a termio.ErrCancelled.
var ErrGroupDeclined = fmt.Errorf("%w: project group config not approved", termio.ErrCancelled)

// ErrGroupApprovalRequired reports that a project-group config needs approval
// but the run cannot ask for it.
var ErrGroupApprovalRequired = errors.New("project group config requires approval")

const (
	approveKey = "a"
	declineKey = "q"
)

// approvalUI is the role set Approve needs: check terminal interactivity and
// ask the approve/quit choice.
type approvalUI interface {
	IsInteractive() bool
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
}

// Approve asks the user to approve a changed project config layer and records
// the approval. Only an interactive answer approves: without a terminal it
// returns ErrApprovalRequired, and it asks through Select, which assume-yes
// does not answer. A declined prompt returns ErrDeclined.
func Approve(ui approvalUI, checkoutSlug string, decision Decision) error {
	if decision.Approved {
		return nil
	}
	wording := wordingFor(decision.FirstApproval)
	if !ui.IsInteractive() {
		return fmt.Errorf("%w: %s\n%s", ErrApprovalRequired, changedPaths(decision.Changes), wording.remedy)
	}
	prompt := RenderChanges(decision) + "\nThe agent can edit these files. " + wording.trailer
	key, err := ui.Select(prompt, []termio.Choice{
		{Key: approveKey, Label: "Approve", Description: "use this project config for this checkout"},
		{Key: declineKey, Label: "Quit", Description: "do not use it; nothing is changed"},
	}, declineKey)
	if err != nil {
		return fmt.Errorf("ask for project config approval: %w", err)
	}
	if key != approveKey {
		return ErrDeclined
	}
	return RecordApproval(checkoutSlug, decision.Current)
}

// ApproveGroup asks the user to approve a changed project-group config layer
// and records the approval keyed by its canonical directory. Only an
// interactive answer approves; without a terminal it returns
// ErrGroupApprovalRequired, and assume-yes does not answer the prompt. A
// declined prompt returns ErrGroupDeclined.
func ApproveGroup(ui approvalUI, groupDir string, decision Decision) error {
	return approveGroup(ui, groupDir, decision, func(projection Projection) error {
		return RecordGroupApproval(groupDir, projection)
	})
}

// ApproveGroupForWorkspace asks for approval of a project-group layer in the
// given workspace and records its shared inputs under the canonical group dir
// and its workspace-only inputs under the group-dir/workspace-root key.
func ApproveGroupForWorkspace(
	ui approvalUI, groupDir, workspaceRoot string, decision Decision,
) error {
	return approveGroup(ui, groupDir, decision, func(projection Projection) error {
		return RecordGroupApprovals(groupDir, workspaceRoot, projection)
	})
}

func approveGroup(
	ui approvalUI, groupDir string, decision Decision, record func(Projection) error,
) error {
	if decision.Approved {
		return nil
	}
	wording := groupWordingFor(decision.FirstApproval, groupDir)
	if !ui.IsInteractive() {
		return fmt.Errorf("%w: %s\n%s", ErrGroupApprovalRequired, changedPaths(decision.Changes), wording.remedy)
	}
	prompt := renderChanges(decision, wording) +
		"\nAny sandbox whose workspace overlays this group's directory tree can edit these files. " + wording.trailer
	key, err := ui.Select(prompt, []termio.Choice{
		{Key: approveKey, Label: "Approve", Description: "use this config for projects in this directory group"},
		{Key: declineKey, Label: "Quit", Description: "do not use it; nothing is changed"},
	}, declineKey)
	if err != nil {
		return fmt.Errorf("ask for project group config approval: %w", err)
	}
	if key != approveKey {
		return ErrGroupDeclined
	}
	return record(decision.Current)
}

// RenderChanges renders the decision's changed inputs with their differing
// entries, every value escaped for the terminal. The headline reads as new
// configuration for a first approval, and as a change since the last approved
// projection otherwise.
func RenderChanges(decision Decision) string {
	return renderChanges(decision, wordingFor(decision.FirstApproval))
}

// RenderGroupChanges is RenderChanges with project-group wording.
func RenderGroupChanges(decision Decision, groupDir string) string {
	return renderChanges(decision, groupWordingFor(decision.FirstApproval, groupDir))
}

func renderChanges(decision Decision, wording approvalWording) string {
	lines := []string{wording.headline}
	for _, change := range decision.Changes {
		lines = append(lines, fmt.Sprintf("  %s %s (%s):",
			change.Status, termio.EscapeControl(change.Path), change.Kind))
		for _, line := range change.Lines {
			lines = append(lines, "      "+termio.EscapeControl(line))
		}
	}
	return strings.Join(lines, "\n")
}

// IgnoredWarning is the notice for a command that runs without an unapproved
// project config layer.
func IgnoredWarning(decision Decision) string {
	wording := wordingFor(decision.FirstApproval)
	return fmt.Sprintf("%s, so it is ignored for this command: %s\n%s",
		wording.reason, changedPaths(decision.Changes), wording.remedy)
}

// IgnoredGroupWarning is the notice for a command that runs without an
// unapproved project-group config layer.
func IgnoredGroupWarning(decision Decision, groupDir string) string {
	wording := groupWordingFor(decision.FirstApproval, groupDir)
	return fmt.Sprintf("%s, so it is ignored for this command: %s\n%s",
		wording.reason, changedPaths(decision.Changes), wording.remedy)
}

// groupWordingFor returns the phrasing for a first group approval or a change
// since the last one, naming the canonical folder the group config comes from.
func groupWordingFor(firstApproval bool, groupDir string) approvalWording {
	name := termio.EscapeControl(groupDir)
	remedy := "Run agents-sandbox interactively in a project inside " +
		termio.EscapeControl(filepath.Dir(groupDir)) + " to review and approve " + name
	if firstApproval {
		return approvalWording{
			headline: "The project group config (" + name + ") is not approved yet. Approve this shared configuration:",
			trailer:  "Approve this shared configuration only if you expect it.",
			reason:   "the project group config is not approved yet",
			remedy:   remedy,
		}
	}
	return approvalWording{
		headline: "The project group config (" + name + ") changed since you last approved it:",
		trailer:  "Approve them only if you expect these changes.",
		reason:   "the project group config changed and is not approved",
		remedy:   remedy,
	}
}

// approvalWording is the phrasing of every approval surface, chosen once by
// whether this is a first approval or a change since the last one. A new
// phrasing state is one edit here, not one per surface.
type approvalWording struct {
	headline string // introduces the change list
	trailer  string // advises how to answer the prompt
	reason   string // why the layer is ignored or the run refuses
	remedy   string // how to resolve it
}

// wordingFor returns the phrasing for a first approval or a change.
func wordingFor(firstApproval bool) approvalWording {
	if firstApproval {
		return approvalWording{
			headline: "The project config (.agents-sandbox) is not approved for this checkout yet. Approve this new configuration:",
			trailer:  "Approve this new configuration only if you expect it.",
			reason:   "the project config is not approved yet",
			remedy:   "This checkout has no approved project config yet. Run agents-sandbox interactively in this checkout to review and approve it",
		}
	}
	return approvalWording{
		headline: "The project config (.agents-sandbox) changed since you last approved it:",
		trailer:  "Approve them only if you expect these changes.",
		reason:   "the project config changed and is not approved",
		remedy:   "Run agents-sandbox interactively in this checkout to review and approve it",
	}
}

func changedPaths(changes []Change) string {
	// One file can carry several inputs (config.yaml's launcher settings and
	// its home: manifest), so each path is named once.
	var paths []string
	for _, change := range changes {
		if path := termio.EscapeControl(change.Path); !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return strings.Join(paths, ", ")
}

// LoadApproval returns the approval recorded for a checkout.
func LoadApproval(checkoutSlug string) (state.ApprovedProjectLayer, bool, error) {
	root, err := state.ReadRootState()
	if err != nil {
		return state.ApprovedProjectLayer{}, false, fmt.Errorf("read project config approval: %w", err)
	}
	approval, found := approvedProjectLayer(root, checkoutSlug)
	return approval, found, nil
}

// RecordApproval records projection as the checkout's approved project config
// layer.
func RecordApproval(checkoutSlug string, projection Projection) error {
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		approveProjectLayer(txn.State(), checkoutSlug, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return fmt.Errorf("record project config approval: %w", err)
	}
	return nil
}

// LoadGroupApproval returns the approval recorded for a project group's
// canonical config dir.
func LoadGroupApproval(groupDir string) (state.ApprovedProjectLayer, bool, error) {
	root, err := state.ReadRootState()
	if err != nil {
		return state.ApprovedProjectLayer{}, false, fmt.Errorf("read project group config approval: %w", err)
	}
	approval, found := approvedGroupLayer(root, resolvedPath(groupDir))
	return approval, found, nil
}

// RecordGroupApproval records projection as a project group's approved config
// layer, keyed by its canonical config dir.
func RecordGroupApproval(groupDir string, projection Projection) error {
	key := resolvedPath(groupDir)
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		approveGroupLayer(txn.State(), key, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return fmt.Errorf("record project group config approval: %w", err)
	}
	return nil
}

// groupWorkspaceApprovalKey combines the canonical group config dir and the
// workspace root into one GroupTrust key for workspace-only group home sources.
func groupWorkspaceApprovalKey(groupDir, workspaceRoot string) string {
	return resolvedPath(groupDir) + "\n" + resolvedPath(workspaceRoot)
}

// LoadGroupWorkspaceApproval returns the approval recorded for a project group's
// workspace-only home sources, keyed by the canonical group config dir and
// workspace root.
func LoadGroupWorkspaceApproval(
	groupDir, workspaceRoot string,
) (state.ApprovedProjectLayer, bool, error) {
	root, err := state.ReadRootState()
	if err != nil {
		return state.ApprovedProjectLayer{}, false, fmt.Errorf("read project group config approval: %w", err)
	}
	approval, found := approvedGroupLayer(root, groupWorkspaceApprovalKey(groupDir, workspaceRoot))
	return approval, found, nil
}

// RecordGroupWorkspaceApproval records projection as a project group's approved
// workspace-only home-source layer, keyed by the canonical group config dir and
// workspace root.
func RecordGroupWorkspaceApproval(groupDir, workspaceRoot string, projection Projection) error {
	key := groupWorkspaceApprovalKey(groupDir, workspaceRoot)
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		approveGroupLayer(txn.State(), key, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return fmt.Errorf("record project group config approval: %w", err)
	}
	return nil
}

// LoadGroupApprovals loads the shared and workspace-only group approvals for
// workspaceRoot and combines them into one approval for evaluating the current
// combined group projection.
func LoadGroupApprovals(
	groupDir, workspaceRoot string,
) (state.ApprovedProjectLayer, bool, error) {
	root, err := state.ReadRootState()
	if err != nil {
		return state.ApprovedProjectLayer{}, false, fmt.Errorf("read project group config approval: %w", err)
	}
	shared, sharedFound := approvedGroupLayer(root, resolvedPath(groupDir))
	workspace, workspaceFound := approvedGroupLayer(root, groupWorkspaceApprovalKey(groupDir, workspaceRoot))
	if !sharedFound && !workspaceFound {
		return state.ApprovedProjectLayer{}, false, nil
	}
	return combineApprovals(shared, workspace), true, nil
}

// combineApprovals merges recorded approvals into one approval whose inputs are
// the union of theirs, recomputing the digest from those inputs.
func combineApprovals(approvals ...state.ApprovedProjectLayer) state.ApprovedProjectLayer {
	projection := Projection{
		Inputs: nil, reads: nil, groupDirIdentity: nil, groupHomeSources: nil,
		groupWorkspaceSources: nil, groupHomeLocations: nil,
	}
	for _, approval := range approvals {
		projection.Inputs = append(projection.Inputs, fromApproval(approval).Inputs...)
	}
	return toApproval(projection)
}

// RecordGroupApprovals records projection split into its shared part keyed by
// the canonical group dir and its workspace-only part keyed by both the group
// dir and workspace root, in one atomic root-state transaction.
func RecordGroupApprovals(groupDir, workspaceRoot string, projection Projection) error {
	shared, workspace := projection.SplitGroup()
	sharedKey := resolvedPath(groupDir)
	workspaceKey := groupWorkspaceApprovalKey(groupDir, workspaceRoot)
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		approveGroupLayer(txn.State(), sharedKey, toApproval(shared))
		if workspace.Empty() {
			delete(txn.State().GroupTrust, workspaceKey)
		} else {
			approveGroupLayer(txn.State(), workspaceKey, toApproval(workspace))
		}
		return txn.Commit()
	})
	if err != nil {
		return fmt.Errorf("record project group config approval: %w", err)
	}
	return nil
}

// ApproveSettingWrite extends the checkout's approval by a setting the launcher
// is about to write to the project launcher config file, so the next run does
// not ask about the launcher's own change. Only that key's entry
// is updated: anything else that differs in the file still needs approval.
// Without an approval there is nothing to extend, and nothing is recorded.
// keepLiteralNull keeps an explicit null entry for key when the pending write is
// a nested mapping that leaves an inert literal dotted null in place.
//
// The approval is recorded before the write: a write without its approval would
// make the next run ask about the launcher's own change. The returned function
// restores the previous approval for a write that then fails; should that
// restore fail too, the approval is ahead of the file, which only makes the next
// run ask again.
func ApproveSettingWrite(checkoutSlug, key string, value any, keepLiteralNull bool) (func(), error) {
	var previous state.ApprovedProjectLayer
	var found bool
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		previous, found = approvedProjectLayer(txn.State(), checkoutSlug)
		if !found {
			return nil
		}
		projection := fromApproval(previous)
		setSetting(projection.Inputs, key, value, keepLiteralNull)
		approveProjectLayer(txn.State(), checkoutSlug, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return nil, fmt.Errorf("record the approval of %s: %w", key, err)
	}
	return func() {
		if !found {
			return
		}
		_, _ = state.WithRootState(true, func(txn *state.RootTxn) error {
			approveProjectLayer(txn.State(), checkoutSlug, previous)
			return txn.Commit()
		})
	}, nil
}

// setSetting sets key to value in the launcher config input, recorded exactly as
// the projection renders it: the value is JSON-encoded here and nowhere else, so
// a boolean or list entry matches what `appendSettingEntries` computes. The
// launcher writes only a key its project config already sets, so that input
// exists; without it the approval stays as it is, and the next run asks.
func setSetting(inputs []Input, key string, value any, keepLiteralNull bool) {
	encoded, _ := json.Marshal(value)
	for i, input := range inputs {
		if input.Kind != KindLauncherConfig {
			continue
		}
		entries := slices.DeleteFunc(slices.Clone(input.Entries), func(existing string) bool {
			if !strings.HasPrefix(existing, key+": ") {
				return false
			}
			return !keepLiteralNull || existing != key+": null"
		})
		entries = append(entries, key+": "+string(encoded))
		slices.Sort(entries)
		inputs[i].Entries = entries
	}
}

// ApproveSecretWrite extends the checkout's approval by a secret the launcher is
// about to remove from the project secret file, so the next run does not ask
// about the launcher's own change. Only that env-var's entry is removed:
// anything else that differs in the file still needs approval. Without an
// approval there is nothing to extend, and nothing is recorded.
//
// The approval is recorded before the write: a write without its approval would
// make the next run ask about the launcher's own change. The returned function
// restores the previous approval for a write that then fails; should that
// restore fail too, the approval is ahead of the file, which only makes the next
// run ask again.
func ApproveSecretWrite(checkoutSlug, envVar string) (func(), error) {
	var previous state.ApprovedProjectLayer
	var found bool
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		previous, found = approvedProjectLayer(txn.State(), checkoutSlug)
		if !found {
			return nil
		}
		projection := fromApproval(previous)
		projection.Inputs = withoutSecretEntry(projection.Inputs, envVar)
		approveProjectLayer(txn.State(), checkoutSlug, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return nil, fmt.Errorf("record the approval of secret %s: %w", envVar, err)
	}
	return func() {
		if !found {
			return
		}
		_, _ = state.WithRootState(true, func(txn *state.RootTxn) error {
			approveProjectLayer(txn.State(), checkoutSlug, previous)
			return txn.Commit()
		})
	}, nil
}

// withoutSecretEntry removes envVar's entry from the structured project secret
// file's input and drops an input left with no entries, so the recorded approval
// matches the projection the file yields once the entry is gone. Only
// env.secret.yaml is extended: the legacy secret file the writer does not touch
// keeps its recorded entries.
func withoutSecretEntry(inputs []Input, envVar string) []Input {
	secretFile := configpaths.EnvSecretFileName + ".yaml"
	result := make([]Input, 0, len(inputs))
	for _, input := range inputs {
		if input.Kind != KindSecrets || filepath.Base(input.Path) != secretFile {
			result = append(result, input)
			continue
		}
		entries := slices.DeleteFunc(slices.Clone(input.Entries), func(entry string) bool {
			return secretEntryNames(entry, envVar)
		})
		if len(entries) == 0 {
			continue
		}
		input.Entries = entries
		result = append(result, input)
	}
	return result
}

// secretEntryNames reports whether entry is envVar's rendering in a secret
// input's entries: the env-var name alone (a secret with no substitution scope)
// or the name before the scope parts describeSecretSpec appends.
func secretEntryNames(entry, envVar string) bool {
	return entry == envVar || strings.HasPrefix(entry, envVar+": ")
}

// RefreshSecretFileInput updates the recorded approval's raw-content input for
// dir's env.secret.yaml, if it has one, to the file's current bytes. A project
// secret file that is also a home: source is projected a second time by content
// digest, so the launcher's own edit must refresh that input too; without it the
// next run gates the launcher's own removal. Without an approval there is
// nothing to refresh.
func RefreshSecretFileInput(checkoutSlug, dir string) error {
	path := filepath.Join(dir, configpaths.EnvSecretFileName+".yaml")
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		previous, _ := approvedProjectLayer(txn.State(), checkoutSlug)
		projection := fromApproval(previous)
		refreshed, changed := refreshFileInput(projection.Inputs, path)
		if !changed {
			return nil
		}
		projection.Inputs = refreshed
		approveProjectLayer(txn.State(), checkoutSlug, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return fmt.Errorf("refresh the approval of %s: %w", path, err)
	}
	return nil
}

// ApproveWrittenFile records path, a file input of the project layer the user
// agreed the launcher writes, with content as approved. It refuses when the
// file no longer holds content. The other inputs stay as approved, so whatever
// else changed or disappeared still needs approval.
func ApproveWrittenFile(checkoutSlug, path string, content []byte) error {
	// The projection records the absolute, resolved spelling.
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
	}
	written, err := readFileInput(resolvedPath(absolute))
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if written.Digest != "sha256:"+projectguard.ApprovalOf(content).Digest {
		return fmt.Errorf("approve %s: %w", path, errChangedWhileReading)
	}
	_, err = state.WithRootState(true, func(txn *state.RootTxn) error {
		previous, _ := approvedProjectLayer(txn.State(), checkoutSlug)
		projection := fromApproval(previous)
		projection.Inputs = append(slices.DeleteFunc(projection.Inputs, func(input Input) bool {
			return input.Kind == KindFile && sameSourcePath(input.Path, written.Path)
		}), written)
		approveProjectLayer(txn.State(), checkoutSlug, toApproval(projection))
		return txn.Commit()
	})
	if err != nil {
		return fmt.Errorf("record the approval of %s: %w", path, err)
	}
	return nil
}

// refreshFileInput rewrites path's raw-content input, if any, to the file's
// current bytes and reports whether it changed anything. Only a file reached
// both as a parsed input and as a home: source carries such an input, digest-only
// so its values stay out of the projection; a file that is no source has none.
func refreshFileInput(inputs []Input, path string) ([]Input, bool) {
	result := make([]Input, 0, len(inputs))
	changed := false
	for _, input := range inputs {
		if input.Kind != KindFile || !sameSourcePath(input.Path, path) {
			result = append(result, input)
			continue
		}
		fileInput, err := readFileInput(path)
		if err != nil {
			// The file is gone or unreadable; the projection adds no home:
			// input for it either.
			changed = true
			continue
		}
		input.Entries = []string{fileInput.Digest}
		input.Digest = fileInput.Digest
		result = append(result, input)
		changed = true
	}
	return result, changed
}

// sameSourcePath reports whether two spellings name the same file: the
// projection resolves the base of every path it records, so a caller's
// unresolved spelling must compare equal to the recorded one.
func sameSourcePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b) || resolvedPath(a) == resolvedPath(b)
}
