package pruning

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// breakStateRoot turns the mock state root into a regular file, so reads of it
// fail with ENOTDIR rather than being mistaken for a missing root.
func breakStateRoot(t *testing.T) {
	t.Helper()
	root := configpaths.Get().UserStateDir()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestPlanRemovalPropagatesErrors drives each planning failure through PlanRemoval
// so the top-level error returns are exercised, not only the helpers.
func TestPlanRemovalPropagatesErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("state keys", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		const slug = "purge-plan-keys-1mjusbm3wikhb0"
		dir := state.SlugDir(slug)
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WritePath(t, dir, "")
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

		if _, err := PlanRemoval(ctx, []string{slug}, "", &ui); err == nil {
			t.Fatal("expected the state-key planning error")
		}
	})

	t.Run("root state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		root := configpaths.Get().UserStateDir()
		if err := os.WriteFile(filepath.Join(root, "state.yaml"), []byte("schema: [not-valid"), 0o600); err != nil {
			t.Fatal(err)
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

		if _, err := PlanRemoval(ctx, nil, "", &ui); err == nil {
			t.Fatal("expected the root-state read error")
		}
	})

	t.Run("volumes", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{ListVolumesErr: errBoom})

		if _, err := PlanRemoval(ctx, nil, "", &ui); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
	})

	t.Run("images", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{ListImagesErr: errBoom})

		if _, err := PlanRemoval(ctx, nil, "", &ui); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
	})

	t.Run("sandboxes", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{ListSandboxesErr: errBoom})

		if _, err := PlanRemoval(ctx, nil, "", &ui); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
	})

	t.Run("state files", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		const slug = "purge-plan-files-1mjusbm3wikhb0"
		volumeName := naming.HomeVolumeName(slug, "opencode", "20260101T000000")
		dir := state.SlugDir(slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		// The agent path is a regular file, so the key (added from the volume
		// name) has no statable state file.
		testutil.WritePath(t, filepath.Join(dir, "opencode"), "")
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: volumeName}},
		})

		if _, err := PlanRemoval(ctx, []string{slug}, "", &ui); err == nil {
			t.Fatal("expected the state-file planning error")
		}
	})

	t.Run("claims", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		const slug = "purge-plan-claims-1mjusbm3wikhb0"
		dir := state.SlugDir(slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WritePath(t, filepath.Join(dir, "claims"), "")
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

		if _, err := PlanRemoval(ctx, []string{slug}, "", &ui); err == nil {
			t.Fatal("expected the claim planning error")
		}
	})
}

// TestPlanStateKeysPropagatesErrors pins the agent-list failure and the legacy
// state-file stat failure.
func TestPlanStateKeysPropagatesErrors(t *testing.T) {
	t.Run("agent list error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const slug = "plan-keys-agent-err"
		dir := state.SlugDir(slug)
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WritePath(t, dir, "")
		err := planStateKeys(map[string]struct{}{slug: {}}, func(state.Key) {})
		if err == nil {
			t.Fatal("expected the agent list error")
		}
	})

	t.Run("legacy state stat error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const slug = "plan-keys-legacy-err"
		dir := state.SlugDir(slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("state.yaml", filepath.Join(dir, "state.yaml")); err != nil {
			t.Fatal(err)
		}
		err := planStateKeys(map[string]struct{}{slug: {}}, func(state.Key) {})
		if err == nil {
			t.Fatal("expected the legacy state stat error")
		}
	})
}

// TestPlanVolumesPropagatesErrors pins the volume-list failure and the
// state-reference scan failure.
func TestPlanVolumesPropagatesErrors(t *testing.T) {
	ctx := context.Background()
	scope := purgeScope{slugs: map[string]struct{}{}}

	t.Run("list error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		client := &msbtest.MockMsbClient{ListVolumesErr: errBoom}
		if _, err := planVolumes(
			ctx,
			client,
			scope,
			&state.RootState{},
			func(state.Key) {},
			&ui,
		); !errors.Is(
			err,
			errBoom,
		) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
	})

	t.Run("reference scan error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		key := state.Key{Slug: "plan-vols-corrupt", Agent: "opencode"}
		if err := os.MkdirAll(state.KeyDir(key), 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WritePath(t, filepath.Join(state.KeyDir(key), "state.yaml"), "schema: [not-valid")
		client := &msbtest.MockMsbClient{}
		if _, err := planVolumes(ctx, client, scope, &state.RootState{}, func(state.Key) {}, &ui); err == nil {
			t.Fatal("expected the state-reference scan error")
		}
	})
}

// TestClassifyVolumeOwnersSkipsEmptyClaimVolume pins that a claim recording no
// volume owns nothing.
func TestClassifyVolumeOwnersSkipsEmptyClaimVolume(t *testing.T) {
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"legacy/opencode": {CheckoutSlug: "checkout", Volume: ""},
		},
	}
	scope := purgeScope{slugs: map[string]struct{}{"checkout": {}}}
	ownership := volume.NewVolumeOwnership(map[string][]state.Key{}, nil, root)
	owned, elsewhere := ownership.SplitByScope("", scope.volumeScope())
	if len(owned) != 0 || len(elsewhere) != 0 {
		t.Fatalf("owned = %v, elsewhere = %v, want both empty", owned, elsewhere)
	}
}

// TestPlanImagesPropagatesErrors pins the image-list failure and that a runner
// image of an unplanned slug is skipped.
func TestPlanImagesPropagatesErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("list error", func(t *testing.T) {
		client := &msbtest.MockMsbClient{ListImagesErr: errBoom}
		if _, err := planImages(ctx, client, nil, "", func(state.Key) {}); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
	})

	t.Run("foreign slug skipped", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				&msbtest.MockImageHandle{Reference_: naming.RunnerImageRef("other-1mjusbm3wikhb0", "opencode")},
			},
		}
		var keys []state.Key
		images, err := planImages(
			ctx,
			client,
			map[string]struct{}{"wanted-1mjusbm3wikhb0": {}},
			"",
			func(k state.Key) { keys = append(keys, k) },
		)
		if err != nil {
			t.Fatalf("planImages: %v", err)
		}
		if len(images) != 0 || len(keys) != 0 {
			t.Errorf("images = %v, keys = %v, want none for an unplanned slug", images, keys)
		}
	})
}

// TestPlanSandboxesPropagatesErrors pins the sandbox-list failure and that a
// launcher sandbox of an unplanned slug is skipped.
func TestPlanSandboxesPropagatesErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("list error", func(t *testing.T) {
		client := &msbtest.MockMsbClient{ListSandboxesErr: errBoom}
		sandboxes, running, ids, _, err := planSandboxes(ctx, client, nil, "", func(state.Key) {})
		if !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
		if len(sandboxes) != 0 || running || len(ids) != 0 {
			t.Errorf("sandboxes = %v, running = %v, ids = %v, want the zero results on the error",
				sandboxes, running, ids)
		}
	})

	t.Run("foreign slug skipped", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{
					Name_:   naming.LegacyVMPrefix + "otherproject",
					Status_: msb.SandboxStatusStopped,
				},
			},
		}
		var keys []state.Key
		sandboxes, running, _, _, err := planSandboxes(
			ctx,
			client,
			map[string]struct{}{"wanted-1mjusbm3wikhb0": {}},
			"",
			func(k state.Key) { keys = append(keys, k) },
		)
		if err != nil {
			t.Fatalf("planSandboxes: %v", err)
		}
		if len(sandboxes) != 0 || running || len(keys) != 0 {
			t.Errorf("sandboxes = %v, running = %v, keys = %v, want none", sandboxes, running, keys)
		}
	})

	t.Run("records the plan-time identity", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{
					Name_:   purgeVMName,
					ID_:     "plan-id",
					Status_: msb.SandboxStatusStopped,
					Cfg: &msb.SandboxConfig{Labels: map[string]string{
						naming.LabelSlug:  purgeVMKey.Slug,
						naming.LabelAgent: purgeVMKey.Agent,
					}},
				},
			},
		}
		sandboxes, _, ids, identities, err := planSandboxes(
			ctx,
			client,
			map[string]struct{}{purgeVMKey.Slug: {}},
			"",
			func(state.Key) {},
		)
		if err != nil {
			t.Fatalf("planSandboxes: %v", err)
		}
		if len(sandboxes) != 1 || ids[purgeVMName] != "plan-id" {
			t.Fatalf("sandboxes = %v, ids = %v, want the planned VM recorded", sandboxes, ids)
		}
		want := naming.ArtifactInfo{Slug: purgeVMKey.Slug, Agent: purgeVMKey.Agent}
		if got := identities[purgeVMName]; got != want {
			t.Errorf("identity = %+v, want %+v: the plan must record the classification Execute destroys by", got, want)
		}
	})

	t.Run("ambiguous name with an unreadable config refuses the plan", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{
					Name_:     naming.LegacyTaskPrefix + "x-1mjusbm3wikhb0-opencode",
					ID_:       "plan-id",
					Status_:   msb.SandboxStatusStopped,
					ConfigErr: errBoom,
					Cfg: &msb.SandboxConfig{Labels: map[string]string{
						naming.LabelSlug: purgeVMKey.Slug,
					}},
				},
			},
		}
		var keys []state.Key
		sandboxes, running, _, identities, err := planSandboxes(
			ctx,
			client,
			map[string]struct{}{purgeVMKey.Slug: {}},
			"",
			func(k state.Key) { keys = append(keys, k) },
		)
		if err == nil || !strings.Contains(err.Error(), "does not pin down its project key") {
			t.Fatalf("planSandboxes = %v, want the ambiguous-config refusal", err)
		}
		if len(sandboxes) != 0 || running || len(keys) != 0 || len(identities) != 0 {
			t.Errorf("sandboxes = %v, running = %v, keys = %v, identities = %v, want nothing cached on the refusal",
				sandboxes, running, keys, identities)
		}
	})

	t.Run("ambiguous name with readable labels plans from the labels", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{
					Name_:   naming.LegacyTaskPrefix + "x-1mjusbm3wikhb0-opencode",
					ID_:     "plan-id",
					Status_: msb.SandboxStatusStopped,
					Cfg: &msb.SandboxConfig{Labels: map[string]string{
						naming.LabelSlug:  purgeVMKey.Slug,
						naming.LabelAgent: purgeVMKey.Agent,
					}},
				},
			},
		}
		sandboxes, _, _, identities, err := planSandboxes(
			ctx,
			client,
			map[string]struct{}{purgeVMKey.Slug: {}},
			"",
			func(state.Key) {},
		)
		if err != nil {
			t.Fatalf("planSandboxes: %v", err)
		}
		if len(sandboxes) != 1 {
			t.Fatalf("sandboxes = %v, want the labeled VM planned", sandboxes)
		}
		want := naming.ArtifactInfo{Slug: purgeVMKey.Slug, Agent: purgeVMKey.Agent}
		if got := identities[naming.LegacyTaskPrefix+"x-1mjusbm3wikhb0-opencode"]; got != want {
			t.Errorf("identity = %+v, want the labels' identity %+v", got, want)
		}
	})

	t.Run("unambiguous name with an unreadable config degrades to the name parse", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{
					Name_:     purgeVMName,
					ID_:       "plan-id",
					Status_:   msb.SandboxStatusStopped,
					ConfigErr: errBoom,
					Cfg: &msb.SandboxConfig{Labels: map[string]string{
						naming.LabelSlug: purgeVMKey.Slug,
					}},
				},
			},
		}
		sandboxes, _, _, identities, err := planSandboxes(
			ctx,
			client,
			map[string]struct{}{purgeVMKey.Slug: {}},
			"",
			func(state.Key) {},
		)
		if err != nil {
			t.Fatalf("planSandboxes: %v", err)
		}
		if len(sandboxes) != 1 {
			t.Fatalf("sandboxes = %v, want the planned VM", sandboxes)
		}
		want := naming.ArtifactInfo{Slug: purgeVMKey.Slug, Agent: purgeVMKey.Agent}
		if got := identities[purgeVMName]; got != want {
			t.Errorf("identity = %+v, want the name-parse identity %+v", got, want)
		}
	})
}

// seedMalformedAdoptionClaim writes an adoption claim under a key without the
// "<slug>/<agent>" separator. The volume API cannot produce one; only a corrupt
// or hand-edited root document can.
func seedMalformedAdoptionClaim(t *testing.T, checkoutSlug, volumeName string) {
	t.Helper()
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		txn.State().AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{
			"no-separator": {CheckoutSlug: checkoutSlug, Volume: volumeName},
		}
		return txn.Commit()
	})
	if err != nil {
		t.Fatalf("seed malformed adoption claim: %v", err)
	}
}

