package prepare

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// TestReadLiveProjectVMWithoutVM pins the first-run case: no project VM exists,
// so there is nothing to read and the zero value is returned.

func TestReadLiveProjectVMWithoutVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)

	live, err := readLiveProjectVM(context.Background(), &msbtest.MockMsbClient{}, testVMKey(), nil, &ui)
	if err != nil {
		t.Fatalf("readLiveProjectVM: %v", err)
	}
	if live.handle != nil || live.config != nil || live.configUnreadable || live.agentConfigFiles != nil {
		t.Errorf("readLiveProjectVM without a VM = %+v, want the zero value", live)
	}
}

// TestReadLiveProjectVMLookupError pins the fail-closed lookup: a lookup that
// cannot confirm the VM absent aborts instead of being read as "no VM".
func TestReadLiveProjectVMLookupError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lookupErr := errors.New("msb unreachable")
	client := (&msbtest.MockMsbClient{}).SetGetSandboxErr(lookupErr)

	_, err := readLiveProjectVM(context.Background(), client, testVMKey(), nil, &ui)
	if !errors.Is(err, lookupErr) {
		t.Fatalf("readLiveProjectVM error = %v, want %v", err, lookupErr)
	}
	if !contains(err.Error(), "locate project VM") {
		t.Errorf("readLiveProjectVM error = %v, want it to name the VM lookup", err)
	}
}

// TestReadLiveProjectVMReadsAgentConfigAndDetaches pins the one attach the
// read performs: it reads the agent config files through a connection to the
// running VM and detaches under a context derived from the caller's, not a
// fresh context.Background() (#341).
func TestReadLiveProjectVMReadsAgentConfigAndDetaches(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	const configPath = "/home/dev/.config/opencode/opencode.json"
	var detachContexts []context.Context
	connected := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{configPath: []byte(`{"model":"m"}`)}),
		DetachFn: func(ctx context.Context) error {
			detachContexts = append(detachContexts, ctx)
			return nil
		},
	}
	vmConfig := &msb.SandboxConfig{Image: "img:tag"}
	handle := &msbtest.MockSandboxHandle{Cfg: vmConfig, ConnectSb: connected}
	client := (&msbtest.MockMsbClient{}).SetGotSandbox(handle)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), callerContextKey{}, "caller"))
	defer cancel()

	live, err := readLiveProjectVM(ctx, client, testVMKey(), []string{configPath}, &ui)
	if err != nil {
		t.Fatalf("readLiveProjectVM: %v", err)
	}
	if live.handle != handle {
		t.Errorf("handle = %v, want the looked-up handle", live.handle)
	}
	if live.config != vmConfig || live.configUnreadable {
		t.Errorf("config = %v (unreadable %v), want the VM's readable config", live.config, live.configUnreadable)
	}
	if got := string(live.agentConfigFiles[configPath]); got != `{"model":"m"}` {
		t.Errorf("agent config file = %q, want the VM's content", got)
	}
	if len(detachContexts) != 1 {
		t.Fatalf("detached %d times, want exactly once", len(detachContexts))
	}
	if detachContexts[0].Value(callerContextKey{}) != "caller" {
		t.Error("detach did not run under a context derived from the caller's")
	}
	cancel()
	if detachContexts[0].Err() != nil {
		t.Error("detach context is cancelled with the caller's; the cleanup must outlive a cancelled run")
	}
}

// TestReadLiveProjectVMConnectFailureKeepsHandle pins a VM that cannot be
// connected (e.g. stopped): its handle and config still feed the decision, and
// only the agent config comparison is skipped.
func TestReadLiveProjectVMConnectFailureKeepsHandle(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	handle := &msbtest.MockSandboxHandle{Cfg: &msb.SandboxConfig{}, ConnectErr: errors.New("not running")}
	client := (&msbtest.MockMsbClient{}).SetGotSandbox(handle)

	live, err := readLiveProjectVM(context.Background(), client, testVMKey(), []string{"/x"}, &ui)
	if err != nil {
		t.Fatalf("readLiveProjectVM: %v", err)
	}
	if live.handle != handle {
		t.Errorf("handle = %v, want the looked-up handle", live.handle)
	}
	if live.agentConfigFiles != nil {
		t.Errorf("agent config files = %v, want nil when the VM cannot be connected", live.agentConfigFiles)
	}
	assertVerbose(t, &ui, "connecting to existing VM failed: not running")
}

// TestResolveReconfigDecisionNoVMSkipsRecreate guards against over-triggering: with no VM
// present, a changed setting must not force a recreate (the VM is created fresh
// with the desired config anyway).
func TestResolveReconfigDecisionNoVMSkipsRecreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no VM"}
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	volumes := volume.NewManager(docker.Get())

	cfs := loadOpencodeConfigFiles(t, &ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{
			Agent:   "opencode2",
			Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
		},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:new"},
		"vol",
		state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected no recreate when no VM exists, even with changed settings")
	}
}

// TestResolveReconfigDecisionNoVMResolvesHomeActionForExistingVolume pins that
// an image change over an existing home with no project VM still resolves the
// home action the new VM's run must apply.
func TestResolveReconfigDecisionNoVMResolvesHomeActionForExistingVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no VM"}
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	volumes := volume.NewManager(docker.Get())
	cfs := loadOpencodeConfigFiles(t, &ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: "keep"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:new"},
		"vol",
		state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"},
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected no recreate when no VM exists")
	}
	if decision.HomeAction == nil || *decision.HomeAction != volume.ActionKeep {
		t.Fatalf("HomeAction = %v, want keep for the existing home volume", decision.HomeAction)
	}
}

// TestResolveReconfigDecisionNoVMDoesNotResolveHomeActionWithoutHome pins that
// a fresh home (no existing volume) needs no home action when the VM is absent.
func TestResolveReconfigDecisionNoVMDoesNotResolveHomeActionWithoutHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no VM"}
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	volumes := volume.NewManager(docker.Get())
	cfs := loadOpencodeConfigFiles(t, &ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: "keep"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:new"},
		"",
		state.HomeState{ImageDigest: "sha256:old"},
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.HomeAction != nil {
		t.Fatalf("HomeAction = %v, want nil without an existing home volume", *decision.HomeAction)
	}
}

// TestResolveReconfigDecisionNoVMResolvesPendingHomeSync pins that a pending
// home sync resolves the keep action even when the recorded image digest
// already matches the current image.
func TestResolveReconfigDecisionNoVMResolvesPendingHomeSync(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no VM"}
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	volumes := volume.NewManager(docker.Get())
	cfs := loadOpencodeConfigFiles(t, &ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: "keep"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:same"},
		"vol",
		state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same", PendingHomeSync: true},
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected no recreate when no VM exists")
	}
	if decision.HomeAction == nil || *decision.HomeAction != volume.ActionKeep {
		t.Fatalf("HomeAction = %v, want keep for the pending home sync", decision.HomeAction)
	}
}

// TestResolveReconfigDecisionPendingHomeSyncForcesRecreate pins that a pending
// home sync on an existing VM marked the same image still recreates the VM so
// the mounted home volume can be merged safely.
func TestResolveReconfigDecisionPendingHomeSyncForcesRecreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{Agent: "opencode2", TmpSize: "2G", WorkspaceQuota: "16G"}
	f := newReconfigFixture(t, launcherLiveMounts(2048, 16384, "vol"), nil)
	hs := matchingHomeState(opts.Network)
	hs.PendingHomeSync = true

	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		f.client,
		f.volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		opts,
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: hs.ImageDigest},
		f.homeVol,
		hs,
		f.cfs,
		f.ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Fatal("expected a recreate for the pending home sync")
	}
	if decision.HomeAction == nil || *decision.HomeAction != volume.ActionKeep {
		t.Fatalf("HomeAction = %v, want keep for the pending home sync", decision.HomeAction)
	}
	assertRebuildReason(t, f.ui, pendingHomeSyncChangeLabel)
}

// TestResolveReconfigDecisionNeedsNoVMAccess pins the split of #341: planning
// works from the facts read up front, so it runs without an msb client at all.
func TestResolveReconfigDecisionNeedsNoVMAccess(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			t.Fatal("resolveReconfigDecision looked up the VM; it must plan from the facts it is given")
			return nil, errors.New("unexpected VM lookup")
		},
	})
	ui := termiotest.NewTestMock(t)
	cfs := loadOpencodeConfigFiles(t, &ui)
	live := liveProjectVM{
		handle:           &msbtest.MockSandboxHandle{},
		configUnreadable: true,
	}

	decision, err := resolveReconfigDecision(
		context.Background(),
		volume.NewManager(docker.Get()),
		testVMKey(),
		options.RunOptions{Agent: "opencode2"},
		nil,
		image.ImageInfo{Digest: "sha256:same"},
		"vol",
		state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
		cfs,
		envsecret.EnvSecrets{},
		live,
		volume.ImageChangePolicy{Answer: "", Remember: nil},
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Error("an unreadable VM config read up front must still force a recreate")
	}
}

// TestResolveReconfigDecisionLogsDetachFailure pins that a failing detach from
// the live VM is verbose-logged and does not fail the decision.
func TestResolveReconfigDecisionLogsDetachFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	sh := &msbtest.MockSandboxHandle{
		Cfg: &msb.SandboxConfig{Image: "img:tag", CPUs: 4, MemoryMiB: 4096},
	}
	liveSb := &msbtest.MockSandbox{DetachErr: errors.New("detach failed")}
	sh.ConnectSb = liveSb
	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return sh, nil
	}
	msbtest.WithMsbMock(t, mock)

	volumes := volume.NewManager(docker.Get())
	persisted := state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"}

	ui := termiotest.NewTestMock(t)
	cfs := loadOpencodeConfigFiles(t, &ui)
	_, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:same"},
		"vol",
		persisted,
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !contains(joinStrings(ui.VerboseCalls), "failed to detach") {
		t.Errorf("expected a verbose message about the failed detach, got %v", ui.VerboseCalls)
	}
}

// TestResolveReconfigDecisionRecreatesWhenVMConfigIsUnreadable pins that an
// unreadable existing VM config is warned about and forces a recreate, so the
// run cannot silently reuse a VM whose image, env, or network may differ from
// the desired config.
func TestResolveReconfigDecisionRecreatesWhenVMConfigIsUnreadable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	handle := &msbtest.MockSandboxHandle{
		ConfigErr: errors.New("config read failed"),
		ConnectSb: &msbtest.MockSandbox{},
	}
	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return handle, nil
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"}

	cfs := loadOpencodeConfigFiles(t, &ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:same"},
		"vol",
		persisted,
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Error("expected a forced recreate when the existing VM's config cannot be read")
	}
	if !contains(joinStrings(ui.WarnCalls), "config read failed") {
		t.Errorf("expected a warning naming the config read failure, got %v", ui.WarnCalls)
	}
	if !contains(joinStrings(ui.WarnCalls), "testproj-opencode2") {
		t.Errorf("expected the warning to name the VM, got %v", ui.WarnCalls)
	}
}

// TestResolveReconfigDecisionOffersUnreadableVMConfigToAttachedClients pins
// that with another client attached the forced recreate goes through the
// rebuild prompt, and choosing "keep" defers it.
func TestResolveReconfigDecisionOffersUnreadableVMConfigToAttachedClients(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	tmpRepo := testutil.InitRepo(t)
	t.Chdir(tmpRepo)
	slug := git.MustCheckoutSlug()

	release, err := state.AcquireClientLease(state.Key{Slug: slug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	handle := &msbtest.MockSandboxHandle{
		ConfigErr: errors.New("config read failed"),
		ConnectSb: &msbtest.MockSandbox{},
	}
	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return handle, nil
	}
	msbtest.WithMsbMock(t, mock)

	var prompt string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(p string, _ []termio.Choice, _ string) (string, error) {
			prompt = p
			return "k", nil
		},
	}
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"}

	cfs := loadOpencodeConfigFiles(t, ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: slug, Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:same"},
		"vol",
		persisted,
		cfs,
		ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the forced recreate to be deferred when the user keeps the current VM")
	}
	if !contains(prompt, "unreadable VM config") {
		t.Errorf("rebuild prompt %q does not name the unreadable VM config", prompt)
	}
}

// TestResolveReconfigDecisionRecreatesOnContentIDSwitch pins the structured
// image identity end to end: a live VM whose persisted content reference differs
// from the desired identity recreates the VM even when the persisted image
// digest already matches. That is the state a failed replacement leaves behind —
// the image-change home action records the new digest before the VM is replaced
// — so the content id is the only remaining signal that the live VM is still on
// the old image (specs/runner-image/image-build.md).
func TestResolveReconfigDecisionRecreatesOnContentIDSwitch(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const slug = "testproj"
	const desiredContentID = "9f2c1a7b4d6e0f31"
	f := newReconfigFixtureForImage(
		t,
		naming.ContentImageRef(slug, "opencode2", "0123456789abcdef"),
		launcherLiveMounts(1024, 16384, "vol"),
		nil,
	)

	// The persisted digest already equals the desired one, so imageChanged is
	// false and only the content id can drive the recreate.
	persisted := matchingHomeState(network.Policy{})
	info := image.ImageInfo{
		Ref:      naming.ContentImageRef(slug, "opencode2", desiredContentID),
		Identity: naming.ImageIdentity{Slug: slug, Agent: "opencode2", ContentID: desiredContentID},
		Digest:   persisted.ImageDigest,
	}

	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		f.client,
		f.volumes,
		state.Key{Slug: slug, Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		info,
		f.homeVol,
		persisted,
		f.cfs,
		f.ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Error("expected a recreate when the persisted content id differs from the desired one")
	}
	assertRebuildReason(t, f.ui, imageChangeLabel)
}

