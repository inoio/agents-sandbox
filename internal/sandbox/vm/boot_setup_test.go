package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// TestMarkBootSetupOwedWritesOnceAndPreservesLiveModify pins the pre-transition
// marker: the first mark writes a fresh token without touching a pending live
// modify record, a second mark leaves the existing token in place so a
// concurrent boot cannot clear another run's obligation, and missing state is a
// no-op.
func TestMarkBootSetupOwedWritesOnceAndPreservesLiveModify(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "live-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	if err := MarkBootSetupOwed(k); err != nil {
		t.Fatalf("MarkBootSetupOwed: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken == "" {
		t.Fatalf("state after mark = %+v, want a fresh boot token", got.PendingLiveModify)
	}
	token := got.PendingLiveModify.BootSetupToken
	want := state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "live-token", BootSetupToken: token,
		},
	}
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state after mark = %+v, want %+v (-want +got):\n%s", *got, want, diff)
	}

	if err := MarkBootSetupOwed(k); err != nil {
		t.Fatalf("second MarkBootSetupOwed: %v", err)
	}
	after, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if after.PendingLiveModify == nil || after.PendingLiveModify.BootSetupToken != token {
		t.Errorf("state after second mark = %+v, want boot token %q preserved", after.PendingLiveModify, token)
	}
}

func TestMarkBootSetupOwedSkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := MarkBootSetupOwed(k); err != nil {
		t.Fatalf("MarkBootSetupOwed: %v", err)
	}
	if _, readErr := state.ReadState(k); !errors.Is(readErr, state.ErrStateNotFound) {
		t.Errorf("ReadState error = %v, want ErrStateNotFound (no document created)", readErr)
	}
}

func TestBeginBootSetupOwedMintsFreshTokenAndCompletesOnlyOwned(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "live-token", BootSetupToken: "old-boot-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	token, err := beginBootSetupOwed(k)
	if err != nil {
		t.Fatalf("beginBootSetupOwed: %v", err)
	}
	if token == "" || token == "old-boot-token" {
		t.Fatalf("beginBootSetupOwed token = %q, want a fresh token", token)
	}
	owed, err := bootSetupOwed(k)
	if err != nil || !owed {
		t.Errorf("bootSetupOwed = (%v, %v), want true/nil", owed, err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := state.PendingLiveModifyState{
		Kind: state.PendingLiveModifyEnv, Token: "live-token", BootSetupToken: token,
	}
	if diff := cmp.Diff(&want, got.PendingLiveModify); diff != "" {
		t.Errorf("pending record after claim = %+v, want %+v (-want +got):\n%s", got.PendingLiveModify, want, diff)
	}

	if err := completeBootSetupOwed(k, "stale-token"); err != nil {
		t.Fatalf("completeBootSetupOwed stale token: %v", err)
	}
	afterStale, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if afterStale.PendingLiveModify == nil || afterStale.PendingLiveModify.BootSetupToken != token {
		t.Errorf("stale completion changed the record: %+v, want boot token %q", afterStale.PendingLiveModify, token)
	}

	if err := completeBootSetupOwed(k, token); err != nil {
		t.Fatalf("completeBootSetupOwed: %v", err)
	}
	after, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	wantLiveOnly := &state.PendingLiveModifyState{Kind: state.PendingLiveModifyEnv, Token: "live-token"}
	if diff := cmp.Diff(wantLiveOnly, after.PendingLiveModify); diff != "" {
		t.Errorf("pending record after completion = %+v, want live record %+v (-want +got):\n%s",
			after.PendingLiveModify, wantLiveOnly, diff)
	}
}

func TestCompleteBootSetupOwedClearsLastRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			BootSetupToken: "boot-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	if err := completeBootSetupOwed(k, "boot-token"); err != nil {
		t.Fatalf("completeBootSetupOwed: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify != nil {
		t.Errorf("PendingLiveModify = %+v, want nil after the last obligation cleared", got.PendingLiveModify)
	}
}

func TestBootSetupOwedFailsClosedOnUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	path := filepath.Join(state.KeyDir(k), "state.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("schema: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	owed, err := bootSetupOwed(k)
	if err == nil || owed {
		t.Errorf("bootSetupOwed on corrupt state = (%v, %v), want false and a read error", owed, err)
	}
	if !strings.Contains(err.Error(), "state") {
		t.Errorf("bootSetupOwed error = %v, want the state read context", err)
	}
}

func TestMarkBootSetupOwedReturnsWriteError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	failStateWritesAfter(t, 0)
	if err := MarkBootSetupOwed(k); !errors.Is(err, errInjectedStateWrite) {
		t.Fatalf("MarkBootSetupOwed error = %v, want %v", err, errInjectedStateWrite)
	}
}

func TestBeginBootSetupOwedCreatesMissingRecordAndReturnsWriteError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	token, err := beginBootSetupOwed(k)
	if err != nil {
		t.Fatalf("beginBootSetupOwed: %v", err)
	}
	if token == "" {
		t.Fatal("beginBootSetupOwed token = empty, want a fresh token")
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken != token {
		t.Fatalf("pending record = %+v, want boot token %q", got.PendingLiveModify, token)
	}
	failStateWritesAfter(t, 0)
	token, err = beginBootSetupOwed(k)
	if !errors.Is(err, errInjectedStateWrite) {
		t.Fatalf("beginBootSetupOwed write error = %v, want %v", err, errInjectedStateWrite)
	}
	if token != "" {
		t.Errorf("beginBootSetupOwed token = %q, want empty on a write failure", token)
	}
}
