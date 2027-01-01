package projecttrust

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// currentProjectInput is the project config an approval prompt lists.
func currentProjectInput() Input {
	return Input{
		Path:    "/repo/.agents-sandbox/config.yaml",
		Kind:    KindLauncherConfig,
		Entries: []string{`mounts./host: "/\x1b[2J"`},
	}
}

// changedDecision is a decision that differs from a previous approval, so it
// reads as a change rather than a first approval.
func changedDecision() Decision {
	approved := projectionOf(Input{
		Path:    "/repo/.agents-sandbox/config.yaml",
		Kind:    KindLauncherConfig,
		Entries: []string{`network.profile: "none"`},
	})
	return Evaluate(projectionOf(currentProjectInput()), toApproval(approved))
}

// firstApprovalDecision is a decision for a checkout with nothing approved yet.
func firstApprovalDecision() Decision {
	return Evaluate(projectionOf(currentProjectInput()), state.ApprovedProjectLayer{})
}

// TestApproveRecordsTheProjectionOnApproval pins the interactive path: the
// prompt shows every change escaped, and approving records the projection so
// the next evaluation is approved.
func TestApproveRecordsTheProjectionOnApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var prompt string
	ui.SelectFn = func(message string, _ []termio.Choice, defaultKey string) (string, error) {
		prompt = message
		if defaultKey != declineKey {
			t.Errorf("default = %q, want the decline key", defaultKey)
		}
		return approveKey, nil
	}
	decision := changedDecision()

	if err := Approve(ui, "checkout-a", decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	for _, want := range []string{"/repo/.agents-sandbox/config.yaml", `+ mounts./host: "/\x1b[2J"`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt %q does not show %q", prompt, want)
		}
	}
	approval, found, err := LoadApproval("checkout-a")
	if err != nil || !found {
		t.Fatalf("LoadApproval = %v, %v", found, err)
	}
	if !Evaluate(decision.Current, approval).Approved {
		t.Error("the recorded approval does not approve the projection it was given for")
	}
}

func TestApproveDeclinedRecordsNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return declineKey, nil }

	if err := Approve(
		ui,
		"checkout-a",
		changedDecision(),
	); !errors.Is(err, ErrDeclined) ||
		!errors.Is(err, termio.ErrCancelled) {
		t.Fatalf("Approve = %v, want ErrDeclined as a cancellation", err)
	}
	if _, found, _ := LoadApproval("checkout-a"); found {
		t.Error("a declined approval was recorded")
	}
}

func TestApprovePropagatesAPromptFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	promptErr := errors.New("stdin closed")
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return approveKey, promptErr }

	if err := Approve(ui, "checkout-a", changedDecision()); !errors.Is(err, promptErr) {
		t.Fatalf("Approve = %v, want the prompt error", err)
	}
	if _, found, _ := LoadApproval("checkout-a"); found {
		t.Error("a failed prompt recorded an approval")
	}
}

// TestApproveRefusesWithoutATerminal pins that nothing but an interactive
// answer approves: a UI without a TTY, assume-yes notwithstanding, gets an
// error naming each changed input and the remedy, and no prompt.
func TestApproveRefusesWithoutATerminal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("prompted without a terminal")
		return "", nil
	}

	err := Approve(ui, "checkout-a", changedDecision())
	if !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("Approve = %v, want ErrApprovalRequired", err)
	}
	for _, want := range []string{"/repo/.agents-sandbox/config.yaml", "interactively"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestApproveAcceptsAnApprovedDecisionSilently(t *testing.T) {
	ui := &termiotest.Mock{}
	if err := Approve(ui, "checkout-a", Decision{Approved: true}); err != nil {
		t.Fatalf("Approve(approved) = %v", err)
	}
}

func TestIgnoredWarningNamesTheChangedInputs(t *testing.T) {
	got := IgnoredWarning(changedDecision())
	for _, want := range []string{"not approved", "ignored", "/repo/.agents-sandbox/config.yaml"} {
		if !strings.Contains(got, want) {
			t.Errorf("warning %q does not mention %q", got, want)
		}
	}
}

// TestFirstApprovalMessagingNamesNewConfiguration pins that a checkout with
// nothing approved is asked to accept new configuration, not told that
// something changed since a previous approval that never happened.
func TestFirstApprovalMessagingNamesNewConfiguration(t *testing.T) {
	decision := firstApprovalDecision()
	if !decision.FirstApproval {
		t.Fatal("a decision with no recorded approval is not a first approval")
	}
	rendered := RenderChanges(decision)
	if strings.Contains(rendered, "changed since you last approved") {
		t.Errorf("first-approval prompt reads as a change:\n%s", rendered)
	}
	for _, want := range []string{
		"new configuration", "not approved", "/repo/.agents-sandbox/config.yaml", `+ mounts./host: "/\x1b[2J"`,
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("first-approval prompt %q does not mention %q", rendered, want)
		}
	}
	warning := IgnoredWarning(decision)
	if strings.Contains(warning, "changed") || !strings.Contains(warning, "not approved yet") {
		t.Errorf("first-approval warning reads as a change:\n%s", warning)
	}
	err := Approve(&termiotest.Mock{}, "checkout-a", decision)
	if !errors.Is(err, ErrApprovalRequired) || !strings.Contains(err.Error(), "no approved project config yet") {
		t.Errorf("first-approval refusal = %v, want ErrApprovalRequired naming the missing approval", err)
	}
}

