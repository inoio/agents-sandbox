package volume

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestRemoveVolumesRefusesReferenced(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	name := "agents-sandbox-home-proj-aBc1234D-opencode-20260812T123456"
	if err := seedHomeState(
		state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
		state.HomeState{HomeVolume: name},
	); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	err := RemoveVolumes(context.Background(), []string{name}, false, &termiotest.Mock{})
	if err == nil {
		t.Fatal("RemoveVolumes() error = nil, want a refusal for a referenced volume")
	}
	if !strings.Contains(err.Error(), "proj-aBc1234D/opencode") {
		t.Errorf("error %q does not name the referencing project", err.Error())
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed", client.RemovedVolumes)
	}
}

func TestRemoveVolumesForceBypassesReference(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	name := "agents-sandbox-home-proj-aBc1234D-opencode-20260812T123456"
	if err := seedHomeState(
		state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
		state.HomeState{HomeVolume: name},
	); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	if err := RemoveVolumes(context.Background(), []string{name}, true, ui); err != nil {
		t.Fatalf("RemoveVolumes(force): %v", err)
	}
	if len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != name {
		t.Fatalf("RemovedVolumes = %v, want [%q]", client.RemovedVolumes, name)
	}
}

func TestRemoveVolumesRemovesSeveral(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	names := []string{"agents-sandbox-home-a-20260812T123456", "agents-sandbox-home-b-20260812T123457"}
	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	if err := RemoveVolumes(context.Background(), names, false, ui); err != nil {
		t.Fatalf("RemoveVolumes: %v", err)
	}
	if len(client.RemovedVolumes) != 2 {
		t.Fatalf("RemovedVolumes = %v, want both", client.RemovedVolumes)
	}
}

func TestRemoveVolumesPropagatesRemoveError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("remove boom")
	client := &msbtest.MockMsbClient{
		RemoveVolumeFn: func(_ context.Context, _ string) error { return wantErr },
	}
	msbtest.WithMsbMock(t, client)

	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	if err := RemoveVolumes(
		context.Background(),
		[]string{"agents-sandbox-home-a-20260812T123456"},
		false,
		ui,
	); !errors.Is(
		err, wantErr,
	) {
		t.Fatalf("RemoveVolumes() error = %v, want %v", err, wantErr)
	}
}

func TestRemoveVolumesFailsClosedOnReferenceScanError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := state.KeyDir(state.Key{Slug: "proj-aBc1234D", Agent: "opencode"})
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.yaml"), []byte("home_volume: ["), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	// The removal is confirmed, so only the failed scan can stop it.
	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	err := RemoveVolumes(context.Background(), []string{"agents-sandbox-home-a-20260812T123456"}, false, ui)
	if err == nil || !strings.Contains(err.Error(), "check volume ownership") || errors.Unwrap(err) == nil {
		t.Fatalf("RemoveVolumes() error = %v, want the fail-closed ownership scan error", err)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed", client.RemovedVolumes)
	}
}

func TestRemoveVolumesConfirmsEachRemovedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	names := []string{"agents-sandbox-home-a-20260812T123456", "agents-sandbox-home-b-20260812T123457"}
	want := []string{
		fmt.Sprintf("removed home volume %q", names[0]),
		fmt.Sprintf("removed home volume %q", names[1]),
	}

	for _, tt := range []struct {
		name  string
		force bool
	}{
		{name: "plain", force: false},
		{name: "force", force: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &msbtest.MockMsbClient{}
			msbtest.WithMsbMock(t, client)
			ui := &termiotest.Mock{}
			ui.SetAssumeYes(true)
			if err := RemoveVolumes(context.Background(), names, tt.force, ui); err != nil {
				t.Fatalf("RemoveVolumes: %v", err)
			}
			if diff := cmp.Diff(want, ui.InfoCalls); diff != "" {
				t.Errorf("confirmation output = %v, want %v (-want +got):\n%s", ui.InfoCalls, want, diff)
			}
		})
	}
}

func TestRemoveVolumesNonInteractiveRequiresConfirmation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	err := RemoveVolumes(
		context.Background(),
		[]string{"agents-sandbox-home-a-20260812T123456"},
		false,
		&termiotest.Mock{},
	)
	if !errors.Is(err, termio.ErrConfirmationRequired) {
		t.Fatalf("RemoveVolumes(non-interactive) = %v, want ErrConfirmationRequired", err)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed", client.RemovedVolumes)
	}
}

// minimalRemovalUI implements only confirmation and logging, proving
// RemoveVolumes no longer depends on the full Prompter or UI.
type minimalRemovalUI struct{}

func (minimalRemovalUI) Confirm(string, bool) (bool, error) { return true, nil }
func (minimalRemovalUI) Info(string)                        {}
func (minimalRemovalUI) Infof(string, ...any)               {}
func (minimalRemovalUI) Warn(string)                        {}
func (minimalRemovalUI) Warnf(string, ...any)               {}
func (minimalRemovalUI) Error(string, error)                {}
func (minimalRemovalUI) Errorf(string, ...any)              {}
func (minimalRemovalUI) Verbose(string)                     {}
func (minimalRemovalUI) Verbosef(string, ...any)            {}

func TestRemoveVolumesSignatureStaysNarrow(t *testing.T) {
	assertAssignable[confirmLoggerUI](minimalRemovalUI{})
	assertAssignable[func(context.Context, []string, bool, confirmLoggerUI) error](RemoveVolumes)
}

func seedRootAdoptionClaim(t *testing.T, key string, claim state.AdoptedHomeVolume) {
	t.Helper()
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		if txn.State().AdoptedHomeVolumes == nil {
			txn.State().AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{}
		}
		txn.State().AdoptedHomeVolumes[key] = claim
		return txn.Commit()
	}); err != nil {
		t.Fatalf("seed adoption claim: %v", err)
	}
}

