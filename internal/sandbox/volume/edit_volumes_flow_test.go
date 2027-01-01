package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/loginshell"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

func TestCmdEdit_LoadImageFails(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	dockertest.WithDefaultErrorDockerMock(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "load runner image") || errors.Unwrap(err) == nil {
		t.Fatalf("expected load runner image error, got: %v", err)
	}
}

func TestCmdEdit_DestroyFailureWarns(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	mock.CreateSandboxFn = func(_ context.Context, name string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		if len(spec.Mounts) == 2 {
			return &msbtest.MockSandbox{Name_: name, DestroyErr: errors.New("destroy failed")}, nil
		}
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	var warned bool
	for _, c := range ui.WarnCalls {
		if strings.Contains(c, "failed to destroy edit sandbox") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("expected an edit destroy-failure warning, got %v", ui.WarnCalls)
	}
}

func TestCmdEdit_LoadImageFailsInMain(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	loadCalls := 0
	mock.ImageLoadFn = func(_ context.Context, _ string, _ io.Reader) error {
		loadCalls++
		if loadCalls == 2 {
			return errors.New("image load failed")
		}
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "load runner image") || errors.Unwrap(err) == nil {
		t.Fatalf("expected load runner image error, got: %v", err)
	}
}

func TestCmdEdit_DryRun(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		true,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ui.InfoCalls) != 1 {
		t.Fatalf("expected 1 Info call, got %d: %v", len(ui.InfoCalls), ui.InfoCalls)
	}
	if !strings.Contains(ui.InfoCalls[0], "dry-run") {
		t.Errorf("unexpected dry-run message: %q", ui.InfoCalls[0])
	}
	if !strings.Contains(ui.InfoCalls[0], "alongside") {
		t.Errorf("expected 'alongside' in message: %q", ui.InfoCalls[0])
	}
}

type lockCheckingAttachSandbox struct {
	*msbtest.MockSandbox

	onAttach func(context.Context) (int, error)
}

func (s *lockCheckingAttachSandbox) Attach(ctx context.Context, _ string, _ ...string) (int, error) {
	return s.onAttach(ctx)
}

func TestCmdEditHoldsHomeVolumeWriteLockDuringSession(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editLock", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	sessionChecked := false
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return &lockCheckingAttachSandbox{
			MockSandbox: &msbtest.MockSandbox{},
			onAttach: func(ctx context.Context) (int, error) {
				_, lockErr := acquireHomeVolumeWriteLock(ctx, "old-vol", nil)
				if lockErr == nil {
					t.Error("edit session ran without holding the source volume write lock")
				} else if !strings.Contains(lockErr.Error(), "already held") {
					t.Errorf("source volume lock error = %v, want held by the edit session", lockErr)
				}
				release, ok, probeErr := state.TryProjectVMLock(k)
				if probeErr != nil {
					t.Errorf("probe project-VM lock: %v", probeErr)
				} else if ok {
					release()
					t.Error("edit session ran without holding the project-VM lifecycle lock")
				}
				sessionChecked = true
				return 0, nil
			},
		}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if !sessionChecked {
		t.Fatal("edit session did not run")
	}
	release, lockErr := acquireHomeVolumeWriteLock(context.Background(), "old-vol", nil)
	if lockErr != nil {
		t.Fatalf("source volume lock still held after CmdEdit: %v", lockErr)
	}
	release()
	projectRelease, ok, projectLockErr := state.TryProjectVMLock(k)
	if projectLockErr != nil {
		t.Fatalf("source project-VM lock probe after CmdEdit: %v", projectLockErr)
	}
	if !ok {
		t.Fatal("project-VM lifecycle lock still held after CmdEdit")
	}
	projectRelease()
}

func TestCmdEditSelectingAnotherSlugsVolumeWaitsOnVolumeWriteLock(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-selectShared", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "own-vol", ImageDigest: "sha256:abc"})

	release, err := acquireHomeVolumeWriteLock(context.Background(), "shared-vol", nil)
	if err != nil {
		t.Fatalf("acquireHomeVolumeWriteLock: %v", err)
	}
	defer release()

	err = CmdEdit(context.Background(), docker.Get(), k, "shared-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), `start volume edit on "shared-vol"`) {
		t.Fatalf("CmdEdit error = %v, want the held per-volume lock refusal", err)
	}
	if !strings.Contains(err.Error(), "already held") {
		t.Errorf("CmdEdit error = %v, want held-lock cause", err)
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none while the volume lock is held", mock.CreatedSandboxes)
	}
}

func TestAcquireWritableSourceLeaseProjectLockWaitIsCancellable(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-cancelLock", Agent: "opencode"}

	held, err := state.AcquireProjectVMLock(k)
	if err != nil {
		t.Fatalf("AcquireProjectVMLock: %v", err)
	}
	heldReleased := false
	t.Cleanup(func() {
		if !heldReleased {
			held()
		}
	})
	volumeLockAttempted := false
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	acquireVolumeWriteLock = func(
		context.Context, string, func(),
	) (func(), error) {
		volumeLockAttempted = true
		return func() {}, nil
	}

	contended := make(chan struct{}, 1)
	previousHook := hostlock.SetWaitAttemptHookForTest(func() {
		select {
		case contended <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { hostlock.SetWaitAttemptHookForTest(previousHook) })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		lease, leaseErr := acquireWritableSourceLease(
			ctx, mock, k, "", "old-vol",
			func() (*state.HomeState, error) {
				return &state.HomeState{HomeVolume: "old-vol"}, nil
			},
			false, ui,
		)
		if leaseErr == nil {
			lease.release()
		}
		result <- leaseErr
	}()
	select {
	case <-contended:
	case <-time.After(2 * time.Second):
		t.Fatal("the waiter never reached project-VM lock contention")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireWritableSourceLease error = %v, want context.Canceled", err)
		}
		if !strings.Contains(err.Error(), "acquire project-VM lock for volume edit") {
			t.Errorf("acquireWritableSourceLease error = %v, want it to name the project-VM lock", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling the context did not stop the project-VM lock wait")
	}
	if volumeLockAttempted {
		t.Error("volume write lock was attempted while the project-VM lock was held")
	}

	held()
	heldReleased = true
	release, ok, probeErr := state.TryProjectVMLock(k)
	if probeErr != nil || !ok {
		t.Fatalf("project-VM lock after the cancelled wait = (ok %v, %v), want free", ok, probeErr)
	}
	release()
}

func TestAcquireWritableSourceLeaseTakesProjectLockBeforeVolumeLock(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-lockOrder", Agent: "opencode"}

	var events []string
	originalProject := acquireProjectVMLock
	originalVolume := acquireVolumeWriteLock
	t.Cleanup(func() {
		acquireProjectVMLock = originalProject
		acquireVolumeWriteLock = originalVolume
	})
	acquireProjectVMLock = func(context.Context, state.Key) (func(), error) {
		events = append(events, "project")
		return func() { events = append(events, "release-project") }, nil
	}
	acquireVolumeWriteLock = func(
		context.Context, string, func(),
	) (func(), error) {
		events = append(events, "volume")
		return func() { events = append(events, "release-volume") }, nil
	}

	lease, err := acquireWritableSourceLease(
		context.Background(), mock, k, "", "old-vol",
		func() (*state.HomeState, error) {
			return &state.HomeState{HomeVolume: "old-vol"}, nil
		},
		false, ui,
	)
	if err != nil {
		t.Fatalf("acquireWritableSourceLease: %v", err)
	}
	lease.release()

	want := []string{"project", "volume", "release-volume", "release-project"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("lock events = %v, want %v", events, want)
	}
}

func TestCmdEditRechecksActiveVMUnderProjectVMLock(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-1mjusbm3wikhb0", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	vmName := k.Slug + "-" + k.Agent
	var listCalls int
	var createdVolumes []string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVolumes = append(createdVolumes, name)
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	recheckHeldProjectLock := false
	mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
		listCalls++
		if listCalls == 1 {
			return []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{Name_: vmName, Status_: msb.SandboxStatusStopped},
			}, nil
		}
		release, ok, err := state.TryProjectVMLock(k)
		switch {
		case err != nil:
			t.Errorf("probe project-VM lock during recheck: %v", err)
		case ok:
			release()
		default:
			recheckHeldProjectLock = true
		}
		return []msb.SandboxHandle{
			&msbtest.MockSandboxHandle{Name_: vmName, Status_: msb.SandboxStatusRunning},
		}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "VM still running") {
		t.Fatalf("CmdEdit error = %v, want active VM refusal", err)
	}
	if listCalls < 2 {
		t.Fatalf("ListSandboxes calls = %d, want initial check and recheck", listCalls)
	}
	if !recheckHeldProjectLock {
		t.Error("active VM recheck ran without holding the project-VM lifecycle lock")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want no edit session after the active VM refusal", mock.CreatedSandboxes)
	}
	if len(createdVolumes) != 0 {
		t.Errorf("created volumes = %v, want no replacement after the active VM refusal", createdVolumes)
	}
	release, ok, lockErr := state.TryProjectVMLock(k)
	if lockErr != nil {
		t.Fatalf("project-VM lock probe after refusal: %v", lockErr)
	}
	if !ok {
		t.Fatal("project-VM lifecycle lock still held after the active VM refusal")
	}
	release()
}