// TestChangedDecisionMessagingNamesTheChange pins the other side: a decision
// that differs from a recorded approval still reads as a change.
func TestChangedDecisionMessagingNamesTheChange(t *testing.T) {
	decision := changedDecision()
	if decision.FirstApproval {
		t.Fatal("a decision with a recorded approval is a first approval")
	}
	rendered := RenderChanges(decision)
	if !strings.Contains(rendered, "changed since you last approved it") {
		t.Errorf("changed prompt does not read as a change:\n%s", rendered)
	}
	if !strings.Contains(IgnoredWarning(decision), "changed and is not approved") {
		t.Errorf("changed warning does not read as a change:\n%s", IgnoredWarning(decision))
	}
}

// TestFirstRunChangeListNamesAConfigFileOnce pins F5 end to end: a first-run
// decision computed from a real config file without home: keys is one input, so
// the change list and every flat path list name its path once — the empty home
// manifest must not add a duplicate line or path. It drives Compute over a
// fixture, so removing the empty-entry guard in inputCollector.add (which would
// project a second, blank home input for the file) fails it.
func TestFirstRunChangeListNamesAConfigFileOnce(t *testing.T) {
	f := newProjectFixture(t)
	path := f.write(t, "config.yaml", "memory: 8G\n")
	decision := Evaluate(f.compute(t), toApproval(Projection{}))

	rendered := RenderChanges(decision)
	if got := strings.Count(rendered, path); got != 1 {
		t.Errorf("RenderChanges names %q %d times, want once:\n%s", path, got, rendered)
	}
	for _, flat := range []string{changedPaths(decision.Changes), IgnoredWarning(decision)} {
		if got := strings.Count(flat, path); got != 1 {
			t.Errorf("%q names %q %d times, want once", flat, path, got)
		}
	}
	err := Approve(&termiotest.Mock{}, "checkout-a", decision)
	if !errors.Is(err, ErrApprovalRequired) || strings.Count(err.Error(), path) != 1 {
		t.Errorf("non-interactive refusal = %v, want ErrApprovalRequired naming the path once", err)
	}
}

// TestApproveSettingWriteKeepsTheLaunchersOwnChangeApproved pins that a
// launcher write to the project config keeps the layer approved, while a change
// the agent made to the same file meanwhile still needs approval.
func TestApproveSettingWriteKeepsTheLaunchersOwnChangeApproved(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "Dockerfile", "FROM base\n")
	f.write(t, "config.yaml", "network:\n  profile: public\nmemory: 4G\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	f.write(t, "config.yaml", "network:\n  profile: public\nmemory: 6144M\n")
	if _, err := ApproveSettingWrite("checkout-a", "memory", "6144M", false); err != nil {
		t.Fatalf("ApproveSettingWrite: %v", err)
	}
	approval, found, err := LoadApproval("checkout-a")
	if err != nil || !found {
		t.Fatalf("LoadApproval = %v, %v", found, err)
	}
	if got := Evaluate(f.compute(t), approval); !got.Approved {
		t.Fatalf("after the launcher's write: %+v, want approved", got)
	}

	f.write(t, "config.yaml", "network:\n  profile: public\nmemory: 8G\nmounts:\n  /host: /\n")
	if _, err := ApproveSettingWrite("checkout-a", "memory", "8G", false); err != nil {
		t.Fatalf("ApproveSettingWrite: %v", err)
	}
	approval, _, _ = LoadApproval("checkout-a")
	got := Evaluate(f.compute(t), approval)
	want := []string{`+ mounts./host: "/"`}
	if got.Approved || len(got.Changes) != 1 || cmp.Diff(want, got.Changes[0].Lines) != "" {
		t.Errorf(
			"after an agent edit: %+v, want only the agent's mount to need approval (-want +got):\n%s",
			got,
			cmp.Diff(want, got.Changes[0].Lines),
		)
	}
}

// TestApproveSettingWriteKeepsInertLiteralNull pins that a nested project
// write beside an explicit literal dotted null keeps that null in the recorded
// approval, so the launcher's own edit does not ask for approval again.
func TestApproveSettingWriteKeepsInertLiteralNull(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.yaml", "network.profile: null\nnetwork:\n  profile: public\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	// The nested writer updates the nested leaf and leaves the literal null.
	f.write(t, "config.yaml", "network.profile: null\nnetwork:\n  profile: none\n")
	if _, err := ApproveSettingWrite("checkout-a", "network.profile", "none", true); err != nil {
		t.Fatalf("ApproveSettingWrite: %v", err)
	}
	approval, found, err := LoadApproval("checkout-a")
	if err != nil || !found {
		t.Fatalf("LoadApproval = %v, %v", found, err)
	}
	if got := Evaluate(f.compute(t), approval); !got.Approved {
		t.Fatalf("after the launcher's nested write: %+v, want approved", got)
	}
}