// TestClassifyVolumeOwnersFailsClosedOnAMalformedClaim pins that a claim key
// without the "<slug>/<agent>" separator owns nothing: its volume is classified
// as elsewhere for both a checkout-scoped and an agent-scoped purge, so a purge
// can never delete a home behind a corrupt claim.
func TestClassifyVolumeOwnersFailsClosedOnAMalformedClaim(t *testing.T) {
	const volumeName = "malformed-claim-volume"
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"no-separator": {CheckoutSlug: "checkout", Volume: volumeName},
		},
	}
	cases := []struct {
		name  string
		scope purgeScope
	}{
		{
			name:  "checkout scope",
			scope: purgeScope{slugs: map[string]struct{}{"checkout": {}}},
		},
		{
			name:  "agent scope",
			scope: purgeScope{slugs: map[string]struct{}{"checkout": {}}, agent: "opencode"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ownership := volume.NewVolumeOwnership(map[string][]state.Key{}, nil, root)
			owned, elsewhere := ownership.SplitByScope(volumeName, tc.scope.volumeScope())
			if len(owned) != 0 {
				t.Errorf("owned = %v, want none for a malformed claim", owned)
			}
			if len(elsewhere) == 0 {
				t.Errorf("elsewhere = %v, want the malformed claim's volume %q", elsewhere, volumeName)
			}
		})
	}
}

// TestPlanRemovalFailsClosedOnAMalformedAdoptionClaim pins that a malformed claim
// keeps its volume out of a removal plan even when the volume's name parses into
// the scope: both a checkout-scoped and an agent-scoped purge treat it as owned
// elsewhere.
func TestPlanRemovalFailsClosedOnAMalformedAdoptionClaim(t *testing.T) {
	const checkout = "malformed-claim-checkout-2nkvtdn4xjlic1"
	volumeName := naming.HomeVolumeName(checkout, "opencode", "20260101T000000")
	cases := []struct {
		name  string
		agent string
	}{
		{name: "checkout scope"},
		{name: "agent scope", agent: "opencode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			seedMalformedAdoptionClaim(t, checkout, volumeName)
			msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
				Volumes: []msb.VolumeHandle{
					&msbtest.MockVolumeHandle{Name_: volumeName},
				},
			})

			ui := termiotest.NewTestMock(t)
			plan, err := PlanRemoval(context.Background(), []string{checkout}, tc.agent, &ui)
			if err != nil {
				t.Fatalf("PlanRemoval: %v", err)
			}
			if len(plan.Volumes) != 0 {
				t.Errorf("Volumes = %v, want none: a malformed claim is never owned", plan.Volumes)
			}
			if len(plan.AdoptionClaims) != 0 {
				t.Errorf("AdoptionClaims = %v, want none: a malformed claim is never planned", plan.AdoptionClaims)
			}
			if len(plan.Keys) != 0 {
				t.Errorf("Keys = %v, want none: refused volume adds no key", plan.Keys)
			}
		})
	}
}

// TestPlanAdoptionClaimsSkipsAMalformedClaim pins that the plan enumerator drops
// a malformed claim rather than fabricating a key from it.
func TestPlanAdoptionClaimsSkipsAMalformedClaim(t *testing.T) {
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"no-separator": {CheckoutSlug: "checkout", Volume: "volume"},
		},
	}
	scope := purgeScope{slugs: map[string]struct{}{"checkout": {}}}
	var keys []state.Key
	claims := planAdoptionClaims(scope, root, func(k state.Key) { keys = append(keys, k) })
	if len(claims) != 0 {
		t.Fatalf("claims = %v, want none for a key without a separator", claims)
	}
	if len(keys) != 0 {
		t.Fatalf("keys = %v, want none for a key without a separator", keys)
	}
}

// TestEnumerateCandidatesIgnoresAMalformedAdoptionClaim pins the candidate side
// of the same rule: a claim key without the "<slug>/<agent>" separator credits
// no key, so it cannot surface a candidate whose purge would then miss it.
func TestEnumerateCandidatesIgnoresAMalformedAdoptionClaim(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		checkout   = "malformed-claim-checkout-2nkvtdn4xjlic1"
		volumeName = "user-data"
	)
	seedMalformedAdoptionClaim(t, checkout, volumeName)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: volumeName},
		},
	})

	candidates, err := EnumerateCandidates(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("EnumerateCandidates: %v", err)
	}
	if len(candidates) != 0 {
		t.Fatalf("candidates = %+v, want none: a malformed claim credits no key", candidates)
	}
}

// TestPlanStateFilesPropagatesError pins that a key whose state path is not
// statable fails the plan.
func TestPlanStateFilesPropagatesError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "plan-files-err"
	if err := os.MkdirAll(state.SlugDir(slug), 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, filepath.Join(state.SlugDir(slug), "opencode"), "")
	keys := map[state.Key]struct{}{{Slug: slug, Agent: "opencode"}: {}}
	if _, err := planStateFiles(keys); err == nil {
		t.Fatal("expected the state-file stat error")
	}
}

// TestPlanClaimsPropagatesError pins the claim-token read failure.
func TestPlanClaimsPropagatesError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "plan-claims-err"
	dir := state.SlugDir(slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, filepath.Join(dir, "claims"), "")
	if _, err := planClaims(map[string]struct{}{slug: {}}); err == nil {
		t.Fatal("expected the claim-token read error")
	}
}

// TestResolveSandboxesSkipsMissingAndPropagatesOtherErrors pins the not-found
// skip and the fail-closed resolution error.
func TestResolveSandboxesSkipsMissingAndPropagatesOtherErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("missing sandbox skipped", func(t *testing.T) {
		p := &RemovalPlan{Sandboxes: []string{"missing-vm"}}
		client := &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
			},
		}
		handles, err := p.resolveSandboxes(ctx, client)
		if err != nil {
			t.Fatalf("resolveSandboxes: %v", err)
		}
		if len(handles) != 0 {
			t.Errorf("handles = %v, want none for a vanished sandbox", handles)
		}
	})

	t.Run("other error propagates", func(t *testing.T) {
		p := &RemovalPlan{Sandboxes: []string{"broken-vm"}}
		client := &msbtest.MockMsbClient{
			GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return nil, errBoom
			},
		}
		if _, err := p.resolveSandboxes(ctx, client); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want %v", err, errBoom)
		}
	})
}

// TestExecuteNilAndCancelled pins the nil-plan and cancelled-context guards.
func TestExecuteNilAndCancelled(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	var nilPlan *RemovalPlan
	if err := nilPlan.Execute(context.Background(), false, false, &ui); err != nil {
		t.Fatalf("nil plan Execute = %v, want nil", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&RemovalPlan{}).Execute(ctx, false, false, &ui); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Execute = %v, want context.Canceled", err)
	}
}

// TestExecutePropagatesSandboxResolutionError pins that a resolution failure
// aborts the purge before any deletion.
func TestExecutePropagatesSandboxResolutionError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return nil, errBoom
		},
	})

	plan := &RemovalPlan{Sandboxes: []string{"broken-vm"}}
	if err := plan.Execute(context.Background(), false, false, &ui); !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want %v", err, errBoom)
	}
}

// sweepPlan drives sweepStaleState inside a destroy region covering the plan's
// keys, the way Execute does.
func sweepPlan(plan *RemovalPlan) error {
	return state.WithDestroyKeyLocks(plan.Keys, func(state.Key) (func(), error) {
		return func() {}, nil
	}, func(region *state.DestroyRegion) error {
		return plan.sweepStaleState(region)
	})
}

// TestSweepStaleStatePropagatesErrors pins the claim-token read failure and the
// unheld-claim removal failure in the purge's step 1.
func TestSweepStaleStatePropagatesErrors(t *testing.T) {
	t.Run("token read error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const slug = "purge-sweep-read"
		dir := state.SlugDir(slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WritePath(t, filepath.Join(dir, "claims"), "")
		plan := &RemovalPlan{Slugs: []string{slug}}
		if err := sweepPlan(plan); err == nil {
			t.Fatal("expected the claim-token read error")
		}
	})

	t.Run("claim removal error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const slug = "purge-sweep-rm"
		claimsDir := filepath.Join(state.SlugDir(slug), "claims")
		if err := os.MkdirAll(claimsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WritePath(t, filepath.Join(claimsDir, "free.claim"), "")
		// Deny the claim unlink through the seam: chmod 0500 no longer denies
		// once the suite runs as uid 0.
		restore := removeUnheldClaim
		removeUnheldClaim = func(string, string) (bool, error) { return false, fs.ErrPermission }
		t.Cleanup(func() { removeUnheldClaim = restore })
		plan := &RemovalPlan{Slugs: []string{slug}}
		if err := sweepPlan(plan); err == nil {
			t.Fatal("expected the claim removal error")
		}
	})
}

func TestSweepStaleStateRemovesVolumeLessStateAndKeepsLiveVolumeState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	emptyKey := state.Key{Slug: "purge-sweep-empty", Agent: "opencode"}
	liveKey := state.Key{Slug: "purge-sweep-live", Agent: "opencode"}
	if err := seedHomeState(emptyKey, state.HomeState{ImageDigest: "digest"}); err != nil {
		t.Fatalf("seed volume-less state: %v", err)
	}
	if err := seedHomeState(liveKey, state.HomeState{HomeVolume: "live-vol"}); err != nil {
		t.Fatalf("seed live-volume state: %v", err)
	}

	plan := &RemovalPlan{Keys: []state.Key{emptyKey, liveKey}}
	if err := sweepPlan(plan); err != nil {
		t.Fatalf("sweepStaleState: %v", err)
	}
	if _, err := state.ReadState(emptyKey); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("volume-less state should be removed, err = %v", err)
	}
	if _, err := state.ReadState(liveKey); err != nil {
		t.Errorf("state naming a live volume should survive, err = %v", err)
	}
}

// TestRemoveSandboxesWarnsAndJoinsFailures pins the stop failure and the removal
// failure of the sandbox step.
func TestRemoveSandboxesWarnsAndJoinsFailures(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	running := &msbtest.MockSandboxHandle{Name_: "run-vm", Status_: msb.SandboxStatusRunning, StopErr: errBoom}
	stopped := &msbtest.MockSandboxHandle{Name_: "stopped-vm", Status_: msb.SandboxStatusStopped, RemoveErr: errBoom}

	errs := removeSandboxes(context.Background(), []msb.SandboxHandle{running, stopped}, &ui)
	if len(errs) != 2 {
		t.Errorf("errs = %v, want both the stop and remove failures", errs)
	}
	if len(ui.WarnCalls) != 2 {
		t.Errorf("WarnCalls = %v, want one warning per failure", ui.WarnCalls)
	}
	if !running.DidStop {
		t.Error("the running sandbox should have been asked to stop")
	}
}

// TestPurgeRoutesThroughSweepSeams pins that the sweep seams intercept the purge
// and candidate call sites, not only sweepSlug: a test that stubs one seam to
// force a failure must not miss a call site that still calls state directly.
func TestPurgeRoutesThroughSweepSeams(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	t.Run("planStateKeys routes through statefulAgentNames", func(t *testing.T) {
		stub := statefulAgentNames
		var called bool
		statefulAgentNames = func(string) ([]string, error) { called = true; return nil, nil }
		t.Cleanup(func() { statefulAgentNames = stub })

		if err := planStateKeys(map[string]struct{}{"seam-slug": {}}, func(state.Key) {}); err != nil {
			t.Fatalf("planStateKeys: %v", err)
		}
		if !called {
			t.Error("planStateKeys did not route through statefulAgentNames")
		}
	})

	t.Run("sweepStaleState routes through removeHomeStateInRegion", func(t *testing.T) {
		key := state.Key{Slug: "seam-sweep", Agent: "opencode"}
		if err := seedHomeState(key, state.HomeState{}); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		stub := removeHomeStateInRegion
		var called bool
		removeHomeStateInRegion = func(*state.DestroyRegion, state.Key, func(*state.HomeState) bool) error {
			called = true
			return nil
		}
		t.Cleanup(func() { removeHomeStateInRegion = stub })

		plan := &RemovalPlan{Slugs: []string{key.Slug}, Keys: []state.Key{key}}
		if err := sweepPlan(plan); err != nil {
			t.Fatalf("sweepStaleState: %v", err)
		}
		if !called {
			t.Error("sweepStaleState did not route through removeHomeStateInRegion")
		}
	})

	t.Run("removeEmptyDirs routes through removeSlugDirIfEmpty", func(t *testing.T) {
		stub := removeSlugDirIfEmpty
		var called bool
		removeSlugDirIfEmpty = func(string) error { called = true; return nil }
		t.Cleanup(func() { removeSlugDirIfEmpty = stub })

		ui := termiotest.NewTestMock(t)
		plan := &RemovalPlan{Slugs: []string{"seam-dirs"}}
		_ = plan.removeEmptyDirs(&ui)
		if !called {
			t.Error("removeEmptyDirs did not route through removeSlugDirIfEmpty")
		}
	})

	t.Run("removeStateForGoneKeys routes through removeHomeStateIf", func(t *testing.T) {
		key := state.Key{Slug: "seam-gone", Agent: "opencode"}
		stub := removeHomeStateIf
		var called bool
		removeHomeStateIf = func(state.Key, func(*state.HomeState) bool) error { called = true; return nil }
		t.Cleanup(func() { removeHomeStateIf = stub })

		ui := termiotest.NewTestMock(t)
		removeStateForGoneKeys(context.Background(), &ui, map[state.Key]int{key: 1}, map[state.Key]int{key: 1})
		if !called {
			t.Error("removeStateForGoneKeys did not route through removeHomeStateIf")
		}
	})
}