func TestCmdEditReportsProjectVMLockFailure(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-lockfail-1mjusbm3wikhb0", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	var createdVolumes []string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVolumes = append(createdVolumes, name)
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	original := acquireProjectVMLock
	t.Cleanup(func() { acquireProjectVMLock = original })
	acquireProjectVMLock = func(context.Context, state.Key) (func(), error) {
		return nil, errors.New("project lock busy")
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "project lock busy") {
		t.Fatalf("CmdEdit error = %v, want project-VM lock failure", err)
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none after project-VM lock failure", mock.CreatedSandboxes)
	}
	if len(createdVolumes) != 0 {
		t.Errorf("created volumes = %v, want none after project-VM lock failure", createdVolumes)
	}
}

func TestCmdEdit_MainPath(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	resolutions := msbtest.WithCountingMsbMock(t, mock)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *resolutions != 1 {
		t.Errorf("msb.Get resolved %d times, want once per CmdEdit", *resolutions)
	}

	// Should have created the home volume
	if len(mock.CreatedSandboxes) == 0 {
		t.Error("expected sandbox creation for edit")
	}
}

func TestCmdEditReusedRetainedReplacementPreservesSeedManifest(t *testing.T) {
	baseManifest := mergeManifest(t, "a")
	baseEncoded := encodedMergeManifest(t, baseManifest)
	theirsManifest := mergeManifest(t, "b")
	theirsManifest.Entries = append(theirsManifest.Entries, mergeTestBOnlyEntry())
	theirsEncoded := encodedMergeManifest(t, theirsManifest)
	for _, tc := range []struct {
		name      string
		manifests map[string]string
		want      string
	}{
		{name: "known seed records image A baseline", manifests: map[string]string{"retained": baseEncoded}, want: baseEncoded},
		{name: "unknown seed records empty baseline", manifests: nil, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-editSeed", Agent: "opencode"}
			const retained = "retained"
			manifests := tc.manifests
			if manifests != nil {
				manifests = map[string]string{retained: tc.manifests["retained"]}
			}
			seedHomeState(k, state.HomeState{
				HomeVolume:                  "recorded-vol",
				ImageDigest:                 "sha256:old",
				RetainedHomeVolumes:         []string{retained},
				RetainedHomeVolumeManifests: manifests,
			})
			mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
			mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
				return nil, errors.New("CreateVolume must not run when the retained replacement is reused")
			}
			mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
				return &msbtest.MockSandbox{}, nil
			}
			refs := useDockerManifest(t, []byte(theirsEncoded), nil)

			err := CmdEdit(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: mergeTestNewDigest},
				false, false, ui,
			)
			if err != nil {
				t.Fatalf("CmdEdit: %v", err)
			}
			if len(*refs) != 0 {
				t.Errorf("manifest reads = %v, want none for a reused replacement", *refs)
			}
			st, readErr := state.ReadState(k)
			if readErr != nil {
				t.Fatalf("ReadState: %v", readErr)
			}
			if st.HomeManifest != tc.want {
				t.Errorf("HomeManifest = %q, want %q", st.HomeManifest, tc.want)
			}
			if st.ImageDigest != mergeTestNewDigest {
				t.Errorf("ImageDigest = %q, want %q", st.ImageDigest, mergeTestNewDigest)
			}
			if len(st.RetainedHomeVolumes) != 0 || len(st.RetainedHomeVolumeManifests) != 0 {
				t.Errorf(
					"retained state = (%v, %v), want both cleared",
					st.RetainedHomeVolumes, st.RetainedHomeVolumeManifests,
				)
			}
		})
	}
}

func mergeTestBOnlyEntry() homemanifest.Entry {
	return homemanifest.Entry{
		Path:          "b-only.txt",
		Kind:          homemanifest.KindFile,
		Mode:          0o644,
		Size:          1,
		MtimeUnixNano: 1,
		Digest:        strings.Repeat("c", 64),
	}
}

func TestCmdEditReusedRetainedReplacementMergesAgainstSeedBaseline(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editSeedMerge", Agent: "opencode"}
	const retained = "retained-seed-merge"
	baseManifest := mergeManifest(t, "a")
	baseEncoded := encodedMergeManifest(t, baseManifest)
	theirsManifest := mergeManifest(t, "b")
	theirsManifest.Entries = append(theirsManifest.Entries, mergeTestBOnlyEntry())
	slices.SortFunc(theirsManifest.Entries, func(a, b homemanifest.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	theirsEncoded := encodedMergeManifest(t, theirsManifest)
	seedHomeState(k, state.HomeState{
		HomeVolume:                  "recorded-vol",
		ImageDigest:                 "sha256:old",
		RetainedHomeVolumes:         []string{retained},
		RetainedHomeVolumeManifests: map[string]string{retained: baseEncoded},
	})
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
	mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
		return nil, errors.New("CreateVolume must not run when the retained replacement is reused")
	}
	mock.ImageInspectFn = func(context.Context, string) (*msb.ImageConfig, error) {
		return &msb.ImageConfig{Digest: mergeTestNewDigest}, nil
	}
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{}, nil
	}
	refs := useDockerManifest(t, []byte(theirsEncoded), nil)
	info := image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: mergeTestNewDigest}

	if err := CmdEdit(context.Background(), docker.Get(), k, "", info, false, false, ui); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if len(*refs) != 0 {
		t.Fatalf("manifest reads during reuse = %v, want none", *refs)
	}

	sandbox := newMergeSandbox()
	sandbox.result = msbtest.NewTestResult(true, 0, "{}", "", nil)
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return sandbox, nil
	}
	vol, err := NewManager(docker.Get()).ApplyHomeAction(
		context.Background(), mock, k, retained, info, ActionKeep, false, ui,
	)
	if err != nil {
		t.Fatalf("keep merge after reuse: %v", err)
	}
	if vol != retained {
		t.Errorf("home volume = %q, want %q", vol, retained)
	}
	if len(sandbox.calls) != 2 {
		t.Fatalf("merge sandbox calls = %d, want home-merge and chown", len(sandbox.calls))
	}
	var request homemanifest.MergeRequest
	if err := json.Unmarshal(sandbox.calls[0].req.StdinBytes, &request); err != nil {
		t.Fatalf("parse merge request: %v", err)
	}
	if request.Base == nil || !reflect.DeepEqual(*request.Base, baseManifest) {
		t.Errorf("merge base = %#v, want image A seed manifest %#v", request.Base, baseManifest)
	}
	if !reflect.DeepEqual(request.Theirs, theirsManifest) {
		t.Errorf("merge theirs = %#v, want image B manifest %#v", request.Theirs, theirsManifest)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeManifest != theirsEncoded {
		t.Errorf("HomeManifest after merge = %q, want %q", st.HomeManifest, theirsEncoded)
	}
}