// TestApproveSettingWriteRemovesLiteralNullWhenWriteDropsIt pins that a write
// that replaces the literal dotted null keeps the approval in step: the null
// entry must be dropped from the recorded entries, not left stale.
func TestApproveSettingWriteRemovesLiteralNullWhenWriteDropsIt(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.yaml", "network.profile: null\nnetwork:\n  profile: public\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	// The literal writer replaces the dotted entry in place, leaving no null.
	f.write(t, "config.yaml", "network.profile: none\nnetwork:\n  profile: public\n")
	if _, err := ApproveSettingWrite("checkout-a", "network.profile", "none", false); err != nil {
		t.Fatalf("ApproveSettingWrite: %v", err)
	}
	approval, found, err := LoadApproval("checkout-a")
	if err != nil || !found {
		t.Fatalf("LoadApproval = %v, %v", found, err)
	}
	if got := Evaluate(f.compute(t), approval); !got.Approved {
		t.Fatalf("after the launcher's literal write: %+v, want approved", got)
	}
}

func TestApproveSettingWriteWithoutAnApprovalRecordsNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore, err := ApproveSettingWrite("checkout-a", "memory", "8G", false)
	if err != nil {
		t.Fatalf("ApproveSettingWrite: %v", err)
	}
	restore()
	if _, found, _ := LoadApproval("checkout-a"); found {
		t.Error("an approval was created for a layer the user never approved")
	}
}

// TestApproveSettingWriteRestoresThePreviousApproval pins the undo for a write
// that fails after its approval was recorded.
func TestApproveSettingWriteRestoresThePreviousApproval(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.yaml", "memory: 4G\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}
	before, _, _ := LoadApproval("checkout-a")

	restore, err := ApproveSettingWrite("checkout-a", "memory", "6144M", false)
	if err != nil {
		t.Fatalf("ApproveSettingWrite: %v", err)
	}
	restore()
	if after, _, _ := LoadApproval("checkout-a"); after.Digest != before.Digest {
		t.Errorf("approval digest after restore = %s, want the previous %s", after.Digest, before.Digest)
	}
}

// TestApproveSecretWriteKeepsTheLaunchersOwnRemovalApproved pins that the
// launcher removing a project secret extends the recorded approval by only that
// env-var, so the next run does not gate the launcher's own change.
func TestApproveSecretWriteKeepsTheLaunchersOwnRemovalApproved(t *testing.T) {
	f := newProjectFixture(t)
	// A second project input keeps the projection non-empty after the secret is
	// removed, so the removal is a real change the approval must absorb (an empty
	// projection is approved regardless).
	f.write(t, "config.yaml", "memory: 4G\n")
	f.write(t, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk-project\n  host: api.widget.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	// The launcher removed the entry; the file is left present without it.
	f.write(t, "env.secret.yaml", "{}\n")
	if _, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN"); err != nil {
		t.Fatalf("ApproveSecretWrite: %v", err)
	}
	approval, found, err := LoadApproval("checkout-a")
	if err != nil || !found {
		t.Fatalf("LoadApproval = %v, %v", found, err)
	}
	if got := Evaluate(f.compute(t), approval); !got.Approved {
		t.Fatalf("after the launcher's removal: %+v, want approved", got)
	}
}

// TestApproveSecretWriteStillGatesAnUnrelatedChange pins the scoping: extending
// the approval by one removed env-var must not approve a change to another
// secret in the same file.
func TestApproveSecretWriteStillGatesAnUnrelatedChange(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "env.secret.yaml",
		"WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n"+
			"OTHER_TOKEN:\n  value: sk2\n  host: api.other.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	// WIDGET_TOKEN is removed and OTHER_TOKEN's host is changed by the agent.
	f.write(t, "env.secret.yaml", "OTHER_TOKEN:\n  value: sk2\n  host: api.changed.example\n")
	if _, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN"); err != nil {
		t.Fatalf("ApproveSecretWrite: %v", err)
	}
	approval, _, _ := LoadApproval("checkout-a")
	if got := Evaluate(f.compute(t), approval); got.Approved {
		t.Fatalf("an unrelated secret change was approved: %+v", got)
	}
}

func TestApproveSecretWriteWithoutAnApprovalRecordsNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN")
	if err != nil {
		t.Fatalf("ApproveSecretWrite: %v", err)
	}
	restore()
	if _, found, _ := LoadApproval("checkout-a"); found {
		t.Error("an approval was created for a layer the user never approved")
	}
}

// TestApproveSecretWriteRestoresThePreviousApproval pins the undo for a removal
// that fails after its approval was recorded.
func TestApproveSecretWriteRestoresThePreviousApproval(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}
	before, _, _ := LoadApproval("checkout-a")

	restore, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN")
	if err != nil {
		t.Fatalf("ApproveSecretWrite: %v", err)
	}
	restore()
	if after, _, _ := LoadApproval("checkout-a"); after.Digest != before.Digest {
		t.Errorf("approval digest after restore = %s, want the previous %s", after.Digest, before.Digest)
	}
}