// TestResolveReconfigDecisionNamesTheChangedImageDigest pins that a later run
// which only changed the runner-image digest under the same reference names
// the old and new digest in the rebuild warning.
func TestResolveReconfigDecisionNamesTheChangedImageDigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const slug = "testproj"
	ref := naming.RunnerImageRef(slug, "opencode2")
	f := newReconfigFixtureForImage(t, ref, launcherLiveMounts(1024, 16384, "vol"), nil)
	persisted := matchingHomeState(network.Policy{})
	persisted.ImageDigest = "sha256:old"
	info := image.ImageInfo{
		Ref:      ref,
		Identity: naming.ImageIdentity{Slug: slug, Agent: "opencode2"},
		Digest:   "sha256:new",
	}

	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		f.client,
		f.volumes,
		state.Key{Slug: slug, Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		info,
		f.homeVol,
		persisted,
		f.cfs,
		f.ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Fatal("expected a recreate when the image digest changes")
	}
	assertRebuildReason(t, f.ui, "image: sha256:old → sha256:new")
}

// TestResolveReconfigDecisionClampsTheNamedMemoryToTheHostMaximum pins that the
// memory named in the rebuild warning is what the recreated VM boots with: a
// request above the host's maximum is shown clamped to it.
func TestResolveReconfigDecisionClampsTheNamedMemoryToTheHostMaximum(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore := hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 })
	t.Cleanup(restore)

	handle := &msbtest.MockSandboxHandle{
		Cfg: &msb.SandboxConfig{
			Image: "img:tag", CPUs: 4, MemoryMiB: 4096, MaxMemoryMiB: 8192,
		},
		Mounts: launcherLiveMounts(1024, 16384, "vol"),
	}
	handle.ConnectSb = &msbtest.MockSandbox{}
	client := &msbtest.MockMsbClient{}
	client.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}
	msbtest.WithMsbMock(t, client)
	ui := termiotest.NewTestMock(t)
	f := reconfigFixture{
		client:  client,
		volumes: volume.NewManager(docker.Get()),
		ui:      &ui,
		cfs:     loadOpencodeConfigFiles(t, &ui),
		homeVol: "vol",
	}
	opts := options.RunOptions{Agent: "opencode2", Memory: "32G"}

	recreate, err := f.decide(t, opts, matchingHomeState(opts.Network))
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !recreate {
		t.Fatal("expected a recreate for a memory raise above the boot maximum")
	}
	assertRebuildReason(t, f.ui, "memory above boot maximum: 4096M → 16384M")
}

// TestResolveReconfigDecisionReusesVMOnSameContentIdentity pins the tolerance
// side: a live VM persisted under the name spelling of the desired identity is
// reused, so the content-addressing change alone never recreates an existing VM.
func TestResolveReconfigDecisionReusesVMOnSameContentIdentity(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const slug = "testproj"
	const contentID = "9f2c1a7b4d6e0f31"
	f := newReconfigFixtureForImage(
		t,
		naming.RunnerImageRef(slug, "opencode2"),
		launcherLiveMounts(1024, 16384, "vol"),
		nil,
	)

	persisted := matchingHomeState(network.Policy{})
	info := image.ImageInfo{
		Ref:      naming.ContentImageRef(slug, "opencode2", contentID),
		Identity: naming.ImageIdentity{Slug: slug, Agent: "opencode2", ContentID: contentID},
		Digest:   persisted.ImageDigest,
	}

	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		f.client,
		f.volumes,
		state.Key{Slug: slug, Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		info,
		f.homeVol,
		persisted,
		f.cfs,
		f.ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Errorf("expected no recreate for the name spelling of the desired image, got %+v", f.ui.VerboseCalls)
	}
}

// TestResolveReconfigDecisionQuitAtRecreatePrompt pins that with another client
// attached an image change prompts the user, and choosing "quit" aborts with an
// error.
func TestResolveReconfigDecisionQuitAtRecreatePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	tmpRepo := testutil.InitRepo(t)
	t.Chdir(tmpRepo)
	slug := git.MustCheckoutSlug()

	release, err := state.AcquireClientLease(state.Key{Slug: slug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	mock := reconfigMockClient()
	msbtest.WithMsbMock(t, mock)

	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "q", nil
		},
	}
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"}

	cfs := loadOpencodeConfigFiles(t, ui)
	_, err = readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: slug, Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		"vol",
		persisted,
		cfs,
		ui,
	)
	if err == nil {
		t.Fatal("expected an error when the user quits the rebuild prompt")
	}
}

// TestResolveReconfigDecisionResolvesRecordedFingerprintDifferences pins how
// the env, secret and network fingerprints recorded for a running VM drive the
// decision: an env difference applies live with a daemon restart, while secret
// and network differences recreate the VM; matching fingerprints reuse it. Each
// case starts from a state matching the desired config and changes one
// fingerprint.
func TestResolveReconfigDecisionResolvesRecordedFingerprintDifferences(t *testing.T) {
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}
	desired := envsecret.EnvSecrets{
		Vars:    map[string]string{"FOO": "bar"},
		Secrets: []msb.SecretEntry{{EnvVar: "TOKEN", Value: "secret"}},
	}
	matching := func() state.HomeState {
		return state.HomeState{
			HomeVolume:   "vol",
			ImageDigest:  "sha256:samedigest",
			EnvState:     state.BuildEnvState(desired.Vars),
			SecretState:  state.BuildSecretState(desired.Secrets),
			NetworkState: state.BuildNetworkState(policy),
		}
	}
	cases := []struct {
		name                 string
		recorded             func() state.HomeState
		desired              envsecret.EnvSecrets
		wantRecreate         bool
		wantModifyEnv        bool
		wantModifyMounts     bool
		wantRestart          bool
		wantFallbackRecreate bool
	}{
		{name: "all fingerprints match", recorded: matching, desired: desired},
		{
			name: "nothing recorded and no env or secrets configured",
			recorded: func() state.HomeState {
				recorded := matching()
				recorded.EnvState, recorded.SecretState = state.EnvState{}, state.SecretState{}
				return recorded
			},
			desired: envsecret.EnvSecrets{},
		},
		{
			name: "env differs",
			recorded: func() state.HomeState {
				recorded := matching()
				recorded.EnvState = state.EnvState{Hash: "sha256:differenthash", Entries: []string{"OLD_KEY"}}
				return recorded
			},
			desired:              desired,
			wantModifyEnv:        true,
			wantRestart:          true,
			wantFallbackRecreate: true,
		},
		{
			name: "secrets differ",
			recorded: func() state.HomeState {
				recorded := matching()
				recorded.SecretState = state.SecretState{Hash: "sha256:oldsecrethash", Entries: []string{"DB_PASS"}}
				return recorded
			},
			desired:      desired,
			wantRecreate: true,
		},
		{
			name: "network policy differs",
			recorded: func() state.HomeState {
				recorded := matching()
				recorded.NetworkState = state.BuildNetworkState(
					network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
				)
				return recorded
			},
			desired:      desired,
			wantRecreate: true,
		},
		{
			name: "no network policy recorded yet",
			recorded: func() state.HomeState {
				recorded := matching()
				recorded.NetworkState = state.NetworkState{}
				return recorded
			},
			desired:      desired,
			wantRecreate: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			mock := reconfigMockClient()
			msbtest.WithMsbMock(t, mock)
			ui := termiotest.NewTestMock(t)
			configFiles := loadOpencodeConfigFiles(t, &ui)
			k := state.Key{Slug: "testproj", Agent: "opencode2"}
			live, err := readLiveProjectVM(context.Background(), mock, k, configFiles.Keys, &ui)
			if err != nil {
				t.Fatalf("readLiveProjectVM: %v", err)
			}

			decision, err := resolveReconfigDecision(
				context.Background(),
				volume.NewManager(docker.Get()),
				k,
				options.RunOptions{Agent: "opencode2", Network: policy},
				nil,
				image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:samedigest"},
				"vol",
				tc.recorded(),
				configFiles,
				tc.desired,
				live,
				volume.ImageChangePolicy{Answer: "", Remember: nil},
				&ui,
			)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if decision.Recreate != tc.wantRecreate ||
				decision.ModifyEnv != tc.wantModifyEnv ||
				decision.ModifyMounts != tc.wantModifyMounts ||
				decision.Restart != tc.wantRestart ||
				decision.FallbackRecreate != tc.wantFallbackRecreate {
				t.Errorf(
					"decision = %+v, want recreate=%v modifyEnv=%v modifyMounts=%v restart=%v "+
						"fallbackRecreate=%v (warnings: %v)",
					decision,
					tc.wantRecreate,
					tc.wantModifyEnv,
					tc.wantModifyMounts,
					tc.wantRestart,
					tc.wantFallbackRecreate,
					ui.WarnCalls,
				)
			}
		})
	}
}

func TestResolveReconfigDecisionDetectsTmpSizeChangeFromLiveMounts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{TmpSize: "4G"}
	f := newReconfigFixture(t, launcherLiveMounts(1024, 16384, "vol"), nil)

	recreate, err := f.decide(t, opts, matchingHomeState(opts.Network))
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !recreate {
		t.Error("expected a recreate for a tmp size change read from the live VM's mounts")
	}
	assertRebuildReason(t, f.ui, "/tmp tmpfs size")
}

// TestResolveReconfigDecisionWarnsWithTheMountsThatChanged pins #230 end to
// end: a mount change applied alone is announced with the host path it adds and
// the one it drops, read from the entries recorded for the running VM, and a
// state that predates recorded entries says so instead of inventing a diff. It
// resolves to a live mount modify with recreate fallback rather than a rebuild.
// TestResolveReconfigDecisionAnnouncesTheRecordingEnd pins that the ordinary run
// after a learning session announces the recreate with one line, not a network
// policy block: the overlay's recording proxy is launcher-owned, so the
// recorded user entries and this run's policy wind up equal and the marker says
// the difference is the recording. An entry change beside it (a saved egress
// lock) keeps the listing, naming only what the user set.
func TestResolveReconfigDecisionAnnouncesTheRecordingEnd(t *testing.T) {
	recordedBase := network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"old.example"},
	}
	overlay := network.Policy{
		Profiles:     []network.Profile{network.ProfileNone},
		EgressAllow:  []string{"old.example"},
		InterceptTLS: network.InterceptOn,
	}
	overlay = overlay.WithUpstreamCACerts("/tmp/learn-ca.pem")
	overlay.Proxy = network.Proxy{Protocol: network.ProxyHTTPConnect, Address: "127.0.0.1:49991"}

	for _, tc := range []struct {
		name        string
		opts        options.RunOptions
		wantWarn    string
		wantNotWarn string
	}{
		{
			name:        "only the recording ended",
			opts:        options.RunOptions{Agent: "opencode2", Network: recordedBase},
			wantWarn:    "Rebuilding the project VM (learn mode recording ended)",
			wantNotWarn: "proxy: http-connect://127.0.0.1:49991",
		},
		{
			name: "a saved egress lock lists beside the recording end",
			opts: options.RunOptions{
				Agent: "opencode2",
				Network: network.Policy{
					Profiles:    []network.Profile{network.ProfileNone},
					EgressAllow: []string{"new.example", "old.example"},
				},
			},
			wantWarn:    "+ egress-allow: new.example",
			wantNotWarn: "proxy: http-connect://127.0.0.1:49991",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			f := newReconfigFixture(t, launcherLiveMounts(0, 0, "vol"), nil)
			hs := matchingHomeState(overlay)
			hs.LearnRecording = true
			hs.NetworkState = state.NetworkState{Hash: overlay.Fingerprint(), Entries: recordedBase.Describe()}

			recreated, err := f.decide(t, tc.opts, hs)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if !recreated {
				t.Fatalf(
					"decision recreate = false, want a recreate for the recording end (warnings %v)",
					f.ui.WarnCalls,
				)
			}
			warnings := f.ui.WarnCalls
			if tc.wantWarn == "Rebuilding the project VM (learn mode recording ended)" {
				if diff := cmp.Diff([]string{tc.wantWarn}, warnings); diff != "" {
					t.Fatalf("warnings = %v, want exactly the recording-end line (-want +got):\n%s", warnings, diff)
				}
				return
			}
			assertRebuildReason(t, f.ui, tc.wantWarn)
			for _, line := range f.ui.WarnCalls {
				if strings.Contains(line, tc.wantNotWarn) {
					t.Errorf("warnings = %v, want none naming %q", f.ui.WarnCalls, tc.wantNotWarn)
				}
			}
		})
	}
}