func TestCmdEditRetainsSeedManifestOnFailedSession(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editRetainedSeed", Agent: "opencode"}
	seedManifest := mergeManifest(t, "a")
	seedEncoded := encodedMergeManifest(t, seedManifest)
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:old"})
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{AttachErr: errors.New("attach dropped")}, nil
	}
	refs := useDockerManifest(t, []byte(seedEncoded), nil)
	info := image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: mergeTestNewDigest}

	err := CmdEdit(context.Background(), docker.Get(), k, "", info, false, false, ui)
	if err == nil {
		t.Fatal("CmdEdit error = nil, want preserved-session error")
	}
	if !strings.Contains(err.Error(), "did not verify a transfer") {
		t.Fatalf("CmdEdit error = %v, want preserved-session error", err)
	}
	if !slices.Contains(*refs, mergeTestNewDigest) {
		t.Errorf("manifest reads = %v, want the seed image %q", *refs, mergeTestNewDigest)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if diff := cmp.Diff([]string{replacement}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(
		map[string]string{replacement: seedEncoded},
		st.RetainedHomeVolumeManifests,
	); diff != "" {
		t.Errorf("RetainedHomeVolumeManifests differs (-want +got):\n%s", diff)
	}
}

func TestCmdEdit_MainFails_RemovesVolume(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	var createdVol string
	var sandboxCount int
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		sandboxCount++
		if sandboxCount == 1 {
			// First call is from PrefillVolume — succeed
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		}
		// Second call is from CmdEdit main — fail
		return nil, errors.New("create edit sandbox failed")
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "create edit sandbox") {
		t.Errorf("unexpected error: %v", err)
	}
	if createdVol == "" {
		t.Fatal("expected new volume to have been created")
	}
	var cleanedUp bool
	for _, v := range mock.RemovedVolumes {
		if v == createdVol {
			cleanedUp = true
		}
	}
	if !cleanedUp {
		t.Errorf("expected new volume %q to be removed on error; removed=%v", createdVol, mock.RemovedVolumes)
	}
}

func TestCmdEdit_UsesResolvedLoginShell(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-editShell"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if sb.AttachCmd != "/usr/bin/zsh" {
		t.Errorf("AttachCmd = %q, want /usr/bin/zsh", sb.AttachCmd)
	}
	if diff := cmp.Diff([]string{"-l"}, sb.AttachArgs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("AttachArgs = %v, want [-l] (-want +got):\n%s", sb.AttachArgs, diff)
	}
}

// TestCmdEditRunsTheStartCheckWithoutVolumes pins the isolation boundary: the
// login-shell start check runs in a sandbox with no volume mounted, so a login
// profile cannot write the source or the replacement before the operator has a
// terminal. The interactive session then runs in a separate sandbox that mounts
// both.
func TestCmdEditRunsTheStartCheckWithoutVolumes(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editProbeIsolation", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	var probeReq msb.ExecRequest
	probeSandbox := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeOut:    msbtest.NewTestResult(true, 0, "", "", nil),
		probeReq:    &probeReq,
	}
	editSandbox := &msbtest.MockSandbox{}
	var probeSpec, editSpec msb.SandboxSpec
	mock.CreateSandboxFn = func(_ context.Context, _ string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		switch len(spec.Mounts) {
		case 0:
			probeSpec = spec
			return probeSandbox, nil
		case 2:
			editSpec = spec
			return editSandbox, nil
		default:
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		}
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if len(probeSpec.Mounts) != 0 {
		t.Errorf("start-check sandbox mounts = %v, want none", probeSpec.Mounts)
	}
	if probeReq.Timeout != 10*time.Second {
		t.Errorf("start-check request on the mount-free sandbox = %+v, want the bounded probe", probeReq)
	}
	for _, target := range []string{srcMount, dstMount} {
		if _, ok := editSpec.Mounts[target]; !ok {
			t.Errorf("edit sandbox mounts = %v, want %s mounted", editSpec.Mounts, target)
		}
	}
	if probeSandbox.AttachCmd != "" {
		t.Errorf(
			"AttachCmd on the start-check sandbox = %q, want the session on the edit sandbox",
			probeSandbox.AttachCmd,
		)
	}
	if editSandbox.AttachCmd != "/bin/sh" {
		t.Errorf("AttachCmd on the edit sandbox = %q, want /bin/sh", editSandbox.AttachCmd)
	}
}

// TestCmdEditFallsBackWhenTheLoginShellIsUnderAMount pins that the edit session
// does not run a shell whose path a volume shadows: the mount-free check sees
// the image's file, while the edit sandbox mounts /src or /dst over it. Such a
// shell falls back to DefaultShell like any other unusable shell. A path with a
// ".." element also falls back, because a volume-provided symlink can resolve it
// into a mount despite the cleaned form.
func TestCmdEditFallsBackWhenTheLoginShellIsUnderAMount(t *testing.T) {
	for _, shell := range []string{
		"/src/bin/sh",
		"/dst/bin/sh",
		"/opt/../src/bin/sh",
		"/src/a/../../opt/bin/sh",
	} {
		t.Run(shell, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-editShellShadow", Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			probe := &scriptedProbeSandbox{
				MockSandbox: &msbtest.MockSandbox{
					FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
						"dev:x:1000:1000::/home/dev:" + shell + "\n",
					)}),
				},
				probeOut: msbtest.NewTestResult(true, 0, "", "", nil),
			}
			mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
				return probe, nil
			}
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}

			if err := CmdEdit(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
				false, false, ui,
			); err != nil {
				t.Fatalf("CmdEdit: %v", err)
			}
			if probe.AttachCmd != loginshell.DefaultShell {
				t.Errorf("AttachCmd = %q, want the fallback %q", probe.AttachCmd, loginshell.DefaultShell)
			}
			if !containsSubstring(ui.VerboseCalls, shell+" resolves beneath a volume mount") {
				t.Errorf("verbose calls = %v, want the mount-shadow fallback reported", ui.VerboseCalls)
			}
		})
	}
}

