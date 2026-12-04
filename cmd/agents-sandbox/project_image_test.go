package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// subdirectoryOfProject prepares an isolated project checkout and moves the
// process into a subdirectory of it, returning that subdirectory. The resolved
// bind root is then the checkout root, which differs from the working directory.
func subdirectoryOfProject(t *testing.T) string {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	root := newOriginClone(t)
	subdirectory := filepath.Join(root, "sub")
	require.NoError(t, os.MkdirAll(subdirectory, 0o755))
	t.Chdir(subdirectory)
	return subdirectory
}

// recordingImageOperation returns an image operation that records the key it
// was called with and returns the given result.
func recordingImageOperation(
	info image.ImageInfo,
	err error,
) (projectImageOperation, *[]state.Key) {
	var calls []state.Key
	operation := func(_ context.Context, key state.Key, _ string) (image.ImageInfo, error) {
		calls = append(calls, key)
		return info, err
	}
	return operation, &calls
}

func setupProjectImageFixture(t *testing.T) (configpaths.ConfigPaths, state.Key) {
	t.Helper()
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	checkoutKey := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	require.NoError(t, seedHomeState(checkoutKey, state.HomeState{HomeVolume: "home-vol"}))
	return configpaths.Get(), checkoutKey
}

func TestAdoptAndPrepareImageRunsTheOperationForTheAdoptedKeyAndRecordsItsVersion(t *testing.T) {
	paths, checkoutKey := setupProjectImageFixture(t)
	operation, calls := recordingImageOperation(image.ImageInfo{AgentVersion: "4.5.6"}, nil)

	key, info, err := adoptAndPrepareImage(
		context.Background(), paths, &msbtest.MockMsbClient{}, defaultAgentName, false, &termiotest.Mock{}, operation,
	)

	require.NoError(t, err)
	require.Equal(t, checkoutKey, key)
	require.Equal(t, "4.5.6", info.AgentVersion)
	require.Equal(t, []state.Key{checkoutKey}, *calls)
	recorded, err := state.ReadState(checkoutKey)
	require.NoError(t, err)
	require.Equal(t, "4.5.6", recorded.AgentVersion)
}

func TestAdoptAndPrepareImagePassesTheResolvedBindRoot(t *testing.T) {
	paths, _ := setupProjectImageFixture(t)
	var gotBindRoot string
	operation := func(_ context.Context, _ state.Key, bindRoot string) (image.ImageInfo, error) {
		gotBindRoot = bindRoot
		return image.ImageInfo{AgentVersion: "4.5.6"}, nil
	}

	_, _, err := adoptAndPrepareImage(
		context.Background(), paths, &msbtest.MockMsbClient{}, defaultAgentName, false, &termiotest.Mock{}, operation,
	)
	require.NoError(t, err)

	identity, err := git.ResolveIdentity(".")
	require.NoError(t, err)
	require.Equal(t, identity.BindRoot, gotBindRoot)
}

// TestPrepareVolumeOpPassesTheResolvedBindRoot pins the volume ops' image
// ensure wiring: the bind root handed to the build comes from the resolved
// identity, so the CA containment check sees the /workspace tree.
func TestPrepareVolumeOpPassesTheResolvedBindRoot(t *testing.T) {
	// Run from a subdirectory, so the bind root (the checkout root) differs from
	// the working directory and the assertion below can tell them apart.
	cwd := subdirectoryOfProject(t)
	dockertest.WithNoopDockerMock(t)
	withMockAgentVersion(t, "9.9.9")
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

	var got image.BuildOptions
	orig := ensureImageFn
	ensureImageFn = func(
		_ context.Context,
		_ docker.Client,
		_ configpaths.ConfigPaths,
		_ agent.Agent,
		_ string,
		_ []byte,
		opts image.BuildOptions,
		_ termio.UI,
	) (image.ImageInfo, error) {
		got = opts
		return image.ImageInfo{AgentVersion: "9.9.9"}, nil
	}
	t.Cleanup(func() { ensureImageFn = orig })
	cmd, _ := setupCommandFixtures(t, cmdVolume, cmdReset)

	if _, _, err := prepareVolumeOp(cmd, &termiotest.Mock{}, false); err != nil {
		t.Fatalf("prepareVolumeOp: %v", err)
	}
	identity, err := git.ResolveIdentity(".")
	require.NoError(t, err)
	require.Equal(t, identity.BindRoot, got.ProjectRoot)
	require.NotEqual(t, cwd, got.ProjectRoot, "the bind root must not be the working directory")
}