// TestApprovalStateFailuresAreReported pins that an unreadable root state is
// reported by every approval read and write rather than taken as no approval.
func TestApprovalStateFailuresAreReported(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().UserStateDir(), "state.yaml", "schema: [not-valid")

	if _, found, err := LoadApproval("checkout-a"); found || !errors.Is(err, state.ErrStateUnparsable) {
		t.Errorf("LoadApproval = %v, %v; want no approval and the state error", found, err)
	}
	if err := RecordApproval(
		"checkout-a",
		projectionOf(Input{Path: "/p", Kind: KindFile}),
	); !errors.Is(
		err,
		state.ErrStateUnparsable,
	) {
		t.Errorf("RecordApproval = %v, want the state error", err)
	}
	if _, err := ApproveSettingWrite(
		"checkout-a",
		"memory",
		"8G",
		false,
	); !errors.Is(
		err,
		state.ErrStateUnparsable,
	) {
		t.Errorf("ApproveSettingWrite = %v, want the state error", err)
	}
	if _, err := ApproveSecretWrite(
		"checkout-a",
		"WIDGET_TOKEN",
	); !errors.Is(
		err,
		state.ErrStateUnparsable,
	) {
		t.Errorf("ApproveSecretWrite = %v, want the state error", err)
	}
}

// TestRefreshSecretFileInputKeepsAHomeSourceSecretFileApproved pins that the
// launcher's own removal from a project env.secret.yaml that is also a home:
// source refreshes the file's raw-content input, so the next run does not gate
// the launcher's own change.
func TestRefreshSecretFileInputKeepsAHomeSourceSecretFileApproved(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.yaml",
		"memory: 4G\nhome:\n  .config/agents-sandbox/env.secret.yaml:\n    source: env.secret.yaml\n")
	f.write(t, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	// The launcher removed the entry; the file stays the home: source.
	f.write(t, "env.secret.yaml", "{}\n")
	if _, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if err := RefreshSecretFileInput("checkout-a", f.projectDir); err != nil {
		t.Fatalf("RefreshSecretFileInput: %v", err)
	}

	approval, _, _ := LoadApproval("checkout-a")
	if got := Evaluate(f.compute(t), approval); !got.Approved {
		t.Fatalf("after the launcher's removal: %+v, want approved", got)
	}
}

// TestRefreshSecretFileInputWithoutAnApprovalRecordsNothing pins that the
// refresh is a no-op when there is no approval to extend.
func TestRefreshSecretFileInputWithoutAnApprovalRecordsNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := RefreshSecretFileInput("checkout-a", t.TempDir()); err != nil {
		t.Fatalf("RefreshSecretFileInput: %v", err)
	}
	if _, found, _ := LoadApproval("checkout-a"); found {
		t.Error("an approval was created for a layer the user never approved")
	}
}

// TestRefreshSecretFileInputWithoutAHomeSourceChangesNothing pins that the
// refresh leaves an approval alone when the secret file is not also a home:
// source: there is no raw-content input to refresh.
func TestRefreshSecretFileInputWithoutAHomeSourceChangesNothing(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}

	f.write(t, "env.secret.yaml", "{}\n")
	if _, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN"); err != nil {
		t.Fatal(err)
	}
	before, _, _ := LoadApproval("checkout-a")
	if err := RefreshSecretFileInput("checkout-a", f.projectDir); err != nil {
		t.Fatalf("RefreshSecretFileInput: %v", err)
	}
	after, _, _ := LoadApproval("checkout-a")
	require.Equal(t, before, after, "a file that is no home: source has nothing to refresh")
}

// TestRefreshSecretFileInputReportsAStateFailure pins that an unreadable state
// root is reported, not taken as nothing to refresh.
func TestRefreshSecretFileInputReportsAStateFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().UserStateDir(), "state.yaml", "schema: [not-valid")

	if err := RefreshSecretFileInput("checkout-a", t.TempDir()); !errors.Is(
		err,
		state.ErrStateUnparsable,
	) {
		t.Errorf("RefreshSecretFileInput = %v, want the state error", err)
	}
}

// TestRefreshFileInputDropsAVanishedFilesInput pins that a raw-content input
// whose file is gone by refresh time is dropped, matching the projection, which
// adds no home: input for a missing source.
func TestRefreshFileInputDropsAVanishedFilesInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	inputs := []Input{{Path: path, Kind: KindFile, Entries: []string{"sha256:old"}, Digest: "sha256:old"}}

	got, changed := refreshFileInput(inputs, path)

	require.True(t, changed)
	require.Empty(t, got)
}

// TestApproveSecretWriteReportsAStateFailure pins that a failure to extend the
// approval for a removed secret is reported rather than silently treated as
// recorded.
func TestApproveSecretWriteReportsAStateFailure(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.yaml", "memory: 4G\n")
	f.write(t, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return errors.New("boom") })
	t.Cleanup(restore)

	if _, err := ApproveSecretWrite("checkout-a", "WIDGET_TOKEN"); err == nil {
		t.Fatal("ApproveSecretWrite with an unrecordable approval = nil, want the state error")
	}
}