// TestCmdEditRemovesTheReplacementWhenTheProbeErrors pins that a failed login
// shell start check aborts the edit and removes the replacement. The check runs
// in a sandbox with no volume mounted, so its login profile cannot have written
// either volume and there is no transfer to preserve.
func TestCmdEditRemovesTheReplacementWhenTheProbeErrors(t *testing.T) {
	for _, tt := range []struct {
		name     string
		probeErr error
	}{
		{"timeout", &msbSdk.Error{Kind: msbSdk.ErrExecTimeout, Message: "exec timed out"}},
		{"dropped guest request", &msbSdk.Error{Kind: msbSdk.ErrInternal, Message: "exec failed without an output"}},
		{"transport", errors.New("exec: no such file")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-editProbeErr", Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			probe := &scriptedProbeSandbox{MockSandbox: &msbtest.MockSandbox{}, probeErr: tt.probeErr}
			mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
				return probe, nil
			}
			var createdVol string
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				createdVol = name
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}
			var removed []string
			mock.RemoveVolumeFn = func(_ context.Context, name string) error {
				removed = append(removed, name)
				return nil
			}

			err := CmdEdit(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
				false, false, ui,
			)
			if !errors.Is(err, tt.probeErr) {
				t.Fatalf("CmdEdit error = %v, want it to wrap the probe error %v", err, tt.probeErr)
			}
			if !strings.Contains(err.Error(), "could not start") {
				t.Errorf("CmdEdit error = %v, want the pre-start error", err)
			}
			if createdVol == "" {
				t.Fatal("expected the replacement volume to have been created")
			}
			if !slices.Contains(removed, createdVol) {
				t.Errorf("removed volumes = %v, want the unstarted replacement %q removed", removed, createdVol)
			}
			if probe.AttachCmd != "" {
				t.Errorf("AttachCmd = %q, want no interactive attach after a probe error", probe.AttachCmd)
			}
			if len(ui.SpinnerStopErrors) != 1 || !errors.Is(ui.SpinnerStopErrors[0], tt.probeErr) {
				t.Errorf("spinner stop errors = %v, want one carrying the probe error %v",
					ui.SpinnerStopErrors, tt.probeErr)
			}
			st, readErr := state.ReadState(k)
			if readErr != nil {
				t.Fatalf("ReadState: %v", readErr)
			}
			if st.HomeVolume != "old-vol" {
				t.Errorf("HomeVolume = %q, want the previously recorded old-vol", st.HomeVolume)
			}
			if len(st.RetainedHomeVolumes) != 0 {
				t.Errorf(
					"RetainedHomeVolumes = %v, want none (a pre-start failure removed the replacement)",
					st.RetainedHomeVolumes,
				)
			}
		})
	}
}

// runDroppedEdit runs `volume edit A` while B is recorded with an attach that
// starts and then drops. It pins that the kept replacement A never becomes the
// recorded volume, that the earlier recorded B stays recorded and is never
// removed, and that --rm (rmOld) does not remove the selected source A either:
// the operator may already have moved A's files into the replacement.
func runDroppedEdit(t *testing.T, rmOld bool) {
	t.Helper()
	var removed []string
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editDropped", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{AttachErr: errors.New("attach connection lost")},
		probeOut:    msbtest.NewTestResult(true, 0, "", "", nil),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		rmOld, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "was kept") {
		t.Fatalf("CmdEdit error = %v, want the preserved-session error naming the kept replacement", err)
	}
	if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "attach connection lost") {
		t.Errorf("errors.Unwrap(error) = %v, want the attach failure", cause)
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	if !strings.Contains(err.Error(), replacement) {
		t.Errorf("CmdEdit error = %v, want it to name the kept replacement %q", err, replacement)
	}
	if slices.Contains(removed, replacement) {
		t.Errorf("removed volumes = %v, want the kept replacement %q preserved", removed, replacement)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Fatalf("HomeVolume = %q, want the previously recorded recorded-vol still recorded", st.HomeVolume)
	}
	if diff := cmp.Diff([]string{replacement}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	for _, volume := range []string{"selected-vol", "recorded-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept", removed, volume)
		}
	}
}

// TestCmdEditPreservesTheReplacementWhenTheSessionDrops pins that a failure
// after the edit session started keeps the replacement: the operator may already
// have moved files into it from the selected source, so removing it would
// destroy their only copy. The previously recorded volume stays recorded
// (runDroppedEdit asserts both).
func TestCmdEditPreservesTheReplacementWhenTheSessionDrops(t *testing.T) {
	runDroppedEdit(t, false)
}

// TestCmdEditSkipsRmWhenTheSessionDrops pins that --rm is skipped after a
// dropped session: the preserved replacement holds files the operator moved out
// of the selected source, so removing the source would complete a transfer that
// never committed (runDroppedEdit asserts nothing was removed).
func TestCmdEditSkipsRmWhenTheSessionDrops(t *testing.T) {
	runDroppedEdit(t, true)
}

