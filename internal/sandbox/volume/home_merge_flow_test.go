package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

type mergeExecCall struct {
	command string
	args    []string
	req     msb.ExecRequest
}

type mergeSandbox struct {
	*msbtest.MockSandbox

	calls       []mergeExecCall
	result      msb.ShellResult
	err         error
	chownResult msb.ShellResult
	chownErr    error
	chownFn     func(ctx context.Context, call int) (msb.ShellResult, error)
	onMerge     func()
}

func (s *mergeSandbox) chownCallCount() int {
	count := 0
	for _, call := range s.calls {
		if len(call.args) > 0 && call.args[0] == "chown" {
			count++
		}
	}
	return count
}

func newMergeSandbox() *mergeSandbox {
	return &mergeSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "merge"}}
}

func (s *mergeSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls = append(s.calls, mergeExecCall{
		command: command,
		args:    append([]string(nil), args...),
		req:     req,
	})
	if len(args) > 0 && args[0] == "home-merge" && s.onMerge != nil {
		s.onMerge()
	}
	if len(args) > 0 && args[0] == "chown" {
		if s.chownFn != nil {
			return s.chownFn(ctx, s.chownCallCount())
		}
		if s.chownErr != nil {
			return nil, s.chownErr
		}
		if s.chownResult != nil {
			return s.chownResult, nil
		}
		return msbtest.NewTestResult(true, 0, "", "", nil), nil
	}
	if s.err != nil {
		return nil, s.err
	}
	if s.result != nil {
		return s.result, nil
	}
	return msbtest.NewTestResult(true, 0, "{}", "", nil), nil
}

func requireChownCall(t *testing.T, call mergeExecCall) {
	t.Helper()
	require.Equal(t, guest.HelperPath, call.command)
	require.Equal(t, []string{"chown", "--recursive", "dev:dev", homeMount}, call.args)
	require.Equal(t, guest.RootUser, call.req.User)
}

func newMergeMock(sandbox msb.Sandbox) *msbtest.MockMsbClient {
	mock := &msbtest.MockMsbClient{
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: mergeTestNewDigest}, nil
		},
	}
	if sandbox != nil {
		mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
			return sandbox, nil
		}
	}
	return mock
}

func forbidVolumeOperations(t *testing.T, mock *msbtest.MockMsbClient) {
	t.Helper()
	mock.GetVolumeFn = func(context.Context, string) (msb.VolumeHandle, error) {
		t.Error("unexpected GetVolume call")
		return nil, errors.New("unexpected GetVolume call")
	}
	mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
		t.Error("unexpected CreateVolume call")
		return nil, errors.New("unexpected CreateVolume call")
	}
	mock.RemoveVolumeFn = func(context.Context, string) error {
		t.Error("unexpected RemoveVolume call")
		return errors.New("unexpected RemoveVolume call")
	}
}

func forbidSandboxCreation(t *testing.T, mock *msbtest.MockMsbClient) {
	t.Helper()
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		t.Error("unexpected CreateSandbox call")
		return nil, errors.New("unexpected CreateSandbox call")
	}
}

func applyKeep(
	t *testing.T,
	k state.Key,
	mock *msbtest.MockMsbClient,
	ui *termiotest.Mock,
	skipVM bool,
) (string, error) {
	t.Helper()
	return applyKeepContext(t, context.Background(), k, mock, ui, skipVM)
}

func applyKeepContext(
	t *testing.T,
	ctx context.Context,
	k state.Key,
	mock *msbtest.MockMsbClient,
	ui *termiotest.Mock,
	skipVM bool,
) (string, error) {
	t.Helper()
	return NewManager(docker.Get()).ApplyHomeAction(
		ctx,
		mock,
		k,
		mergeTestOldVolume,
		mergeTestImageInfo(),
		ActionKeep,
		skipVM,
		ui,
	)
}