// TestPruneSurvivingClaims pins the claim-retention rule: a planned claim is
// dropped when its volume was removed or no longer exists, but kept when its
// volume survived a failed removal — the surviving home's only owner record when
// the checkout's state is gone. A claim key not in the plan is never touched.
func TestPruneSurvivingClaims(t *testing.T) {
	const volumeName = "legacy-volume"
	const slug = "purge-claimkeep-1mjusbm3wikhb0"
	cases := []struct {
		name           string
		volumes        []string
		removed        map[string]struct{}
		elsewhere      map[string]struct{}
		claims         []volume.AdoptionClaim
		wantClaimDrops bool
	}{
		{
			name:           "removed volume drops the claim",
			volumes:        []string{volumeName},
			removed:        map[string]struct{}{volumeName: {}},
			claims:         []volume.AdoptionClaim{{Slug: slug, Agent: "opencode"}},
			wantClaimDrops: true,
		},
		{
			name:           "absent volume drops the claim",
			claims:         []volume.AdoptionClaim{{Slug: slug, Agent: "opencode"}},
			wantClaimDrops: true,
		},
		{
			name:    "surviving volume keeps the claim",
			volumes: []string{volumeName},
			claims:  []volume.AdoptionClaim{{Slug: slug, Agent: "opencode"}},
		},
		{
			name:      "volume left in place by another owner keeps the claim",
			elsewhere: map[string]struct{}{volumeName: {}},
			claims:    []volume.AdoptionClaim{{Slug: slug, Agent: "opencode"}},
		},
		{
			name:           "removal retires the claim even if the volume is also owned elsewhere",
			volumes:        []string{volumeName},
			removed:        map[string]struct{}{volumeName: {}},
			elsewhere:      map[string]struct{}{volumeName: {}},
			claims:         []volume.AdoptionClaim{{Slug: slug, Agent: "opencode"}},
			wantClaimDrops: true,
		},
		{
			name:   "unmatched claim key is a no-op",
			claims: []volume.AdoptionClaim{{Slug: slug, Agent: "absent"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			seedAdoptionClaim(t, slug, "opencode", slug, volumeName)
			root, err := state.ReadRootState()
			if err != nil {
				t.Fatalf("ReadRootState: %v", err)
			}
			plan := &RemovalPlan{Volumes: tc.volumes, adoptionClaims: tc.claims}
			changed := plan.pruneSurvivingClaims(root, tc.removed, tc.elsewhere)
			_, kept := volume.AdoptedHomeVolume(root, slug, "opencode")
			if kept == tc.wantClaimDrops {
				t.Errorf("claim kept = %v, want kept = %v", kept, !tc.wantClaimDrops)
			}
			if changed != tc.wantClaimDrops {
				t.Errorf("changed = %v, want %v", changed, tc.wantClaimDrops)
			}
		})
	}
}

// TestExecuteJoinsOwnershipUpdateFailure pins that a root-state write failure
// while pruning claims warns, is joined, and does not abort the rest.
func TestExecuteJoinsOwnershipUpdateFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const slug = "purge-claimfail-1mjusbm3wikhb0"
	seedAdoptionClaim(t, slug, "opencode", slug, "legacy-volume")
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

	plan, err := PlanRemoval(context.Background(), []string{slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if len(plan.AdoptionClaims) == 0 {
		t.Fatal("expected the checkout's adoption claim to be planned")
	}

	// Deny the root-state write through the seam: chmod 0500 no longer denies
	// once the suite runs as uid 0.
	restore := state.OverrideStateWriteForTest(func(path string, _ []byte) error {
		return &os.PathError{Op: "write", Path: path, Err: os.ErrPermission}
	})
	t.Cleanup(restore)

	if err := plan.Execute(context.Background(), false, false, &ui); err == nil {
		t.Fatal("expected the ownership-update failure to be joined")
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(s string) bool { return strings.Contains(s, "home-volume ownership") }) {
		t.Errorf("WarnCalls = %v, want a warning naming the ownership-update failure", ui.WarnCalls)
	}
}

// TestExecuteJoinsStateAndDirRemovalFailures pins the fail-closed state removal
// and the empty-dir reclaim failures: a state dir that cannot be written keeps
// the state file, a slug dir that cannot be written keeps its claims dir, and
// both errors are joined.
func TestExecuteJoinsStateAndDirRemovalFailures(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const slug = "purge-rmfail-1mjusbm3wikhb0"
	volumeName := naming.HomeVolumeName(slug, "opencode", "20260101T000000")
	agentKey := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(agentKey, state.HomeState{HomeVolume: volumeName}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(state.SlugDir(slug), "claims"), 0o700); err != nil {
		t.Fatal(err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: volumeName}},
	})

	plan, err := PlanRemoval(context.Background(), []string{slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}

	// Deny the state-file removal and the claims-dir unlink through the seams:
	// chmod 0500 no longer denies once the suite runs as uid 0. The state seam
	// fails only a removal that would actually happen, so step 1's sweep
	// (predicate false: the state still names its volume) is not intercepted.
	restoreState := removeHomeStateIf
	removeHomeStateIf = func(k state.Key, shouldRemove func(*state.HomeState) bool) error {
		cur, err := state.ReadState(k)
		if err == nil && !shouldRemove(cur) {
			return nil
		}
		return fs.ErrPermission
	}
	t.Cleanup(func() { removeHomeStateIf = restoreState })
	restoreDir := removeSweepEntry
	removeSweepEntry = func(string) error { return fs.ErrPermission }
	t.Cleanup(func() { removeSweepEntry = restoreDir })

	if err := plan.Execute(context.Background(), false, false, &ui); err == nil {
		t.Fatal("expected the state and dir removal failures to be joined")
	}
	if len(ui.WarnCalls) < 2 {
		t.Errorf("WarnCalls = %v, want a warning for the state and the claims-dir failures", ui.WarnCalls)
	}
	if _, statErr := os.Stat(filepath.Join(state.KeyDir(agentKey), "state.yaml")); statErr != nil {
		t.Errorf("the state file must survive a failed removal, stat err = %v", statErr)
	}
	if _, readErr := state.ReadState(agentKey); readErr != nil {
		t.Errorf("the state pointer must survive, read err = %v", readErr)
	}
}

// TestRemoveStateProcessesKeysAfterAFailedOne pins that a failed state removal
// skips only its own key: the failing key comes first, and the later key is
// still processed, so one unreadable state never decides whether another is
// reclaimed.
func TestRemoveStateProcessesKeysAfterAFailedOne(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	failing := state.Key{Slug: "aaaa-failing"}
	succeeding := state.Key{Slug: "bbbb-succeeding"}
	// A non-empty directory named state.yaml makes the state unreadable, so
	// RemoveHomeStateIf fails for the failing key.
	stateYAML := filepath.Join(state.KeyDir(failing), "state.yaml")
	if err := os.MkdirAll(stateYAML, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateYAML, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedHomeState(succeeding, state.HomeState{}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	plan := &RemovalPlan{Keys: []state.Key{failing, succeeding}}
	ui := &termiotest.Mock{}
	errs := plan.removeState(context.Background(), map[string]struct{}{}, ui)
	if len(errs) != 1 {
		t.Errorf("errs = %v, want only the failing key's error", errs)
	}
	if _, err := state.ReadState(succeeding); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("the later key must still be processed after the failed one, got %v", err)
	}
}

// TestStateRemovableAfterVolumes pins the tear-down predicate: a state with no
// volume is removable, a settled or pending volume follows the removed set, and
// a surviving volume keeps the state.
func TestStateRemovableAfterVolumes(t *testing.T) {
	predicate := stateRemovableAfterVolumes(map[string]struct{}{"removed": {}}, nil)
	cases := []struct {
		name  string
		state state.HomeState
		want  bool
	}{
		{"no volume", state.HomeState{}, true},
		{"settled volume removed", state.HomeState{HomeVolume: "removed"}, true},
		{"settled volume surviving", state.HomeState{HomeVolume: "survivor"}, false},
		{"recovered volume removed", state.HomeState{RecoveredHomeVolume: "removed"}, true},
		{"recovered volume surviving", state.HomeState{RecoveredHomeVolume: "survivor"}, false},
		{"retained volume removed", state.HomeState{RetainedHomeVolumes: []string{"removed"}}, true},
		{"retained volume surviving", state.HomeState{RetainedHomeVolumes: []string{"survivor"}}, false},
		{
			"settled removed while retained survives",
			state.HomeState{HomeVolume: "removed", RetainedHomeVolumes: []string{"survivor"}},
			false,
		},
		{
			"settled survives while retained removed",
			state.HomeState{HomeVolume: "survivor", RetainedHomeVolumes: []string{"removed"}},
			false,
		},
		{
			"settled and retained removed",
			state.HomeState{HomeVolume: "removed", RetainedHomeVolumes: []string{"removed"}},
			true,
		},
		{
			"recovered removed while settled survives",
			state.HomeState{HomeVolume: "survivor", RecoveredHomeVolume: "removed"},
			false,
		},
		{
			"one of several retained volumes survives",
			state.HomeState{RetainedHomeVolumes: []string{"removed", "survivor"}},
			false,
		},
		{
			"all recorded volumes removed",
			state.HomeState{
				HomeVolume:          "removed",
				RecoveredHomeVolume: "removed",
				RetainedHomeVolumes: []string{"removed", "removed"},
			},
			true,
		},
		{
			"empty retained entry ignored",
			state.HomeState{RetainedHomeVolumes: []string{"", "removed"}},
			true,
		},
		{
			"empty retained entry before a surviving volume",
			state.HomeState{RetainedHomeVolumes: []string{"", "survivor"}},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := predicate(&tc.state); got != tc.want {
				t.Errorf("removable = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestExecutePurgeJoinsStateRetainedLookupFailure pins that failing to check a
// retained replacement at the runtime while deciding which states to drop
// warns, joins the error, and leaves the state file in place.
func TestExecutePurgeJoinsStateRetainedLookupFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const slug = "purge-lookupfail-1mjusbm3wikhb0"
	retained := naming.HomeVolumeName(slug, "opencode", "20260101T000000")
	key := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		RetainedHomeVolumes: []string{retained},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{GetVolumeErr: errBoom})

	plan, err := PlanRemoval(context.Background(), []string{slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if err := plan.Execute(context.Background(), false, false, &ui); !errors.Is(err, errBoom) {
		t.Fatalf("Execute error = %v, want %v", err, errBoom)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(s string) bool {
		return strings.Contains(s, "failed to check the retained replacement volume")
	}) {
		t.Errorf("WarnCalls = %v, want the retained-volume lookup failure warning", ui.WarnCalls)
	}
	if _, err := state.ReadState(key); err != nil {
		t.Errorf("state should survive the failed retained-volume lookup, err = %v", err)
	}
}

// TestExecutePurgeKeepsStateWhoseRetainedReplacementAppearedAfterTheListSnapshot
// pins the #1043 purge data-loss race: the earlier volume list omits the
// replacement a concurrent edit created and retained after the list was taken.
// The state is its only retention record and must survive because the
// replacement exists at the runtime when the state is decided.
func TestExecutePurgeKeepsStateWhoseRetainedReplacementAppearedAfterTheListSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const (
		slug        = "purge-lateretained-1mjusbm3wikhb0"
		staleVolume = "agents-sandbox-home-purge-lateretained-1mjusbm3wikhb0-opencode-20260806T143022"
		newRetained = "agents-sandbox-home-purge-lateretained-1mjusbm3wikhb0-opencode-20260806T143099"
	)
	key := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	client := &msbtest.MockMsbClient{
		ListVolumesFn: func(context.Context) ([]msb.VolumeHandle, error) {
			return []msb.VolumeHandle{staleHomeHandle(staleVolume)}, nil
		},
	}
	client.RemoveVolumeFn = func(_ context.Context, name string) error {
		if name != staleVolume {
			return nil
		}
		client.Volumes = append(client.Volumes, &msbtest.MockVolumeHandle{Name_: newRetained})
		return seedHomeState(key, state.HomeState{RetainedHomeVolumes: []string{newRetained}})
	}
	msbtest.WithMsbMock(t, client)

	plan, err := PlanRemoval(context.Background(), []string{slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if err := plan.Execute(context.Background(), false, false, &ui); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !slices.Contains(client.RemovedVolumes, staleVolume) {
		t.Errorf("RemovedVolumes = %v, want the stale volume removed", client.RemovedVolumes)
	}
	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("state whose retained replacement appeared after the snapshot must survive, got err=%v", err)
	}
	if diff := cmp.Diff([]string{newRetained}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

func TestExecutePurgeDropsAStateWhoseOnlyRetainedVolumeIsGone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const slug = "purge-gone-retained-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		RetainedHomeVolumes: []string{naming.HomeVolumeName(slug, "opencode", "20251201T000000")},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

	plan, err := PlanRemoval(context.Background(), []string{slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if err := plan.Execute(context.Background(), false, false, &ui); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if _, err := state.ReadState(key); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("state with a gone retained volume must be dropped, err = %v", err)
	}
}

func TestExecutePurgeReleasesTheRetainedRecordOfARemovedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const (
		slug       = "purge-release-retained-1mjusbm3wikhb0"
		otherSlug  = "purge-other-1mjusbm3wikhb0"
		sharedHome = "shared-home-vol"
		retained   = "agents-sandbox-home-purge-release-retained-1mjusbm3wikhb0-opencode-20260101T000000"
	)
	key := state.Key{Slug: slug, Agent: "opencode"}
	otherKey := state.Key{Slug: otherSlug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          sharedHome,
		RetainedHomeVolumes: []string{retained},
	}); err != nil {
		t.Fatalf("seed target state: %v", err)
	}
	if err := seedHomeState(otherKey, state.HomeState{HomeVolume: sharedHome}); err != nil {
		t.Fatalf("seed other state: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: sharedHome},
			&msbtest.MockVolumeHandle{Name_: retained},
		},
	}
	msbtest.WithMsbMock(t, client)

	plan, err := PlanRemoval(context.Background(), []string{slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if err := plan.Execute(context.Background(), false, false, &ui); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !slices.Contains(client.RemovedVolumes, retained) {
		t.Errorf("removed volumes = %v, want the retained volume %q removed", client.RemovedVolumes, retained)
	}
	if slices.Contains(client.RemovedVolumes, sharedHome) {
		t.Errorf("removed volumes = %v, want the shared home %q kept", client.RemovedVolumes, sharedHome)
	}
	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("target state should survive while the shared home remains: %v", err)
	}
	if st.HomeVolume != sharedHome {
		t.Errorf("HomeVolume = %q, want %q", st.HomeVolume, sharedHome)
	}
	if diff := cmp.Diff([]string(nil), st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

func TestStateRemovableAfterVolumesGoneRetained(t *testing.T) {
	predicate := stateRemovableAfterVolumes(nil, map[string]struct{}{"gone": {}})
	cases := []struct {
		name  string
		state state.HomeState
		want  bool
	}{
		{"gone retained volume", state.HomeState{RetainedHomeVolumes: []string{"gone"}}, true},
		{"surviving retained volume", state.HomeState{RetainedHomeVolumes: []string{"survivor"}}, false},
		{
			"home volume still needs removal",
			state.HomeState{HomeVolume: "gone", RetainedHomeVolumes: []string{"gone"}},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := predicate(&tc.state); got != tc.want {
				t.Errorf("removable = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestOwnsClaimMatchesCheckoutAndAgent pins the typed claim scope: the claim's
// checkout must be targeted and, when an agent is given, the claim's own agent
// must match it.
func TestOwnsClaimMatchesCheckoutAndAgent(t *testing.T) {
	checkoutScope := purgeScope{slugs: map[string]struct{}{"checkout": {}}}
	agentScope := purgeScope{slugs: map[string]struct{}{"checkout": {}}, agent: "pi"}
	cases := []struct {
		name  string
		scope purgeScope
		claim volume.AdoptionClaim
		want  bool
	}{
		{
			name:  "checkout scope owns any agent's claim",
			scope: checkoutScope,
			claim: volume.AdoptionClaim{CheckoutSlug: "checkout", Agent: "opencode"},
			want:  true,
		},
		{
			name:  "agent scope owns the matching agent's claim",
			scope: agentScope,
			claim: volume.AdoptionClaim{CheckoutSlug: "checkout", Agent: "pi"},
			want:  true,
		},
		{
			name:  "agent scope skips another agent's claim",
			scope: agentScope,
			claim: volume.AdoptionClaim{CheckoutSlug: "checkout", Agent: "opencode"},
			want:  false,
		},
		{
			name:  "another checkout's claim is foreign",
			scope: agentScope,
			claim: volume.AdoptionClaim{CheckoutSlug: "other", Agent: "pi"},
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.scope.ownsClaim(tc.claim); got != tc.want {
				t.Errorf("ownsClaim = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPlanRemovalScopesAdoptionClaimsToAgent pins that an agent-scoped purge
// owns only that agent's adoption claim and the volume behind it: another
// agent's claim (and any volume it names) is foreign to the scope and survives.
func TestPlanRemovalScopesAdoptionClaimsToAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testUI := termiotest.NewTestMock(t)
	const (
		checkout       = "scope-claims-checkout-2nkvtdn4xjlic1"
		legacyPi       = "scope-claims-pi-1mjusbm3wikhb0"
		legacyOpencode = "scope-claims-oc-1mjusbm3wikhb0"
	)
	piVolume := naming.HomeVolumeName(legacyPi, "pi", "20260101T000000")
	ocVolume := naming.HomeVolumeName(legacyOpencode, "opencode", "20260101T000000")
	seedAdoptionClaim(t, legacyPi, "pi", checkout, piVolume)
	seedAdoptionClaim(t, legacyOpencode, "opencode", checkout, ocVolume)
	mock := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: piVolume},
			&msbtest.MockVolumeHandle{Name_: ocVolume},
		},
	}
	msbtest.WithMsbMock(t, mock)

	plan, err := PlanRemoval(context.Background(), []string{checkout}, "pi", &testUI)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if want := []string{legacyPi + "/pi"}; !slices.Equal(plan.AdoptionClaims, want) {
		t.Errorf("AdoptionClaims = %v, want %v", plan.AdoptionClaims, want)
	}
	if diff := cmp.Diff([]string{piVolume}, plan.Volumes); diff != "" {
		t.Errorf("Volumes = %v, want %v (-want +got):\n%s", plan.Volumes, []string{piVolume}, diff)
	}

	if err := plan.Execute(context.Background(), false, false, &testUI); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !slices.Contains(mock.RemovedVolumes, piVolume) {
		t.Errorf("RemovedVolumes = %v, want to contain %s", mock.RemovedVolumes, piVolume)
	}
	if slices.Contains(mock.RemovedVolumes, ocVolume) {
		t.Errorf("another agent's volume %q must survive, got %v", ocVolume, mock.RemovedVolumes)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if _, ok := volume.AdoptedHomeVolume(root, legacyOpencode, "opencode"); !ok {
		t.Error("another agent's adoption claim must survive the scoped purge")
	}
}

// TestExecuteRefusesVolumeAdoptedAfterPlanning pins the purge/adoption race: a
// volume another checkout adopts while the confirmation prompt is open must not
// be deleted, and its new owner record must survive, because ownership is
// re-derived under the root lock at execution time.
func TestExecuteRefusesVolumeAdoptedAfterPlanning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const (
		legacy   = "purge-lateadopt-1mjusbm3wikhb0"
		checkout = "purge-latecheckout-2nkvtdn4xjlic1"
	)
	volumeName := naming.HomeVolumeName(legacy, "opencode", "20260101T000000")
	if err := seedHomeState(
		state.Key{Slug: legacy, Agent: "opencode"},
		state.HomeState{HomeVolume: volumeName},
	); err != nil {
		t.Fatalf("seed legacy state: %v", err)
	}
	mock := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: volumeName}},
	}
	msbtest.WithMsbMock(t, mock)

	plan, err := PlanRemoval(context.Background(), []string{legacy}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if !slices.Contains(plan.Volumes, volumeName) {
		t.Fatalf("Volumes = %v, want the legacy volume planned", plan.Volumes)
	}

	// Between planning and execution another checkout adopts the volume, so the
	// volume is no longer unmounted: the purge must refuse it.
	seedAdoptionClaim(t, legacy, "opencode", checkout, volumeName)

	if err := plan.Execute(context.Background(), false, false, &ui); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if slices.Contains(mock.RemovedVolumes, volumeName) {
		t.Errorf("RemovedVolumes = %v, want the adopted volume kept", mock.RemovedVolumes)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(s string) bool {
		return strings.Contains(s, "adopted by another project")
	}) {
		t.Errorf("WarnCalls = %v, want the adoption refusal", ui.WarnCalls)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if _, ok := volume.AdoptedHomeVolume(root, legacy, "opencode"); !ok {
		t.Error("the adopted home's claim must survive the refused purge")
	}
}

// TestExecuteFailsClosedWhenReferencesGoCorrupt pins the fail-closed re-derivation:
// if a project state file becomes unreadable between planning and execution, the
// ownership recheck cannot prove a volume is unreferenced, so the purge warns and
// removes nothing.
func TestExecuteFailsClosedWhenReferencesGoCorrupt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	const (
		target  = "purge-refcorrupt-1mjusbm3wikhb0"
		foreign = "purge-refcorrupt-other-1mjusbm3wikhb0"
	)
	volumeName := naming.HomeVolumeName(target, "opencode", "20260101T000000")
	if err := seedHomeState(
		state.Key{Slug: target, Agent: "opencode"},
		state.HomeState{HomeVolume: volumeName},
	); err != nil {
		t.Fatalf("seed target state: %v", err)
	}
	mock := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: volumeName}},
	}
	msbtest.WithMsbMock(t, mock)

	plan, err := PlanRemoval(context.Background(), []string{target}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}

	// A state file outside the target's keys goes corrupt after planning.
	foreignKey := state.Key{Slug: foreign, Agent: "opencode"}
	if err := os.MkdirAll(state.KeyDir(foreignKey), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(state.KeyDir(foreignKey), "state.yaml"), []byte("schema: [not-valid"), 0o600,
	); err != nil {
		t.Fatal(err)
	}

	if err := plan.Execute(context.Background(), false, false, &ui); err == nil {
		t.Fatal("expected the reference-read failure to be joined")
	}
	if slices.Contains(mock.RemovedVolumes, volumeName) {
		t.Errorf("RemovedVolumes = %v, want nothing removed on a failed reference read", mock.RemovedVolumes)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(s string) bool {
		return strings.Contains(s, "home-volume ownership")
	}) {
		t.Errorf("WarnCalls = %v, want the ownership-update failure warning", ui.WarnCalls)
	}
}

// TestPlanRemovalScopesVolumesByAgent pins agent scoping of volume ownership: a
// volume referenced solely by the scoped agent's state is planned, while one
// referenced solely by another agent's state is refused, so a single-key purge
// never deletes another agent's home.
func TestPlanRemovalScopesVolumesByAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "agentscope-1mjusbm3wikhb0"
	ownedVolume := naming.HomeVolumeName(slug, "opencode", "20260101T000000")
	foreignVolume := naming.HomeVolumeName(slug, "pi", "20260101T000000")
	if err := seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: ownedVolume},
	); err != nil {
		t.Fatalf("seed scoped state: %v", err)
	}
	if err := seedHomeState(
		state.Key{Slug: slug, Agent: "pi"},
		state.HomeState{HomeVolume: foreignVolume},
	); err != nil {
		t.Fatalf("seed foreign state: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: ownedVolume, CreatedAt_: time.Now()},
			&msbtest.MockVolumeHandle{Name_: foreignVolume, CreatedAt_: time.Now()},
		},
	})

	plan, err := PlanRemoval(context.Background(), []string{slug}, "opencode", &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if diff := cmp.Diff([]string{ownedVolume}, plan.Volumes); diff != "" {
		t.Errorf(
			"plan.Volumes = %v, want only the scoped agent's volume %v (-want +got):\n%s",
			plan.Volumes,
			[]string{ownedVolume},
			diff,
		)
	}
}

// TestStateFileExistsMissingStateIsAbsent pins that a missing state file is
// absence, not "exists": planStateFiles must never list a path that does not
// exist on disk.
func TestStateFileExistsMissingStateIsAbsent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	exists, err := stateFileExists(state.Key{Slug: "missing-1mjusbm3wikhb0", Agent: "opencode"})
	if err != nil {
		t.Fatalf("stateFileExists: %v", err)
	}
	if exists {
		t.Error("stateFileExists = true for a missing state file, want false")
	}
}

// TestSortedStringsOrdersLexicographically pins that a plan's string sets render
// in stable sorted order rather than map-iteration order.
func TestSortedStringsOrdersLexicographically(t *testing.T) {
	got := sortedStrings(map[string]struct{}{"c": {}, "a": {}, "b": {}})
	if diff := cmp.Diff([]string{"a", "b", "c"}, got); diff != "" {
		t.Errorf("sortedStrings = %v, want %v (-want +got):\n%s", got, []string{"a", "b", "c"}, diff)
	}
}

// TestPlanRemovalContinuesPastForeignAndBlockedArtifacts pins that a foreign or
// out-of-scope artifact ahead of an owned one does not end its list: the owned
// volume, image and sandbox listed last are still planned. A skip mutated from
// `continue` to `break` would silently under-plan the purge.
func TestPlanRemovalContinuesPastForeignAndBlockedArtifacts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		owned = "purgemix-1mjusbm3wikhb0"
		other = "purgemixother-2nkvtdn4xjlic1"
	)
	ownedVolume := naming.HomeVolumeName(owned, "opencode", "20260101T000000")
	blockedVolume := naming.HomeVolumeName(owned, "pi", "20260101T000000")
	ownedImage := naming.RunnerImageRef(owned, "opencode")
	unownedImage := naming.RunnerImageRef(other, "opencode")
	ownedSandbox := owned + "-opencode"
	unownedSandbox := other + "-opencode"

	if err := seedHomeState(
		state.Key{Slug: owned, Agent: "opencode"},
		state.HomeState{HomeVolume: ownedVolume},
	); err != nil {
		t.Fatalf("seed owned state: %v", err)
	}
	// blockedVolume is referenced in scope and by another checkout, so it is
	// refused rather than planned; a break there would drop the owned volume.
	for _, key := range []state.Key{
		{Slug: owned, Agent: "pi"},
		{Slug: other, Agent: "pi"},
	} {
		if err := seedHomeState(key, state.HomeState{HomeVolume: blockedVolume}); err != nil {
			t.Fatalf("seed blocked state: %v", err)
		}
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: "user-data", CreatedAt_: time.Now()},
			&msbtest.MockVolumeHandle{Name_: blockedVolume, CreatedAt_: time.Now()},
			&msbtest.MockVolumeHandle{Name_: ownedVolume, CreatedAt_: time.Now()},
		},
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: "docker.io/library/alpine:latest", LastUsedAt_: time.Now()},
			&msbtest.MockImageHandle{Reference_: unownedImage, LastUsedAt_: time.Now()},
			&msbtest.MockImageHandle{Reference_: ownedImage, LastUsedAt_: time.Now()},
		},
		Sandboxes: []msb.SandboxHandle{
			&msbtest.MockSandboxHandle{Name_: "builder-vm", Status_: msb.SandboxStatusRunning, UpdatedAt_: time.Now()},
			&msbtest.MockSandboxHandle{
				Name_:      unownedSandbox,
				Status_:    msb.SandboxStatusStopped,
				UpdatedAt_: time.Now(),
			},
			&msbtest.MockSandboxHandle{Name_: ownedSandbox, Status_: msb.SandboxStatusStopped, UpdatedAt_: time.Now()},
		},
	})

	plan, err := PlanRemoval(context.Background(), []string{owned}, "", &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if diff := cmp.Diff([]string{ownedVolume}, plan.Volumes); diff != "" {
		t.Errorf("plan.Volumes = %v, want %v (-want +got):\n%s", plan.Volumes, []string{ownedVolume}, diff)
	}
	if diff := cmp.Diff([]string{ownedImage}, plan.Images); diff != "" {
		t.Errorf("plan.Images = %v, want %v (-want +got):\n%s", plan.Images, []string{ownedImage}, diff)
	}
	if diff := cmp.Diff([]string{ownedSandbox}, plan.Sandboxes); diff != "" {
		t.Errorf("plan.Sandboxes = %v, want %v (-want +got):\n%s", plan.Sandboxes, []string{ownedSandbox}, diff)
	}
}

// purgeVMName and purgeVMKey name the project VM the lock tests purge, under
// the prefix-free naming with an agent.
const purgeVMName = "proj-1mjusbm3wikhb0-opencode"

var purgeVMKey = state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}