// TestCmdEditPreservesTheReplacementWhenTheCommitFails pins that a failed state
// write after a completed edit session keeps the replacement: the operator moved
// files into it from the source, so a commit refusal (for example another writer
// changed the recorded home volume) must not delete their only copy. The other
// writer's volume stays recorded, and --rm does not run.
func TestCmdEditPreservesTheReplacementWhenTheCommitFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editCommitFail", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})

	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		attachFn: func(context.Context) (int, error) {
			// Simulate another client changing the recorded home volume
			// while the interactive edit session runs.
			return 0, state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
				cur.HomeVolume = "concurrent-vol"
				return true, nil
			})
		},
		probeOut: msbtest.NewTestResult(true, 0, "", "", nil),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if err == nil {
		t.Fatal("CmdEdit error = nil, want the preserved-commit error")
	}
	if !strings.Contains(err.Error(), "was kept") || !strings.Contains(err.Error(), replacement) {
		t.Errorf("CmdEdit error = %v, want it to name the kept replacement %q", err, replacement)
	}
	if !strings.Contains(err.Error(), "home volume changed concurrently") {
		t.Errorf("CmdEdit error = %v, want it to wrap the commit refusal", err)
	}
	if cause := errors.Unwrap(
		err,
	); cause == nil ||
		!strings.Contains(cause.Error(), "home volume changed concurrently") {
		t.Errorf("errors.Unwrap(error) = %v, want the commit refusal", cause)
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	if slices.Contains(removed, replacement) {
		t.Errorf("removed volumes = %v, want the kept replacement %q preserved", removed, replacement)
	}
	for _, volume := range []string{"selected-vol", "recorded-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept (--rm must not run after a failed commit)", removed, volume)
		}
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "concurrent-vol" {
		t.Errorf("HomeVolume = %q, want the concurrent writer's concurrent-vol preserved", st.HomeVolume)
	}
	if diff := cmp.Diff([]string{replacement}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

// TestCmdEditReusesTheRetainedReplacement pins the retry path of a retained
// replacement (#1043): a retried edit targets the retained volume as the
// session's target instead of minting another deterministic-name replacement,
// its successful commit records it as the project's home ("recovering"), and
// the spent keep record is cleared. The selected source and the recorded
// volume survive until the operator confirms removal.
func TestCmdEditReportsSourceVolumeLockFailure(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editLockFail", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	acquireVolumeWriteLock = func(
		_ context.Context, _ string, onWait func(),
	) (func(), error) {
		if onWait != nil {
			onWait()
		}
		return nil, errors.New("volume busy")
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err == nil {
		t.Fatal("CmdEdit error = nil, want source volume lock failure")
	}
	if !strings.Contains(err.Error(), "start volume edit on") || !strings.Contains(err.Error(), "volume busy") {
		t.Fatalf("CmdEdit error = %v, want source volume lock failure", err)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "waiting for another home-volume operation") {
		t.Errorf("info calls = %v, want the edit wait announcement", ui.InfoCalls)
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none after lock failure", mock.CreatedSandboxes)
	}
}

// TestCmdEditReReadsStateAfterWaitingForLock pins that a queued edit whose
// source and retained plan changed while it waited for the write lock re-reads
// state, re-plans against the new current home, and opens the session against a
// fresh replacement instead of mounting the now-current retained volume as its
// stale destination.
func TestCmdEditReReadsStateAfterWaitingForLock(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-queuedEdit", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-queuedEdit-opencode-20260814T132349"
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:          "old-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}

	originalAcquire := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = originalAcquire })
	var lockVolumes []string
	acquireVolumeWriteLock = func(
		_ context.Context, volume string, _ func(),
	) (func(), error) {
		lockVolumes = append(lockVolumes, volume)
		if len(lockVolumes) == 1 {
			// The edit we queued behind committed the retained volume as home.
			if err := seedHomeState(k, state.HomeState{
				HomeVolume:  retained,
				ImageDigest: "sha256:abc",
			}); err != nil {
				t.Fatalf("update home state: %v", err)
			}
		}
		return func() {}, nil
	}

	var created string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var editMounts map[string]msb.MountConfig
	mock.CreateSandboxFn = func(_ context.Context, _ string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		switch len(spec.Mounts) {
		case 0:
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		case 2:
			editMounts = spec.Mounts
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		default:
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		}
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if diff := cmp.Diff([]string{"old-vol", retained}, lockVolumes); diff != "" {
		t.Errorf("locked volumes differ (-want +got):\n%s", diff)
	}
	if created == "" || created == retained {
		t.Fatalf("created = %q, want a fresh replacement, not the now-current retained volume %q", created, retained)
	}
	if editMounts[srcMount].Named != retained || editMounts[dstMount].Named != created {
		t.Errorf(
			"edit mounts = %+v, want /src=%q and /dst=%q",
			editMounts,
			retained,
			created,
		)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != created {
		t.Errorf("HomeVolume = %q, want the fresh replacement %q", st.HomeVolume, created)
	}
}

func TestCmdEditReusesTheRetainedReplacement(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editReuse", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-editReuse-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
	var mountedTargets []string
	mock.CreateSandboxFn = func(_ context.Context, _ string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		for target := range spec.Mounts {
			mountedTargets = append(mountedTargets, target)
		}
		return &msbtest.MockSandbox{}, nil
	}
	createVolumeCalls := 0
	mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
		createVolumeCalls++
		return nil, errors.New("CreateVolume must not run when the retained replacement is reused")
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit reusing the retained replacement: %v", err)
	}
	if createVolumeCalls != 0 {
		t.Errorf("CreateVolume calls = %d, want 0 (the retained replacement is reused)", createVolumeCalls)
	}
	if slices.Contains(mountedTargets, homeMount) {
		t.Errorf(
			"mounted targets = %v, want the reused retained volume never prefilled or chowned",
			mountedTargets,
		)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "reusing the retained replacement volume") ||
		!strings.Contains(strings.Join(ui.InfoCalls, "\n"), "unchanged") {
		t.Errorf("info calls = %v, want the reuse reported and its files left unchanged", ui.InfoCalls)
	}
	for _, volume := range []string{retained, "recorded-vol", "selected-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept", removed, volume)
		}
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != retained {
		t.Errorf("HomeVolume = %q, want the reused replacement %q recorded", st.HomeVolume, retained)
	}
	if len(st.RetainedHomeVolumes) != 0 {
		t.Errorf(
			"RetainedHomeVolumes = %v, want the keep record spent once the volume is the recorded home",
			st.RetainedHomeVolumes,
		)
	}
}

// TestCmdMigrateAndResetDoNotReuseRetainedReplacement pins that only
// `volume edit` reuses a failed edit's retained replacement: migrate and reset
// create a fresh replacement and leave the retained record protecting the old
// volume.
func TestCmdMigrateAndResetDoNotReuseRetainedReplacement(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(ctx context.Context, k state.Key, info image.ImageInfo, ui EditUI) error
	}{
		{
			"migrate",
			func(ctx context.Context, k state.Key, info image.ImageInfo, ui EditUI) error {
				return CmdMigrate(ctx, docker.Get(), k, "", info, false, false, ui)
			},
		},
		{
			"reset",
			func(ctx context.Context, k state.Key, info image.ImageInfo, ui EditUI) error {
				return CmdReset(ctx, docker.Get(), k, "", info, false, false, ui)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			slug := "testproj-noReuse-" + tc.name
			k := state.Key{Slug: slug, Agent: "opencode"}
			retained := "agents-sandbox-home-" + slug + "-opencode-20260814T132349"
			seedHomeState(k, state.HomeState{
				HomeVolume:          "recorded-vol",
				ImageDigest:         "sha256:abc",
				RetainedHomeVolumes: []string{retained},
			})
			mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
			var created string
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				created = name
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}
			mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
				return msbtest.NewMockSandbox(msbtest.SandboxOpts{
					ExecOut: map[string]msb.ShellResult{
						"sh -c " + prefillScript():  msbtest.NewTestResult(true, 0, "", "", nil),
						"sh -c " + copyVolumeScript: msbtest.NewTestResult(true, 0, "", "", nil),
					},
				}), nil
			}

			err := tc.run(context.Background(), k,
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"}, ui)
			if err != nil {
				t.Fatalf("Cmd %s: %v", tc.name, err)
			}
			if created == "" || created == retained {
				t.Fatalf("created = %q, want a fresh replacement, not the retained %q", created, retained)
			}
			st, readErr := state.ReadState(k)
			if readErr != nil {
				t.Fatalf("ReadState: %v", readErr)
			}
			if st.HomeVolume != created {
				t.Errorf("HomeVolume = %q, want the fresh replacement %q", st.HomeVolume, created)
			}
			if diff := cmp.Diff([]string{retained}, st.RetainedHomeVolumes); diff != "" {
				t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
			}
		})
	}
}

// TestCmdEditKeepsAReusedReplacementOnAnEarlyFailure pins that any failure
// after reuse (a prefill failure here) never removes the retained replacement:
// it may already hold the only copy of files a previous failed edit moved into
// it, and its retention record stays set.
func TestCmdEditKeepsAReusedReplacementOnAnEarlyFailure(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editReuseFail", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-editReuseFail-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
	sandboxCount := 0
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		sandboxCount++
		if sandboxCount == 1 {
			return nil, errors.New("create prefill sandbox failed")
		}
		return &msbtest.MockSandbox{}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if err == nil {
		t.Fatalf("CmdEdit error = nil, want the early failure after reuse")
	}
	if slices.Contains(mock.RemovedVolumes, retained) {
		t.Errorf("removed volumes = %v, want the retained replacement %q kept", mock.RemovedVolumes, retained)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if diff := cmp.Diff([]string{retained}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Errorf("HomeVolume = %q, want the recorded volume unchanged", st.HomeVolume)
	}
}

// TestCmdEditDryRunPreviewsAReusedRetainedReplacement pins the dry-run
// preview's reuse wording: when a retained replacement would be reused, the
// preview names the reuse instead of a fresh create, and it creates nothing.
func TestCmdEditDryRunPreviewsAReusedRetainedReplacement(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editDryRunReuse", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-editDryRunReuse-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "old-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, true, ui,
	); err != nil {
		t.Fatalf("CmdEdit dry run reusing the retained replacement: %v", err)
	}
	if created := mock.CreatedSandboxes; len(created) != 0 {
		t.Errorf("created sandboxes = %v, want none", created)
	}
	want := fmt.Sprintf(
		"dry-run: Would reuse the retained replacement volume %q (of a failed edit) alongside %q for manual transfer",
		retained,
		"old-vol",
	)
	if !slices.Contains(ui.InfoCalls, want) {
		t.Errorf("info calls = %v, want %q", ui.InfoCalls, want)
	}
}