func TestAdoptAndPrepareImageDryRunSkipsTheOperation(t *testing.T) {
	paths, checkoutKey := setupProjectImageFixture(t)
	operation, calls := recordingImageOperation(image.ImageInfo{AgentVersion: "4.5.6"}, nil)

	key, info, err := adoptAndPrepareImage(
		context.Background(), paths, &msbtest.MockMsbClient{}, defaultAgentName, true, &termiotest.Mock{}, operation,
	)

	require.NoError(t, err)
	require.Equal(t, checkoutKey, key)
	require.Equal(t, image.ImageInfo{}, info)
	require.Empty(t, *calls)
	recorded, err := state.ReadState(checkoutKey)
	require.NoError(t, err)
	require.Empty(t, recorded.AgentVersion)
}

func TestAdoptAndPrepareImageReturnsTheOperationErrorWithoutRecording(t *testing.T) {
	paths, checkoutKey := setupProjectImageFixture(t)
	operationErr := errors.New("image failed")
	operation, _ := recordingImageOperation(image.ImageInfo{AgentVersion: "4.5.6"}, operationErr)

	_, _, err := adoptAndPrepareImage(
		context.Background(), paths, &msbtest.MockMsbClient{}, defaultAgentName, false, &termiotest.Mock{}, operation,
	)

	require.ErrorIs(t, err, operationErr)
	recorded, err := state.ReadState(checkoutKey)
	require.NoError(t, err)
	require.Empty(t, recorded.AgentVersion)
}

func TestAdoptAndPrepareImageWarnsWhenRecordingTheVersionFails(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	checkoutKey := state.Key{Slug: git.MustCheckoutSlug(), Agent: defaultAgentName}
	// A directory at the state file's path makes the version write fail.
	require.NoError(t, os.MkdirAll(filepath.Join(state.KeyDir(checkoutKey), "state.yaml"), 0o700))
	operation, _ := recordingImageOperation(image.ImageInfo{AgentVersion: "4.5.6"}, nil)
	ui := &termiotest.Mock{}

	_, info, err := adoptAndPrepareImage(
		context.Background(), configpaths.Get(), &msbtest.MockMsbClient{}, defaultAgentName, false, ui, operation,
	)

	require.NoError(t, err)
	require.Equal(t, "4.5.6", info.AgentVersion)
	assertWarnContains(t, ui, "could not persist the agent version")
}

func TestAdoptAndPrepareImageFailsClosedOnAnAdoptionError(t *testing.T) {
	clone := newOriginClone(t)
	identity := mustIdentity(t, clone)
	t.Chdir(clone)
	configpathstest.WithMockConfigPaths(t)
	writeUnparsableLegacyState(t, state.Key{Slug: identity.RepoSlug, Agent: defaultAgentName})
	operation, calls := recordingImageOperation(image.ImageInfo{}, nil)

	_, _, err := adoptAndPrepareImage(
		context.Background(), configpaths.Get(), &msbtest.MockMsbClient{}, defaultAgentName, false, &termiotest.Mock{},
		operation,
	)

	require.ErrorContains(t, err, "adopt legacy identity")
	require.Error(t, errors.Unwrap(err))
	require.Empty(t, *calls)
}

func TestAdoptAndPrepareImageFailsOnAnUnresolvableIdentity(t *testing.T) {
	t.Chdir(unresolvableIdentityDir(t))
	configpathstest.WithMockConfigPaths(t)
	operation, calls := recordingImageOperation(image.ImageInfo{}, nil)

	_, _, err := adoptAndPrepareImage(
		context.Background(), configpaths.Get(), &msbtest.MockMsbClient{}, defaultAgentName, false, &termiotest.Mock{},
		operation,
	)

	require.Error(t, err)
	require.Empty(t, *calls)
}