// purgeVMPlan is a plan targeting only that project VM, with the given handles
// live under the mock client.
func purgeVMPlan(t *testing.T, handles ...msb.SandboxHandle) *RemovalPlan {
	t.Helper()
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: handles})
	return &RemovalPlan{Sandboxes: []string{purgeVMName}}
}

// TestExecuteDestroysProjectVMsUnderTheirLock pins the destroy phase's happy paths:
// a stopped project VM is removed under its key's lock, one already gone is
// skipped, and a task sandbox is removed without any project-VM lock.
func TestExecuteDestroysProjectVMsUnderTheirLock(t *testing.T) {
	ctx := context.Background()

	t.Run("destroys a stopped project VM and releases the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		plan := purgeVMPlan(t, handle)
		ui := &termiotest.Mock{}

		if err := plan.Execute(ctx, false, false, ui); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !handle.DidRemove() {
			t.Error("the stopped project VM was not removed")
		}
		release, ok, err := state.TryProjectVMLock(purgeVMKey)
		if err != nil || !ok {
			t.Fatalf("project-VM lock after the purge = (ok %v, %v), want it released", ok, err)
		}
		release()
	})
	t.Run("skips a VM already gone under the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		snapshot := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return snapshot, nil
				}
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: purgeVMName}
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}
		ui := &termiotest.Mock{}

		if err := plan.Execute(ctx, false, false, ui); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if snapshot.DidRemove() {
			t.Error("a VM already gone must not be removed again")
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), purgeVMName+" was already removed") {
			t.Errorf("VerboseCalls = %v, want the already-removed skip line", ui.VerboseCalls)
		}
	})
	t.Run("removes a task sandbox without a project-VM lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		task := &msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729",
			Status_: msb.SandboxStatusStopped,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{task}})
		plan := &RemovalPlan{Sandboxes: []string{task.Name_}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !task.DidRemove() {
			t.Error("the task sandbox was not removed")
		}
	})
}