// TestCmdEditFailsClosedWhenTheRetainedLookupFails pins the fail-closed
// contract of the retained lookup: a transient GetVolume error stops the
// retried edit before anything is created, with the retention record intact
// and nothing removed.
func TestCmdEditFailsClosedWhenTheRetainedLookupFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editRetainedLookup", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-editRetainedLookup-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	mock.GetVolumeFn = lookupMock(nil, true).GetVolumeFn

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "checking the retained replacement volume") {
		t.Fatalf("CmdEdit error = %v, want the fail-closed retained lookup error", err)
	}
	if len(mock.CreatedSandboxes) != 0 || len(mock.RemovedVolumes) != 0 {
		t.Errorf(
			"created = %v, removed = %v, want nothing created or removed",
			mock.CreatedSandboxes, mock.RemovedVolumes,
		)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if diff := cmp.Diff([]string{retained}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

// TestCmdEditDiscardsAStaleRetainedRecordAndCreates runs the stale-record path
// through the whole operation: a retention whose volume no longer resolves is
// discarded with a warning and the retried edit creates a fresh replacement
// whose commit clears the record.
func TestCmdEditDiscardsAStaleRetainedRecordAndCreates(t *testing.T) {
	// The expected name is derived after the run, so the clock must not move.
	withFakeHomeVolumeClock(t)
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editStaleRetained", Agent: "opencode"}
	stale := "agents-sandbox-home-testproj-editStaleRetained-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{stale},
	})
	var created string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{}, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit over a stale retained record: %v", err)
	}
	if created != HomeVolumeName(k) || containsSubstring(ui.WarnCalls, "CreateVolume must not run") {
		t.Fatalf("created = %q, want the fresh deterministic name", created)
	}
	if !containsSubstring(ui.WarnCalls, fmt.Sprintf("the retained replacement volume %q no longer exists", stale)) {
		t.Errorf("warnings = %v, want the stale-record warning", ui.WarnCalls)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if len(st.RetainedHomeVolumes) != 0 || st.HomeVolume != created {
		t.Errorf(
			"state = (retained %v, home %q), want ([], %q)",
			st.RetainedHomeVolumes, st.HomeVolume, created,
		)
	}
}

// TestCmdEditNeverReusesTheRetainedSourceAsReplacement pins the P1 trace: a
// retained replacement named as the edit's explicit source must not be reused
// as the replacement mounted at /dst. The edit creates a fresh replacement,
// commits it as home, and --rm removes only the source, releasing its record.
func TestCmdEditNeverReusesTheRetainedSourceAsReplacement(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editRetainedSource", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-editRetainedSource-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
	var created string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, retained,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if created == "" {
		t.Fatal("no fresh replacement was created; the retained source must not be reused")
	}
	if created == retained {
		t.Fatalf("created replacement = %q, want a fresh volume instead of the retained source", created)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != created {
		t.Errorf("HomeVolume = %q, want the committed fresh replacement %q", st.HomeVolume, created)
	}
	if diff := cmp.Diff([]string(nil), st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if !slices.Contains(removed, retained) {
		t.Errorf("removed volumes = %v, want the retained source %q removed by --rm", removed, retained)
	}
	if slices.Contains(removed, created) {
		t.Errorf("removed volumes = %v, want the just-committed replacement %q kept", removed, created)
	}
}

// TestCmdEditNeverReusesTheRetainedRecordedHomeAsReplacement pins that a
// retained record naming the recorded home is never reused as the replacement
// either: the edit creates and commits a fresh volume.
func TestCmdEditNeverReusesTheRetainedRecordedHomeAsReplacement(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editRetainedHome", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-editRetainedHome-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          retained,
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
	var created string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{}, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if created == "" || created == retained {
		t.Fatalf(
			"created replacement = %q, want a fresh volume instead of the retained recorded home %q",
			created,
			retained,
		)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != created {
		t.Errorf("HomeVolume = %q, want the committed fresh replacement %q", st.HomeVolume, created)
	}
}

// TestCmdEditDryRunDoesNotClearAStaleRetainedRecord pins that a dry run writes
// no state: the stale-record self-heal is deferred to the real path.
func TestCmdEditDryRunDoesNotClearAStaleRetainedRecord(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editDryRunStale", Agent: "opencode"}
	stale := "agents-sandbox-home-testproj-editDryRunStale-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{stale},
	})
	mock.Volumes = nil

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, true, ui,
	); err != nil {
		t.Fatalf("CmdEdit dry run: %v", err)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if diff := cmp.Diff([]string{stale}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs after a dry run (-want +got):\n%s", diff)
	}
}

// TestCmdMigrateRmReleasesTheRemovedVolumesRetainedRecord pins that the --rm
// removal releases the retention record of the volume it removes.
func TestCmdMigrateRmReleasesTheRemovedVolumesRetainedRecord(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-migrateRetained", Agent: "opencode"}
	retained := "agents-sandbox-home-testproj-migrateRetained-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{retained},
	})
	var created string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	if err := CmdMigrate(context.Background(), docker.Get(), k, retained,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	); err != nil {
		t.Fatalf("CmdMigrate: %v", err)
	}
	if created == "" {
		t.Fatal("no replacement volume was created")
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != created {
		t.Errorf("HomeVolume = %q, want the migrated replacement %q", st.HomeVolume, created)
	}
	if diff := cmp.Diff([]string(nil), st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if !slices.Contains(removed, retained) {
		t.Errorf("removed volumes = %v, want the source %q removed by --rm", removed, retained)
	}
	if slices.Contains(removed, created) {
		t.Errorf("removed volumes = %v, want the replacement %q kept", removed, created)
	}
}

// scriptedProbeSandbox is a MockSandbox whose Exec answers the login-shell
// probe from a script, while every other Exec (the prefill's `sh -c`) succeeds.
type scriptedProbeSandbox struct {
	*msbtest.MockSandbox

	probeOut msb.ShellResult
	probeErr error
	// probeReq records the request the probe Exec received.
	probeReq *msb.ExecRequest
	// typedNil returns a typed nil result with the error, the shape an adapter
	// wrapping a nil SDK output produces on a launcher-side failure.
	typedNil bool
	// attachFn, when set, runs on the interactive Attach instead of the embedded
	// mock's fixed result.
	attachFn func(ctx context.Context) (int, error)
}

func (s *scriptedProbeSandbox) Attach(ctx context.Context, command string, args ...string) (int, error) {
	s.AttachCmd = command
	s.AttachArgs = args
	if s.attachFn != nil {
		return s.attachFn(ctx)
	}
	return s.MockSandbox.Attach(ctx, command, args...)
}

func (s *scriptedProbeSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == "sh" || command == guest.HelperPath {
		return s.MockSandbox.Exec(ctx, command, args, req)
	}
	if s.probeReq != nil {
		*s.probeReq = req
	}
	if s.typedNil {
		var typedNil *msbtest.TestResult
		return typedNil, s.probeErr
	}
	return s.probeOut, s.probeErr
}

// TestCmdEditBoundedLoginShellProbe pins that the login-shell probe carries a
// bounded timeout, so a login profile that blocks cannot stall volume edit.
func TestCmdEditBoundedLoginShellProbe(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editProbeBound", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	var probeReq msb.ExecRequest
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeOut:    msbtest.NewTestResult(true, 0, "", "", nil),
		probeReq:    &probeReq,
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	// The request must carry the literal bound, so a changed constant value is a
	// test failure rather than a self-consistent comparison.
	if probeReq.Timeout != 10*time.Second {
		t.Errorf("probe request timeout = %v, want 10s", probeReq.Timeout)
	}
}

// TestCmdEditProceedsWhenTheLoginShellProbeExitsNonzero pins that the probe's
// exit status is not a gate: a login profile that fails a non-interactive
// `-c true` (it permits interactive shells only) must not abort an edit that
// works interactively. The attach still runs, and its clean end commits the
// replacement.
func TestCmdEditProceedsWhenTheLoginShellProbeExitsNonzero(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editProfileGate", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeOut:    msbtest.NewTestResult(false, 1, "", "interactive shells only", nil),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if probe.AttachCmd != "/bin/sh" || cmp.Diff([]string{"-l"}, probe.AttachArgs) != "" {
		t.Errorf(
			"attach = %q %v, want the interactive login shell (-want +got):\n%s",
			probe.AttachCmd,
			probe.AttachArgs,
			cmp.Diff([]string{"-l"}, probe.AttachArgs),
		)
	}
	if !slices.Contains(ui.InfoCalls, "Checking the /bin/sh login shell…") {
		t.Errorf("info calls = %v, want the login-shell check line before the session", ui.InfoCalls)
	}
	if !containsSubstring(ui.VerboseCalls, "login shell probe /bin/sh -l -c true exited with status 1") {
		t.Errorf("verbose calls = %v, want the nonzero probe exit reported", ui.VerboseCalls)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != createdVol {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, createdVol)
	}
	if slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the committed replacement kept", removed)
	}
}