func TestSyncHomeManifestOnKeep_EqualManifestRecordsDigestSilently(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	manifest := mergeManifest(t, "a")
	encoded := encodedMergeManifest(t, manifest)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:            mergeTestOldVolume,
		ImageDigest:           mergeTestOldDigest,
		HomeManifest:          encoded,
		PendingHomeSync:       true,
		HostCopySettledVolume: mergeTestOldVolume,
		AgentVersion:          "1.2.3",
	}))
	refs := useDockerManifest(t, []byte(encoded), nil)
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Equal(t, []string{mergeTestNewDigest}, *refs)
	require.Empty(t, mock.CreatedSandboxes)
	require.Empty(t, ui.InfoCalls)
	require.Empty(t, ui.WarnCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestNewDigest, st.ImageDigest)
	require.Equal(t, encoded, st.HomeManifest)
	require.False(t, st.PendingHomeSync)
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
	require.Equal(t, mergeTestOldVolume, st.HostCopySettledVolume)
	require.Equal(t, "1.2.3", st.AgentVersion)
}

func TestSyncHomeManifestOnKeep_DifferingManifestMergesAndRecords(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	theirsEncoded := encodedMergeManifest(t, theirs)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:            mergeTestOldVolume,
		ImageDigest:           mergeTestOldDigest,
		HomeManifest:          baseEncoded,
		HostCopySettledVolume: mergeTestOldVolume,
	}))
	refs := useDockerManifest(t, []byte(theirsEncoded), nil)
	sandbox := newMergeSandbox()
	resultJSON, err := json.Marshal(homemanifest.MergeResult{
		Conflicts: []string{"a/path", "z/path"},
		Kept:      0,
	})
	require.NoError(t, err)
	sandbox.result = msbtest.NewTestResult(true, 0, string(resultJSON), "", nil)
	mock := newMergeMock(sandbox)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Equal(t, []string{mergeTestNewDigest}, *refs)
	require.Len(t, mock.CreatedSandboxCalls, 1)
	require.Equal(t, map[string]msb.MountConfig{
		homeMount: msb.Mount.Named(mergeTestOldVolume, msb.MountOptions{}),
	}, mock.CreatedSandboxCalls[0].Spec.Mounts)
	require.True(t, sandbox.Destroyed)
	require.Len(t, sandbox.calls, 2)
	call := sandbox.calls[0]
	require.Equal(t, guest.HelperPath, call.command)
	require.Equal(t, []string{"home-merge", homeMount}, call.args)
	require.Equal(t, guest.RootUser, call.req.User)
	var request homemanifest.MergeRequest
	require.NoError(t, json.Unmarshal(call.req.StdinBytes, &request))
	require.NotNil(t, request.Base)
	require.Equal(t, base, *request.Base)
	require.Equal(t, theirs, request.Theirs)
	requireChownCall(t, sandbox.calls[1])
	require.Equal(t, []string{
		"home file changed in both the image and the volume; kept your version: a/path",
		"home file changed in both the image and the volume; kept your version: z/path",
	}, ui.InfoCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestNewDigest, st.ImageDigest)
	require.Equal(t, theirsEncoded, st.HomeManifest)
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
	require.Equal(t, mergeTestOldVolume, st.HostCopySettledVolume)
}