// TestExecutePurgeRefusesUnderTheProjectVMLock pins the non-forced destroy
// guard: a held lock (a creation or a starter) and a VM that started while
// the purge was being confirmed fail the whole purge without deleting
// anything, and the locks come back released.
func TestExecutePurgeRefusesUnderTheProjectVMLock(t *testing.T) {
	ctx := context.Background()

	t.Run("fails fast on a running sandbox before anything is deleted", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusRunning}
		plan := purgeVMPlan(t, handle)

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "is running") {
			t.Fatalf("Execute = %v, want the running-sandbox refusal", err)
		}
		if handle.DidRemove() {
			t.Error("a purge that refused a running sandbox must not have removed the VM")
		}
	})

	t.Run("fails without deleting while a creation holds the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		plan := purgeVMPlan(t, handle)
		release, err := state.AcquireProjectVMLock(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()
		ui := &termiotest.Mock{}

		err = plan.Execute(ctx, false, false, ui)
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("Execute = %v, want the in-use refusal", err)
		}
		if handle.DidRemove() {
			t.Error("a purge that failed on a held lock must not have removed the VM")
		}
	})
	t.Run("fails without deleting while a starter holds the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		plan := purgeVMPlan(t, handle)
		release, err := state.AcquireProjectVMLockShared(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLockShared: %v", err)
		}
		defer release()

		err = plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("Execute = %v, want the in-use refusal", err)
		}
		if handle.DidRemove() {
			t.Error("a purge that failed on a held lock must not have removed the VM")
		}
	})
	t.Run("refuses a VM that started between the plan and the destroy", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		snapshot := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		live := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusRunning}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return snapshot, nil
				}
				return live, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "started while the purge was being confirmed") {
			t.Fatalf("Execute = %v, want the started-while-confirming refusal", err)
		}
		if snapshot.DidRemove() || live.DidRemove() {
			t.Error("a purge that refused a started VM must not have removed anything")
		}
		release, ok, err := state.TryProjectVMLock(purgeVMKey)
		if err != nil || !ok {
			t.Fatalf("project-VM lock after the refusal = (ok %v, %v), want it released", ok, err)
		}
		release()
	})
	t.Run("deletes nothing when one VM of several started meanwhile", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const otherName = "zzz-1mjusbm3wikhb0-codex"
		otherKey := state.Key{Slug: "zzz-1mjusbm3wikhb0", Agent: "codex"}
		idleSnapshot := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		started := &msbtest.MockSandboxHandle{Name_: otherName, Status_: msb.SandboxStatusRunning}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				calls++
				if name == otherName && calls > 2 {
					return started, nil
				}
				if name == purgeVMName {
					return idleSnapshot, nil
				}
				return &msbtest.MockSandboxHandle{Name_: name, Status_: msb.SandboxStatusStopped}, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName, otherName}}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "started while the purge was being confirmed") {
			t.Fatalf("Execute = %v, want the started-while-confirming refusal", err)
		}
		if idleSnapshot.DidRemove() {
			t.Error("the idle VM the first lookup returned must stay when a later key started; " +
				"the refusal must come before any destroy")
		}
		release, ok, err := state.TryProjectVMLock(otherKey)
		if err != nil || !ok {
			t.Fatalf("other key's lock after the refusal = (ok %v, %v), want it released", ok, err)
		}
		release()
	})
}

// TestExecuteForcedPurgeWaitsForTheProjectVMLock pins the forced destroy:
// the purge waits for a held lock and then stops and removes a VM that
// started meanwhile, through the handle the plan resolved.
func TestExecuteForcedPurgeWaitsForTheProjectVMLock(t *testing.T) {
	ctx := context.Background()

	t.Run("force waits for the lock and stops a VM that started meanwhile", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		snapshot := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		live := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusRunning}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return snapshot, nil
				}
				return live, nil
			},
		})
		release, err := state.AcquireProjectVMLock(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		go func() {
			time.Sleep(50 * time.Millisecond) //testenv:allow the holder releases while the blocking acquire waits
			release()
		}()
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}
		ui := &termiotest.Mock{}

		if err := plan.Execute(ctx, true, false, ui); err != nil {
			t.Fatalf("Execute(force): %v", err)
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "waiting for the project-VM lock") {
			t.Errorf("VerboseCalls = %v, want the waiting announcement", ui.VerboseCalls)
		}
		if !snapshot.DidStop || !snapshot.DidRemove() {
			t.Errorf("stopped %v, removed %v; want the forced VM stopped and removed through the resolved handle",
				snapshot.DidStop, snapshot.DidRemove())
		}
		if live.DidStop || live.DidRemove() {
			t.Error("the destroy must go through the resolved handle, not the re-read one")
		}
	})

	t.Run("re-reads and destroys only after the holder releases the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		snapshot := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		live := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusRunning}
		var gets atomic.Int64
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				gets.Add(1)
				if gets.Load() == 1 {
					return snapshot, nil
				}
				if release, ok, err := state.TryProjectVMLock(purgeVMKey); err != nil || ok {
					t.Errorf("TryProjectVMLock during the re-read = (%v, %v), want it held", ok, err)
					if ok {
						release()
					}
				}
				return live, nil
			},
		})
		release, err := state.AcquireProjectVMLock(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		blockedInAcquire := make(chan struct{})
		mayAcquire := make(chan struct{})
		orig := lockProjectVM
		lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
			blockedInAcquire <- struct{}{}
			<-mayAcquire
			return orig(key, name, wait)
		}
		t.Cleanup(func() { lockProjectVM = orig })

		done := make(chan error, 1)
		go func() {
			done <- (&RemovalPlan{Sandboxes: []string{purgeVMName}}).Execute(ctx, true, false, &termiotest.Mock{})
		}()

		select {
		case <-blockedInAcquire:
		case <-time.After(5 * time.Second): //testenv:allow the forced purge must block on the held lock
			t.Fatal("the forced purge never reached the project-VM acquire")
		}
		if gets.Load() != 1 {
			t.Errorf("GetSandbox calls while the lock is held = %d, want only the plan resolution", gets.Load())
		}
		if live.DidStop || live.DidRemove() {
			t.Error("nothing may be destroyed while the lock is still held")
		}

		close(mayAcquire)
		select {
		case err := <-done:
			t.Fatalf("Execute(force) = %v while the lock was held, want it to wait", err)
		case <-time.After(200 * time.Millisecond): //testenv:allow the real acquire must block while the lock is held
		}
		if gets.Load() != 1 {
			t.Errorf("GetSandbox calls while the acquire blocks = %d, want no re-read yet", gets.Load())
		}
		release()
		if err := <-done; err != nil {
			t.Fatalf("Execute(force): %v", err)
		}
		if gets.Load() != 2 {
			t.Errorf("GetSandbox calls after the release = %d, want the re-read under the lock", gets.Load())
		}
		if !snapshot.DidStop || !snapshot.DidRemove() {
			t.Error("the forced VM must be stopped and removed once the lock frees")
		}
	})
}