func TestResolveReconfigDecisionDoesNotEndActiveLearningSessionForShell(t *testing.T) {
	for _, tc := range []struct {
		name             string
		activeLearnOwner bool
		wantPrompt       bool
	}{
		{name: "active learn owner keeps the recording", activeLearnOwner: true},
		{name: "ended recording keeps the normal prompt", wantPrompt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "testproj", Agent: "opencode2"}
			if tc.activeLearnOwner {
				releaseLearnOwner, err := learn.ClaimSession(key)
				if err != nil {
					t.Fatalf("ClaimSession: %v", err)
				}
				t.Cleanup(releaseLearnOwner)
			}
			releaseClient, err := state.AcquireClientLease(key)
			if err != nil {
				t.Fatalf("AcquireClientLease: %v", err)
			}
			t.Cleanup(releaseClient)

			base := network.Policy{
				Profiles:    []network.Profile{network.ProfileNone},
				EgressAllow: []string{"old.example"},
			}
			overlay := network.Policy{
				Profiles:     []network.Profile{network.ProfileNone},
				EgressAllow:  []string{"old.example"},
				InterceptTLS: network.InterceptOn,
			}
			overlay = overlay.WithUpstreamCACerts("/tmp/learn-ca.pem")
			overlay.Proxy = network.Proxy{Protocol: network.ProxyHTTPConnect, Address: "127.0.0.1:49991"}
			homeState := matchingHomeState(overlay)
			homeState.LearnRecording = true
			homeState.NetworkState = state.NetworkState{Hash: overlay.Fingerprint(), Entries: base.Describe()}

			fixture := newReconfigFixture(t, launcherLiveMounts(0, 0, "vol"), nil)
			fixture.ui.IsInteractiveResult = true
			var prompts []string
			fixture.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				prompts = append(prompts, prompt)
				return "k", nil
			}
			recreated, err := fixture.decide(t, options.RunOptions{Agent: "opencode2", Network: base}, homeState)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if recreated {
				t.Error("shell preparation recreated the VM while a client was attached")
			}
			if diff := cmp.Diff(tc.wantPrompt, len(prompts) > 0); diff != "" {
				t.Errorf("shell preparation proposed a rebuild (-want +got):\n%s", diff)
			}
			if tc.wantPrompt && len(prompts) > 0 && !strings.Contains(prompts[0], "learn mode recording ended") {
				t.Errorf("rebuild prompt %q does not report the ended recording", prompts[0])
			}
			if diff := cmp.Diff([]string(nil), fixture.ui.WarnCalls); diff != "" {
				t.Errorf("shell preparation emitted warnings (-want +got):\n%s", diff)
			}
		})
	}
}

// TestResolveReconfigDecisionProposesTheRecordingEndRecreateWithoutOtherClients
// pins the deferral's boundary: with no other client attached the recording-end
// recreate is still proposed, even while another launcher holds the learn owner
// lock — the deferral only waits for sessions this run would disconnect.
func TestResolveReconfigDecisionProposesTheRecordingEndRecreateWithoutOtherClients(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := testVMKey()
	releaseLearnOwner, err := learn.ClaimSession(key)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	t.Cleanup(releaseLearnOwner)

	base := network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"old.example"},
	}
	overlay := network.Policy{
		Profiles:     []network.Profile{network.ProfileNone},
		EgressAllow:  []string{"old.example"},
		InterceptTLS: network.InterceptOn,
	}
	overlay = overlay.WithUpstreamCACerts("/tmp/learn-ca.pem")
	overlay.Proxy = network.Proxy{Protocol: network.ProxyHTTPConnect, Address: "127.0.0.1:49991"}
	homeState := matchingHomeState(overlay)
	homeState.LearnRecording = true
	homeState.NetworkState = state.NetworkState{Hash: overlay.Fingerprint(), Entries: base.Describe()}

	fixture := newReconfigFixture(t, launcherLiveMounts(0, 0, "vol"), nil)
	fixture.ui.IsInteractiveResult = true
	var prompts []string
	fixture.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		return "k", nil
	}
	recreated, err := fixture.decide(t, options.RunOptions{Agent: "opencode2", Network: base}, homeState)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !recreated {
		t.Error("the recording-end recreate was deferred with no other client attached")
	}
	if diff := cmp.Diff(
		[]string{"Rebuilding the project VM (learn mode recording ended)"},
		fixture.ui.WarnCalls,
	); diff != "" {
		t.Errorf("warnings (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string(nil), prompts); diff != "" {
		t.Errorf("prompts (-want +got):\n%s", diff)
	}
}

// TestResolveReconfigDecisionPromptsForAnUnrelatedRecreateWhileTheLearnOwnerHolds
// pins the deferral's scope: it waits only for a recording-only recreate. A
// recreate forced by another change still goes to the attached clients as the
// normal rebuild prompt, even while another launcher holds the learn owner lock.
func TestResolveReconfigDecisionPromptsForAnUnrelatedRecreateWhileTheLearnOwnerHolds(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := testVMKey()
	releaseLearnOwner, err := learn.ClaimSession(key)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	t.Cleanup(releaseLearnOwner)
	releaseClient, err := state.AcquireClientLease(key)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	t.Cleanup(releaseClient)

	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}
	fixture := newReconfigFixture(t, launcherLiveMounts(1024, 16384, "vol"), nil)
	fixture.ui.IsInteractiveResult = true
	var prompts []string
	fixture.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		return "k", nil
	}
	recreated, err := fixture.decide(
		t,
		options.RunOptions{Agent: "opencode2", Network: policy, TmpSize: "4G"},
		matchingHomeState(policy),
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if recreated {
		t.Error("the unrelated recreate was applied with a client attached")
	}
	if len(prompts) != 1 {
		t.Fatalf("prompts = %v, want the one rebuild prompt for the attached client", prompts)
	}
	if !strings.Contains(prompts[0], "/tmp tmpfs size") {
		t.Errorf("rebuild prompt %q does not name the tmp size change", prompts[0])
	}
}

// TestLearnSessionOwned pins the ownership probe: a free lock reads as
// unowned and the probe gives its claim back so the run can take the session,
// while a held lock reads as owned and the holder's claim survives the probe.
func TestLearnSessionOwned(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()

	if learnSessionOwned(k) {
		t.Error("learnSessionOwned = true for a free lock, want false")
	}
	release, err := learn.ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession after the probe = %v, want the probe's claim released", err)
	}
	release()

	ownerRelease, err := learn.ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	t.Cleanup(ownerRelease)
	if !learnSessionOwned(k) {
		t.Error("learnSessionOwned = false while another launcher holds the lock, want true")
	}
	if _, err := learn.ClaimSession(k); !errors.Is(err, learn.ErrSessionOwned) {
		t.Errorf("ClaimSession after the probe = %v, want the holder's claim untouched", err)
	}
}

func TestResolveReconfigDecisionWarnsWithTheMountsThatChanged(t *testing.T) {
	previous := mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}}
	desired := mounts.Mounts{"/host": {Source: "/"}}
	for _, tc := range []struct {
		name    string
		applied state.MountState
		want    []string
	}{
		{
			name:    "entries recorded",
			applied: state.BuildMountState(previous),
			want:    []string{"- /home/dev/.m2 ← /host/.m2 (read-write)", "+ /host ← / (read-write)"},
		},
		{
			name:    "state predates entries",
			applied: state.MountState{Hash: mounts.Fingerprint(previous)},
			want:    []string{"(previous value not recorded)", "+ /host ← / (read-write)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
			f := newReconfigFixture(t, launcherLiveMounts(0, 0, "vol"), nil)
			hs := matchingHomeState(opts.Network)
			hs.MountState = tc.applied

			decision, err := readAndResolveReconfigDecision(
				context.Background(),
				f.client,
				f.volumes,
				state.Key{Slug: "testproj", Agent: "opencode2"},
				opts,
				image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: hs.ImageDigest},
				f.homeVol,
				hs,
				f.cfs,
				f.ui,
			)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if decision.Recreate || decision.ModifyEnv || !decision.ModifyMounts ||
				decision.Restart || !decision.FallbackRecreate {
				t.Errorf(
					"decision = %+v, want a live mount modify with recreate fallback",
					decision,
				)
			}
			for _, line := range tc.want {
				assertRestartReason(t, f.ui, line)
			}
		})
	}
}

// TestResolveReconfigDecisionCarriesLiveModifyActions pins that the resolved
// live env and mount actions reach the decision the ensure-vm stage consumes,
// along with the fallback-recreate permission and daemon-restart flag.
func TestResolveReconfigDecisionCarriesLiveModifyActions(t *testing.T) {
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}
	recordedWith := func(change func(*state.HomeState)) state.HomeState {
		hs := state.HomeState{
			HomeVolume:   "vol",
			ImageDigest:  "sha256:samedigest",
			NetworkState: state.BuildNetworkState(policy),
		}
		change(&hs)
		return hs
	}
	desiredMounts := mounts.Mounts{"/host": {Source: "/"}}
	tests := []struct {
		name                 string
		recorded             state.HomeState
		opts                 options.RunOptions
		env                  envsecret.EnvSecrets
		wantRecreate         bool
		wantModifyEnv        bool
		wantModifyMounts     bool
		wantRestart          bool
		wantFallbackRecreate bool
	}{
		{
			name: "env change applies live with daemon restart",
			recorded: recordedWith(func(hs *state.HomeState) {
				hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"OLD"}}
			}),
			opts:                 options.RunOptions{Agent: "opencode2", Network: policy},
			env:                  envsecret.EnvSecrets{Vars: map[string]string{"FOO": "bar"}},
			wantModifyEnv:        true,
			wantRestart:          true,
			wantFallbackRecreate: true,
		},
		{
			name: "mount change applies live with fallback recreate",
			recorded: recordedWith(func(hs *state.HomeState) {
				hs.MountState = state.BuildMountState(mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}})
			}),
			opts:                 options.RunOptions{Agent: "opencode2", Network: policy, Mounts: desiredMounts},
			wantModifyMounts:     true,
			wantFallbackRecreate: true,
		},
		{
			name: "unchanged fingerprints remain no-op",
			recorded: recordedWith(func(hs *state.HomeState) {
				hs.EnvState = state.BuildEnvState(map[string]string{"FOO": "bar"})
				hs.MountState = state.BuildMountState(desiredMounts)
			}),
			opts: options.RunOptions{Agent: "opencode2", Network: policy, Mounts: desiredMounts},
			env:  envsecret.EnvSecrets{Vars: map[string]string{"FOO": "bar"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			f := newReconfigFixture(t, launcherLiveMounts(0, 0, "vol"), nil)
			k := state.Key{Slug: "testproj", Agent: "opencode2"}
			live, err := readLiveProjectVM(context.Background(), f.client, k, f.cfs.Keys, f.ui)
			if err != nil {
				t.Fatalf("readLiveProjectVM: %v", err)
			}
			decision, err := resolveReconfigDecision(
				context.Background(),
				f.volumes,
				k,
				tc.opts,
				tc.opts.Mounts,
				image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: tc.recorded.ImageDigest},
				f.homeVol,
				tc.recorded,
				f.cfs,
				tc.env,
				live,
				homeVolumePolicy(configpaths.Get(), tc.opts, k, false),
				f.ui,
			)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if decision.Recreate != tc.wantRecreate ||
				decision.ModifyEnv != tc.wantModifyEnv ||
				decision.ModifyMounts != tc.wantModifyMounts ||
				decision.Restart != tc.wantRestart ||
				decision.FallbackRecreate != tc.wantFallbackRecreate {
				t.Errorf(
					"decision = %+v, want recreate=%v modifyEnv=%v modifyMounts=%v restart=%v fallbackRecreate=%v",
					decision,
					tc.wantRecreate,
					tc.wantModifyEnv,
					tc.wantModifyMounts,
					tc.wantRestart,
					tc.wantFallbackRecreate,
				)
			}
		})
	}
}

func TestResolveReconfigDecisionNoRecreateWhenLiveMountsMatch(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{TmpSize: "2G", WorkspaceQuota: "16G"}
	f := newReconfigFixture(t, launcherLiveMounts(2048, 16384, "vol"), nil)

	recreate, err := f.decide(t, opts, matchingHomeState(opts.Network))
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if recreate {
		t.Error("expected no recreate when the live mounts already match the options")
	}
	for _, line := range f.ui.WarnCalls {
		if strings.Contains(line, "rebuilding the project VM") {
			t.Errorf("expected no rebuild warning, got %q", line)
		}
	}
}

func TestResolveReconfigDecisionRecreatesOnWorkspaceQuotaChange(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{TmpSize: "2G", WorkspaceQuota: "32G"}
	f := newReconfigFixture(t, launcherLiveMounts(2048, 8192, "vol"), nil)

	recreate, err := f.decide(t, opts, matchingHomeState(opts.Network))
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !recreate {
		t.Error("expected a recreate for a workspace quota change read from the live VM's mounts")
	}
	assertRebuildReason(t, f.ui, "/workspace write quota")
}

// TestResolveReconfigDecisionRecreatesOnHomeVolumeChangeFromLiveMounts pins
// that a live VM still mounting the previous home volume is recreated when home
// resolution points at a different one.
func TestResolveReconfigDecisionRecreatesOnHomeVolumeChangeFromLiveMounts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{TmpSize: "2G", WorkspaceQuota: "16G"}
	f := newReconfigFixture(t, launcherLiveMounts(2048, 16384, "old-vol"), nil)

	recreate, err := f.decide(t, opts, matchingHomeState(opts.Network))
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !recreate {
		t.Error("expected a recreate when the live home volume differs from the resolved one")
	}
	assertRebuildReason(t, f.ui, "home volume")
}

func TestResolveReconfigDecisionMountsReadFailureDegrades(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{TmpSize: "2G", WorkspaceQuota: "16G"}
	f := newReconfigFixture(t, nil, errors.New("mounts boom"))

	recreate, err := f.decide(t, opts, matchingHomeState(opts.Network))
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v, want a degraded decision instead of aborting the startup", err)
	}
	if recreate {
		t.Error("expected no recreate when the mounts cannot be read")
	}
	assertVerbose(t, f.ui, "reading VM mounts failed")
}