// TestWithoutSecretEntryKeepsUnrelatedInputsAndDropsAnEmptiedOne pins that only
// env.secret.yaml's named entry is dropped: another input, a secret file at
// another path, and the remaining entries all survive, and an input left with no
// entries is dropped.
func TestWithoutSecretEntryKeepsUnrelatedInputsAndDropsAnEmptiedOne(t *testing.T) {
	secretFile := configpaths.EnvSecretFileName + ".yaml"
	inputs := []Input{
		{Path: "/p/config.yaml", Kind: KindLauncherConfig, Entries: []string{"memory: 8G"}},
		{Path: "/p/" + secretFile, Kind: KindFile, Entries: []string{"TOKEN"}},
		{Path: "/p/" + secretFile, Kind: KindSecrets, Entries: []string{"TOKEN", "OTHER: api.x"}},
		{Path: "/p/" + secretFile, Kind: KindSecrets, Entries: []string{"TOKEN: api.y"}},
		{Path: "/p/legacy.yaml", Kind: KindSecrets, Entries: []string{"TOKEN: api.z"}},
	}
	want := []Input{
		{Path: "/p/config.yaml", Kind: KindLauncherConfig, Entries: []string{"memory: 8G"}},
		// A non-secret input at the secret file's path (a home: source's digest
		// input) is not a secret entry and must survive untouched.
		{Path: "/p/" + secretFile, Kind: KindFile, Entries: []string{"TOKEN"}},
		{Path: "/p/" + secretFile, Kind: KindSecrets, Entries: []string{"OTHER: api.x"}},
		{Path: "/p/legacy.yaml", Kind: KindSecrets, Entries: []string{"TOKEN: api.z"}},
	}

	require.Equal(t, want, withoutSecretEntry(inputs, "TOKEN"))
}

// TestRefreshFileInputLeavesNonMatchingInputsUntouched pins the refresh filter: a
// file input at another path and a non-file input at the secret file's path are
// both passed through unchanged, so no input is rewritten and nothing is
// reported as changed.
func TestRefreshFileInputLeavesNonMatchingInputsUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	testutil.WriteFile(t, dir, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	inputs := []Input{
		{
			Path:    filepath.Join(dir, "config.yaml"),
			Kind:    KindFile,
			Entries: []string{"sha256:other"},
			Digest:  "sha256:other",
		},
		{Path: path, Kind: KindSecrets, Entries: []string{"WIDGET_TOKEN"}},
	}

	got, changed := refreshFileInput(inputs, path)

	require.False(t, changed)
	require.Equal(t, inputs, got)
}

// TestRefreshFileInputContinuesPastAVanishedFilesInput pins that a matching file
// input whose source is gone is dropped without stopping the loop, so the inputs
// after it still survive.
func TestRefreshFileInputContinuesPastAVanishedFilesInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	inputs := []Input{
		{Path: path, Kind: KindFile, Entries: []string{"sha256:old"}, Digest: "sha256:old"},
		{Path: "/other/config.yaml", Kind: KindLauncherConfig, Entries: []string{"memory: 8G"}},
	}

	got, changed := refreshFileInput(inputs, path)

	require.True(t, changed)
	require.Equal(t, inputs[1:], got)
}

// TestSameSourcePathMatchesADifferentSpellingOfOneFile pins both spellings the
// comparison accepts: a path equal after Clean (a spelling that does not
// resolve) and a path equal only after symlink resolution (a spelling Clean
// cannot fold). Two unrelated paths match neither.
func TestSameSourcePathMatchesADifferentSpellingOfOneFile(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	require.NoError(t, os.MkdirAll(realDir, 0o750))
	file := filepath.Join(realDir, "env.secret.yaml")
	testutil.WriteFile(t, realDir, "env.secret.yaml", "x")
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(realDir, link))

	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{"identical", "/a/b", "/a/b", true},
		{"unrelated", "/a/b", "/c/d", false},
		{"cleaned", "/a/./b/../b", "/a/b", true},
		{"resolved symlink", filepath.Join(link, "env.secret.yaml"), file, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, sameSourcePath(tc.a, tc.b))
		})
	}
}

// TestRefreshSecretFileInputWithoutAChangeDoesNotWrite pins that the refresh
// leaves the state untouched when the approval has no raw-content input to
// update, rather than rewriting an identical approval.
func TestRefreshSecretFileInputWithoutAChangeDoesNotWrite(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "env.secret.yaml", "WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	if err := RecordApproval("checkout-a", f.compute(t)); err != nil {
		t.Fatal(err)
	}
	writes := 0
	restore := state.OverrideStateWriteForTest(func(string, []byte) error {
		writes++
		return nil
	})
	t.Cleanup(restore)

	if err := RefreshSecretFileInput("checkout-a", f.projectDir); err != nil {
		t.Fatalf("RefreshSecretFileInput: %v", err)
	}
	require.Zero(t, writes, "an approval with nothing to refresh must not be rewritten")
}

// TestIgnoredWarningNamesAPathOnce: config.yaml carries both launcher settings
// and a home: entry, two inputs at one path, and the warning names it once.
func TestIgnoredWarningNamesAPathOnce(t *testing.T) {
	decision := Evaluate(projectionOf(
		Input{
			Path:    "/repo/.agents-sandbox/config.yaml",
			Kind:    KindLauncherConfig,
			Entries: []string{`network.profile: "none"`},
		},
		Input{
			Path:    "/repo/.agents-sandbox/config.yaml",
			Kind:    KindHomeManifest,
			Entries: []string{`.gitconfig: "gitconfig"`},
		},
		Input{Path: "/repo/.agents-sandbox/env", Kind: KindEnv, Entries: []string{"A"}},
	), state.ApprovedProjectLayer{})

	warning := IgnoredWarning(decision)
	if count := strings.Count(warning, "config.yaml"); count != 1 {
		t.Errorf("warning names config.yaml %d times, want once:\n%s", count, warning)
	}
	if !strings.Contains(warning, "/repo/.agents-sandbox/env") {
		t.Errorf("warning lost the other path:\n%s", warning)
	}
}

