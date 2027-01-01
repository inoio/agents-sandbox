package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// editUI returns a mock UI with the operator capabilities a volume edit needs
// (a terminal and one confirmation after a clean session exit).
func editUI() *termiotest.Mock {
	return &termiotest.Mock{
		HasTerminalResult:   true,
		IsInteractiveResult: true,
		ConfirmResult:       true,
	}
}

// editSandboxMock builds the msb sandbox double a volume edit drives:
// prefills and the mount-free login-shell check succeed; the two-mount edit
// session sandbox can carry its own Attach behaviour.
func editSandboxMock(session *msbtest.MockSandbox) func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
	return func(_ context.Context, _ string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		if len(spec.Mounts) == 2 {
			return session, nil
		}
		return &msbtest.MockSandbox{}, nil
	}
}

// TestVolumeEditRecordsRetainedReplacementOnDroppedSession pins the ownership
// contract of a kept edit replacement: after a dropped attach the replacement
// is reported, recorded as this project's retained volume (never as its home
// volume), never removed, and its error names how to release the record.
func TestVolumeEditRecordsRetainedReplacementOnDroppedSession(t *testing.T) {
	initTestProjectDir(t)
	ui := editUI()
	cmd := setupCommandFixturesWithUI(t, ui, "volume", cmdEdit, "--"+flagRemove)
	dropped := &msbtest.MockSandbox{AttachErr: errors.New("attach connection lost")}
	mock := &msbtest.MockMsbClient{}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.CreateSandboxFn = editSandboxMock(dropped)
	msbtest.WithMsbMock(t, mock)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:  "recorded-vol",
		ImageDigest: "sha256:abc",
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	err := cmd.Execute()
	if err == nil {
		t.Fatal("volume edit error = nil, want the preserved-session error")
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	if !strings.Contains(err.Error(), "was kept") || !strings.Contains(err.Error(), replacement) {
		t.Errorf("volume edit error = %v, want it to name the kept replacement %q", err, replacement)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("agents-sandbox volume remove %s", replacement)) {
		t.Errorf("volume edit error = %v, want it to name how to release the record", err)
	}

	after, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("read state after the dropped session: %v", err)
	}
	if after.HomeVolume != "recorded-vol" {
		t.Errorf("HomeVolume = %q, want the previously recorded volume unchanged", after.HomeVolume)
	}
	if diff := cmp.Diff([]string{replacement}, after.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if len(mock.RemovedVolumes) != 0 {
		t.Errorf("removed volumes = %v, want the kept replacement preserved (--rm must not run)", mock.RemovedVolumes)
	}
	if warns := parseEditRetentionWarns(ui); len(warns) != 0 {
		t.Errorf("warnings = %v, want none (the retained record was written)", warns)
	}
}

// parseEditRetentionWarns returns the warnings that report a failed or skipped
// retained-replacement record.
func parseEditRetentionWarns(ui *termiotest.Mock) []string {
	var warns []string
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "retained") {
			warns = append(warns, w)
		}
	}
	return warns
}

// TestVolumeEditReusesRetainedReplacement pins that a retried edit does not
// mint another replacement: the recorded retained replacement is reused as the
// session's target, its successful commit records it as the project's home (the
// "recovering" outcome), and the retention is cleared with the record spent.
func TestVolumeEditReusesRetainedReplacement(t *testing.T) {
	initTestProjectDir(t)
	ui := editUI()
	cmd := setupCommandFixturesWithUI(t, ui, "volume", cmdEdit)
	retained := "agents-sandbox-home-reuse-aBc1234D-opencode-20260814T132349"
	mock := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}},
	}
	createVolumeCalls := 0
	mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
		createVolumeCalls++
		return nil, errors.New("CreateVolume must not run when the retained replacement is reused")
	}
	mock.CreateSandboxFn = editSandboxMock(&msbtest.MockSandbox{})
	msbtest.WithMsbMock(t, mock)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("volume edit reusing the retained replacement: %v", err)
	}
	if createVolumeCalls != 0 {
		t.Errorf("CreateVolume called %d times, want 0 (the retained replacement is reused)", createVolumeCalls)
	}
	if !confirmNamedVolume(ui, retained) {
		t.Errorf("confirm calls = %v, want a prompt naming the reused replacement %q", ui.ConfirmCalls, retained)
	}

	after, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("read state after the reuse: %v", err)
	}
	if after.HomeVolume != retained {
		t.Errorf("HomeVolume = %q, want the reused replacement %q recorded", after.HomeVolume, retained)
	}
	if len(after.RetainedHomeVolumes) != 0 {
		t.Errorf(
			"RetainedHomeVolumes = %v, want the retention cleared once the volume is the recorded home",
			after.RetainedHomeVolumes,
		)
	}
}