// TestResolveReconfigDecisionAgentConfigDrivesRestart pins the agent config
// comparison against the files read from the VM: a differing file restarts the
// daemon, a matching one or none read (VM not connected) does not.
func TestResolveReconfigDecisionAgentConfigDrivesRestart(t *testing.T) {
	const mirrorPath = "/home/dev/.config/opencode/AGENTS.md"
	tests := []struct {
		name             string
		agentConfigFiles map[string][]byte
		wantRestart      bool
	}{
		{"differing file", map[string][]byte{mirrorPath: []byte("old")}, true},
		{"matching file", map[string][]byte{mirrorPath: []byte("new")}, false},
		{"nothing read", nil, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			configFiles := &reprovision.ConfigFiles{
				Mirror: map[string][]byte{mirrorPath: []byte("new")},
				Keys:   []string{mirrorPath},
			}
			persisted := matchingHomeState(network.Policy{})
			live := liveProjectVM{
				handle: &msbtest.MockSandboxHandle{},
				config: &msb.SandboxConfig{
					Image:     "img:tag",
					CPUs:      4,
					MemoryMiB: 4096,
					Volumes:   launcherLiveMounts(1024, 16384, "vol"),
				},
				agentConfigFiles: test.agentConfigFiles,
			}

			decision, err := resolveReconfigDecision(
				context.Background(),
				volume.NewManager(docker.Get()),
				testVMKey(),
				options.RunOptions{Agent: "opencode2"},
				nil,
				image.ImageInfo{Ref: "img:tag", Digest: persisted.ImageDigest},
				"vol",
				persisted,
				configFiles,
				envsecret.EnvSecrets{},
				live,
				volume.ImageChangePolicy{Answer: "", Remember: nil},
				&ui,
			)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if decision.Recreate {
				t.Fatalf("decision recreates (%v); only the agent config may differ in this test", ui.VerboseCalls)
			}
			if decision.Restart != test.wantRestart {
				t.Errorf("Restart = %v, want %v", decision.Restart, test.wantRestart)
			}
		})
	}
}

// TestResolveReconfigDecisionDaemonlessAgentConfigRestartsNothing pins the
// wiring of #810: a daemonless agent's differing config file restarts nothing
// and is named in one info line.
func TestResolveReconfigDecisionDaemonlessAgentConfigRestartsNothing(t *testing.T) {
	const mirrorPath = "/home/dev/.codex/AGENTS.md"
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	codex, _ := agent.Lookup("codex")
	persisted := matchingHomeState(network.Policy{})
	live := liveProjectVM{
		handle: &msbtest.MockSandboxHandle{},
		config: &msb.SandboxConfig{
			Image: "img:tag", CPUs: 4, MemoryMiB: 4096, Volumes: launcherLiveMounts(1024, 16384, "vol"),
		},
		agentConfigFiles: map[string][]byte{mirrorPath: []byte("old")},
	}

	decision, err := resolveReconfigDecision(
		context.Background(),
		volume.NewManager(docker.Get()),
		testVMKey(),
		options.RunOptions{Agent: "codex", ResolvedAgent: agent.Resolve(codex)},
		nil,
		image.ImageInfo{Ref: "img:tag", Digest: persisted.ImageDigest},
		"vol",
		persisted,
		&reprovision.ConfigFiles{Mirror: map[string][]byte{mirrorPath: []byte("new")}, Keys: []string{mirrorPath}},
		envsecret.EnvSecrets{},
		live,
		volume.ImageChangePolicy{Answer: "", Remember: nil},
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Restart || decision.Recreate {
		t.Errorf("decision = %+v, want no restart and no recreate for a daemonless agent", decision)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), mirrorPath) {
		t.Errorf("info %v, want the changed file named", ui.InfoCalls)
	}
}

func TestResolveReconfigDecisionAgentConfigChangeOnStoppedVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	// Desired opencode config: a snippet producing {"model":"y"} (new config).
	testutil.WriteFile(t,
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), opencodeAgent(t).ConfigDirName())),
		"a.json",
		`{"model":"y"}`,
	)

	// Existing VM whose Connect fails (stopped/suspended VM):
	// resolveReconfigDecision cannot read live config, so it must neither
	// recreate nor spuriously flag a daemon restart. Provisioning + fresh daemon
	// pickup happen downstream in vm.SetUpSandbox once the VM is started.
	sh := &msbtest.MockSandboxHandle{
		Cfg: &msb.SandboxConfig{Image: "img:tag", CPUs: 4, MemoryMiB: 4096},
	}
	sh.ConnectErr = errors.New("vm not running")
	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return sh, nil
	}
	msbtest.WithMsbMock(t, mock)

	volumes := volume.NewManager(docker.Get())
	persisted := state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:same",
		NetworkState: state.BuildNetworkState(network.Policy{}),
	}

	ui := termiotest.NewTestMock(t)
	cfs := loadOpencodeConfigFiles(t, &ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2"},
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:same"},
		"vol",
		persisted,
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected no recreate for an opencode-config-only change on a stopped VM")
	}
	if decision.Restart {
		t.Error("expected no daemon-restart flag from a stopped VM (fresh daemon picks up config on start)")
	}
}

// TestResolveReconfigDecisionNoHomeActionOnUnchangedDigest pins that the
// home-volume action is resolved only when the image digest changed: a rebuild
// driven by a non-image change must leave HomeAction nil, so no home-volume
// prompt or state write happens for it.
func TestResolveReconfigDecisionNoHomeActionOnUnchangedDigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	opts := options.RunOptions{TmpSize: "4G"} // the tmp-size change forces a recreate
	f := newReconfigFixture(t, launcherLiveMounts(1024, 16384, "vol"), nil)
	hs := matchingHomeState(opts.Network) // the seeded digest matches the run's image

	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		f.client,
		f.volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		opts,
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: hs.ImageDigest},
		f.homeVol,
		hs,
		f.cfs,
		f.ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Fatal("expected a recreate for the tmp-size change")
	}
	if decision.HomeAction != nil {
		t.Error("expected no home-volume action when the image digest is unchanged")
	}
}

func TestResolveReconfigDecisionHomePromptDeferredWhenRebuildDeferred(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := reconfigMockClient()
	msbtest.WithMsbMock(t, mock)

	key := state.Key{Slug: "testproj", Agent: "opencode2"}
	release, err := state.AcquireClientLease(key)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	reconfigPrompted := false
	homePrompted := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, _ []termio.Choice, _ string) (string, error) {
			switch {
			case strings.Contains(prompt, "Applying requires rebuilding"):
				reconfigPrompted = true
				return "k", nil
			case strings.Contains(prompt, "runner image changed"):
				homePrompted = true
			}
			return "", nil
		},
	}
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:old",
	}

	cfs := loadOpencodeConfigFiles(t, ui)
	imageInfo := image.ImageInfo{
		DockerTag: "img:tag",
		Ref:       "img:tag",
		// imageRef == cfg.Image; the digest still identifies the image
		Digest: "sha256:new",
	} // stored digest differs -> image-triggered rebuild
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		key,
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: volume.AnswerAsk},
		imageInfo,
		"vol",
		persisted,
		cfs,
		ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	homeVol, err := applyReconfigHomeAction(
		context.Background(), mock, volumes, key, "vol", imageInfo,
		false, decision, ui,
	)
	if err != nil {
		t.Fatalf("applyReconfigHomeAction: %v", err)
	}
	if !reconfigPrompted {
		t.Error("expected VM-recreate prompt when another client is active")
	}
	if homePrompted {
		t.Error("expected home-volume prompt to be deferred with the VM rebuild")
	}
	if homeVol != "vol" {
		t.Errorf("homeVol = %q, want unchanged %q", homeVol, "vol")
	}
	if decision.Recreate {
		t.Error("expected VM rebuild to be deferred when another client keeps the current VM")
	}
	if decision.Restart {
		t.Error("expected no restart")
	}
	if joined := strings.Join(ui.VerboseCalls, "\n"); !strings.Contains(joined, "image digest changed") {
		t.Errorf("verbose calls = %v, want the image-digest change reason", ui.VerboseCalls)
	}
}

func TestResolveReconfigDecisionHomePromptAskedWhenRebuildConfirmed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)

	mock := reconfigMockClient()
	msbtest.WithMsbMock(t, mock)

	prompted := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, _ []termio.Choice, _ string) (string, error) {
			if strings.Contains(prompt, "runner image changed") {
				prompted = true
				return "k", nil // keep volume
			}
			return "", nil
		},
	}
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:old",
	}
	slug := git.MustCheckoutSlug()
	seedHomeState(state.Key{Slug: slug, Agent: "opencode2"}, persisted)

	cfs := loadOpencodeConfigFiles(t, ui)
	imageInfo := image.ImageInfo{
		DockerTag: "img:new",
		Ref:       "img:new",
		// imageRef != cfg.Image("img:tag") -> image-triggered rebuild
		Digest: "sha256:new",
	} // stored digest differs -> image change detected
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: slug, Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: volume.AnswerAsk},
		imageInfo,
		"vol",
		persisted,
		cfs,
		ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	homeVol, err := applyReconfigHomeAction(
		context.Background(), mock, volumes, state.Key{Slug: slug, Agent: "opencode2"}, "vol", imageInfo,
		false, decision, ui,
	)
	if err != nil {
		t.Fatalf("applyReconfigHomeAction: %v", err)
	}
	if !prompted {
		t.Error("expected home-volume prompt to fire when the rebuild onto the new image is confirmed")
	}
	if !decision.Recreate {
		t.Error("expected recreate when switching to the new image")
	}
	if decision.Restart {
		t.Error("expected no restart (env/secret/config unchanged)")
	}
	if homeVol != "vol" {
		t.Errorf("homeVol = %q, want %q (keep chosen)", homeVol, "vol")
	}

	st, rerr := state.ReadState(state.Key{Slug: slug, Agent: "opencode2"})
	if rerr != nil {
		t.Fatalf("ReadState: %v", rerr)
	}
	if st.ImageDigest != "sha256:new" {
		t.Errorf("state ImageDigest = %q, want %q (keep records the new digest)", st.ImageDigest, "sha256:new")
	}
}

// TestApplyReconfigHomeActionError pins that a failing home-volume action
// aborts the reconfig with that error.
func TestApplyReconfigHomeActionError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := reconfigMockClient()
	createErr := errors.New("create volume failed")
	mock.CreateVolumeFn = func(_ context.Context, _ string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return nil, createErr
	}
	msbtest.WithMsbMock(t, mock)

	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, _ []termio.Choice, _ string) (string, error) {
			if contains(prompt, "runner image changed") {
				return "m", nil // migrate -> triggers ApplyHomeAction -> CreateVolume
			}
			return "", nil
		},
	}
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"}

	cfs := loadOpencodeConfigFiles(t, ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: volume.AnswerAsk},
		image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		"vol",
		persisted,
		cfs,
		ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	_, err = applyReconfigHomeAction(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		"vol",
		image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		false,
		decision,
		ui,
	)
	if err == nil {
		t.Fatal("expected an error when applying the home-volume action fails")
	}
	if !contains(err.Error(), "apply home action") {
		t.Errorf("error = %v, want it to mention the home action", err)
	}
	if !errors.Is(err, createErr) {
		t.Errorf("error = %v, want it to wrap the create-volume failure", err)
	}
}

// TestApplyReconfigHomeActionReturnsNewVolume pins that a migrate action
// returns the freshly created home volume, not the old one, so the run mounts
// what the action produced.
func TestApplyReconfigHomeActionReturnsNewVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)

	const oldVolume = "home-applyproj-old"
	key := state.Key{Slug: "applyproj", Agent: "opencode2"}
	if err := seedHomeState(key, state.HomeState{HomeVolume: oldVolume, ImageDigest: "sha256:old"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	action := volume.ActionMigrate
	decision := reconfigDecision{Recreate: true, HomeAction: &action}

	ui := termiotest.NewTestMock(t)
	newVolume, err := applyReconfigHomeAction(
		context.Background(),
		&msbtest.MockMsbClient{},
		volume.NewManager(docker.Get()),
		key,
		oldVolume,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		decision,
		&ui,
	)
	if err != nil {
		t.Fatalf("applyReconfigHomeAction: %v", err)
	}
	if newVolume == "" || newVolume == oldVolume {
		t.Fatalf("newVolume = %q, want a fresh volume differing from %q", newVolume, oldVolume)
	}
}

// TestApplyReconfigHomeActionQuit pins that answering the home-volume prompt
// with "quit" makes applyReconfigHomeAction abort the session with a
// vm.ExitError.
func TestApplyReconfigHomeActionQuit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sh := &msbtest.MockSandboxHandle{
		Cfg: &msb.SandboxConfig{Image: "img:tag", CPUs: 4, MemoryMiB: 4096},
	}
	sh.ConnectSb = &msbtest.MockSandbox{}
	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return sh, nil
	}
	msbtest.WithMsbMock(t, mock)

	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, _ []termio.Choice, _ string) (string, error) {
			if contains(prompt, "runner image changed") {
				return "q", nil
			}
			return "", nil
		},
	}
	volumes := volume.NewManager(docker.Get())

	persisted := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:old",
	}

	cfs := loadOpencodeConfigFiles(t, ui)
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: volume.AnswerAsk},
		image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		"vol",
		persisted,
		cfs,
		ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	_, err = applyReconfigHomeAction(
		context.Background(),
		mock,
		volumes,
		state.Key{Slug: "testproj", Agent: "opencode2"},
		"vol",
		image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		false,
		decision,
		ui,
	)
	if err == nil {
		t.Fatal("expected a vm.ExitError when the user quits the home-volume prompt")
	}
	var exitErr *vm.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *vm.ExitError, got %T: %v", err, err)
	}
	if exitErr.Code != 1 {
		t.Errorf("expected exit code 1, got %d", exitErr.Code)
	}
	if !contains(joinStrings(ui.InfoCalls), "exiting as requested by user") {
		t.Errorf("expected the quit to log the exit notice, got %v", ui.InfoCalls)
	}
}