func TestRefuseOwnedVolumesContinuesAndFormatsLabels(t *testing.T) {
	key := state.Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	ownership := NewVolumeOwnership(map[string][]state.Key{
		"vol-owned": {key},
	}, nil, nil)

	err := refuseOwnedVolumes([]string{"vol-free", "vol-owned"}, ownership)
	if err == nil {
		t.Fatal("refuseOwnedVolumes() = nil, want a refusal for the owned volume after a free one")
	}
	if want := "vol-owned (owned by proj-aBc1234D/opencode)"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain exact owner label %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "vol-free") {
		t.Errorf("error %q names a volume that has no owner", err.Error())
	}
}

func TestRefuseOwnedVolumesContinuesPastRetainedOnlyVolume(t *testing.T) {
	key := state.Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	ownership := NewVolumeOwnership(
		map[string][]state.Key{"vol-owned": {key}},
		map[string][]state.Key{"vol-retained": {key}},
		nil,
	)

	err := refuseOwnedVolumes([]string{"vol-retained", "vol-owned"}, ownership)
	if err == nil {
		t.Fatal("refuseOwnedVolumes() = nil, want a refusal for the owned volume after the retained one")
	}
	if want := "vol-owned (owned by proj-aBc1234D/opencode)"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "vol-retained") {
		t.Errorf("error %q must not refuse the retained-replacement-only volume", err.Error())
	}
}

func TestAllRetainedReplacementRequiresEveryOwnerAndAtLeastOne(t *testing.T) {
	retained := Owner{Kind: OwnerRetainedReplacement, Key: state.Key{Slug: "proj", Agent: "opencode"}}
	stateOwner := Owner{Kind: OwnerState, Key: state.Key{Slug: "proj", Agent: "opencode"}}
	cases := []struct {
		name   string
		owners []Owner
		want   bool
	}{
		{name: "nil owners", owners: nil, want: false},
		{name: "empty owners", owners: []Owner{}, want: false},
		{name: "all retained", owners: []Owner{retained, retained}, want: true},
		{name: "mixed owners", owners: []Owner{retained, stateOwner}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allRetainedReplacement(tc.owners); got != tc.want {
				t.Errorf("allRetainedReplacement() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRemoveVolumesRefusesAdoptionClaim(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		name         = "agents-sandbox-home-legacy-20260812T123456"
		checkoutSlug = "checkout-1mjusbm3wikhb0"
	)
	seedRootAdoptionClaim(t, "legacy/opencode", state.AdoptedHomeVolume{
		CheckoutSlug: checkoutSlug,
		Volume:       name,
	})
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	err := RemoveVolumes(context.Background(), []string{name}, false, ui)
	if err == nil {
		t.Fatal("RemoveVolumes() error = nil, want a refusal for an adoption-claimed volume")
	}
	if !strings.Contains(err.Error(), checkoutSlug+"/opencode") {
		t.Errorf("error %q does not name the claim owner", err.Error())
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed", client.RemovedVolumes)
	}
}

func TestRemoveVolumesForceBypassesAdoptionClaim(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		name         = "agents-sandbox-home-legacy-20260812T123456"
		checkoutSlug = "checkout-1mjusbm3wikhb0"
	)
	seedRootAdoptionClaim(t, "legacy/opencode", state.AdoptedHomeVolume{
		CheckoutSlug: checkoutSlug,
		Volume:       name,
	})
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	if err := RemoveVolumes(context.Background(), []string{name}, true, ui); err != nil {
		t.Fatalf("RemoveVolumes(force): %v", err)
	}
	if len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != name {
		t.Fatalf("RemovedVolumes = %v, want [%q]", client.RemovedVolumes, name)
	}
}

func TestRemoveVolumesRefusesMalformedClaim(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const name = "agents-sandbox-home-malformed-20260812T123456"
	seedRootAdoptionClaim(t, "no-separator", state.AdoptedHomeVolume{
		CheckoutSlug: "checkout-1mjusbm3wikhb0",
		Volume:       name,
	})
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	err := RemoveVolumes(context.Background(), []string{name}, false, ui)
	if err == nil {
		t.Fatal("RemoveVolumes() error = nil, want a refusal for a malformed-claim volume")
	}
	if !strings.Contains(err.Error(), "malformed adoption claim") {
		t.Errorf("error %q does not mark the malformed claim", err.Error())
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed", client.RemovedVolumes)
	}
}

// TestRemoveVolumesReleasesRetainedReplacement pins the retained-replacement
// release contract (#1043): a volume a state retained as a failed edit's
// replacement is removable without --force (that record is the launcher's own
// pending keep, not a dependency), the removal clears the record, and the
// project's recorded home stays untouched.
func TestRemoveVolumesReleasesRetainedReplacement(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	retained := "agents-sandbox-home-proj-aBc1234D-opencode-20260812T123456"
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "recorded-vol",
		RetainedHomeVolumes: []string{retained},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)

	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	if err := RemoveVolumes(context.Background(), []string{retained}, false, ui); err != nil {
		t.Fatalf("RemoveVolumes(retained replacement): %v", err)
	}
	if len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != retained {
		t.Fatalf("RemovedVolumes = %v, want [%q]", client.RemovedVolumes, retained)
	}
	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.HomeVolume != "recorded-vol" || len(st.RetainedHomeVolumes) != 0 {
		t.Errorf(
			"state = (home %q, retained %v), want (\"recorded-vol\", [])",
			st.HomeVolume, st.RetainedHomeVolumes,
		)
	}
}