// TestVolumeEditDiscardsAStaleRetainedRecord pins the self-heal: a retention
// whose volume no longer resolves is discarded with a warning and the retried
// edit creates a fresh replacement instead of failing.
func TestVolumeEditDiscardsAStaleRetainedRecord(t *testing.T) {
	initTestProjectDir(t)
	ui := editUI()
	cmd := setupCommandFixturesWithUI(t, ui, "volume", cmdEdit)
	stale := "agents-sandbox-home-stale-aBc1234D-opencode-20260814T132349"
	mock := &msbtest.MockMsbClient{}
	var created []string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = append(created, name)
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.CreateSandboxFn = editSandboxMock(&msbtest.MockSandbox{})
	msbtest.WithMsbMock(t, mock)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{stale},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	if err := cmd.Execute(); err != nil {
		t.Fatalf("volume edit over a stale retained record: %v", err)
	}
	if !warnContainsPrefix(ui.WarnCalls, "retained replacement volume "+fmt.Sprintf("%q", stale)) {
		t.Errorf("warnings = %v, want one naming the gone retained volume", ui.WarnCalls)
	}
	if len(created) != 1 {
		t.Errorf("created volumes = %v, want one fresh replacement", created)
	}

	after, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("read state after the fresh replacement: %v", err)
	}
	if len(after.RetainedHomeVolumes) != 0 {
		t.Errorf("RetainedHomeVolumes = %v, want the stale record cleared", after.RetainedHomeVolumes)
	}
	if after.HomeVolume != created[0] {
		t.Errorf("HomeVolume = %q, want the new replacement %q committed", after.HomeVolume, created[0])
	}
}

// TestVolumeEditNamesDiscardWhenReplacementExists pins the deterministic-name
// guard: a replacement name that is already taken fails the edit and the error
// says exactly how to discard the existing volume.
func TestVolumeEditNamesDiscardWhenReplacementExists(t *testing.T) {
	initTestProjectDir(t)
	cmd := setupCommandFixturesWithUI(t, editUI(), "volume", cmdEdit)
	var attempted string
	mock := &msbtest.MockMsbClient{
		CreateVolumeFn: func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			attempted = name
			return nil, &msbSdk.Error{Kind: msbSdk.ErrVolumeAlreadyExists, Message: name}
		},
	}
	msbtest.WithMsbMock(t, mock)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:  "recorded-vol",
		ImageDigest: "sha256:abc",
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	err := cmd.Execute()
	if err == nil {
		t.Fatal("volume edit error = nil, want the already-exists error")
	}
	if attempted == "" {
		t.Fatal("no replacement name was attempted")
	}
	if !strings.Contains(err.Error(), attempted) {
		t.Errorf("volume edit error = %v, want it to name the taken replacement %q", err, attempted)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("agents-sandbox volume remove %s", attempted)) {
		t.Errorf("volume edit error = %v, want it to name how to discard the volume", err)
	}
}

// confirmNamedVolume reports whether the confirmation list includes a prompt
// naming volume.
func confirmNamedVolume(ui *termiotest.Mock, volume string) bool {
	for _, prompt := range ui.ConfirmCalls {
		if strings.Contains(prompt, volume) {
			return true
		}
	}
	return false
}

// warnContainsPrefix reports whether any warning starts with prefix.
func warnContainsPrefix(warns []string, prefix string) bool {
	for _, w := range warns {
		if strings.Contains(w, prefix) {
			return true
		}
	}
	return false
}