// loadOpencodeConfigFiles loads opencode's config files from an empty host
// config directory.
func loadOpencodeConfigFiles(t *testing.T, ui termio.UI) *reprovision.ConfigFiles {
	t.Helper()
	configFiles, err := reprovision.LoadConfigFilesForHost(
		opencodeResolved(t),
		"",
		t.TempDir(),
		reprovision.VMHomeDir,
		ui,
		true,
	)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	return configFiles
}

// imageChangeLabel is the plan's image change label; assertRebuildReason matches
// on the label text reported at verbose level.
const imageChangeLabel = "image"

type callerContextKey struct{}

// newReconfigFixture builds a project VM whose persisted config carries the
// given mounts. The mounts are seeded through the seam (ConfigMounts) rather
// than Cfg.Volumes, because that is how a live VM's mounts reach the decision.
func newReconfigFixture(t *testing.T, liveMounts map[string]msb.MountConfig, mountsErr error) reconfigFixture {
	t.Helper()
	return newReconfigFixtureForImage(t, "img:tag", liveMounts, mountsErr)
}

// newReconfigFixtureForImage is newReconfigFixture with an explicit persisted
// runner-image reference, so a test can drive the image-identity comparison.
func newReconfigFixtureForImage(
	t *testing.T,
	cfgImage string,
	liveMounts map[string]msb.MountConfig,
	mountsErr error,
) reconfigFixture {
	t.Helper()

	handle := &msbtest.MockSandboxHandle{
		Cfg:       &msb.SandboxConfig{Image: cfgImage, CPUs: 4, MemoryMiB: 4096},
		Mounts:    liveMounts,
		MountsErr: mountsErr,
	}
	handle.ConnectSb = &msbtest.MockSandbox{}
	client := &msbtest.MockMsbClient{}
	client.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return handle, nil
	}
	msbtest.WithMsbMock(t, client)

	ui := termiotest.NewTestMock(t)
	cfs := loadOpencodeConfigFiles(t, &ui)
	return reconfigFixture{
		client:  client,
		volumes: volume.NewManager(docker.Get()),
		ui:      &ui,
		cfs:     cfs,
		homeVol: "vol",
	}
}

// launcherLiveMounts is the mount set buildMounts creates: a tmpfs /tmp, a
// quota-bound /workspace bind, and the named home volume.
func launcherLiveMounts(tmpSizeMiB, workspaceQuotaMiB uint32, homeVolume string) map[string]msb.MountConfig {
	return map[string]msb.MountConfig{
		mounts.TmpMountPath:       msb.Mount.Tmpfs(msb.TmpfsOptions{SizeMiB: tmpSizeMiB}),
		mounts.WorkspaceMountPath: msb.Mount.Bind("/host/repo", msb.MountOptions{QuotaMiB: workspaceQuotaMiB}),
		mounts.VMHomeDir:          msb.Mount.Named(homeVolume, msb.MountOptions{}),
	}
}

// matchingHomeState is a persisted state that agrees with the live VM, so only
// the mounts can drive the decision. NetworkState must be seeded explicitly:
// an empty one always reads as "policy changed" and would recreate on its own.
func matchingHomeState(networkPolicy network.Policy) state.HomeState {
	return state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:new",
		NetworkState: state.BuildNetworkState(networkPolicy),
	}
}

// assertRebuildReason fails unless the alone-rebuild warning names want,
// proving the expected detector drove the recreate rather than some unrelated
// change.
func assertRebuildReason(t *testing.T, ui *termiotest.Mock, want string) {
	t.Helper()
	for _, line := range ui.WarnCalls {
		if strings.Contains(line, "rebuilding the project VM") && strings.Contains(line, want) {
			return
		}
	}
	t.Errorf("rebuild warnings %v do not name %q", ui.WarnCalls, want)
}

// assertRestartReason fails unless the alone-restart-VM warning names want,
// proving a live mount modify announced the expected change.
func assertRestartReason(t *testing.T, ui *termiotest.Mock, want string) {
	t.Helper()
	for _, line := range ui.WarnCalls {
		if strings.Contains(line, "restarting the project VM") && strings.Contains(line, want) {
			return
		}
	}
	t.Errorf("restart warnings %v do not name %q", ui.WarnCalls, want)
}

// assertVerbose fails unless one verbose line contains want.
func assertVerbose(t *testing.T, ui *termiotest.Mock, want string) {
	t.Helper()
	for _, line := range ui.VerboseCalls {
		if strings.Contains(line, want) {
			return
		}
	}
	t.Errorf("verbose calls %v do not contain %q", ui.VerboseCalls, want)
}

func reconfigMockClient() *msbtest.MockMsbClient {
	mock := &msbtest.MockMsbClient{}
	sh := &msbtest.MockSandboxHandle{Cfg: &msb.SandboxConfig{
		Image: "img:tag", CPUs: 4, MemoryMiB: 4096,
	}}
	sh.ConnectSb = &msbtest.MockSandbox{}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return sh, nil
	}
	return mock
}

// projectReconfigScenario is the per-test variation over a live project VM
// read and resolved at a test checkout's slug.
type projectReconfigScenario struct {
	attachedClient bool
	portBindings   []msb.PortBinding
	configErr      error
	runOptions     options.RunOptions
	homeState      state.HomeState
}

// resolveProjectReconfigDecision runs the full live-VM read and decision path
// against a project checkout. attachedClient holds a client lease and answers
// the resulting keep/rebuild prompt with keep, so the decision takes the
// deferred path instead of recreating automatically.
func resolveProjectReconfigDecision(t *testing.T, scenario projectReconfigScenario) (reconfigDecision, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	repoDir := testutil.InitRepo(t)
	t.Chdir(repoDir)
	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}

	if scenario.attachedClient {
		release, err := state.AcquireClientLease(key)
		if err != nil {
			t.Fatalf("AcquireClientLease: %v", err)
		}
		t.Cleanup(release)
	}

	handle := &msbtest.MockSandboxHandle{
		PortBindings: scenario.portBindings,
		ConfigErr:    scenario.configErr,
		ConnectSb:    &msbtest.MockSandbox{},
	}
	if scenario.configErr == nil {
		handle.Cfg = &msb.SandboxConfig{Image: "img:tag", CPUs: 4, MemoryMiB: 4096}
	}
	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}
	msbtest.WithMsbMock(t, mock)

	ui := &termiotest.Mock{}
	if scenario.attachedClient {
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			return "k", nil
		}
	}

	return readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volume.NewManager(docker.Get()),
		key,
		scenario.runOptions,
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:same"},
		"vol",
		scenario.homeState,
		loadOpencodeConfigFiles(t, ui),
		ui,
	)
}

// TestResolveReconfigDecisionDeferredPortsKeepsReachableServePort covers the
// deferred ports change on a kept VM: when another client is attached and the
// user keeps the current VM, the VM still serves on its existing agent binding,
// so the decision must not adopt the freshly probed serve port (that port
// applies at the next recreate). Because the live binding is still reachable,
// the serve port is not deferred and the serve-only message may hand out its
// URL.
func TestResolveReconfigDecisionDeferredPortsKeepsReachableServePort(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		attachedClient: true,
		portBindings: []msb.PortBinding{
			{
				Bind:      "127.0.0.1",
				HostPort:  ports.ServeOnlyBasePort,
				GuestPort: ports.ServeOnlyBasePort,
				Protocol:  msb.PortProtocolTCP,
			},
		},
		runOptions: options.RunOptions{
			Agent:     "opencode2",
			ServeOnly: true,
			// The new mapping claims the agent's host port, so the plan must
			// probe a different serve port for the recreated VM.
			Ports: []ports.PortMapping{{HostPort: ports.ServeOnlyBasePort, GuestPort: 3000}},
		},
		homeState: state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the ports change to be deferred when the user keeps the current VM")
	}
	if !decision.PortsChanged {
		t.Error("expected PortsChanged for a mapping that claims the agent host port")
	}
	if decision.ServeHostPort != ports.ServeOnlyBasePort {
		t.Errorf("ServeHostPort = %d, want %d (the kept VM still serves on its existing binding)",
			decision.ServeHostPort, ports.ServeOnlyBasePort)
	}
	if decision.ServePortDeferred {
		t.Error("a kept VM whose existing serve binding is still reachable must not defer the serve port")
	}
}

// TestResolveReconfigDecisionChangedUserPortKeepsServeBinding pins the other
// side of the deferral: a kept VM whose serve binding is unchanged but whose
// user ports differ still serves the agent, so ServePortDeferred stays false and
// the serve-only message may hand out the URL.
func TestResolveReconfigDecisionChangedUserPortKeepsServeBinding(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		attachedClient: true,
		portBindings: append(
			ports.ServeOnlyBindings(ports.ServeOnlyBasePort),
			ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 3000}})...,
		),
		runOptions: options.RunOptions{
			Agent:     "opencode2",
			ServeOnly: true,
			Ports:     []ports.PortMapping{{HostPort: 3001, GuestPort: 3000}},
		},
		homeState: state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the ports change to be deferred when the user keeps the current VM")
	}
	if !decision.PortsChanged {
		t.Error("expected PortsChanged for a changed user mapping")
	}
	if decision.ServePortDeferred {
		t.Error("a changed user port must not defer the unchanged serve binding")
	}
	if decision.ServeHostPort != ports.ServeOnlyBasePort {
		t.Errorf("ServeHostPort = %d, want %d (the reused serve binding)",
			decision.ServeHostPort, ports.ServeOnlyBasePort)
	}
}

// TestResolveReconfigDecisionKeptVMWithoutServeBindingDefers covers the
// genuinely unreachable case: the kept VM was created by a run that published
// no serve binding (e.g. an interactive shell), so even after the ports change
// is deferred the agent server has no host binding and the serve port must be
// deferred.
func TestResolveReconfigDecisionKeptVMWithoutServeBindingDefers(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		attachedClient: true,
		portBindings:   ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 3000}}),
		runOptions: options.RunOptions{
			Agent:     "opencode2",
			ServeOnly: true,
			Ports:     []ports.PortMapping{{HostPort: 3000, GuestPort: 3000}},
		},
		homeState: state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the ports change to be deferred when the user keeps the current VM")
	}
	if !decision.PortsChanged {
		t.Error("expected PortsChanged for the missing serve binding")
	}
	if !decision.ServePortDeferred {
		t.Error("a kept VM without a serve binding must defer the serve port")
	}
}

// TestResolveReconfigDecisionStaleUserBindingDefersServePort covers a kept
// serve-only VM whose only published binding belonged to a user port this run no
// longer maps: the binding names a guest port other than the serve port, so it is
// a different service and the agent server is unreachable — the serve port must
// be deferred instead of handing out the user port's URL.
func TestResolveReconfigDecisionStaleUserBindingDefersServePort(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		attachedClient: true,
		portBindings:   ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 3000}}),
		runOptions:     options.RunOptions{Agent: "opencode2", ServeOnly: true},
		homeState:      state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the ports change to be deferred when the user keeps the current VM")
	}
	if !decision.PortsChanged {
		t.Error("expected PortsChanged for the missing serve binding")
	}
	if !decision.ServePortDeferred {
		t.Error("a kept VM whose only binding is a stale user port must defer the serve port")
	}
}

// TestResolveReconfigDecisionUnreadableConfigKeepDefersServePort covers the
// unreadable-config keep path in serve-only mode: the VM's bindings could not be
// read, so after the user keeps the VM no port can be claimed reachable and the
// serve port must be deferred rather than a freshly probed port printed.
func TestResolveReconfigDecisionUnreadableConfigKeepDefersServePort(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		attachedClient: true,
		configErr:      errors.New("config read failed"),
		runOptions:     options.RunOptions{Agent: "opencode2", ServeOnly: true},
		homeState:      state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the forced recreate to be deferred when the user keeps the current VM")
	}
	if !decision.ServePortDeferred {
		t.Error("a kept VM whose config could not be read must defer the serve port")
	}
}