// TestExecuteDestroyPhaseFailures pins the destroy phase's error paths: a lock
// acquire that fails, a status re-read that fails under the lock, and a stop or
// removal that fails there — each fails the purge without deleting anything
// that was not already destroyed, and the task sandboxes survive for the later
// phase.
func TestExecuteDestroyPhaseFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("fails when the non-forced lock acquire errors", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		plan := purgeVMPlan(t, handle)
		orig := lockProjectVM
		lockProjectVM = func(state.Key, string, bool) (func(), error) { return nil, errBoom }
		t.Cleanup(func() { lockProjectVM = orig })

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute = %v, want the lock acquire failure", err)
		}
		if handle.DidRemove() {
			t.Error("a purge that failed to take the lock must not have removed the VM")
		}
	})

	t.Run("fails when the forced lock acquire errors", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		plan := purgeVMPlan(t, handle)
		orig := lockProjectVM
		lockProjectVM = func(state.Key, string, bool) (func(), error) { return nil, errBoom }
		t.Cleanup(func() { lockProjectVM = orig })

		err := plan.Execute(ctx, true, false, &termiotest.Mock{})
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute(force) = %v, want the lock acquire failure", err)
		}
		if handle.DidRemove() {
			t.Error("a purge that failed to take the lock must not have removed the VM")
		}
	})

	t.Run("fails when the status re-read under the lock errors", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return handle, nil
				}
				return nil, errBoom
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if !errors.Is(err, errBoom) || !strings.Contains(err.Error(), "re-read sandbox") {
			t.Fatalf("Execute = %v, want the re-read failure", err)
		}
		if handle.DidRemove() {
			t.Error("a purge that failed to re-read the status must not have removed the VM")
		}
	})

	t.Run("warns and joins a failed stop under force", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{
			Name_:   purgeVMName,
			Status_: msb.SandboxStatusStopped,
			StopErr: errBoom,
		}
		live := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusRunning}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return handle, nil
				}
				return live, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}
		ui := &termiotest.Mock{}

		err := plan.Execute(ctx, true, false, ui)
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute(force) = %v, want the joined stop failure", err)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "failed to stop sandbox") {
			t.Errorf("WarnCalls = %v, want the stop failure warning", ui.WarnCalls)
		}
		if handle.DidRemove() {
			t.Error("a VM whose stop failed must not be removed")
		}
	})

	t.Run("warns and joins a failed removal", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{
			Name_:     purgeVMName,
			Status_:   msb.SandboxStatusStopped,
			RemoveErr: errBoom,
		}
		plan := purgeVMPlan(t, handle)
		ui := &termiotest.Mock{}

		err := plan.Execute(ctx, false, false, ui)
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute = %v, want the joined removal failure", err)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "failed to remove sandbox") {
			t.Errorf("WarnCalls = %v, want the removal failure warning", ui.WarnCalls)
		}
	})

	t.Run("joins a task sandbox removal failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		task := &msbtest.MockSandboxHandle{
			Name_:     "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729",
			Status_:   msb.SandboxStatusStopped,
			RemoveErr: errBoom,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{task}})
		plan := &RemovalPlan{Sandboxes: []string{task.Name_}}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute = %v, want the joined task removal failure", err)
		}
	})

	t.Run("keeps destroying the VMs after one was already gone", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const goneName = "aaa-1mjusbm3wikhb0-opencode"
		gone := &msbtest.MockSandboxHandle{Name_: goneName, Status_: msb.SandboxStatusStopped}
		staying := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				calls++
				if name == goneName {
					if calls > 2 {
						return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
					}
					return gone, nil
				}
				return staying, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{goneName, purgeVMName}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !staying.DidRemove() {
			t.Error("the surviving VM was not removed after the gone VM was skipped")
		}
		if gone.DidRemove() {
			t.Error("a VM already gone must not be removed again")
		}
	})

	t.Run("keeps destroying the other VMs when one stop fails under force", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const brokenName = "aaa-1mjusbm3wikhb0-opencode"
		broken := &msbtest.MockSandboxHandle{
			Name_:   brokenName,
			Status_: msb.SandboxStatusRunning,
			StopErr: errBoom,
		}
		other := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				if name == brokenName {
					return broken, nil
				}
				return other, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{brokenName, purgeVMName}}
		ui := &termiotest.Mock{}

		err := plan.Execute(ctx, true, false, ui)
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute(force) = %v, want the joined stop failure", err)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "failed to stop sandbox") {
			t.Errorf("WarnCalls = %v, want the stop failure warning", ui.WarnCalls)
		}
		if !other.DidRemove() {
			t.Error("the other VM must still be removed when one stop fails")
		}
		if broken.DidRemove() {
			t.Error("a VM whose stop failed must not be removed")
		}
	})
}

// TestExecuteRefusalLeavesEverything pins the refusal guarantee: the locks and
// the status re-reads run before the stale-state sweep deletes anything, so a
// purge that fails on a held lock leaves even the safe-tier stale state in
// place.
func TestExecuteRefusalLeavesEverything(t *testing.T) {
	ctx := context.Background()

	t.Run("a held lock leaves even the stale state of step 2", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
		if err := seedHomeState(key, state.HomeState{}); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}})
		plan := &RemovalPlan{
			Slugs:     []string{key.Slug},
			Keys:      []state.Key{key},
			Sandboxes: []string{purgeVMName},
		}
		release, err := state.AcquireProjectVMLock(key)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()

		err = plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("Execute = %v, want the in-use refusal", err)
		}
		if _, readErr := state.ReadState(key); readErr != nil {
			t.Errorf("state after the refusal = %v, want the stale state file untouched", readErr)
		}
	})
}

// TestExecuteDestroysNonProjectSandboxesWithoutTheVMMachinery pins the split of
// the destroy phase: a task sandbox and a name that parses to no slug are
// neither locked nor re-read — they are removed with the task sandboxes — and
// they do not stop the project VMs around them from being destroyed.
func TestExecuteDestroysNonProjectSandboxesWithoutTheVMMachinery(t *testing.T) {
	ctx := context.Background()

	t.Run("removes them around a project VM without locking or re-reading them", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		task := &msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729",
			Status_: msb.SandboxStatusStopped,
		}
		noSlug := &msbtest.MockSandboxHandle{
			Name_:   naming.LegacyHomePrefix + "not-a-sandbox",
			Status_: msb.SandboxStatusStopped,
		}
		vm := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		gets := map[string]int{}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				gets[name]++
				switch name {
				case task.Name_:
					return task, nil
				case noSlug.Name_:
					return noSlug, nil
				default:
					return vm, nil
				}
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{task.Name_, purgeVMName, noSlug.Name_}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !vm.DidRemove() || !task.DidRemove() || !noSlug.DidRemove() {
			t.Errorf("removed vm %v, task %v, no-slug %v; want all three removed",
				vm.DidRemove(), task.DidRemove(), noSlug.DidRemove())
		}
		for _, name := range []string{task.Name_, noSlug.Name_} {
			if gets[name] != 1 {
				t.Errorf("GetSandbox(%q) calls = %d, want exactly the plan resolution", name, gets[name])
			}
		}
		if gets[purgeVMName] != 2 {
			t.Errorf("GetSandbox(%q) calls = %d, want the plan resolution and the re-read under the lock",
				purgeVMName, gets[purgeVMName])
		}
		release, ok, err := state.TryProjectVMLock(purgeVMKey)
		if err != nil || !ok {
			t.Fatalf("project-VM lock after the purge = (ok %v, %v), want it released", ok, err)
		}
		release()
	})

	t.Run("fails closed on a VM replaced under its name", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		replaced := &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "handle was replaced"}
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped, RemoveErr: replaced}
		plan := purgeVMPlan(t, handle)

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !msb.IsReplaced(err) || !strings.Contains(err.Error(), "replaced by a different sandbox") {
			t.Fatalf("Execute = %v, want the classified replaced refusal", err)
		}
		if handle.DidRemove() {
			t.Error("a replaced handle must not mark the sandbox removed")
		}
	})

	t.Run("keeps destroying the other VMs when one was replaced", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const replacedName = "aaa-1mjusbm3wikhb0-opencode"
		replacedErr := &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "handle was replaced"}
		replaced := &msbtest.MockSandboxHandle{
			Name_:     replacedName,
			Status_:   msb.SandboxStatusStopped,
			RemoveErr: replacedErr,
		}
		other := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				if name == replacedName {
					return replaced, nil
				}
				return other, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{replacedName, purgeVMName}}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !msb.IsReplaced(err) {
			t.Fatalf("Execute = %v, want the classified replaced refusal", err)
		}
		if !other.DidRemove() {
			t.Error("the other VM must still be removed when one was replaced")
		}
		if replaced.DidRemove() {
			t.Error("a replaced handle must not mark the sandbox removed")
		}
	})

	t.Run("keeps destroying the key's other VM after one was already gone", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const legacyName = "agents-sandbox-vm-proj-1mjusbm3wikhb0"
		const plainName = "proj-1mjusbm3wikhb0"
		gone := &msbtest.MockSandboxHandle{Name_: legacyName, Status_: msb.SandboxStatusStopped}
		staying := &msbtest.MockSandboxHandle{Name_: plainName, Status_: msb.SandboxStatusStopped}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				calls++
				if name == legacyName {
					if calls > 2 {
						return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
					}
					return gone, nil
				}
				return staying, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{legacyName, plainName}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !staying.DidRemove() {
			t.Error("the key's surviving VM was not removed after its twin was skipped")
		}
		if gone.DidRemove() {
			t.Error("a VM already gone must not be removed again")
		}
	})
}

// TestExecuteTakesTheProjectVMLocksInSortedOrder pins the stable lock order:
// the keys are sorted before any lock is taken, whatever order the plan's
// handles resolved in, so two purges can never deadlock on each other's locks.
func TestExecuteTakesTheProjectVMLocksInSortedOrder(t *testing.T) {
	ctx := context.Background()
	configpathstest.WithMockConfigPaths(t)

	const aName = "aaa-1mjusbm3wikhb0-opencode"
	const bName = "bbb-1mjusbm3wikhb0-opencode"
	a := &msbtest.MockSandboxHandle{Name_: aName, Status_: msb.SandboxStatusStopped}
	b := &msbtest.MockSandboxHandle{Name_: bName, Status_: msb.SandboxStatusStopped}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{b, a}})
	plan := &RemovalPlan{Sandboxes: []string{bName, aName}}

	var order []string
	orig := lockProjectVM
	lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
		order = append(order, name)
		return state.LockProjectVMForDestroy(key, name, wait, true)
	}
	t.Cleanup(func() { lockProjectVM = orig })

	if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if diff := cmp.Diff([]string{aName, bName}, order); diff != "" {
		t.Errorf("lock order = %v, want the sorted keys %v (-want +got):\n%s", order, []string{aName, bName}, diff)
	}
}

// TestExecuteReleasesTheTakenLocksWhenAnAcquireFails pins the partial-acquire
// cleanup: a failed acquire releases every lock taken before it.
func TestExecuteReleasesTheTakenLocksWhenAnAcquireFails(t *testing.T) {
	ctx := context.Background()
	configpathstest.WithMockConfigPaths(t)

	const aName = "aaa-1mjusbm3wikhb0-opencode"
	const bName = "bbb-1mjusbm3wikhb0-opencode"
	aKey := state.Key{Slug: "aaa-1mjusbm3wikhb0", Agent: "opencode"}
	a := &msbtest.MockSandboxHandle{Name_: aName, Status_: msb.SandboxStatusStopped}
	b := &msbtest.MockSandboxHandle{Name_: bName, Status_: msb.SandboxStatusStopped}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{a, b}})
	plan := &RemovalPlan{Sandboxes: []string{aName, bName}}

	orig := lockProjectVM
	lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
		if key == aKey {
			return state.LockProjectVMForDestroy(key, name, wait, true)
		}
		return nil, errBoom
	}
	t.Cleanup(func() { lockProjectVM = orig })

	err := plan.Execute(ctx, false, false, &termiotest.Mock{})
	if !errors.Is(err, errBoom) {
		t.Fatalf("Execute = %v, want the failed acquire", err)
	}
	release, ok, err := state.TryProjectVMLock(aKey)
	if err != nil || !ok {
		t.Fatalf("first key's lock after the failure = (ok %v, %v), want it released", ok, err)
	}
	release()
}

// TestExecuteDestroyFailureAbortsTheLaterPhases pins the deliberate abort: a VM
// that fails to destroy stops the purge before the images, volumes, state and
// directories, since a surviving VM still uses its image and its home volume.
func TestExecuteDestroyFailureAbortsTheLaterPhases(t *testing.T) {
	ctx := context.Background()
	configpathstest.WithMockConfigPaths(t)

	handle := &msbtest.MockSandboxHandle{
		Name_:     purgeVMName,
		Status_:   msb.SandboxStatusStopped,
		RemoveErr: errBoom,
	}
	const homeVolume = "agents-sandbox-home-1mjusbm3wikhb0"
	client := &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}}
	msbtest.WithMsbMock(t, client)
	plan := &RemovalPlan{Sandboxes: []string{purgeVMName}, Volumes: []string{homeVolume}}

	err := plan.Execute(ctx, false, false, &termiotest.Mock{})
	if !errors.Is(err, errBoom) {
		t.Fatalf("Execute = %v, want the joined destroy failure", err)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("volumes removed = %v, want none: a surviving VM keeps its volume", client.RemovedVolumes)
	}
}

// TestExecuteSweepFailureAbortsBeforeDestroying pins the fail-closed sweep: a
// stale-state failure stops the purge before the destroy phase deletes a VM.
func TestExecuteSweepFailureAbortsBeforeDestroying(t *testing.T) {
	ctx := context.Background()
	configpathstest.WithMockConfigPaths(t)

	handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}})
	plan := &RemovalPlan{
		Slugs:     []string{purgeVMKey.Slug},
		Keys:      []state.Key{purgeVMKey},
		Sandboxes: []string{purgeVMName},
	}
	orig := removeHomeStateInRegion
	calls := 0
	removeHomeStateInRegion = func(*state.DestroyRegion, state.Key, func(*state.HomeState) bool) error {
		calls++
		if calls == 1 {
			return errBoom
		}
		return nil
	}
	t.Cleanup(func() { removeHomeStateInRegion = orig })

	err := plan.Execute(ctx, false, false, &termiotest.Mock{})
	if !errors.Is(err, errBoom) {
		t.Fatalf("Execute = %v, want the sweep failure", err)
	}
	if handle.DidRemove() {
		t.Error("a purge whose sweep failed must not have destroyed the VM")
	}
}