func TestSyncHomeManifestOnKeep_MergeFailureLeavesStateAndVolumeUnchanged(t *testing.T) {
	for name, configure := range map[string]struct {
		result  msb.ShellResult
		execErr error
		wantErr string
	}{
		"non-zero exit": {
			result:  msbtest.NewTestResult(false, 1, "", "merge boom", nil),
			wantErr: "home merge failed (exit 1): merge boom",
		},
		"exec error": {
			execErr: errors.New("exec unavailable"),
			wantErr: "exec unavailable",
		},
		"unparseable result": {
			result:  msbtest.NewTestResult(true, 0, "{not json", "", nil),
			wantErr: "parse home merge result",
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := mergeTestKey()
			base := mergeManifest(t, "a")
			theirs := mergeManifest(t, "b")
			baseEncoded := encodedMergeManifest(t, base)
			theirsEncoded := encodedMergeManifest(t, theirs)
			require.NoError(t, seedHomeState(k, state.HomeState{
				HomeVolume:      mergeTestOldVolume,
				ImageDigest:     mergeTestOldDigest,
				HomeManifest:    baseEncoded,
				PendingHomeSync: true,
			}))
			useDockerManifest(t, []byte(theirsEncoded), nil)
			sandbox := newMergeSandbox()
			sandbox.result = configure.result
			sandbox.err = configure.execErr
			mock := newMergeMock(sandbox)
			forbidVolumeOperations(t, mock)
			ui := &termiotest.Mock{}

			vol, err := applyKeep(t, k, mock, ui, false)

			require.ErrorContains(t, err, configure.wantErr)
			if configure.execErr != nil {
				require.ErrorIs(t, err, configure.execErr)
			}
			if configure.wantErr == "parse home merge result" {
				require.Error(t, errors.Unwrap(err))
			}
			require.Empty(t, vol)
			require.Len(t, sandbox.calls, 2)
			requireChownCall(t, sandbox.calls[1])
			require.Empty(t, mock.RemovedVolumes)
			require.Empty(t, ui.InfoCalls)
			st, err := state.ReadState(k)
			require.NoError(t, err)
			require.Equal(t, mergeTestOldDigest, st.ImageDigest)
			require.Equal(t, baseEncoded, st.HomeManifest)
			require.True(t, st.PendingHomeSync)
			require.Equal(t, mergeTestOldVolume, st.HomeVolume)
		})
	}
}

func TestSyncHomeManifestOnKeep_MissingImageManifestRecordsDigestWithoutMerge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:      mergeTestOldVolume,
		ImageDigest:     mergeTestOldDigest,
		HomeManifest:    baseEncoded,
		PendingHomeSync: true,
	}))
	useDockerManifest(t, nil, cerrdefs.ErrNotFound.WithMessage("no home manifest"))
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Empty(t, mock.CreatedSandboxes)
	require.Empty(t, ui.InfoCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestNewDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
	require.False(t, st.PendingHomeSync)
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
}

func TestSyncHomeManifestOnKeep_WaitsForVolumeWriteLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	theirsEncoded := encodedMergeManifest(t, theirs)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	refs := useDockerManifest(t, []byte(theirsEncoded), nil)
	sandbox := newMergeSandbox()
	sandbox.result = msbtest.NewTestResult(true, 0, "{}", "", nil)
	mock := newMergeMock(sandbox)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}

	release, err := acquireHomeVolumeWriteLock(context.Background(), mergeTestOldVolume, nil)
	require.NoError(t, err)
	_, err = applyKeep(t, k, mock, ui, false)
	require.ErrorContains(t, err, "wait for home volume")
	require.Empty(t, *refs)
	require.Empty(t, mock.CreatedSandboxCalls)
	st, readErr := state.ReadState(k)
	require.NoError(t, readErr)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)

	release()
	vol, err := applyKeep(t, k, mock, ui, false)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Equal(t, []string{mergeTestNewDigest}, *refs)
	require.Len(t, mock.CreatedSandboxCalls, 1)
	st, err = state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestNewDigest, st.ImageDigest)
	require.Equal(t, theirsEncoded, st.HomeManifest)

	reacquire, err := acquireHomeVolumeWriteLock(context.Background(), mergeTestOldVolume, nil)
	require.NoError(t, err)
	reacquire()
}

func TestSyncHomeManifestOnKeep_AnnouncesLockWaitAndFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:  mergeTestOldVolume,
		ImageDigest: mergeTestOldDigest,
	}))
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	lockErr := errors.New("lock busy")
	acquireVolumeWriteLock = func(
		_ context.Context, _ string, onWait func(),
	) (func(), error) {
		if onWait != nil {
			onWait()
		}
		return nil, lockErr
	}

	_, err := applyKeep(t, k, mock, ui, false)
	require.ErrorContains(t, err, "wait for home volume")
	require.ErrorIs(t, err, lockErr)
	require.Contains(t, ui.InfoCalls, fmt.Sprintf(
		"waiting for the volume edit session on %q to finish before merging the home volume",
		mergeTestOldVolume,
	))
	require.Empty(t, mock.CreatedSandboxCalls)
}