// TestCmdEditHandlesATypedNilProbeResult pins that a probe answer whose result
// is a typed nil (an adapter wrapping a nil SDK output) never has its methods
// called. The SDK returns that shape with an error, so the error is classified
// first: the edit aborts and the replacement is removed.
func TestCmdEditHandlesATypedNilProbeResult(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editTypedNil", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	probeErr := &msbSdk.Error{Kind: msbSdk.ErrExecTimeout, Message: "exec timed out"}
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeErr:    probeErr,
		typedNil:    true,
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if !errors.Is(err, probeErr) {
		t.Fatalf("CmdEdit error = %v, want it to wrap the probe failure %v", err, probeErr)
	}
	if !strings.Contains(err.Error(), "could not start") {
		t.Errorf("CmdEdit error = %v, want the pre-start error", err)
	}
	if createdVol == "" {
		t.Fatal("expected the replacement volume to have been created")
	}
	if !slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the unstarted replacement %q removed", removed, createdVol)
	}
}

// TestCmdEditHandlesANilProbeResult pins that a probe answer with no result and
// no error (a misbehaving adapter) is a pre-start failure instead of a panic:
// the replacement is removed and the previous volume stays recorded.
func TestCmdEditHandlesANilProbeResult(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editNilResult", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	probe := &scriptedProbeSandbox{MockSandbox: &msbtest.MockSandbox{}}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if !errors.Is(err, errLoginShellProbeNoResult) {
		t.Fatalf("CmdEdit error = %v, want it to wrap the no-result sentinel %v", err, errLoginShellProbeNoResult)
	}
	if got := errors.Unwrap(err); !errors.Is(got, errLoginShellProbeNoResult) {
		t.Errorf("errors.Unwrap(err) = %v, want the no-result sentinel", got)
	}
	if got := errors.Unwrap(err); got == nil {
		t.Error("edit session start error unwraps to nil, want the no-result sentinel")
	}
	if !strings.Contains(err.Error(), "edit session via /bin/sh could not start") ||
		!strings.Contains(err.Error(), "login-shell probe returned no result") {
		t.Errorf("CmdEdit error = %v, want it to name the shell and the missing probe result", err)
	}
	if !slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the uncommitted replacement %q", removed, createdVol)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "old-vol" {
		t.Errorf("HomeVolume = %q, want the previously recorded old-vol", st.HomeVolume)
	}
}

// TestCmdEditQuietAfterACleanSessionExit pins that a session that exits 0
// reports no "exited with status" line, while the nonzero test below reports it:
// the status line belongs to abnormal exits only.
func TestCmdEditQuietAfterACleanSessionExit(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editCleanExit", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if containsSubstring(ui.VerboseCalls, "exited with status") {
		t.Errorf("verbose calls = %v, want no exit-status line after a clean exit", ui.VerboseCalls)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != createdVol {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, createdVol)
	}
}

// runNonzeroEdit runs `volume edit A` (with B recorded) when the interactive
// shell exits nonzero, the shape a shell that dies during startup reports. It
// pins that a non-zero exit commits nothing and removes nothing: the shell may
// have ended before the operator reached it, so the transfer is unverified.
func runNonzeroEdit(t *testing.T, rmOld bool) {
	t.Helper()
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editExit", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		AttachCode: 1,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		rmOld, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "was kept") {
		t.Fatalf("CmdEdit error = %v, want the preserved-session error naming the kept replacement", err)
	}
	if as, ok := errors.AsType[*editSessionPreservedError](err); !ok || as.volume != replacement {
		t.Errorf("CmdEdit error = %v, want it to preserve the replacement %q", err, replacement)
	}
	if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "exited with status 1") {
		t.Errorf("errors.Unwrap(error) = %v, want the shell's exit status", cause)
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	if !strings.Contains(err.Error(), replacement) {
		t.Errorf("CmdEdit error = %v, want it to name the kept replacement %q", err, replacement)
	}
	if slices.Contains(removed, replacement) {
		t.Errorf("removed volumes = %v, want the kept replacement %q preserved", removed, replacement)
	}
	if sb.AttachCmd != "/bin/sh" {
		t.Errorf("AttachCmd = %q, want the shell that exited nonzero", sb.AttachCmd)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Fatalf("HomeVolume = %q, want the previously recorded recorded-vol still recorded", st.HomeVolume)
	}
	for _, volume := range []string{"selected-vol", "recorded-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept", removed, volume)
		}
	}
}

// TestCmdEditPreservesTheReplacementAfterANonzeroSessionExit pins that a
// non-zero shell exit is treated as no verified transfer (runNonzeroEdit
// asserts the replacement, the recorded volume, and the source are all kept).
func TestCmdEditPreservesTheReplacementAfterANonzeroSessionExit(t *testing.T) {
	runNonzeroEdit(t, false)
}

// TestCmdEditSkipsRmWhenTheSessionExitsNonzero pins that --rm does not remove
// the selected source after a non-zero exit: the edit never committed, so
// removing the source would complete a transfer the operator did not verify.
func TestCmdEditSkipsRmWhenTheSessionExitsNonzero(t *testing.T) {
	runNonzeroEdit(t, true)
}