// TestExecuteLocksPlannedKeysWithoutLiveHandles pins the recreation-gap guard
// and the plan-time identity: a planned project VM whose sandbox is gone by
// execution time still yields its key's project-VM lock, so a recreation
// holding it blocks the purge; under the lock the name is looked up again, and
// a sandbox whose ID differs from the one the plan recorded is a replacement
// the purge never confirmed — refused, with force included, and nothing
// deleted.
func TestExecuteLocksPlannedKeysWithoutLiveHandles(t *testing.T) {
	ctx := context.Background()

	t.Run("takes the planned key's lock even when the sandbox is gone", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		var locked []string
		orig := lockProjectVM
		lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
			locked = append(locked, name)
			return state.LockProjectVMForDestroy(key, name, wait, true)
		}
		t.Cleanup(func() { lockProjectVM = orig })
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: purgeVMName}
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}
		ui := &termiotest.Mock{}

		if err := plan.Execute(ctx, false, false, ui); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if diff := cmp.Diff([]string{purgeVMName}, locked, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf(
				"locked = %v, want the planned VM's key locked despite no live handle (-want +got):\n%s",
				locked,
				diff,
			)
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "was already removed") {
			t.Errorf("VerboseCalls = %v, want the already-removed note", ui.VerboseCalls)
		}
	})

	t.Run("refuses a sandbox whose ID differs from the plan", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		replacement := &msbtest.MockSandboxHandle{
			Name_:   purgeVMName,
			ID_:     "replacement-id",
			Status_: msb.SandboxStatusStopped,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{replacement}})
		plan := &RemovalPlan{
			Sandboxes:  []string{purgeVMName},
			sandboxIDs: map[string]string{purgeVMName: "planned-id"},
		}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "was replaced by a different sandbox") {
			t.Fatalf("Execute = %v, want the replaced-sandbox refusal", err)
		}
		if replacement.DidRemove() {
			t.Error("a replacement must not be removed: the plan never confirmed it")
		}
		release, ok, err := state.TryProjectVMLock(purgeVMKey)
		if err != nil || !ok {
			t.Fatalf("project-VM lock after the refusal = (ok %v, %v), want it released", ok, err)
		}
		release()
	})

	t.Run("force does not adopt a replaced sandbox either", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		replacement := &msbtest.MockSandboxHandle{
			Name_:   purgeVMName,
			ID_:     "replacement-id",
			Status_: msb.SandboxStatusStopped,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{replacement}})
		plan := &RemovalPlan{
			Sandboxes:  []string{purgeVMName},
			sandboxIDs: map[string]string{purgeVMName: "planned-id"},
		}

		err := plan.Execute(ctx, true, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "was replaced by a different sandbox") {
			t.Fatalf("Execute(force) = %v, want the replaced-sandbox refusal", err)
		}
		if replacement.DidRemove() {
			t.Error("force must not adopt a replacement the plan never confirmed")
		}
	})

	t.Run("allows a sandbox whose ID matches the plan", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		planned := &msbtest.MockSandboxHandle{
			Name_:   purgeVMName,
			ID_:     "planned-id",
			Status_: msb.SandboxStatusStopped,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{planned}})
		plan := &RemovalPlan{
			Sandboxes:  []string{purgeVMName},
			sandboxIDs: map[string]string{purgeVMName: "planned-id"},
		}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !planned.DidRemove() {
			t.Error("the planned sandbox must be removed when its ID matches the plan")
		}
	})
}

// tryLockHomeFile probes the key's home lock file from outside: true means a
// flock is already held on it — contention, so some region of the process
// holds the home lock.
func tryLockHomeFile(t *testing.T, k state.Key) bool {
	t.Helper()
	name := k.Agent + ".lock"
	if k.Agent == "" {
		name = "legacy.lock"
	}
	path := filepath.Join(configpaths.Get().UserStateDir(), "locks", k.Slug, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open home lock probe %s: %v", path, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// TestExecuteDestroyRegionPins pins the destroy region's wiring that the
// refusal tests do not observe: the sweep runs under the plan's home locks,
// the planned VMs are re-read in the stable key order, a replacement between
// the resolve and the re-read is refused, an unknown ID skips the check, and a
// VM recreated before the locks were taken is destroyed under them.
func TestExecuteDestroyRegionPins(t *testing.T) {
	ctx := context.Background()

	t.Run("sweeps under the home locks of the plan's state keys", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}})
		sweepOnly := state.Key{Slug: purgeVMKey.Slug, Agent: "codex"}
		plan := &RemovalPlan{
			Slugs:     []string{purgeVMKey.Slug},
			Keys:      []state.Key{purgeVMKey, sweepOnly},
			Sandboxes: []string{purgeVMName},
		}
		var held bool
		orig := removeHomeStateInRegion
		removeHomeStateInRegion = func(region *state.DestroyRegion, k state.Key, shouldRemove func(*state.HomeState) bool) error {
			if k == sweepOnly {
				held = tryLockHomeFile(t, k)
			}
			return orig(region, k, shouldRemove)
		}
		t.Cleanup(func() { removeHomeStateInRegion = orig })

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !held {
			t.Error("the sweep must run under the plan key's home lock, held across the whole region")
		}
	})

	t.Run("takes each key's project-VM lock before its home lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}
		orig := lockProjectVM
		lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
			release, err := orig(key, name, wait)
			if err == nil && key == purgeVMKey && tryLockHomeFile(t, key) {
				t.Error("the purge held the home lock before taking the project-VM lock")
			}
			return release, err
		}
		t.Cleanup(func() { lockProjectVM = orig })

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
	})

	t.Run("re-reads the planned VMs in the stable key order", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const legacyName = "agents-sandbox-vm-aaa-1mjusbm3wikhb0"
		const plainName = "aaa-1mjusbm3wikhb0-zzz"
		legacy := &msbtest.MockSandboxHandle{Name_: legacyName, Status_: msb.SandboxStatusStopped}
		plain := &msbtest.MockSandboxHandle{Name_: plainName, Status_: msb.SandboxStatusStopped}
		var reads []string
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, name string) (msb.SandboxHandle, error) {
				reads = append(reads, name)
				if name == legacyName {
					return legacy, nil
				}
				return plain, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{plainName, legacyName}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		want := []string{legacyName, plainName}
		rereads := reads[len(reads)/2:]
		if diff := cmp.Diff(want, rereads); diff != "" {
			t.Errorf(
				"re-read order = %v, want the stable key order %v, not the plan's name order (-want +got):\n%s",
				rereads,
				want,
				diff,
			)
		}
	})

	t.Run("refuses a sandbox replaced between the resolve and the re-read", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		resolved := &msbtest.MockSandboxHandle{
			Name_: purgeVMName, ID_: "resolved-id", Status_: msb.SandboxStatusStopped,
		}
		replacement := &msbtest.MockSandboxHandle{
			Name_: purgeVMName, ID_: "replacement-id", Status_: msb.SandboxStatusStopped,
		}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return resolved, nil
				}
				return replacement, nil
			},
		})
		plan := &RemovalPlan{
			Sandboxes:  []string{purgeVMName},
			sandboxIDs: map[string]string{purgeVMName: "resolved-id"},
		}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "was replaced by a different sandbox") {
			t.Fatalf("Execute = %v, want the replaced-sandbox refusal", err)
		}
		if resolved.DidRemove() || replacement.DidRemove() {
			t.Error("nothing may be destroyed when the name changed hands under the purge")
		}
	})

	t.Run("skips the ID check when no ID is known", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		resolved := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		live := &msbtest.MockSandboxHandle{Name_: purgeVMName, ID_: "live-id", Status_: msb.SandboxStatusStopped}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return resolved, nil
				}
				return live, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !resolved.DidRemove() {
			t.Error("the destroy must go through the resolved handle when no planned ID is known")
		}
	})

	t.Run("destroys a VM recreated before the locks were taken", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		recreated := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
		calls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: purgeVMName}
				}
				return recreated, nil
			},
		})
		plan := &RemovalPlan{Sandboxes: []string{purgeVMName}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !recreated.DidRemove() {
			t.Error("a VM recreated before the locks were taken must be destroyed under them")
		}
	})
}

// TestPlanRemovalRecordsThePlannedSandboxIDs pins the plan-time identity: the
// IDs recorded when the plan was built reach Execute, so a sandbox replaced
// under its name while the confirmation prompt was open is refused instead of
// adopted.
func TestPlanRemovalRecordsThePlannedSandboxIDs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	seedHomeState(purgeVMKey, state.HomeState{})
	planned := &msbtest.MockSandboxHandle{
		Name_: purgeVMName, ID_: "planned-id", Status_: msb.SandboxStatusStopped,
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{planned}})
	plan, err := PlanRemoval(context.Background(), []string{purgeVMKey.Slug}, "", &ui)
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}

	replacement := &msbtest.MockSandboxHandle{
		Name_: purgeVMName, ID_: "replacement-id", Status_: msb.SandboxStatusStopped,
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{replacement}})

	err = plan.Execute(context.Background(), false, false, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "was replaced by a different sandbox") {
		t.Fatalf("Execute = %v, want the replaced-sandbox refusal", err)
	}
	if replacement.DidRemove() {
		t.Error("a replacement must not be removed: only the plan-time ID knows it was never confirmed")
	}
}

// TestExecuteKeepsPlannedProjectVMsOnTheLockedPath pins the plan-time
// classification: a sandbox the plan recorded as a project VM stays on the
// locked destroy path even when its runtime config cannot be read and its
// name alone would parse as a task sandbox, so a config-read failure can
// never move a planned VM onto the unlocked task path.
func TestExecuteKeepsPlannedProjectVMsOnTheLockedPath(t *testing.T) {
	ctx := context.Background()
	// A folder literally named with the legacy task prefix parses as a task
	// sandbox, so the name-only fallback would drop the planned VM from the
	// refs and remove it without the project-VM lock.
	unreadableName := naming.LegacyTaskPrefix + "x-1mjusbm3wikhb0-opencode"
	planIdentity := naming.ArtifactInfo{Slug: purgeVMKey.Slug, Agent: purgeVMKey.Agent}
	configErr := errors.New("config read boom")

	planWithUnreadableConfig := func(t *testing.T) (*RemovalPlan, *msbtest.MockSandboxHandle) {
		t.Helper()
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{
			Name_:     unreadableName,
			Status_:   msb.SandboxStatusStopped,
			ConfigErr: configErr,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}})
		plan := &RemovalPlan{
			Sandboxes: []string{unreadableName},
			sandboxIdentities: map[string]naming.ArtifactInfo{
				unreadableName: planIdentity,
			},
		}
		return plan, handle
	}

	t.Run("destroys under the plan-time key", func(t *testing.T) {
		plan, handle := planWithUnreadableConfig(t)
		var locked []state.Key
		orig := lockProjectVM
		lockProjectVM = func(key state.Key, name string, wait bool) (func(), error) {
			locked = append(locked, key)
			return orig(key, name, wait)
		}
		t.Cleanup(func() { lockProjectVM = orig })

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !handle.DidRemove() {
			t.Error("the planned project VM was not removed")
		}
		if diff := cmp.Diff([]state.Key{purgeVMKey}, locked, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf(
				"locked keys = %v, want the plan-time key %v, not a key re-derived from the unreadable runtime config (-want +got):\n%s",
				locked,
				purgeVMKey,
				diff,
			)
		}
	})

	t.Run("refuses on a contended plan-time key", func(t *testing.T) {
		plan, handle := planWithUnreadableConfig(t)
		release, err := state.AcquireProjectVMLock(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()

		err = plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "is in use") {
			t.Fatalf("Execute = %v, want the project-VM lock contention refusal", err)
		}
		if handle.DidRemove() {
			t.Error("a planned project VM must not be removed while its plan-time key's lock is held elsewhere")
		}
	})
}

// TestExecuteFallsBackToTheResolvedHandleLabels pins the execution-time
// classification for plans built without recorded identities: the resolved
// handle's labels decide the key and kind, whatever the name alone parses to.
func TestExecuteFallsBackToTheResolvedHandleLabels(t *testing.T) {
	ctx := context.Background()
	configpathstest.WithMockConfigPaths(t)
	// The name parses as a task sandbox, so only the labels keep the VM on
	// the locked project path.
	name := naming.LegacyTaskPrefix + "x-1mjusbm3wikhb0-opencode"
	handle := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "plan-id",
		Status_: msb.SandboxStatusStopped,
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelSlug:  purgeVMKey.Slug,
			naming.LabelAgent: purgeVMKey.Agent,
		}},
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{handle}})
	plan := &RemovalPlan{Sandboxes: []string{name}}

	var locked []state.Key
	orig := lockProjectVM
	lockProjectVM = func(key state.Key, lockName string, wait bool) (func(), error) {
		locked = append(locked, key)
		return orig(key, lockName, wait)
	}
	t.Cleanup(func() { lockProjectVM = orig })

	if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !handle.DidRemove() {
		t.Error("the labeled project VM was not removed")
	}
	if diff := cmp.Diff([]state.Key{purgeVMKey}, locked, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("locked keys = %v, want the labels' key %v (-want +got):\n%s", locked, purgeVMKey, diff)
	}
}