func TestSyncHomeManifestOnKeep_PreManifestMergesWithNoBaseAndSummarizes(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		kept      int
		wantInfos []string
	}{
		{name: "kept entries summarized", kept: 3, wantInfos: []string{
			"merged the image's home into the volume; kept 3 existing paths",
		}},
		{name: "one kept entry summarized", kept: 1, wantInfos: []string{
			"merged the image's home into the volume; kept 1 existing path",
		}},
		{name: "nothing kept is silent", kept: 0, wantInfos: nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := mergeTestKey()
			theirs := mergeManifest(t, "b")
			theirsEncoded := encodedMergeManifest(t, theirs)
			require.NoError(t, seedHomeState(k, state.HomeState{
				HomeVolume:  mergeTestOldVolume,
				ImageDigest: mergeTestOldDigest,
			}))
			useDockerManifest(t, []byte(theirsEncoded), nil)
			sandbox := newMergeSandbox()
			resultJSON, err := json.Marshal(homemanifest.MergeResult{Kept: testCase.kept})
			require.NoError(t, err)
			sandbox.result = msbtest.NewTestResult(true, 0, string(resultJSON), "", nil)
			mock := newMergeMock(sandbox)
			forbidVolumeOperations(t, mock)
			ui := &termiotest.Mock{}

			vol, err := applyKeep(t, k, mock, ui, false)

			require.NoError(t, err)
			require.Equal(t, mergeTestOldVolume, vol)
			require.Len(t, sandbox.calls, 2)
			requireChownCall(t, sandbox.calls[1])
			raw := map[string]json.RawMessage{}
			require.NoError(t, json.Unmarshal(sandbox.calls[0].req.StdinBytes, &raw))
			_, hasBase := raw["base"]
			require.False(t, hasBase)
			var request homemanifest.MergeRequest
			require.NoError(t, json.Unmarshal(sandbox.calls[0].req.StdinBytes, &request))
			require.Nil(t, request.Base)
			require.Equal(t, theirs, request.Theirs)
			require.Equal(t, testCase.wantInfos, ui.InfoCalls)
			st, err := state.ReadState(k)
			require.NoError(t, err)
			require.Equal(t, mergeTestNewDigest, st.ImageDigest)
			require.Equal(t, theirsEncoded, st.HomeManifest)
		})
	}
}

func TestSyncHomeManifestOnKeep_MergeWithBaseDoesNotSummarizeKeptPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	theirsEncoded := encodedMergeManifest(t, mergeManifest(t, "b"))
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	useDockerManifest(t, []byte(theirsEncoded), nil)
	sandbox := newMergeSandbox()
	sandbox.result = msbtest.NewTestResult(true, 0, `{"kept":3}`, "", nil)
	mock := newMergeMock(sandbox)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}

	_, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Empty(t, ui.InfoCalls)
}

func TestSyncHomeManifestOnKeep_SkipVMDuplicatesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	theirsEncoded := encodedMergeManifest(t, theirs)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	useDockerManifest(t, []byte(theirsEncoded), nil)
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, true)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Empty(t, mock.CreatedSandboxes)
	require.Empty(t, ui.InfoCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
}

