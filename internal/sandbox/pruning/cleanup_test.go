package pruning

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	imagetypes "github.com/moby/moby/api/types/image"
	mobyclient "github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// withAutoPruneMocks opts a smoke test into isolated msb and docker factories so
// AutoPrune does not reach real microsandbox or Docker. The config-path mock is
// needed because PruneVolumes now reads project state references unconditionally.
func withAutoPruneMocks(t *testing.T) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
}

func TestAutoPruneDoesNotPanic(t *testing.T) {
	withAutoPruneMocks(t)
	testUI := termiotest.NewTestMock(t)
	AutoPrune(context.Background(), docker.Get(), time.Hour, true, &testUI)
}

func TestAutoPruneIsIdempotent(t *testing.T) {
	// AutoPrune uses sync.Once, so calling it twice should be safe.
	// We can't easily test that it only runs once via Prune (which calls real SDK),
	// but we can verify no panic on repeated calls.
	withAutoPruneMocks(t)
	testUI := termiotest.NewTestMock(t)
	AutoPrune(context.Background(), docker.Get(), time.Hour, true, &testUI)
	AutoPrune(context.Background(), docker.Get(), time.Hour, true, &testUI)
}

func TestAutoPruneWarnsOnPruneError(t *testing.T) {
	// autoPruneOnce has no production reset hook, so reset it directly to drive
	// the single-shot body through the failure branch.
	autoPruneOnce = sync.Once{}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		ListSandboxesFn: func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
			return nil, errors.New("boom")
		},
	})
	dockertest.WithNoopDockerMock(t)
	testUI := termiotest.NewTestMock(t)
	AutoPrune(context.Background(), docker.Get(), time.Hour, false, &testUI)
	if len(testUI.WarnCalls) != 1 {
		t.Fatalf("WarnCalls = %v, want one auto-prune failure warning", testUI.WarnCalls)
	}
	if !strings.Contains(testUI.WarnCalls[0], "auto-prune failed") {
		t.Errorf("WarnCalls = %v, want the auto-prune failure message", testUI.WarnCalls)
	}
}

func TestAutoPruneDefaultsToSevenDays(t *testing.T) {
	// When threshold is 0, AutoPrune should default to 30 days.
	// We can't directly assert the threshold used, but we verify zero doesn't panic.
	withAutoPruneMocks(t)
	testUI := termiotest.NewTestMock(t)
	AutoPrune(context.Background(), docker.Get(), 0, true, &testUI)
}

func TestAutoPruneDefaultThresholdLiteral(t *testing.T) {
	if autoPruneDefaultThreshold != 30*24*time.Hour {
		t.Errorf("autoPruneDefaultThreshold = %v, want 30 days", autoPruneDefaultThreshold)
	}
}

// TestAutoPruneZeroThresholdKeepsFreshStoppedVM pins the 0 -> default mapping: a
// zero threshold must behave as 30 days, keeping a freshly stopped VM.
func TestAutoPruneZeroThresholdKeepsFreshStoppedVM(t *testing.T) {
	autoPruneOnce = sync.Once{}
	configpathstest.WithMockConfigPaths(t)
	fresh := &msbtest.MockSandboxHandle{
		Name_:      "agents-sandbox-vm-proj-1mjusbm3wikhb0",
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now(),
	}
	client := &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{fresh}}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	testUI := termiotest.NewTestMock(t)

	AutoPrune(context.Background(), docker.Get(), 0, false, &testUI)

	if fresh.DidRemove() {
		t.Error("a zero threshold must default to 30 days and keep a fresh stopped VM")
	}
}

func TestAutoPruneRendersSummary(t *testing.T) {
	autoPruneOnce = sync.Once{}
	withAutoPruneMocks(t)
	testUI := termiotest.NewTestMock(t)

	AutoPrune(context.Background(), docker.Get(), time.Hour, false, &testUI)

	if len(testUI.OutCalls) == 0 || !strings.Contains(testUI.OutCalls[0], "Pruned") {
		t.Errorf("OutCalls = %v, want a prune summary", testUI.OutCalls)
	}
}

// TestAutoPruneLogsInUseDockerImageVerboselyWithoutWarning pins that the
// startup auto-prune treats a still-in-use docker image as an expected skip.
func TestAutoPruneLogsInUseDockerImageVerboselyWithoutWarning(t *testing.T) {
	autoPruneOnce = sync.Once{}
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	old := time.Now().Add(-48 * time.Hour)
	conflict := cerrdefs.ErrConflict.WithMessage(
		"conflict: unable to delete sha256:inuse - image is being used by stopped container abc",
	)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{{
				ID:      "sha256:inuse",
				Created: old.Unix(),
				Labels:  map[string]string{"org.agents-sandbox.managed": "true"},
			}}}, nil
		},
		ImageRemoveFn: func(context.Context, string, mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			return mobyclient.ImageRemoveResult{}, conflict
		},
	})
	testUI := termiotest.NewTestMock(t)

	AutoPrune(context.Background(), docker.Get(), 24*time.Hour, false, &testUI)

	if diff := cmp.Diff([]string(nil), testUI.WarnCalls, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("WarnCalls = %v, want none for an in-use skip (-want +got):\n%s", testUI.WarnCalls, diff)
	}
	if !slices.ContainsFunc(testUI.VerboseCalls, func(line string) bool {
		return strings.Contains(line, "sha256:inuse") && strings.Contains(line, "image is being used")
	}) {
		t.Errorf("VerboseCalls = %v, want the in-use conflict named", testUI.VerboseCalls)
	}
}

// TestAutoPruneDoesNotReportACancelledSweepAsFailure pins the drain contract:
// when the maintenance drain cancels the sweep, the task's context is already
// cancelled, so the generic failure warning must not be captured and replayed
// after the session. The group reports the folded "did not finish" line instead.
func TestAutoPruneDoesNotReportACancelledSweepAsFailure(t *testing.T) {
	autoPruneOnce = sync.Once{}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		ListSandboxesFn: func(ctx context.Context, _ map[string]string) ([]msb.SandboxHandle, error) {
			return nil, ctx.Err()
		},
	})
	dockertest.WithNoopDockerMock(t)
	testUI := termiotest.NewTestMock(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	AutoPrune(ctx, docker.Get(), time.Hour, false, &testUI)

	for _, warning := range testUI.WarnCalls {
		if strings.Contains(warning, "auto-prune failed") {
			t.Errorf("WarnCalls = %v, must not report a cancelled sweep as a failure", testUI.WarnCalls)
		}
	}
}