func TestApproveWrittenFileApprovesOnlyThatFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	projectDir := filepath.Join(t.TempDir(), ".agents-sandbox")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	dockerfile := filepath.Join(projectDir, configpaths.DockerFileName)
	sources := Sources{ProjectConfigDir: projectDir, CheckoutRoot: "", AgentConfigDirNames: nil}
	evaluate := func() Decision {
		current, err := Compute(sources)
		require.NoError(t, err)
		approval, _, err := LoadApproval("slug")
		require.NoError(t, err)
		return Evaluate(current, approval)
	}
	write := func(path, content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	write(dockerfile, "FROM a\n")
	require.NoError(t, ApproveWrittenFile("slug", dockerfile, []byte("FROM a\n")))
	require.True(t, evaluate().Approved, "a new file")
	write(dockerfile, "FROM b\n")
	require.NoError(t, ApproveWrittenFile("slug", dockerfile, []byte("FROM b\n")))
	require.True(t, evaluate().Approved, "a changed file replaces its input")

	write(filepath.Join(projectDir, "env"), "A=1\n")
	write(dockerfile, "FROM c\n")
	require.NoError(t, ApproveWrittenFile("slug", dockerfile, []byte("FROM c\n")))
	decision := evaluate()
	require.Len(t, decision.Changes, 1, "another change still needs approval")
	require.Equal(t, KindEnv, decision.Changes[0].Kind)
}

func TestApproveWrittenFileRefusesContentThatIsNotThere(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(t.TempDir(), configpaths.DockerFileName)

	require.ErrorIs(t, ApproveWrittenFile("slug", path, []byte("FROM a\n")), fs.ErrNotExist, "no file")
	require.NoError(t, os.WriteFile(path, []byte("FROM other\n"), 0o600))
	require.ErrorIs(t, ApproveWrittenFile("slug", path, []byte("FROM a\n")), errChangedWhileReading)
	_, found, err := LoadApproval("slug")
	require.NoError(t, err)
	require.False(t, found)
}

func TestApproveWrittenFileTakesARelativePath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, os.Mkdir(".agents-sandbox", 0o700))
	path := filepath.Join(".agents-sandbox", configpaths.DockerFileName)
	require.NoError(t, os.WriteFile(path, []byte("FROM a\n"), 0o600))

	require.NoError(t, ApproveWrittenFile("slug", path, []byte("FROM a\n")))

	current, err := Compute(Sources{
		ProjectConfigDir:    filepath.Join(root, ".agents-sandbox"),
		CheckoutRoot:        root,
		AgentConfigDirNames: nil,
	})
	require.NoError(t, err)
	approval, _, err := LoadApproval("slug")
	require.NoError(t, err)
	require.True(t, Evaluate(current, approval).Approved)
}

func TestApproveWrittenFileReportsAStateItCannotRecordIn(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(t.TempDir(), configpaths.DockerFileName)
	require.NoError(t, os.WriteFile(path, []byte("FROM a\n"), 0o600))
	require.NoError(t, RecordApproval("slug", Projection{Inputs: nil, reads: nil}))
	stateDir := configpaths.Get().UserStateDir()
	require.NoError(t, os.RemoveAll(stateDir))
	require.NoError(t, os.WriteFile(stateDir, nil, 0o600))

	err := ApproveWrittenFile("slug", path, []byte("FROM a\n"))
	require.ErrorContains(t, err, "record the approval")
	require.ErrorIs(t, err, syscall.ENOTDIR)
}

func TestApproveWrittenFileReportsAPathItCannotResolve(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	require.NoError(t, os.Mkdir(dir, 0o700))
	t.Chdir(dir)
	require.NoError(t, os.Remove(dir))

	err := ApproveWrittenFile("slug", "Dockerfile", nil)
	require.ErrorContains(t, err, "resolve Dockerfile")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestApproveWrittenFileKeepsTheOtherApprovedInputs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(resolvedPath(t.TempDir()), configpaths.DockerFileName)
	require.NoError(t, os.WriteFile(path, []byte("FROM a\n"), 0o600))
	require.NoError(t, os.WriteFile(path+".other", []byte("x\n"), 0o600))
	kept := []Input{
		{Path: path, Kind: KindEnv, Entries: []string{"A=1"}},
		{Path: path + ".other", Kind: KindFile, Entries: []string{"x"}},
	}
	stale := Input{Path: path, Kind: KindFile, Entries: []string{"old"}}
	require.NoError(t, RecordApproval("slug", Projection{Inputs: append(slices.Clone(kept), stale)}))

	require.NoError(t, ApproveWrittenFile("slug", path, []byte("FROM a\n")))

	approval, _, err := LoadApproval("slug")
	require.NoError(t, err)
	inputs := fromApproval(approval).Inputs
	require.Len(t, inputs, 3)
	require.Equal(t, []string{"FROM a"}, inputs[2].Entries)
	require.Equal(t, kept[0].key(), inputs[0].key())
	require.Equal(t, kept[1].key(), inputs[1].key())
}