// TestServeBindingReachable pins the live-config reachability rule's guard: an
// unreadable config and a nil config are unreachable without dereferencing, and
// a readable config is reachable only when its bindings resolve to a live serve
// candidate this run does not claim.
func TestServeBindingReachable(t *testing.T) {
	serveBinding := func() *msb.SandboxConfig {
		return &msb.SandboxConfig{PortBindings: ports.ServeOnlyBindings(4096)}
	}
	userBinding := func() *msb.SandboxConfig {
		return &msb.SandboxConfig{
			PortBindings: ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 3000}}),
		}
	}
	tests := []struct {
		name     string
		live     liveProjectVM
		mappings []ports.PortMapping
		want     bool
	}{
		{
			name: "readable config with a serve binding",
			live: liveProjectVM{config: serveBinding()},
			want: true,
		},
		{
			name: "unreadable config that still carries a config",
			live: liveProjectVM{configUnreadable: true, config: serveBinding()},
			want: false,
		},
		{
			name: "nil config",
			live: liveProjectVM{},
			want: false,
		},
		{
			name:     "readable config whose binding this run claims",
			live:     liveProjectVM{config: userBinding()},
			mappings: []ports.PortMapping{{HostPort: 3000, GuestPort: 3000}},
			want:     false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := serveBindingReachable(tc.live, tc.mappings); got != tc.want {
				t.Errorf("serveBindingReachable = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestResolveReconfigDecisionRecreateDoesNotDeferServePort pins that the serve
// port is deferred only for a kept VM: a recreate applies fresh bindings, so its
// serve port is reachable even when the live VM published no candidate (here it
// could not be read at all). Without the kept-VM operand a serve-only recreate
// would withhold the connect URL it just published.
func TestResolveReconfigDecisionRecreateDoesNotDeferServePort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := termiotest.NewTestMock(t)
	live := liveProjectVM{
		handle:           &msbtest.MockSandboxHandle{},
		configUnreadable: true,
	}
	persisted := state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"}

	decision, err := resolveReconfigDecision(
		context.Background(),
		volume.NewManager(docker.Get()),
		testVMKey(),
		options.RunOptions{Agent: "opencode2", ServeOnly: true},
		nil,
		image.ImageInfo{Digest: "sha256:same"},
		"vol",
		persisted,
		loadOpencodeConfigFiles(t, &ui),
		envsecret.EnvSecrets{},
		live,
		volume.ImageChangePolicy{Answer: "", Remember: nil},
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Fatal("an unreadable live config with no other client must recreate")
	}
	if decision.ServePortDeferred {
		t.Error("a recreate republishes the serve binding; the serve port must not be deferred")
	}
}

// TestResolveReconfigDecisionUntaggedServeBindingReachable covers a read-back
// that lost the serve binding's guest port: the live binding still resolves to a
// host port the kept VM serves on (ports.ResolveServeHostPort's untagged
// fallback), so the serve port must not be deferred and its URL stays valid.
func TestResolveReconfigDecisionUntaggedServeBindingReachable(t *testing.T) {
	const liveServePort = 5000
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		attachedClient: true,
		portBindings: []msb.PortBinding{
			{
				Bind:      ports.ServeOnlyBindAddr,
				HostPort:  liveServePort,
				GuestPort: 0,
				Protocol:  msb.PortProtocolTCP,
			},
		},
		runOptions: options.RunOptions{Agent: "opencode2", ServeOnly: true},
		homeState:  state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate {
		t.Error("expected the ports change to be deferred when the user keeps the current VM")
	}
	if decision.ServePortDeferred {
		t.Error("a kept VM whose untagged serve binding still resolves to a live port must not defer")
	}
	if decision.ServeHostPort != liveServePort {
		t.Errorf("ServeHostPort = %d, want %d (the untagged live binding)", decision.ServeHostPort, liveServePort)
	}
}

// TestResolveReconfigDecisionFirstServeOnlyRunNotDeferred pins the no-VM guard
// on the deferral: a first `run --serve-only` creates the VM this run, so its
// probed serve port is reachable and must not be withheld as deferred. Dropping
// the live-VM operand would withhold the connect URL on every first serve-only
// run.
func TestResolveReconfigDecisionFirstServeOnlyRunNotDeferred(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	mock := &msbtest.MockMsbClient{}
	mock.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no VM"}
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	cfs := loadOpencodeConfigFiles(t, &ui)
	opts := options.RunOptions{
		Agent:     "opencode2",
		ServeOnly: true,
		Network:   network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	}
	decision, err := readAndResolveReconfigDecision(
		context.Background(),
		mock,
		volume.NewManager(docker.Get()),
		testVMKey(),
		opts,
		image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag", Digest: "sha256:new"},
		"vol",
		state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
		cfs,
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.ServePortDeferred {
		t.Error("a first serve-only run must not defer; the VM is created reachable this run")
	}
	serveHostPort, err := resolveServeHostPort(opts, decision.ServeHostPort)
	if err != nil {
		t.Fatalf("resolveServeHostPort: %v", err)
	}
	if serveHostPort == 0 {
		t.Error("a first serve-only run must resolve a nonzero serve host port")
	}
}

// TestResolveReconfigDecisionRecreateAdoptsProbedServePort covers the accepted
// ports change: with no other client attached the recreate applies without a
// prompt, and the decision adopts the freshly probed serve port the recreated
// VM will bind.
func TestResolveReconfigDecisionRecreateAdoptsProbedServePort(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		portBindings: []msb.PortBinding{
			{
				Bind:      "127.0.0.1",
				HostPort:  ports.ServeOnlyBasePort,
				GuestPort: ports.ServeOnlyBasePort,
				Protocol:  msb.PortProtocolTCP,
			},
		},
		runOptions: options.RunOptions{
			Agent:     "opencode2",
			ServeOnly: true,
			Ports:     []ports.PortMapping{{HostPort: ports.ServeOnlyBasePort, GuestPort: 3000}},
		},
		homeState: state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.Recreate {
		t.Error("expected an automatic recreate with no other client attached")
	}
	if decision.ServeHostPort == ports.ServeOnlyBasePort {
		t.Errorf("ServeHostPort = %d, want a freshly probed port above the user-claimed %d",
			decision.ServeHostPort, ports.ServeOnlyBasePort)
	}
}

// TestResolveReconfigDecisionDroppedPortsRecreate pins the other side: a run
// without user ports against a VM that has them is a change — the recreate
// drops the published ports.
func TestResolveReconfigDecisionDroppedPortsRecreate(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		portBindings: ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 3000}}),
		runOptions:   options.RunOptions{Agent: "opencode2"},
		homeState:    state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if !decision.PortsChanged {
		t.Error("a run without ports against a VM that has them must read as changed")
	}
}

// TestResolveReconfigDecisionUnchangedPortsNoRecreate pins the read-back
// contract for the "unchanged second run": the ports the persisted config
// records (via ConfigPorts) equal the desired bindings, so nothing reads as
// changed, the VM is not recreated, and the serve port is reused.
func TestResolveReconfigDecisionUnchangedPortsNoRecreate(t *testing.T) {
	decision, err := resolveProjectReconfigDecision(t, projectReconfigScenario{
		portBindings: append(
			ports.ServeOnlyBindings(ports.ServeOnlyBasePort),
			ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 3000}})...,
		),
		runOptions: options.RunOptions{
			Agent:     "opencode2",
			ServeOnly: true,
			Ports:     []ports.PortMapping{{HostPort: 3000, GuestPort: 3000}},
		},
		homeState: state.HomeState{
			HomeVolume:   "vol",
			ImageDigest:  "sha256:same",
			NetworkState: state.BuildNetworkState(network.Policy{}),
		},
	})
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.PortsChanged {
		t.Error("an unchanged second run must not read the ports as changed")
	}
	if decision.Recreate {
		t.Error("an unchanged second run must not recreate the VM")
	}
	if decision.ServeHostPort != ports.ServeOnlyBasePort {
		t.Errorf(
			"ServeHostPort = %d, want %d (the reused serve binding)",
			decision.ServeHostPort,
			ports.ServeOnlyBasePort,
		)
	}
}

// TestApplyLivePortsReadFailureDegrades covers the read-back failure branch:
// when the live VM's published ports cannot be read, the bindings are left
// untouched and the failure is reported at verbose level instead of aborting.
func TestApplyLivePortsReadFailureDegrades(t *testing.T) {
	cfg := &msb.SandboxConfig{}
	failing := &msbtest.MockSandboxHandle{PortsErr: errors.New("ports boom")}
	ui := termiotest.NewTestMock(t)

	applyLivePorts(cfg, failing, &ui)

	if cfg.PortBindings != nil {
		t.Errorf("PortBindings = %+v, want untouched (nil) after a read failure", cfg.PortBindings)
	}
	assertVerbose(t, &ui, "reading VM ports failed")
}

func TestExistingServeHostPort(t *testing.T) {
	if got := existingServeHostPort(nil, 4100, nil); got != 4100 {
		t.Errorf("existingServeHostPort(nil, 4100) = %d, want the fallback", got)
	}
	cfg := &msb.SandboxConfig{PortBindings: []msb.PortBinding{
		{Bind: "127.0.0.1", HostPort: 3000, GuestPort: 3000, Protocol: msb.PortProtocolTCP},
		{Bind: "127.0.0.1", HostPort: 4096, GuestPort: ports.ServeOnlyBasePort, Protocol: msb.PortProtocolTCP},
	}}
	if got := existingServeHostPort(cfg, 4100, nil); got != 4096 {
		t.Errorf("existingServeHostPort = %d, want 4096 (the agent guest port binding)", got)
	}
	lostGuest := &msb.SandboxConfig{PortBindings: []msb.PortBinding{
		{Bind: "127.0.0.1", HostPort: 5000, GuestPort: 0, Protocol: msb.PortProtocolTCP},
	}}
	if got := existingServeHostPort(lostGuest, 4100, nil); got != 5000 {
		t.Errorf("existingServeHostPort(lost guest port) = %d, want 5000 (the sole live binding)", got)
	}
	userOnly := &msb.SandboxConfig{PortBindings: []msb.PortBinding{
		{Bind: "127.0.0.1", HostPort: 3000, GuestPort: 3000, Protocol: msb.PortProtocolTCP},
	}}
	if got := existingServeHostPort(userOnly, 4100, nil); got != 4100 {
		t.Errorf("existingServeHostPort(other guest port) = %d, want the fallback (a different service)", got)
	}
	claimed := []ports.PortMapping{{HostPort: 5000, GuestPort: 3000}}
	if got := existingServeHostPort(lostGuest, 4100, claimed); got != 4100 {
		t.Errorf("existingServeHostPort(claimed live binding) = %d, want the fallback", got)
	}
}

// TestBootMaxMemoryGrew pins the flag that lets the plan recreate for memory
// above the live boot maximum: only a live VM booted with a lower maximum than
// a fresh VM would get counts.
func TestBootMaxMemoryGrew(t *testing.T) {
	// Pin the seam so the fresh maximum is deterministic, and halve it for the
	// lower case so it is strictly lower without underflowing a small RAM pin.
	restore := hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 })
	t.Cleanup(restore)
	freshMaxMiB := vm.BootMaxMemoryMiB() //testenv:allow the recreate flag compares against the boot maximum the host-figure seam supplies
	tests := []struct {
		name string
		live liveProjectVM
		want bool
	}{
		{name: "no live config", live: liveProjectVM{}, want: false},
		{
			name: "same maximum",
			live: liveProjectVM{config: &msb.SandboxConfig{MaxMemoryMiB: freshMaxMiB}},
			want: false,
		},
		{
			name: "lower live maximum",
			live: liveProjectVM{config: &msb.SandboxConfig{MaxMemoryMiB: freshMaxMiB / 2}},
			want: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := bootMaxMemoryGrew(tc.live); got != tc.want {
				t.Errorf("bootMaxMemoryGrew = %v, want %v", got, tc.want)
			}
		})
	}
}

// memoryRaiseLogEntry builds a system-log entry carrying a parseable OOM kill
// naming the harness.
func memoryRaiseLogEntry(at time.Time) msb.LogEntry {
	return msb.LogEntry{
		Source:    msb.LogSourceSystem,
		Timestamp: at,
		Data:      []byte("Out of memory: Killed process 42 (opencode) total-vm:1kB"),
	}
}

// trippedMetrics is a snapshot at ~95% memory usage, above the 90% trip level.
func trippedMetrics() *msb.Metrics {
	return &msb.Metrics{MemoryBytes: 7800 << 20, MemoryLimitBytes: 8192 << 20}
}

// floorTrippedMetrics is a snapshot at ~79% memory usage: below the 80% re-arm
// level but with only ~861 MiB free, so the absolute floor (1024 MiB) still
// trips. It is the overlap that must not count as recovery.
func floorTrippedMetrics() *msb.Metrics {
	return &msb.Metrics{MemoryBytes: 3235 << 20, MemoryLimitBytes: 4096 << 20}
}

// seedEmptyHomeState creates the key's state file with no recorded pressure, so
// the writers (which no-op without a state file) take effect.
func seedEmptyHomeState(t *testing.T, k state.Key) {
	t.Helper()
	if err := seedHomeState(k, state.HomeState{}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
}

// readPressureMarker reads the key's current pressure marker.
func readPressureMarker(t *testing.T, k state.Key) *state.ResourcePressureState {
	t.Helper()
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	return hs.ResourcePressure
}

// pressureHomeState re-reads the key's HomeState, as a fresh launch's
// ensure-home would.
func pressureHomeState(t *testing.T, k state.Key) state.HomeState {
	t.Helper()
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	return *hs
}

// resolvePreparedMemory reads back the resolved memory value for slug.
func resolvePreparedMemory(t *testing.T, slug string) string {
	t.Helper()
	r, err := viperconfig.NewResolver(nil, configpaths.Get(), slug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return r.Config().Memory
}

// withoutMemoryEnv clears the memory env vars so PersistSetting's shadow guard
// does not refuse the write.
func withoutMemoryEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
}

// TestDetectAndOfferMemoryRaiseNewerOOMOffersAndPersists pins the primary path:
// an OOM kill newer than the marker's recorded, answered kill is offered once
// and an accepted raise is persisted.
func TestDetectAndOfferMemoryRaiseNewerOOMOffersAndPersists(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	k := testVMKey()
	oldKill := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := seedHomeState(k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "old",
		OOMSeenAt: oldKill, OfferedAt: oldKill.Add(time.Minute),
	}}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newKill := oldKill.Add(time.Hour)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 8192}
	handle := &msbtest.MockSandboxHandle{
		Cfg:        cfg,
		LogsResult: []msb.LogEntry{memoryRaiseLogEntry(newKill)},
	}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "raise", nil
		},
		InputFn: func(string, string) (string, error) { return "8G", nil },
	}

	outcome := detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1", selects)
	}
	if outcome.EnableAccepted {
		t.Error("enabled = true; want false when no enable offer was accepted")
	}
	marker := readPressureMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(newKill) || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the new kill recorded and answered", marker)
	}
	if got := resolvePreparedMemory(t, k.Slug); got != "8192M" {
		t.Errorf("persisted memory = %q, want 8192M", got)
	}
}