func TestSyncHomeManifestOnKeep_MalformedManifestFailsClosed(t *testing.T) {
	valid := mergeManifest(t, "a")
	validEncoded := encodedMergeManifest(t, valid)
	unsafe := `{"v":1,"e":[{"p":"../escape","k":"file","m":420,"s":1,"t":1,"d":"` +
		strings.Repeat("a", 64) + `"}]}`
	for name, testCase := range map[string]struct {
		stateManifest     string
		imageData         []byte
		stateManifestFail bool
	}{
		"malformed image manifest": {
			stateManifest: validEncoded,
			imageData:     []byte(`{"v":1,"e":[`),
		},
		"malformed state manifest": {
			stateManifest:     `{"v":1,"e":[`,
			imageData:         []byte(validEncoded),
			stateManifestFail: true,
		},
		"unsafe state manifest": {
			stateManifest:     unsafe,
			imageData:         []byte(validEncoded),
			stateManifestFail: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := mergeTestKey()
			require.NoError(t, seedHomeState(k, state.HomeState{
				HomeVolume:   mergeTestOldVolume,
				ImageDigest:  mergeTestOldDigest,
				HomeManifest: testCase.stateManifest,
			}))
			useDockerManifest(t, testCase.imageData, nil)
			mock := newMergeMock(nil)
			forbidVolumeOperations(t, mock)
			forbidSandboxCreation(t, mock)
			ui := &termiotest.Mock{}

			vol, err := applyKeep(t, k, mock, ui, false)

			require.Error(t, err)
			if testCase.stateManifestFail {
				require.ErrorContains(t, err, "recorded home manifest")
				require.Error(t, errors.Unwrap(err))
			}
			require.Empty(t, vol)
			require.Empty(t, mock.CreatedSandboxes)
			require.Empty(t, ui.InfoCalls)
			st, err := state.ReadState(k)
			require.NoError(t, err)
			require.Equal(t, mergeTestOldDigest, st.ImageDigest)
			require.Equal(t, testCase.stateManifest, st.HomeManifest)
			require.Equal(t, mergeTestOldVolume, st.HomeVolume)
		})
	}
}

func TestSyncHomeManifestOnKeep_MissingStateIsNoop(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	encoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	useDockerManifest(t, []byte(encoded), nil)
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Empty(t, mock.CreatedSandboxes)
	require.Empty(t, ui.InfoCalls)
	_, err = state.ReadState(k)
	require.ErrorIs(t, err, state.ErrStateNotFound)
}

func TestSyncHomeManifestOnKeep_MissingStatePropagatesRecordError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	lockPath := filepath.Join(configpaths.Get().UserStateDir(), "locks", k.Slug, k.Agent+".lock")
	require.NoError(t, os.MkdirAll(lockPath, 0o700))
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.Error(t, err)
	require.ErrorContains(t, err, "home lock")
	require.Empty(t, vol)
	require.Empty(t, mock.CreatedSandboxes)
}

func TestSyncHomeManifestOnKeep_StateReadErrorWrapsCause(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	statePath := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent, "state.yaml")
	require.NoError(t, os.MkdirAll(statePath, 0o700))
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.ErrorContains(t, err, "read home state")
	require.Error(t, errors.Unwrap(err))
	require.Empty(t, vol)
}

func TestSyncHomeManifestOnKeep_ChownFailureSurfacesAndLeavesStateUnchanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	theirsEncoded := encodedMergeManifest(t, theirs)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	useDockerManifest(t, []byte(theirsEncoded), nil)
	sandbox := newMergeSandbox()
	sandbox.result = msbtest.NewTestResult(true, 0, "{}", "", nil)
	chownErr := errors.New("chown failed")
	cleanupErr := errors.New("cleanup chown failed")
	sandbox.chownFn = func(ctx context.Context, call int) (msb.ShellResult, error) {
		if call == 1 {
			return nil, chownErr
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			t.Error("cleanup chown context is not bounded")
		}
		if ctx.Err() != nil {
			t.Errorf("cleanup chown context is cancelled: %v", ctx.Err())
		}
		return nil, cleanupErr
	}
	mock := newMergeMock(sandbox)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.ErrorContains(t, err, "hand merged home files to dev")
	require.ErrorContains(t, err, "hand partially merged home files")
	require.ErrorIs(t, err, chownErr)
	require.ErrorIs(t, err, cleanupErr)
	require.Empty(t, vol)
	require.Len(t, sandbox.calls, 3)
	requireChownCall(t, sandbox.calls[1])
	requireChownCall(t, sandbox.calls[2])
	require.Empty(t, ui.InfoCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
}