// TestExecuteGuardsKeysAndReplacements pins what the purge refuses or locks
// beyond the listed project VMs.
func TestExecuteGuardsKeysAndReplacements(t *testing.T) {
	ctx := context.Background()
	const imageRef = "planned-image"
	countingImageRemovals := func(removed *int) func(context.Context, string, bool) error {
		return func(context.Context, string, bool) error {
			*removed++
			return nil
		}
	}

	t.Run("a creation for a key without a sandbox fails the purge", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		removed := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{ImageRemoveFn: countingImageRemovals(&removed)})
		release, err := state.AcquireProjectVMLock(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()
		plan := &RemovalPlan{Keys: []state.Key{purgeVMKey}, Images: []string{imageRef}}

		err = plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), purgeVMName+" is in use") {
			t.Fatalf("Execute = %v, want the in-use refusal", err)
		}
		if removed != 0 {
			t.Error("the runner image must survive a refused purge")
		}
	})

	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("refuses a VM recreated under another name, force=%v", force), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			removed := 0
			recreated := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusStopped}
			msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
				Sandboxes:     []msb.SandboxHandle{recreated},
				ImageRemoveFn: countingImageRemovals(&removed),
			})
			plan := &RemovalPlan{
				Keys:      []state.Key{purgeVMKey},
				Sandboxes: []string{naming.LegacyVMPrefix + purgeVMName},
				Images:    []string{imageRef},
				scope:     purgeScope{slugs: slugSetOf([]string{purgeVMKey.Slug})},
			}

			err := plan.Execute(ctx, force, false, &termiotest.Mock{})
			if err == nil || !strings.Contains(err.Error(), "appeared while the purge was being confirmed") {
				t.Fatalf("Execute = %v, want the unplanned-VM refusal", err)
			}
			if recreated.DidRemove() || removed != 0 {
				t.Error("a refused purge must delete nothing")
			}
		})
	}

	t.Run("refuses a replaced task sandbox", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		name := "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729"
		task := &msbtest.MockSandboxHandle{Name_: name, ID_: "replacement-id", Status_: msb.SandboxStatusStopped}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{task}})
		plan := &RemovalPlan{Sandboxes: []string{name}, sandboxIDs: map[string]string{name: "planned-id"}}

		err := plan.Execute(ctx, true, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "was replaced by a different sandbox") {
			t.Fatalf("Execute = %v, want the replaced-sandbox refusal", err)
		}
		if task.DidRemove() {
			t.Error("a replacement must not be removed")
		}
	})

	t.Run("bounds the stop made under the locks", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: purgeVMName, Status_: msb.SandboxStatusRunning}
		plan := purgeVMPlan(t, handle)

		if err := plan.Execute(ctx, true, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if handle.StopOptions.Timeout != options.SandboxStopTimeout {
			t.Errorf("Stop timeout = %v, want %v", handle.StopOptions.Timeout, options.SandboxStopTimeout)
		}
	})
}

// TestExecuteRefusesUnplannedProjectVMs pins what the unplanned-VM check refuses
// and what it leaves alone.
func TestExecuteRefusesUnplannedProjectVMs(t *testing.T) {
	ctx := context.Background()
	scope := purgeScope{slugs: slugSetOf([]string{purgeVMKey.Slug})}

	t.Run("fails when the sandboxes cannot be listed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{ListSandboxesErr: errBoom})

		err := (&RemovalPlan{scope: scope}).Execute(ctx, false, false, &termiotest.Mock{})
		if !errors.Is(err, errBoom) {
			t.Fatalf("Execute = %v, want the list failure", err)
		}
	})

	t.Run("refuses an unplanned sandbox whose key cannot be determined", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		unreadable := &msbtest.MockSandboxHandle{
			Name_:     "agents-sandbox-task-x-1mjusbm3wikhb0-opencode",
			Status_:   msb.SandboxStatusStopped,
			ConfigErr: errBoom,
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{unreadable}})

		err := (&RemovalPlan{scope: scope}).Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), "does not pin down its project key") {
			t.Fatalf("Execute = %v, want the unreadable-labels refusal", err)
		}
	})

	stoppedVM := func(name string) *msbtest.MockSandboxHandle {
		return &msbtest.MockSandboxHandle{Name_: name, Status_: msb.SandboxStatusStopped}
	}

	t.Run("finds an unplanned VM behind listed and ignored sandboxes", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		listed := naming.LegacyVMPrefix + purgeVMName
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{
			stoppedVM(listed),
			stoppedVM("other-1mjusbm3wikhb0-opencode"),
			stoppedVM(purgeVMName),
		}})
		plan := &RemovalPlan{Sandboxes: []string{listed}, scope: scope}

		err := plan.Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), purgeVMName+" appeared") {
			t.Fatalf("Execute = %v, want the unplanned-VM refusal", err)
		}
	})

	t.Run("ignores sandboxes whose labels or name settle another owner", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		unreadable := stoppedVM("other-1mjusbm3wikhb0-opencode")
		unreadable.ConfigErr = errBoom
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{
			unreadable,
			// ambiguous by name, settled by readable labels
			stoppedVM("agents-sandbox-vm-x-1mjusbm3wikhb0-opencode"),
			// no launcher slug hash: not owned, whatever the scope says
			stoppedVM("proj-opencode"),
		}})
		plan := &RemovalPlan{scope: purgeScope{slugs: slugSetOf([]string{purgeVMKey.Slug, "proj"})}}

		if err := plan.Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
	})

	t.Run("names the planned VM when its key is locked", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		listed := naming.LegacyVMPrefix + purgeVMName
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{stoppedVM(listed)}})
		release, err := state.AcquireProjectVMLock(purgeVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()

		err = (&RemovalPlan{Sandboxes: []string{listed}}).Execute(ctx, false, false, &termiotest.Mock{})
		if err == nil || !strings.Contains(err.Error(), listed+" is in use") {
			t.Fatalf("Execute = %v, want the in-use refusal naming %s", err, listed)
		}
	})

	t.Run("ignores another project's sandbox and a task sandbox", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{
			&msbtest.MockSandboxHandle{Name_: "other-1mjusbm3wikhb0-opencode", Status_: msb.SandboxStatusStopped},
			&msbtest.MockSandboxHandle{Name_: purgeVMName + "-1729", Status_: msb.SandboxStatusStopped},
		}})

		if err := (&RemovalPlan{scope: scope}).Execute(ctx, false, false, &termiotest.Mock{}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
	})
}

// TestPlanVolumesAddsInScopeOwnerKey pins that an in-scope state key that
// references a volume under another name is planned even when the volume's name
// parses out of the scope.
func TestPlanVolumesAddsInScopeOwnerKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const legacyVolume = "agents-sandbox-home-legacyslug-20260101T000000"
	key := state.Key{Slug: "checkout", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{HomeVolume: legacyVolume}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: legacyVolume}},
	})
	ui := termiotest.NewTestMock(t)
	added := map[state.Key]struct{}{}
	volumes, err := planVolumes(
		context.Background(),
		msb.Get(),
		purgeScope{slugs: map[string]struct{}{"checkout": {}}, agent: "opencode"},
		&state.RootState{},
		func(k state.Key) { added[k] = struct{}{} },
		&ui,
	)
	if err != nil {
		t.Fatalf("planVolumes: %v", err)
	}
	if _, ok := volumes[legacyVolume]; !ok {
		t.Fatalf("volumes = %v, want %q planned", volumes, legacyVolume)
	}
	if _, ok := added[key]; !ok {
		t.Errorf("added keys = %v, want in-scope owner key %v", added, key)
	}
}

// TestPlanVolumesRefusesOutsideOwnerOfSameVolume pins that an outside adoption
// claim on a volume an in-scope state key also references blocks the removal.
func TestPlanVolumesRefusesOutsideOwnerOfSameVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const volumeName = "agents-sandbox-home-shared-20260101T000000"
	key := state.Key{Slug: "checkout", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{HomeVolume: volumeName}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"legacy/opencode": {CheckoutSlug: "other", Volume: volumeName},
		},
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: volumeName}},
	})
	ui := termiotest.NewTestMock(t)
	volumes, err := planVolumes(
		context.Background(),
		msb.Get(),
		purgeScope{slugs: map[string]struct{}{"checkout": {}}},
		root,
		func(state.Key) {},
		&ui,
	)
	if err != nil {
		t.Fatalf("planVolumes: %v", err)
	}
	if _, ok := volumes[volumeName]; ok {
		t.Fatalf("volumes = %v, want %q refused while another owner names it", volumes, volumeName)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "still owned by another project") {
		t.Errorf("WarnCalls = %v, want outside-owner warning", ui.WarnCalls)
	}
}

// TestPlanVolumesNeverAttributesForeignVolumeToEmptySlug pins that a foreign
// volume name parses to no slug and is never owned, even if the scope happens to
// contain an empty slug.
func TestPlanVolumesNeverAttributesForeignVolumeToEmptySlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "user-data"}},
	}
	added := map[state.Key]struct{}{}
	volumes, err := planVolumes(
		context.Background(),
		client,
		purgeScope{slugs: map[string]struct{}{"": {}}},
		&state.RootState{},
		func(k state.Key) { added[k] = struct{}{} },
		&ui,
	)
	if err != nil {
		t.Fatalf("planVolumes: %v", err)
	}
	if len(volumes) != 0 {
		t.Errorf("volumes = %v, want none for a foreign volume name", volumes)
	}
	if len(added) != 0 {
		t.Errorf("added keys = %v, want none for a foreign volume name", added)
	}
}

// TestBlockedClaimVolumes pins the execution-time claim guard: a plan claim
// whose current volume also has an outside owner is blocked, while an absent or
// volume-less claim blocks nothing.
func TestBlockedClaimVolumes(t *testing.T) {
	const blockedVolume = "blocked-volume"
	root := &state.RootState{
		AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
			"legacy/opencode": {CheckoutSlug: "checkout", Volume: blockedVolume},
			"empty/opencode":  {CheckoutSlug: "checkout", Volume: ""},
		},
	}
	ownership := volume.NewVolumeOwnership(map[string][]state.Key{
		blockedVolume: {{Slug: "other", Agent: "opencode"}},
	}, nil, root)
	blocked := blockedClaimVolumes(
		ownership,
		volume.Scope{Slugs: map[string]struct{}{"checkout": {}}},
		[]volume.AdoptionClaim{
			{Slug: "legacy", Agent: "opencode"},
			{Slug: "missing", Agent: "opencode"},
			{Slug: "empty", Agent: "opencode"},
		},
		root,
	)
	if len(blocked) != 1 {
		t.Fatalf("blocked = %v, want only %q", blocked, blockedVolume)
	}
	if _, ok := blocked[blockedVolume]; !ok {
		t.Errorf("blocked = %v, want %q", blocked, blockedVolume)
	}
}

// TestRemoveUnblockedVolumes pins the volume-removal loop: an externally owned
// volume is skipped with a warning while later volumes still remove, and a
// failed removal warns, joins the error, and continues to the next volume.
func TestRemoveUnblockedVolumes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopeView := volume.Scope{Slugs: map[string]struct{}{"checkout": {}}}

	t.Run("continues after an externally owned volume", func(t *testing.T) {
		root := &state.RootState{
			AdoptedHomeVolumes: map[string]state.AdoptedHomeVolume{
				"legacy/opencode": {CheckoutSlug: "other", Volume: "blocked"},
			},
		}
		ownership := volume.NewVolumeOwnership(nil, nil, root)
		var attempted []string
		client := &msbtest.MockMsbClient{
			RemoveVolumeFn: func(_ context.Context, name string) error {
				attempted = append(attempted, name)
				return nil
			},
		}
		ui := &termiotest.Mock{}
		plan := &RemovalPlan{Volumes: []string{"blocked", "free"}}

		removed, errs := plan.removeUnblockedVolumes(
			context.Background(), client, ownership, scopeView, ui, nil,
		)
		if len(errs) != 0 {
			t.Fatalf("errs = %v, want none", errs)
		}
		if diff := cmp.Diff([]string{"free"}, attempted, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("attempted removals = %v, want only the unblocked volume (-want +got):\n%s", attempted, diff)
		}
		if _, ok := removed["free"]; !ok || len(removed) != 1 {
			t.Errorf("removed = %v, want only free", removed)
		}
		if !slices.ContainsFunc(ui.WarnCalls, func(s string) bool {
			return strings.Contains(s, "adopted by another project")
		}) {
			t.Errorf("WarnCalls = %v, want the adoption refusal warning", ui.WarnCalls)
		}
	})

	t.Run("warns joins failure and continues", func(t *testing.T) {
		ownership := volume.NewVolumeOwnership(nil, nil, nil)
		var removedCalls []string
		client := &msbtest.MockMsbClient{
			RemoveVolumeFn: func(_ context.Context, name string) error {
				if name == "bad" {
					return errBoom
				}
				removedCalls = append(removedCalls, name)
				return nil
			},
		}
		ui := &termiotest.Mock{}
		plan := &RemovalPlan{Volumes: []string{"bad", "good"}}

		removed, errs := plan.removeUnblockedVolumes(
			context.Background(), client, ownership, scopeView, ui, nil,
		)
		if len(errs) != 1 || !errors.Is(errs[0], errBoom) {
			t.Fatalf("errs = %v, want the joined removal failure", errs)
		}
		if diff := cmp.Diff([]string{"good"}, removedCalls, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf(
				"successful removals = %v, want the next volume still removed (-want +got):\n%s",
				removedCalls,
				diff,
			)
		}
		if _, ok := removed["good"]; !ok || len(removed) != 1 {
			t.Errorf("removed = %v, want only good", removed)
		}
		if !slices.ContainsFunc(ui.WarnCalls, func(s string) bool {
			return strings.Contains(s, "failed to remove home volume bad")
		}) {
			t.Errorf("WarnCalls = %v, want the failed-removal warning", ui.WarnCalls)
		}
	})
}