// TestDetectAndOfferMemoryRaiseEnableOfferUsesTheConfiguredMemory pins the enable
// offer's ceiling basis: a VM whose recorded memory is an unpinned growth (6144)
// is shrunk back to the configured 4G by this launch's reconcile, so the offer
// must derive from 4G, not the recorded 6144.
func TestDetectAndOfferMemoryRaiseEnableOfferUsesTheConfiguredMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := testVMKey()
	seedEmptyHomeState(t, k)
	kill := time.Date(2026, 2, 20, 0, 0, 0, 0, time.UTC)
	cfg := &msb.SandboxConfig{MemoryMiB: 6144, MaxMemoryMiB: 8192}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, LogsResult: []msb.LogEntry{memoryRaiseLogEntry(kill)}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
	}

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{Memory: "4G"}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("Confirm called %d times, want the one enable offer", len(ui.ConfirmCalls))
	}
	if want := "up to 6G (50% above the applied 4G"; !strings.Contains(ui.ConfirmCalls[0], want) {
		t.Errorf("enable prompt %q does not derive its ceiling from the configured 4G (%q)",
			ui.ConfirmCalls[0], want)
	}
}

// TestDetectAndOfferMemoryRaiseReturnsEnableAcceptance pins that accepting the
// enable offer is reported to the caller so the session that accepted it can
// start its supervisor in the same run.
func TestDetectAndOfferMemoryRaiseReturnsEnableAcceptance(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := testVMKey()
	seedEmptyHomeState(t, k)
	kill := time.Date(2026, 2, 21, 0, 0, 0, 0, time.UTC)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 8192}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, LogsResult: []msb.LogEntry{memoryRaiseLogEntry(kill)}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
		ConfirmResult:       true,
	}

	outcome := detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{Memory: "4G"}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if outcome.PersistedMemorySetting != "" {
		t.Errorf("PersistedMemorySetting = %q, want no memory raise after declining", outcome.PersistedMemorySetting)
	}
	if !outcome.EnableAccepted {
		t.Error("enabled = false, want the accepted enable offer reported")
	}
	if value, ok := viperconfig.SettingValue(
		configpaths.Get(),
		k.Slug,
		"memory-autogrow.enabled",
	); !ok ||
		value != true {
		t.Errorf("memory-autogrow.enabled = %v (found %v), want true", value, ok)
	}
}

// TestDetectAndOfferMemoryRaiseReadsTheHostFigureSeam pins that the offer
// derives its host-available figure from the host-figure seam: with the host
// unable to hand out the raise, the warning is emitted.
func TestDetectAndOfferMemoryRaiseReadsTheHostFigureSeam(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	restore := hostfigures.OverrideAvailableMemoryMiBForTest(func() (uint32, bool) { return 0, true })
	t.Cleanup(restore)

	k := testVMKey()
	oldKill := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := seedHomeState(k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "old",
		OOMSeenAt: oldKill, OfferedAt: oldKill.Add(time.Minute),
	}}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newKill := oldKill.Add(time.Hour)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 8192}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, LogsResult: []msb.LogEntry{memoryRaiseLogEntry(newKill)}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(string, string) (string, error) { return "8G", nil },
	}

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if !contains(joinStrings(ui.WarnCalls), "host has only") {
		t.Errorf("warn calls = %v, want the host-lacks-the-raise warning", ui.WarnCalls)
	}
}

// TestDetectAndOfferMemoryRaiseDeclineDoesNotReOfferSameOOM pins the decline
// answer: it advances the marker, so the same log entry is not offered again.
func TestDetectAndOfferMemoryRaiseDeclineDoesNotReOfferSameOOM(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seedEmptyHomeState(t, k)
	kill := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, LogsResult: []msb.LogEntry{memoryRaiseLogEntry(kill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "keep", nil
		},
	}
	live := liveProjectVM{handle: handle, config: cfg}

	detectAndOfferMemoryRaise(
		context.Background(),
		live,
		k,
		options.RunOptions{},
		pressureHomeState(t, k),
		configpaths.Get(),
		ui,
	)
	detectAndOfferMemoryRaise(
		context.Background(),
		live,
		k,
		options.RunOptions{},
		pressureHomeState(t, k),
		configpaths.Get(),
		ui,
	)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 (a declined kill is not re-offered)", selects)
	}
	if marker := readPressureMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the decline recorded", marker)
	}
}

// TestDetectAndOfferMemoryRaiseLogOrMetricsErrorIsBestEffort pins that a failed
// evidence read never prompts and never fails.
func TestDetectAndOfferMemoryRaiseLogOrMetricsErrorIsBestEffort(t *testing.T) {
	cases := []struct {
		name   string
		handle *msbtest.MockSandboxHandle
	}{
		{"system log read fails", &msbtest.MockSandboxHandle{LogsErr: errors.New("logs boom")}},
		{"metrics read fails", &msbtest.MockSandboxHandle{MetricsErr: errors.New("metrics boom")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := testVMKey()
			seedEmptyHomeState(t, k)
			var selects int
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn: func(string, []termio.Choice, string) (string, error) {
					selects++
					return "raise", nil
				},
			}

			detectAndOfferMemoryRaise(
				context.Background(), liveProjectVM{handle: tc.handle}, k,
				options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
			)

			if selects != 0 {
				t.Errorf("Select called %d times, want 0 after an evidence read error", selects)
			}
			if marker := readPressureMarker(t, k); marker != nil {
				t.Errorf("marker = %+v, want none recorded after an evidence read error", marker)
			}
		})
	}
}

// TestDetectAndOfferMemoryRaiseNonInteractiveRecordsAndLaterOffers pins the
// deferral: a non-interactive launch records the hit but does not answer it, so
// the next interactive launch offers it.
func TestDetectAndOfferMemoryRaiseNonInteractiveRecordsAndLaterOffers(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seedEmptyHomeState(t, k)
	kill := time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, LogsResult: []msb.LogEntry{memoryRaiseLogEntry(kill)}}
	live := liveProjectVM{handle: handle, config: cfg}

	detectAndOfferMemoryRaise(
		context.Background(), live, k, options.RunOptions{},
		pressureHomeState(t, k), configpaths.Get(), &termiotest.Mock{},
	)

	marker := readPressureMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(kill) || !marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the kill recorded but unanswered", marker)
	}

	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "keep", nil
		},
	}
	detectAndOfferMemoryRaise(
		context.Background(),
		live,
		k,
		options.RunOptions{},
		pressureHomeState(t, k),
		configpaths.Get(),
		ui,
	)

	if selects != 1 {
		t.Fatalf("Select called %d times on the interactive launch, want 1", selects)
	}
	if marker := readPressureMarker(t, k); marker.OfferedAt.IsZero() {
		t.Error("OfferedAt is zero after the interactive launch answered")
	}
}

// TestDetectAndOfferMemoryRaiseFreshHeadroomAtLaunchDoesNotOffer pins that the
// next-launch path offers no raise for a busy VM: a tripped metrics read with no
// OOM line and no recorded hit is not a limit hit (another client may simply be
// using the memory).
func TestDetectAndOfferMemoryRaiseFreshHeadroomAtLaunchDoesNotOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	k := testVMKey()
	seedEmptyHomeState(t, k)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 8192}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, MetricsResult: floorTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "raise", nil
		},
	}

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if selects != 0 {
		t.Fatalf("selects=%d, want no offer for a busy VM at launch", selects)
	}
}

// TestDetectAndOfferMemoryRaisePreservesHeadroomSeenTime pins the fingerprint
// of a recorded-but-unanswered headroom trip: offering it again keeps the
// first-seen time rather than starting a new one.
func TestDetectAndOfferMemoryRaisePreservesHeadroomSeenTime(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seen := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if err := seedHomeState(k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen,
	}}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	cfg := &msb.SandboxConfig{MemoryMiB: 4096}
	handle := &msbtest.MockSandboxHandle{Cfg: cfg, MetricsResult: trippedMetrics()}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
	}

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	marker := readPressureMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(seen) {
		t.Fatalf("marker = %+v, want the first-seen headroom time %v preserved", marker, seen)
	}
}

// TestDetectAndOfferMemoryRaiseCurrentMemoryFallbacks pins the suggestion
// basis: the metrics limit when the live config is unreadable, and the memory
// the run applies (the launcher default) when the config is unreadable and no
// memory is configured.
func TestDetectAndOfferMemoryRaiseCurrentMemoryFallbacks(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	t.Run("metrics limit when the config is unreadable", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		withoutMemoryEnv(t)
		k := testVMKey()
		seedEmptyHomeState(t, k)
		handle := &msbtest.MockSandboxHandle{
			LogsResult:    []msb.LogEntry{memoryRaiseLogEntry(time.Now())},
			MetricsResult: trippedMetrics(),
		}
		ui, inputDefault := raiseUI(t)
		detectAndOfferMemoryRaise(
			context.Background(), liveProjectVM{handle: handle}, k,
			options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
		)
		if *inputDefault != "10G" {
			t.Errorf("Input default = %q, want 10G from the metrics limit", *inputDefault)
		}
	})

	t.Run("applied default when no memory is configured", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		withoutMemoryEnv(t)
		k := testVMKey()
		seedEmptyHomeState(t, k)
		handle := &msbtest.MockSandboxHandle{
			LogsResult: []msb.LogEntry{memoryRaiseLogEntry(time.Now())},
		}
		ui, inputDefault := raiseUI(t)
		detectAndOfferMemoryRaise(
			context.Background(), liveProjectVM{handle: handle}, k,
			options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
		)
		if *inputDefault != "5G" {
			t.Errorf("Input default = %q, want 5G from the applied default 4G", *inputDefault)
		}
	})
}

// TestDetectAndOfferMemoryRaiseCapsAtTheHostNotTheLiveMaximum pins the
// pre-recreate offer cap: a kept VM at an 8 GiB live maximum on a 16 GiB host
// must suggest a raise above 8 GiB, because the run may recreate the VM with the
// host's current RAM. The live maximum only bounds the auto-grow ceiling, so it
// must not cap the offer.
func TestDetectAndOfferMemoryRaiseCapsAtTheHostNotTheLiveMaximum(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := testVMKey()
	seedEmptyHomeState(t, k)
	cfg := &msb.SandboxConfig{MemoryMiB: 8192, MaxMemoryMiB: 8192}
	handle := &msbtest.MockSandboxHandle{
		Cfg:           cfg,
		LogsResult:    []msb.LogEntry{memoryRaiseLogEntry(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 7800 << 20, MemoryLimitBytes: 8192 << 20},
	}
	ui, inputDefault := raiseUI(t)

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{Memory: "8G"}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if *inputDefault != "10G" {
		t.Errorf("Input default = %q, want 10G from the 16G host maximum, not the 8G live maximum", *inputDefault)
	}
	// The enable offer derives its ceiling from the raised 10G but must clamp it
	// at the live VM's 8G maximum, not the 16G host figure: a live growth can
	// never exceed the creation-time maximum.
	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("Confirm called %d times, want the one enable offer", len(ui.ConfirmCalls))
	}
	if !strings.Contains(ui.ConfirmCalls[0], "boot maximum 8G") {
		t.Errorf("enable prompt %q does not clamp its ceiling at the live 8G maximum", ui.ConfirmCalls[0])
	}
	if strings.Contains(ui.ConfirmCalls[0], "16G") {
		t.Errorf("enable prompt %q uses the 16G host figure instead of the live maximum", ui.ConfirmCalls[0])
	}
}

// raiseUI returns an interactive UI that accepts the raise, plus a pointer to
// the value prompt's default.
func raiseUI(t *testing.T) (*termiotest.Mock, *string) {
	t.Helper()
	inputDefault := ""
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}
	return ui, &inputDefault
}

// TestDetectAndOfferMemoryRaisePromptErrorIsBestEffort pins that a prompt
// failure records the hit unanswered and does not fail the run.
func TestDetectAndOfferMemoryRaisePromptErrorIsBestEffort(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seedEmptyHomeState(t, k)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096}
	handle := &msbtest.MockSandboxHandle{
		Cfg:        cfg,
		LogsResult: []msb.LogEntry{memoryRaiseLogEntry(time.Now())},
	}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "", errors.New("prompt boom") },
	}

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if marker := readPressureMarker(t, k); marker == nil || !marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the hit recorded but unanswered after a prompt error", marker)
	}
	assertVerbose(t, ui, "memory raise prompt failed")
}

// TestDetectAndOfferMemoryRaisePersistErrorWarns pins that a persist refusal
// (here a JSON config the launcher does not edit) warns rather than failing, and
// still advances the marker.
func TestDetectAndOfferMemoryRaisePersistErrorWarns(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seedEmptyHomeState(t, k)
	cfg := &msb.SandboxConfig{MemoryMiB: 4096}
	handle := &msbtest.MockSandboxHandle{
		Cfg:        cfg,
		LogsResult: []msb.LogEntry{memoryRaiseLogEntry(time.Now())},
	}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(string, string) (string, error) { return "8G", nil },
	}
	withoutMemoryEnv(t)
	testutil.WriteFile(t, configpaths.Get().UserSlugConfigDir(k.Slug), "config.json", "{}")

	detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{handle: handle, config: cfg}, k,
		options.RunOptions{}, pressureHomeState(t, k), configpaths.Get(), ui,
	)

	if marker := readPressureMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the answer recorded despite the persist refusal", marker)
	}
	warned := false
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, "could not persist") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("warnings %v do not report the persist failure", ui.WarnCalls)
	}
}

// TestDetectAndOfferMemoryRaiseSkipsWithoutVM pins the no-VM guard.
func TestDetectAndOfferMemoryRaiseSkipsWithoutVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	outcome := detectAndOfferMemoryRaise(
		context.Background(), liveProjectVM{}, testVMKey(), options.RunOptions{},
		state.HomeState{}, configpaths.Get(), &ui,
	)
	if outcome != (resourceproposal.MemoryRaiseOutcome{}) {
		t.Errorf(
			"detectAndOfferMemoryRaise without a VM = %+v; want zero outcome",
			outcome,
		)
	}
}

