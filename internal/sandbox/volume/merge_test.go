package volume

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	mergeTestOldVolume = "agents-sandbox-home-mergeproj-old"
	mergeTestOldDigest = "sha256:old"
	mergeTestNewDigest = "sha256:new"
)

func mergeTestKey() state.Key {
	return state.Key{Slug: "mergeproj", Agent: "opencode"}
}

func mergeTestImageInfo() image.ImageInfo {
	return image.ImageInfo{
		DockerTag: "merge-img:latest",
		Ref:       "merge-ref",
		Digest:    mergeTestNewDigest,
	}
}

func mergeManifest(t *testing.T, digestChar string) homemanifest.Manifest {
	t.Helper()
	return homemanifest.Manifest{
		Version: homemanifest.Version,
		Entries: []homemanifest.Entry{{
			Path:          "config/app.conf",
			Kind:          homemanifest.KindFile,
			Mode:          0o644,
			Size:          12,
			MtimeUnixNano: 42,
			Digest:        strings.Repeat(digestChar, 64),
		}},
	}
}

func encodedMergeManifest(t *testing.T, manifest homemanifest.Manifest) string {
	t.Helper()
	data, err := manifest.Encode()
	require.NoError(t, err)
	return string(data)
}

type mergeExecCall struct {
	command string
	args    []string
	req     msb.ExecRequest
}

type mergeSandbox struct {
	*msbtest.MockSandbox

	calls  []mergeExecCall
	result msb.ShellResult
	err    error
}

func newMergeSandbox() *mergeSandbox {
	return &mergeSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "merge"}}
}

func (s *mergeSandbox) Exec(
	_ context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls = append(s.calls, mergeExecCall{
		command: command,
		args:    append([]string(nil), args...),
		req:     req,
	})
	if s.err != nil {
		return nil, s.err
	}
	if s.result != nil {
		return s.result, nil
	}
	return msbtest.NewTestResult(true, 0, "{}", "", nil), nil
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

func useDockerManifest(t *testing.T, data []byte, readErr error) *[]string {
	t.Helper()
	var refs []string
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ReadImageFileFn: func(_ context.Context, imageRef, path string) ([]byte, error) {
			refs = append(refs, imageRef)
			if path != image.HomeManifestPath {
				t.Errorf("ReadImageFile path = %q, want %q", path, image.HomeManifestPath)
			}
			return data, readErr
		},
	})
	return &refs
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
	return NewManager(docker.Get()).ApplyHomeAction(
		context.Background(),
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
	require.Len(t, sandbox.calls, 1)
	call := sandbox.calls[0]
	require.Equal(t, guest.HelperPath, call.command)
	require.Equal(t, []string{"home-merge", homeMount}, call.args)
	var request homemanifest.MergeRequest
	require.NoError(t, json.Unmarshal(call.req.StdinBytes, &request))
	require.NotNil(t, request.Base)
	require.Equal(t, base, *request.Base)
	require.Equal(t, theirs, request.Theirs)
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
				HomeVolume:   mergeTestOldVolume,
				ImageDigest:  mergeTestOldDigest,
				HomeManifest: baseEncoded,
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
			require.Empty(t, vol)
			require.Len(t, sandbox.calls, 1)
			require.Empty(t, mock.RemovedVolumes)
			require.Empty(t, ui.InfoCalls)
			st, err := state.ReadState(k)
			require.NoError(t, err)
			require.Equal(t, mergeTestOldDigest, st.ImageDigest)
			require.Equal(t, baseEncoded, st.HomeManifest)
			require.Equal(t, mergeTestOldVolume, st.HomeVolume)
		})
	}
}

func TestSyncHomeManifestOnKeep_MissingImageManifestRecordsDigestWithoutMerge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	baseEncoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	require.NoError(t, seedHomeState(k, state.HomeState{
		HomeVolume:   mergeTestOldVolume,
		ImageDigest:  mergeTestOldDigest,
		HomeManifest: baseEncoded,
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
	require.Equal(t, mergeTestOldVolume, st.HomeVolume)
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
			require.Len(t, sandbox.calls, 1)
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
		stateManifest string
		imageData     []byte
	}{
		"malformed image manifest": {
			stateManifest: validEncoded,
			imageData:     []byte(`{"v":1,"e":[`),
		},
		"malformed state manifest": {
			stateManifest: `{"v":1,"e":[`,
			imageData:     []byte(validEncoded),
		},
		"unsafe state manifest": {
			stateManifest: unsafe,
			imageData:     []byte(validEncoded),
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