func TestSyncHomeManifestOnKeep_ChownCancellationRunsBoundedCleanup(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	useDockerManifest(t, []byte(encodedMergeManifest(t, theirs)), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sandbox := newMergeSandbox()
	sandbox.result = msbtest.NewTestResult(true, 0, "{}", "", nil)
	sandbox.onMerge = cancel
	sandbox.chownFn = func(chownCtx context.Context, call int) (msb.ShellResult, error) {
		switch call {
		case 1:
			if chownCtx.Err() == nil {
				t.Error("first chown context was not cancelled with the run")
				return nil, errors.New("uncancelled first chown")
			}
			return nil, chownCtx.Err()
		case 2:
			if chownCtx.Err() != nil {
				t.Errorf("cleanup chown context inherited cancellation: %v", chownCtx.Err())
			}
			if _, hasDeadline := chownCtx.Deadline(); !hasDeadline {
				t.Error("cleanup chown context is not bounded")
			}
			return msbtest.NewTestResult(true, 0, "", "", nil), nil
		default:
			t.Errorf("unexpected chown call %d", call)
			return nil, errors.New("unexpected chown call")
		}
	}
	mock := newMergeMock(sandbox)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeepContext(t, ctx, k, mock, ui, false)

	require.ErrorContains(t, err, "hand merged home files to dev")
	require.ErrorIs(t, err, context.Canceled)
	require.NotContains(t, err.Error(), "partially merged")
	require.Empty(t, vol)
	require.Len(t, sandbox.calls, 3)
	requireChownCall(t, sandbox.calls[1])
	requireChownCall(t, sandbox.calls[2])
	require.Empty(t, ui.InfoCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
}

func TestSyncHomeManifestOnKeep_RejectsStateHomeVolumeMismatch(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	theirsEncoded := encodedMergeManifest(t, theirs)
	const otherVolume = "agents-sandbox-home-mergeproj-other"
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   otherVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	refs := useDockerManifest(t, []byte(theirsEncoded), nil)
	mock := newMergeMock(newMergeSandbox())
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.ErrorIs(t, err, errHomeStateChangedConcurrently)
	require.ErrorContains(t, err, "before merge")
	require.Empty(t, vol)
	require.Empty(t, *refs)
	require.Empty(t, mock.CreatedSandboxes)
	require.Empty(t, ui.InfoCalls)
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
	require.Equal(t, otherVolume, st.HomeVolume)
}

func TestSyncHomeManifestOnKeep_PartialFailureChownErrorIsSurfaced(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	base := mergeManifest(t, "a")
	theirs := mergeManifest(t, "b")
	baseEncoded := encodedMergeManifest(t, base)
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	useDockerManifest(t, []byte(encodedMergeManifest(t, theirs)), nil)
	sandbox := newMergeSandbox()
	sandbox.result = msbtest.NewTestResult(false, 1, "", "merge boom", nil)
	chownErr := errors.New("partial chown failed")
	sandbox.chownErr = chownErr
	mock := newMergeMock(sandbox)
	forbidVolumeOperations(t, mock)
	ui := &termiotest.Mock{}

	_, err := applyKeep(t, k, mock, ui, false)

	require.ErrorContains(t, err, "home merge failed (exit 1): merge boom")
	require.ErrorContains(t, err, "hand partially merged home files to dev")
	require.ErrorIs(t, err, chownErr)
	require.Len(t, sandbox.calls, 2)
	requireChownCall(t, sandbox.calls[1])
}

func TestSyncHomeManifestOnKeep_TransportErrorWarnsAndLeavesStateUnchanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	useDockerManifest(t, nil, errors.New("daemon unavailable"))
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Empty(t, mock.CreatedSandboxes)
	require.Empty(t, ui.InfoCalls)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "failed to read home manifest from image")
	require.Contains(t, ui.WarnCalls[0], "daemon unavailable")
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
}

