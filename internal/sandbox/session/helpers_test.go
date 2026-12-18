package session

import (
	"context"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// stubHostOpener swaps the host-opener seams. The watch stub blocks until its
// context is cancelled, like the real watcher, and returns report.
func stubHostOpener(t *testing.T, volumePath string, report opener.Report, watchErr error) *[]string {
	t.Helper()
	var watchedPaths []string
	originalResolve, originalWatch := resolveHomeVolumePath, watchHostOpener
	resolveHomeVolumePath = func(_ context.Context, volumeName string) (string, error) {
		if volumeName != "home-vol" {
			t.Errorf("resolved volume %q, want home-vol", volumeName)
		}
		return volumePath, nil
	}
	watchHostOpener = func(ctx context.Context, homeVolumePath string, _ msb.SandboxExecutor) (opener.Report, error) {
		watchedPaths = append(watchedPaths, homeVolumePath)
		<-ctx.Done()
		return report, watchErr
	}
	t.Cleanup(func() { resolveHomeVolumePath, watchHostOpener = originalResolve, originalWatch })
	return &watchedPaths
}

// opencodeResolved returns the registered opencode profile with its
// capabilities resolved, which implements SessionStatusProvider (the v1
// session-status endpoints the quiescence wait polls).
func opencodeResolved(t *testing.T) agent.Resolved {
	t.Helper()
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	return agent.Resolve(a)
}

// v1SessionStatusAgent models the retired v1 opencode profile's
// SessionStatusProvider until Task 6 removes the quiescence wait and its tests.
type v1SessionStatusAgent struct{}

func (v1SessionStatusAgent) Name() string               { return "opencode" }
func (v1SessionStatusAgent) Experimental() bool         { return false }
func (v1SessionStatusAgent) ConfigDirName() string      { return "opencode" }
func (v1SessionStatusAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

func (v1SessionStatusAgent) SessionStatusCmd() string {
	return "curl -sf http://127.0.0.1:4096/session/status"
}

func (v1SessionStatusAgent) QuestionListCmd() string {
	return "curl -sf http://127.0.0.1:4096/question"
}

func v1SessionStatusResolved(t *testing.T) agent.Resolved {
	t.Helper()
	return agent.Resolve(v1SessionStatusAgent{})
}

// noSessionStatusAgent implements agent.Agent without SessionStatusProvider,
// modeling daemons whose servers expose no v1 session-status endpoints.
type noSessionStatusAgent struct{}

func (noSessionStatusAgent) Name() string { return "no-session-status" }

func (noSessionStatusAgent) Experimental() bool { return false }

func (noSessionStatusAgent) ConfigDirName() string { return "nosessionstatus" }

func (noSessionStatusAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

// errWithResultSandbox returns output alongside a Shell error, modeling a client
// that produced a partial result before failing. A plain MockSandbox cannot: it
// returns either a result or an error, never both.
type errWithResultSandbox struct {
	*msbtest.MockSandbox

	out msb.ShellResult
	err error
}

func (s errWithResultSandbox) Shell(
	context.Context,
	string,
	msb.ExecRequest,
) (msb.ShellResult, error) {
	return s.out, s.err
}

// canceledContextSandbox models the real SDK's Shell, which aborts on a canceled
// context (exec.go/ffi.go: `case <-ctx.Done(): return ctx.Err()`). A plain
// MockSandbox ignores ctx, so it cannot reproduce the serve-only exit path where
// the reaper's context is already canceled.
type canceledContextSandbox struct {
	msb.Sandbox
}

func (s canceledContextSandbox) Shell(
	ctx context.Context,
	command string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.Sandbox.Shell(ctx, command, req)
}

// nonAttachAgent implements agent.Agent but not agent.AttachRunner, so
// buildAttachCommand must return "" for it.
type nonAttachAgent struct{}

func (nonAttachAgent) Name() string { return "nonattach" }

func (nonAttachAgent) Experimental() bool { return false }

func (nonAttachAgent) ConfigDirName() string { return "nonattach" }

func (nonAttachAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

type fakePrepared struct {
	sb                msb.Sandbox
	target            string
	serveHostPort     int
	servePortDeferred bool
	guestCWD          string
	key               state.Key
	homeVolume        string
	imageDigest       string
	limits            prepare.AppliedLimits
	resizer           msb.SandboxResizer
	bootMaxMemoryMiB  uint32
	offerBootMaxMiB   uint32
	launcherFiles     map[string][]byte
	homeProvisioned   bool
}

func (f *fakePrepared) Cleanup() {}

func (f *fakePrepared) Sandbox() msb.Sandbox { return f.sb }

func (f *fakePrepared) Target() string { return f.target }

func (f *fakePrepared) ServeHostPort() int { return f.serveHostPort }

func (f *fakePrepared) ServePortDeferred() bool { return f.servePortDeferred }

func (f *fakePrepared) GuestCWD() string { return f.guestCWD }

func (f *fakePrepared) Key() state.Key { return f.key }

func (f *fakePrepared) HomeVolume() string { return f.homeVolume }

func (f *fakePrepared) ImageDigest() string { return f.imageDigest }

func (f *fakePrepared) AppliedLimits() prepare.AppliedLimits { return f.limits }

func (f *fakePrepared) Resizer() msb.SandboxResizer { return f.resizer }

func (f *fakePrepared) BootMaxMemoryMiB() uint32 { return f.bootMaxMemoryMiB }

func (f *fakePrepared) LauncherHomeFiles() (map[string][]byte, bool) {
	return f.launcherFiles, f.homeProvisioned
}

func (f *fakePrepared) ProvisioningGeneration() uint64 { return 7 }

func (f *fakePrepared) OfferBootMaxMemoryMiB() uint32 {
	if f.offerBootMaxMiB != 0 {
		return f.offerBootMaxMiB
	}
	return f.bootMaxMemoryMiB
}

// fakeLearnRun is a learnSession double that records each lifecycle call's name,
// so a test can assert the order session.Run drives it in without a real
// observation channel or home volume. baselineErr and finishErr drive the
// failure branches; finishInput captures what the after-run was handed.
type fakeLearnRun struct {
	overlay network.Policy
	passive bool
	stopped bool
	closed  bool
	// continuedFrom is what ContinuedFrom reports.
	continuedFrom time.Time
	// replacedSaved is what ReplacedSavedSession reports.
	replacedSaved time.Time
	finished      bool
	preserved     bool
	baselineErr   error
	finishErr     error
	preserveErr   error
	finishInput   learn.FinishInput
	onFinish      func(learn.FinishInput)
	events        *[]string
	secrets       []msb.SecretEntry
	// baselineGeneration is the provisioning generation RecordManagedBaseline
	// was handed.
	baselineGeneration uint64
	// managedBaseline is the config RecordManagedBaseline was handed, nil
	// when it was not called; managedBaselineErr is what it returns.
	managedBaseline    map[string][]byte
	recordedBaseline   bool
	managedBaselineErr error
}

func (f *fakeLearnRun) Overlay() network.Policy { return f.overlay }

func (f *fakeLearnRun) Passive() bool { return f.passive }

func (f *fakeLearnRun) SetCredentials(secrets []msb.SecretEntry) {
	f.secrets = append([]msb.SecretEntry(nil), secrets...)
	f.record("set-credentials")
}

func (f *fakeLearnRun) Stop() channel.Observation {
	f.record("stop")
	f.stopped = true
	return channel.Observation{}
}

func (f *fakeLearnRun) ContinuedFrom() (time.Time, bool) {
	return f.continuedFrom, !f.continuedFrom.IsZero()
}

func (f *fakeLearnRun) ReplacedSavedSession() (time.Time, bool) {
	return f.replacedSaved, !f.replacedSaved.IsZero()
}

func (f *fakeLearnRun) Close() {
	f.Stop()
	f.closed = true
}

func (f *fakeLearnRun) CaptureBaseline(context.Context, state.Key, string) (string, error) {
	f.record("baseline")
	if f.baselineErr != nil {
		return "", f.baselineErr
	}
	return "/home/vol", nil
}

func (f *fakeLearnRun) RecordManagedBaseline(
	_ state.Key, launcherFiles map[string][]byte, _ bool, generation uint64, _ readback.WriteBackPolicy,
) error {
	f.record("managed-baseline")
	f.recordedBaseline = true
	f.managedBaseline = launcherFiles
	f.baselineGeneration = generation
	return f.managedBaselineErr
}

func (f *fakeLearnRun) Finish(_ context.Context, in learn.FinishInput) error {
	f.record("finish")
	f.finished = true
	f.finishInput = in
	if f.onFinish != nil {
		f.onFinish(in)
	}
	return f.finishErr
}

func (f *fakeLearnRun) PreserveForReplay(termio.Logger) error {
	f.record("preserve")
	f.preserved = true
	return f.preserveErr
}

func (f *fakeLearnRun) record(event string) {
	if f.events != nil {
		*f.events = append(*f.events, event)
	}
}