// runUnconfirmedCleanExitEdit runs `volume edit` when the attach returns status
// 0, the shape a login profile that exits during startup reports, and the
// operator declines the confirmation that follows. It pins that a zero exit is
// not enough on its own: the replacement stays unrecorded, the recorded volume
// is untouched, and --rm does not remove the selected source.
func runUnconfirmedCleanExitEdit(t *testing.T, rmOld bool) {
	t.Helper()
	mock, ui := setupVolumeOpsFixtures(t)
	ui.ConfirmResult = false
	k := state.Key{Slug: "testproj-editStartupExit0", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		AttachCode: 0,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		rmOld, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "was kept") {
		t.Fatalf("CmdEdit error = %v, want the preserved-session error naming the kept replacement", err)
	}
	if as, ok := errors.AsType[*editSessionPreservedError](err); !ok || as.volume != replacement {
		t.Errorf("CmdEdit error = %v, want it to preserve the replacement %q", err, replacement)
	}
	if cause := errors.Unwrap(err); !errors.Is(cause, errEditTransferNotConfirmed) {
		t.Errorf("errors.Unwrap(error) = %v, want the unconfirmed-transfer cause", cause)
	}
	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("confirm calls = %v, want one confirmation after the clean exit", ui.ConfirmCalls)
	}
	if !strings.Contains(ui.ConfirmCalls[0], replacement) {
		t.Errorf("confirm prompt = %q, want it to name the replacement %q", ui.ConfirmCalls[0], replacement)
	}
	if rmOld && !strings.Contains(ui.ConfirmCalls[0], "selected-vol") {
		t.Errorf("confirm prompt = %q, want it to name the source it would remove", ui.ConfirmCalls[0])
	}
	if ui.DiscardTypeAheadCalls != 1 {
		t.Errorf(
			"DiscardTypeAhead calls = %d, want stale guest input dropped before the prompt",
			ui.DiscardTypeAheadCalls,
		)
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	for _, volume := range []string{replacement, "selected-vol", "recorded-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept", removed, volume)
		}
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Fatalf("HomeVolume = %q, want the previously recorded recorded-vol still recorded", st.HomeVolume)
	}
}

// TestCmdEditPreservesTheReplacementWhenACleanExitIsUnconfirmed pins that a
// zero attach status without operator confirmation never activates the
// replacement: a login profile that exits 0 during startup reports a clean
// process exit.
func TestCmdEditPreservesTheReplacementWhenACleanExitIsUnconfirmed(t *testing.T) {
	runUnconfirmedCleanExitEdit(t, false)
}

// TestCmdEditSkipsRmWhenACleanExitIsUnconfirmed pins that --rm never removes
// the selected source when the operator did not confirm the transfer.
func TestCmdEditSkipsRmWhenACleanExitIsUnconfirmed(t *testing.T) {
	runUnconfirmedCleanExitEdit(t, true)
}

// TestCmdEditPreservesTheReplacementWhenTheConfirmationFails pins that a
// failed confirmation prompt keeps the replacement instead of letting the
// ordinary error path remove a possible only copy of the transferred files.
func TestCmdEditPreservesTheReplacementWhenTheConfirmationFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	ui.ConfirmErr = errors.New("stdin closed")
	k := state.Key{Slug: "testproj-editConfirmErr", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if as, ok := errors.AsType[*editSessionPreservedError](err); !ok || as.volume != replacement {
		t.Fatalf("CmdEdit error = %v, want it to preserve the replacement %q", err, replacement)
	}
	if !strings.Contains(err.Error(), "stdin closed") {
		t.Errorf("CmdEdit error = %v, want it to report the failed prompt", err)
	}
	if slices.Contains(removed, replacement) {
		t.Errorf("removed volumes = %v, want the replacement preserved", removed)
	}
	if slices.Contains(removed, "selected-vol") {
		t.Errorf("removed volumes = %v, want the selected source kept", removed)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if diff := cmp.Diff([]string{replacement}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

// TestCmdEditCommitsAndRemovesTheSourceAfterACleanSessionExit pins the normal
// path: an interactive session that exits 0 records the replacement and, with
// --rm, removes the selected source once the operator confirms.
func TestCmdEditCommitsAndRemovesTheSourceAfterACleanSessionExit(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editRm", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != replacement {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, replacement)
	}
	if !slices.Contains(removed, "selected-vol") {
		t.Errorf("removed volumes = %v, want the selected source removed by --rm", removed)
	}
	if slices.Contains(removed, replacement) || slices.Contains(removed, "recorded-vol") {
		t.Errorf("removed volumes = %v, want the replacement and the recorded volume kept", removed)
	}
	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("confirm calls = %v, want the clean exit confirmed", ui.ConfirmCalls)
	}
	if !strings.Contains(ui.ConfirmCalls[0], replacement) ||
		!strings.Contains(ui.ConfirmCalls[0], "selected-vol") {
		t.Errorf("confirm prompt = %q, want it to name the replacement and the source --rm removes", ui.ConfirmCalls[0])
	}
}

// TestCmdEditAssumeYesConfirmsACleanExit pins that the global --yes flag
// answers the post-session confirmation, so an operator who opted into
// non-interactive consent still commits a clean exit.
func TestCmdEditAssumeYesConfirmsACleanExit(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	ui.ConfirmResult = false
	ui.SetAssumeYes(true)
	k := state.Key{Slug: "testproj-editAssumeYes", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != replacement {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, replacement)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm calls = %v, want --yes to answer without a prompt", ui.ConfirmCalls)
	}
}

// TestCmdEditRefusesWithoutATerminal pins that an edit with no operator
// terminal changes nothing: it never creates a replacement, runs a sandbox, or
// touches the recorded volume, because no interactive session could run.
func TestCmdEditRefusesWithoutATerminal(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	ui.HasTerminalResult = false
	k := state.Key{Slug: "testproj-editNoTTY", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	var created bool
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		created = true
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("CmdEdit error = %v, want a refusal naming the missing interactive terminal", err)
	}
	if created {
		t.Error("a replacement volume was created without a terminal")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", mock.CreatedSandboxes)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Errorf("HomeVolume = %q, want the recorded volume untouched", st.HomeVolume)
	}
}

// TestCmdEditDryRunNeedsNoTerminal pins that a dry run still reports its plan
// without an operator terminal, since it never starts a session.
func TestCmdEditDryRunNeedsNoTerminal(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	ui.HasTerminalResult = false
	k := state.Key{Slug: "testproj-editDryNoTTY", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, true, ui,
	); err != nil {
		t.Fatalf("CmdEdit dry run: %v", err)
	}
}

func containsSubstring(calls []string, substr string) bool {
	for _, call := range calls {
		if strings.Contains(call, substr) {
			return true
		}
	}
	return false
}

// TestVolumeOpRemovesTheReplacementWhenThePrefillFails pins that a failed
// prefill removes the replacement volume it just created: nothing was written
// to it for the operator, so it must not linger as an orphan, and the previous
// volume stays recorded.
func TestVolumeOpRemovesTheReplacementWhenThePrefillFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-prefillFail", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	prefillErr := errors.New("prefill copy failed")
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{ExecErr: prefillErr}, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if !errors.Is(err, prefillErr) {
		t.Fatalf("CmdEdit error = %v, want it to wrap the prefill failure %v", err, prefillErr)
	}
	if createdVol == "" {
		t.Fatal("expected the replacement volume to have been created")
	}
	if !slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the failed prefill's replacement %q removed", removed, createdVol)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "old-vol" {
		t.Errorf("HomeVolume = %q, want the previous old-vol still recorded", st.HomeVolume)
	}
}