func TestApproveWrittenFileLeavesARemovalToBeApproved(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := resolvedPath(t.TempDir())
	gone := filepath.Join(dir, "config.yaml")
	require.NoError(t, RecordApproval("slug", Projection{Inputs: []Input{
		{Path: gone, Kind: KindLauncherConfig, Entries: []string{"a: 1"}},
	}}))
	path := filepath.Join(dir, "Dockerfile")
	require.NoError(t, os.WriteFile(path, []byte("FROM x\n"), 0o600))

	require.NoError(t, ApproveWrittenFile("slug", path, []byte("FROM x\n")))

	current, err := Compute(Sources{ProjectConfigDir: dir, CheckoutRoot: "", AgentConfigDirNames: nil})
	require.NoError(t, err)
	approval, _, err := LoadApproval("slug")
	require.NoError(t, err)
	changes := Evaluate(current, approval).Changes
	require.Len(t, changes, 1)
	require.Equal(t, KindLauncherConfig, changes[0].Kind)
	require.Equal(t, StatusRemoved, changes[0].Status)
}

func TestApproveGroupRecordsTheProjectionOnApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var prompt string
	ui.SelectFn = func(message string, _ []termio.Choice, defaultKey string) (string, error) {
		prompt = message
		require.Equal(t, declineKey, defaultKey)
		return approveKey, nil
	}

	require.NoError(t, ApproveGroup(ui, groupDir, decision))
	require.Contains(t, prompt, "project group config")
	require.Contains(t, prompt, groupDir)
	require.Contains(t, prompt, "not approved yet")
	require.Contains(t, prompt, "GROUP=1")
	approval, found, err := LoadGroupApproval(groupDir)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, Evaluate(projection, approval).Approved)

	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=2\n")
	changedProjection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	changed := Evaluate(changedProjection, approval)
	require.False(t, changed.Approved)
	require.Contains(t, RenderGroupChanges(changed, groupDir), "changed since you last approved")
	require.Contains(t, IgnoredGroupWarning(changed, groupDir), "project group config changed and is not approved")
}

func TestApproveGroupIsNoOpWhenApprovedAndReportsPromptErrors(t *testing.T) {
	require.NoError(t, ApproveGroup(&termiotest.Mock{}, "/tmp/group", Decision{Approved: true}))

	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})
	ui := &termiotest.Mock{IsInteractiveResult: true}
	promptErr := os.ErrPermission
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", promptErr }
	err = ApproveGroup(ui, groupDir, decision)
	require.ErrorIs(t, err, promptErr)
}

func TestGroupApprovalSurfacesRootStateErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	testutil.WriteFile(t, configpaths.Get().UserStateDir(), "state.yaml", "schema: [not-valid")

	approvalBefore, foundBefore, err := LoadGroupApproval(groupDir)
	require.ErrorIs(t, err, state.ErrStateUnparsable)
	require.False(t, foundBefore)
	require.Empty(t, approvalBefore.Digest)
	require.ErrorIs(t, RecordGroupApproval(groupDir, projection), state.ErrStateUnparsable)
}

func TestApproveGroupRefusesWithoutTerminalOrOnDecline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})

	err = ApproveGroup(&termiotest.Mock{}, groupDir, decision)
	require.ErrorIs(t, err, ErrGroupApprovalRequired)
	_, found, loadErr := LoadGroupApproval(groupDir)
	require.NoError(t, loadErr)
	require.False(t, found)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return declineKey, nil }
	err = ApproveGroup(ui, groupDir, decision)
	require.ErrorIs(t, err, ErrGroupDeclined)
	require.ErrorIs(t, err, termio.ErrCancelled)
	_, found, loadErr = LoadGroupApproval(groupDir)
	require.NoError(t, loadErr)
	require.False(t, found)
}

func TestLoadGroupApprovalWithoutARecordedApprovalReportsNotFound(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")

	approval, found, err := LoadGroupApproval(groupDir)

	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, approval.Digest)
}

func TestGroupApprovalIsKeyedByCanonicalGroupDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(groupDir, link))

	require.NoError(t, RecordGroupApproval(link, projection))
	for _, dir := range []string{groupDir, link} {
		approval, found, err := LoadGroupApproval(dir)
		require.NoError(t, err)
		require.True(t, found)
		require.True(t, Evaluate(projection, approval).Approved)
	}
}

func TestGroupApprovalRemedyNamesAProjectInsideTheParent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), "group", configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})

	err = ApproveGroup(&termiotest.Mock{}, groupDir, decision)
	require.ErrorIs(t, err, ErrGroupApprovalRequired)
	require.Contains(t, err.Error(), "in a project inside "+filepath.Dir(groupDir))
	require.NotContains(t, err.Error(), "interactively under "+groupDir)
}