func TestSyncHomeManifestOnKeep_FallbacksRejectConcurrentHomeVolumeChange(t *testing.T) {
	const otherVolume = "agents-sandbox-home-mergeproj-other"
	for name, readErr := range map[string]error{
		"missing manifest": cerrdefs.ErrNotFound.WithMessage("no home manifest"),
		"read failure":     errors.New("daemon unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := mergeTestKey()
			baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
			require.NoError(t, seedHomeState(k, state.HomeState{
				HomeVolume:      mergeTestOldVolume,
				ImageDigest:     mergeTestOldDigest,
				HomeManifest:    baseEncoded,
				PendingHomeSync: true,
			}))
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ReadImageFileFn: func(context.Context, string, string) ([]byte, error) {
					require.NoError(t, state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
						cur.HomeVolume = otherVolume
						return true, nil
					}))
					return nil, readErr
				},
			})
			mock := newMergeMock(nil)
			forbidVolumeOperations(t, mock)
			forbidSandboxCreation(t, mock)
			ui := &termiotest.Mock{}

			vol, err := applyKeep(t, k, mock, ui, false)

			require.ErrorIs(t, err, errHomeStateChangedConcurrently)
			require.ErrorContains(t, err, "before merge")
			require.Empty(t, vol)
			require.Empty(t, mock.CreatedSandboxes)
			st, readErrState := state.ReadState(k)
			require.NoError(t, readErrState)
			require.Equal(t, otherVolume, st.HomeVolume)
			require.Equal(t, mergeTestOldDigest, st.ImageDigest)
			require.Equal(t, baseEncoded, st.HomeManifest)
			require.True(t, st.PendingHomeSync)
		})
	}
}

func TestSyncHomeManifestOnKeep_FallbackStateErrors(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		mutate  func(t *testing.T, statePath string)
		wantErr string
	}{
		{
			name: "missing state is a no-op",
			mutate: func(t *testing.T, statePath string) {
				require.NoError(t, os.Remove(statePath))
			},
		},
		{
			name: "unreadable state surfaces",
			mutate: func(t *testing.T, statePath string) {
				require.NoError(t, os.Remove(statePath))
				require.NoError(t, os.Mkdir(statePath, 0o700))
			},
			wantErr: "read home state",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := mergeTestKey()
			baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
			require.NoError(t, seedHomeState(k, state.HomeState{
				HomeVolume:   mergeTestOldVolume,
				ImageDigest:  mergeTestOldDigest,
				HomeManifest: baseEncoded,
			}))
			statePath := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent, "state.yaml")
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ReadImageFileFn: func(context.Context, string, string) ([]byte, error) {
					testCase.mutate(t, statePath)
					return nil, errors.New("daemon unavailable")
				},
			})
			mock := newMergeMock(nil)
			forbidVolumeOperations(t, mock)
			forbidSandboxCreation(t, mock)
			ui := &termiotest.Mock{}

			vol, err := applyKeep(t, k, mock, ui, false)

			if testCase.wantErr != "" {
				require.ErrorContains(t, err, testCase.wantErr)
				require.Empty(t, vol)
				return
			}
			require.NoError(t, err)
			require.Equal(t, mergeTestOldVolume, vol)
			_, readErr := state.ReadState(k)
			require.ErrorIs(t, readErr, state.ErrStateNotFound)
		})
	}
}

func TestSyncHomeManifestOnKeep_MissingImageWarnsAndLeavesStateUnchanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
	}))
	missingImage := fmt.Errorf("%w: %w", docker.ErrImageNotFound, cerrdefs.ErrNotFound.WithMessage("No such image"))
	useDockerManifest(t, nil, missingImage)
	mock := newMergeMock(nil)
	forbidVolumeOperations(t, mock)
	forbidSandboxCreation(t, mock)
	ui := &termiotest.Mock{}

	vol, err := applyKeep(t, k, mock, ui, false)

	require.NoError(t, err)
	require.Equal(t, mergeTestOldVolume, vol)
	require.Empty(t, mock.CreatedSandboxes)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "failed to read home manifest from image")
	st, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, mergeTestOldDigest, st.ImageDigest)
	require.Equal(t, baseEncoded, st.HomeManifest)
}