// TestBootMaxMemoryMiB pins the live-VM boot-maximum read: the configured value
// is returned, and an unread config reports 0 (no clamp).
func TestBootMaxMemoryMiB(t *testing.T) {
	live := liveProjectVM{config: &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 8192}}
	if got := bootMaxMemoryMiB(live); got != 8192 {
		t.Errorf("bootMaxMemoryMiB = %d, want 8192", got)
	}
	if got := bootMaxMemoryMiB(liveProjectVM{}); got != 0 {
		t.Errorf("bootMaxMemoryMiB(nil config) = %d, want 0", got)
	}
}

// TestOfferMemoryCeilingMiB pins the raise-offer cap: the host's current
// maximum when it exceeds the live VM's, so a recreate after a host RAM increase
// can be offered, and the live maximum otherwise.
func TestOfferMemoryCeilingMiB(t *testing.T) {
	t.Run("host grew above the live maximum", func(t *testing.T) {
		t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
		live := liveProjectVM{config: &msb.SandboxConfig{MaxMemoryMiB: 8192}}
		if got, want := offerMemoryCeilingMiB(live), uint32(16384); got != want {
			t.Errorf("offerMemoryCeilingMiB = %d, want the host maximum %d", got, want)
		}
		if got, want := offerMemoryCeilingMiB(liveProjectVM{}), uint32(16384); got != want {
			t.Errorf("offerMemoryCeilingMiB(no VM) = %d, want the host maximum %d", got, want)
		}
	})

	t.Run("live maximum exceeds the host", func(t *testing.T) {
		t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 4 }))
		live := liveProjectVM{config: &msb.SandboxConfig{MaxMemoryMiB: 8192}}
		if got, want := offerMemoryCeilingMiB(live), uint32(8192); got != want {
			t.Errorf("offerMemoryCeilingMiB = %d, want the live maximum %d", got, want)
		}
	})
}

// TestDetectAndOfferDiskRaiseAtLaunch pins the next-launch disk offer: each
// recorded, unanswered disk hit is offered from its marker, and an accepted
// raise replaces the run's size so this run applies it; a decline keeps it.
func TestDetectAndOfferDiskRaiseAtLaunch(t *testing.T) {
	for _, tc := range []struct {
		answer                       string
		wantDisk, wantQuota, wantTmp string
	}{
		{answer: "raise", wantDisk: "6144M", wantQuota: "24576M", wantTmp: "3072M"},
		{answer: "keep", wantDisk: "4G", wantQuota: "16G", wantTmp: "2G"},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			for _, key := range []string{"DISK_SIZE", "WORKSPACE_QUOTA", "TMP_SIZE"} {
				t.Setenv("AGENTS_SANDBOX_"+key, "")
			}
			k := testVMKey()
			seen := time.Now().Add(-time.Hour)
			hs := state.HomeState{HomeVolume: "vol", DiskPressure: map[string]state.DiskPressureState{
				"root-disk":       {SeenAt: seen, SizeKiB: 4 << 20, AvailKiB: 100 << 10},
				"workspace-quota": {SeenAt: seen, SizeKiB: 16 << 20, AvailKiB: 100 << 10},
				"tmp":             {SeenAt: seen, SizeKiB: 2 << 20, AvailKiB: 100 << 10},
			}}
			if err := seedHomeState(k, hs); err != nil {
				t.Fatalf("seedHomeState: %v", err)
			}
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn:            func(string, []termio.Choice, string) (string, error) { return tc.answer, nil },
				InputFn:             func(_, defaultValue string) (string, error) { return defaultValue, nil },
			}

			opts := detectAndOfferDiskRaise(
				k,
				options.RunOptions{DiskSize: "4G", WorkspaceQuota: "16G", TmpSize: "2G", Memory: "4G"},
				hs,
				configpaths.Get(),
				ui,
			)

			if opts.DiskSize != tc.wantDisk || opts.WorkspaceQuota != tc.wantQuota || opts.TmpSize != tc.wantTmp {
				t.Errorf("disk %q quota %q tmp %q, want %q %q %q",
					opts.DiskSize, opts.WorkspaceQuota, opts.TmpSize, tc.wantDisk, tc.wantQuota, tc.wantTmp)
			}
		})
	}
}

func TestIsDaemonless(t *testing.T) {
	for name, want := range map[string]bool{"codex": true, "claude-code": true, "pi": true, "opencode2": false} {
		profile, ok := agent.Lookup(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if got := isDaemonless(agent.Resolve(profile)); got != want {
			t.Errorf("isDaemonless(%s) = %v, want %v", name, got, want)
		}
	}
	if isDaemonless(agent.Resolved{}) {
		t.Error("an unresolved agent was treated as daemonless")
	}
}

// TestResolveReconfigDecisionPendingEnvRecordTriggersLiveEnv pins that a durable
// pending env record makes planning honor env independently of fingerprint
// equality: a daemon agent gets the normal live env modify plus daemon restart,
// a daemonless agent gets the live env modify without a restart, and a recreate
// trigger still wins.
func TestResolveReconfigDecisionPendingEnvRecordTriggersLiveEnv(t *testing.T) {
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}
	desiredEnv := envsecret.EnvSecrets{Vars: map[string]string{"FOO": "bar"}}
	recorded := state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:samedigest",
		EnvState:     state.BuildEnvState(desiredEnv.Vars),
		NetworkState: state.BuildNetworkState(policy),
		MountState:   state.BuildMountState(mounts.Mounts{}),
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "env-token",
		},
	}
	live := liveProjectVM{
		handle: &msbtest.MockSandboxHandle{},
		config: &msb.SandboxConfig{
			Image: "img:tag", CPUs: 4, MemoryMiB: 4096,
			Volumes: launcherLiveMounts(1024, 16384, "vol"),
		},
	}
	codex, _ := agent.Lookup("codex")
	for _, tc := range []struct {
		name          string
		opts          options.RunOptions
		recorded      state.HomeState
		wantRecreate  bool
		wantModifyEnv bool
		wantRestart   bool
	}{
		{
			name:          "daemon agent reconciles and restarts",
			opts:          options.RunOptions{Agent: "opencode2", ResolvedAgent: opencodeResolved(t), Network: policy},
			recorded:      recorded,
			wantModifyEnv: true,
			wantRestart:   true,
		},
		{
			name: "daemonless agent reconciles without restart",
			opts: options.RunOptions{Agent: "codex", ResolvedAgent: agent.Resolve(codex), Network: policy},
			recorded: func() state.HomeState {
				hs := recorded
				hs.EnvState = state.BuildEnvState(nil)
				return hs
			}(),
			wantModifyEnv: true,
		},
		{
			name: "recreate wins over the pending record",
			opts: options.RunOptions{Agent: "opencode2", ResolvedAgent: opencodeResolved(t), Network: policy},
			recorded: func() state.HomeState {
				hs := recorded
				hs.ImageDigest = "sha256:olddigest"
				return hs
			}(),
			wantRecreate: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			decision, err := resolveReconfigDecision(
				context.Background(),
				volume.NewManager(docker.Get()),
				testVMKey(),
				tc.opts,
				tc.opts.Mounts,
				image.ImageInfo{Ref: "img:tag", Digest: "sha256:samedigest"},
				"vol",
				tc.recorded,
				&reprovision.ConfigFiles{},
				desiredEnv,
				live,
				volume.ImageChangePolicy{Answer: "", Remember: nil},
				&ui,
			)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if decision.Recreate != tc.wantRecreate ||
				decision.ModifyEnv != tc.wantModifyEnv ||
				decision.Restart != tc.wantRestart {
				t.Errorf(
					"decision = %+v, want recreate=%v modifyEnv=%v restart=%v",
					decision, tc.wantRecreate, tc.wantModifyEnv, tc.wantRestart,
				)
			}
		})
	}
}

// TestResolveReconfigDecisionPendingMountRecordTriggersLiveMount pins that a
// durable pending mount record makes planning choose the live mount tier even
// when the persisted MountState already matches the desired mounts.
func TestResolveReconfigDecisionPendingMountRecordTriggersLiveMount(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}
	desiredMounts := mounts.Mounts{"/host": {Source: "/"}}
	recorded := state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:samedigest",
		EnvState:     state.BuildEnvState(nil),
		NetworkState: state.BuildNetworkState(policy),
		MountState:   state.BuildMountState(desiredMounts),
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "mount-token",
		},
	}
	live := liveProjectVM{
		handle: &msbtest.MockSandboxHandle{},
		config: &msb.SandboxConfig{
			Image: "img:tag", CPUs: 4, MemoryMiB: 4096,
			Volumes: launcherLiveMounts(1024, 16384, "vol"),
		},
	}
	ui := termiotest.NewTestMock(t)
	decision, err := resolveReconfigDecision(
		context.Background(),
		volume.NewManager(docker.Get()),
		testVMKey(),
		options.RunOptions{
			Agent:         "opencode2",
			ResolvedAgent: opencodeResolved(t),
			Network:       policy,
			Mounts:        desiredMounts,
		},
		desiredMounts,
		image.ImageInfo{Ref: "img:tag", Digest: "sha256:samedigest"},
		"vol",
		recorded,
		&reprovision.ConfigFiles{},
		envsecret.EnvSecrets{},
		live,
		volume.ImageChangePolicy{Answer: "", Remember: nil},
		&ui,
	)
	if err != nil {
		t.Fatalf("resolveReconfigDecision: %v", err)
	}
	if decision.Recreate || decision.ModifyEnv || !decision.ModifyMounts || !decision.FallbackRecreate {
		t.Errorf("decision = %+v, want live mount reconciliation with fallback", decision)
	}
}

// TestResolveReconfigDecisionPendingRecordHonorsKeep pins that a pending
// live-modify record flows through the normal prompts: keeping the current VM
// for an attached client defers the action (and leaves the record in state for
// the next launch) without scheduling any restart or action.
func TestResolveReconfigDecisionPendingRecordHonorsKeep(t *testing.T) {
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}
	desiredMounts := mounts.Mounts{"/host": {Source: "/"}}
	live := liveProjectVM{
		handle: &msbtest.MockSandboxHandle{},
		config: &msb.SandboxConfig{
			Image: "img:tag", CPUs: 4, MemoryMiB: 4096,
			Volumes: launcherLiveMounts(1024, 16384, "vol"),
		},
	}
	cases := []struct {
		name     string
		recorded state.HomeState
		opts     options.RunOptions
		env      envsecret.EnvSecrets
	}{
		{
			name: "keep-defers pending env record",
			recorded: state.HomeState{
				HomeVolume:   "vol",
				ImageDigest:  "sha256:samedigest",
				EnvState:     state.BuildEnvState(map[string]string{"FOO": "new"}),
				NetworkState: state.BuildNetworkState(policy),
				MountState:   state.BuildMountState(mounts.Mounts{}),
				PendingLiveModify: &state.PendingLiveModifyState{
					Kind: state.PendingLiveModifyEnv, Token: "env-token",
				},
			},
			opts: options.RunOptions{Agent: "opencode2", ResolvedAgent: opencodeResolved(t), Network: policy},
			env:  envsecret.EnvSecrets{Vars: map[string]string{"FOO": "new"}},
		},
		{
			name: "keep-defers pending mount record",
			recorded: state.HomeState{
				HomeVolume:   "vol",
				ImageDigest:  "sha256:samedigest",
				EnvState:     state.BuildEnvState(nil),
				NetworkState: state.BuildNetworkState(policy),
				MountState:   state.BuildMountState(desiredMounts),
				PendingLiveModify: &state.PendingLiveModifyState{
					Kind: state.PendingLiveModifyMount, Token: "mount-token",
				},
			},
			opts: options.RunOptions{
				Agent:         "opencode2",
				ResolvedAgent: opencodeResolved(t),
				Network:       policy,
				Mounts:        desiredMounts,
			},
		},
		{
			name: "keep-defers tmp size recreate alongside pending env record",
			recorded: state.HomeState{
				HomeVolume:   "vol",
				ImageDigest:  "sha256:samedigest",
				EnvState:     state.BuildEnvState(nil),
				NetworkState: state.BuildNetworkState(policy),
				MountState:   state.BuildMountState(mounts.Mounts{}),
				PendingLiveModify: &state.PendingLiveModifyState{
					Kind: state.PendingLiveModifyEnv, Token: "env-token",
				},
			},
			opts: options.RunOptions{
				Agent: "opencode2", ResolvedAgent: opencodeResolved(t), Network: policy, TmpSize: "4G",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			release, err := state.AcquireClientLease(testVMKey())
			if err != nil {
				t.Fatalf("AcquireClientLease: %v", err)
			}
			defer release()
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn:            func(string, []termio.Choice, string) (string, error) { return "k", nil },
			}
			decision, err := resolveReconfigDecision(
				context.Background(),
				volume.NewManager(docker.Get()),
				testVMKey(),
				tc.opts,
				tc.opts.Mounts,
				image.ImageInfo{Ref: "img:tag", Digest: "sha256:samedigest"},
				"vol",
				tc.recorded,
				&reprovision.ConfigFiles{},
				tc.env,
				live,
				volume.ImageChangePolicy{Answer: "", Remember: nil},
				ui,
			)
			if err != nil {
				t.Fatalf("resolveReconfigDecision: %v", err)
			}
			if decision.Recreate || decision.ModifyEnv || decision.ModifyMounts || decision.Restart {
				t.Errorf("decision = %+v, want keep to defer every change and restart", decision)
			}
		})
	}
}