// TestLoadGroupApprovalsWithoutRecordedApprovalsReportsNotFound pins that a
// group with neither shared nor workspace-only approvals reports not found.
func TestLoadGroupApprovalsWithoutRecordedApprovalsReportsNotFound(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()

	approval, found, err := LoadGroupApprovals(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, approval.Digest)
}

// TestApproveGroupForWorkspaceSplitsApprovalByWorkspace pins that approving a
// group with a workspace-only home source records the shared part under the
// group dir and the workspace-only part under the group-dir/workspace-root
// key, that both load back combined to the approved projection, and that a
// later projection without workspace-only sources deletes the stale key.
func TestApproveGroupForWorkspaceSplitsApprovalByWorkspace(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	sharedFile := filepath.Join(groupDir, "shared.txt")
	workspaceFile := filepath.Join(workspaceRoot, "workspace.txt")
	configPath := filepath.Join(groupDir, "config.yaml")
	writeGroupFile(t, groupDir, "shared.txt", "shared\n")
	writeFile(t, workspaceFile, "workspace\n")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf(`home:
  .shared: {source: shared.txt}
  .workspace: {source: %q}
`, workspaceFile))

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	inputPaths := func(approval state.ApprovedProjectLayer) []string {
		paths := make([]string, 0, len(approval.Inputs))
		for _, input := range approval.Inputs {
			paths = append(paths, input.Path)
		}
		slices.Sort(paths)
		return slices.Compact(paths)
	}

	decision := Evaluate(projection, state.ApprovedProjectLayer{})
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return approveKey, nil }
	require.NoError(t, ApproveGroupForWorkspace(ui, groupDir, workspaceRoot, decision))

	sharedApproval, found, err := LoadGroupApproval(groupDir)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, []string{configPath, sharedFile}, inputPaths(sharedApproval))
	workspaceApproval, found, err := LoadGroupWorkspaceApproval(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, []string{workspaceFile}, inputPaths(workspaceApproval))
	combined, found, err := LoadGroupApprovals(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, Evaluate(projection, combined).Approved)

	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .shared: {source: shared.txt}\n")
	withoutWorkspace, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.NoError(t, RecordGroupApprovals(groupDir, workspaceRoot, withoutWorkspace))
	_, found, err = LoadGroupWorkspaceApproval(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.False(t, found)
	combined, found, err = LoadGroupApprovals(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, Evaluate(withoutWorkspace, combined).Approved)
}

// TestGroupWorkspaceApprovalIsKeyedByCanonicalDirs pins that recording and
// loading a workspace approval works through symlinked spellings of the group
// directory and workspace root.
func TestGroupWorkspaceApprovalIsKeyedByCanonicalDirs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	workspaceFile := filepath.Join(workspaceRoot, "workspace.txt")
	writeFile(t, workspaceFile, "workspace\n")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .workspace: {source: %q}\n", workspaceFile))
	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)

	require.NoError(t, RecordGroupWorkspaceApproval(groupDir, workspaceRoot, projection))
	groupLink := filepath.Join(t.TempDir(), "group-link")
	require.NoError(t, os.Symlink(groupDir, groupLink))
	workspaceLink := filepath.Join(t.TempDir(), "workspace-link")
	require.NoError(t, os.Symlink(workspaceRoot, workspaceLink))

	approval, found, err := LoadGroupWorkspaceApproval(groupLink, workspaceLink)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, Evaluate(projection, approval).Approved)
}

// TestGroupWorkspaceApprovalSurfacesStateErrors pins that an unreadable root
// state is reported by every workspace approval read and write.
func TestGroupWorkspaceApprovalSurfacesStateErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	workspaceFile := filepath.Join(workspaceRoot, "workspace.txt")
	writeFile(t, workspaceFile, "workspace\n")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .workspace: {source: %q}\n", workspaceFile))
	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	testutil.WriteFile(t, configpaths.Get().UserStateDir(), "state.yaml", "schema: [not-valid")

	_, found, err := LoadGroupWorkspaceApproval(groupDir, workspaceRoot)
	require.ErrorIs(t, err, state.ErrStateUnparsable)
	require.False(t, found)
	require.ErrorIs(t, RecordGroupWorkspaceApproval(groupDir, workspaceRoot, projection), state.ErrStateUnparsable)
	_, found, err = LoadGroupApprovals(groupDir, workspaceRoot)
	require.ErrorIs(t, err, state.ErrStateUnparsable)
	require.False(t, found)
	require.ErrorIs(t, RecordGroupApprovals(groupDir, workspaceRoot, projection), state.ErrStateUnparsable)
}

// TestGroupWorkspaceApprovalReportsWriteFailures pins that a failed state
// commit is reported by both workspace approval writers rather than treated as
// recorded.
func TestGroupWorkspaceApprovalReportsWriteFailures(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	workspaceFile := filepath.Join(workspaceRoot, "workspace.txt")
	writeFile(t, workspaceFile, "workspace\n")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .workspace: {source: %q}\n", workspaceFile))
	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return errors.New("boom") })
	t.Cleanup(restore)

	require.ErrorContains(
		t,
		RecordGroupWorkspaceApproval(groupDir, workspaceRoot, projection),
		"record project group config approval",
	)
	require.ErrorContains(
		t,
		RecordGroupApprovals(groupDir, workspaceRoot, projection),
		"record project group config approval",
	)
}
