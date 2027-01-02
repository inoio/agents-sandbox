package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestStartNotifyWatcherReturnsWatchError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	origWatch := notifyWatch
	defer func() { notifyWatch = origWatch }()
	notifyWatch = func(_ context.Context, _ notify.StreamOpener, _ agent.EventStreamSpec, _ notify.Backend) error {
		return errors.New("watch boom")
	}
	spec := agent.EventStreamSpec{
		StreamRequest: guest.HTTPRequest{
			Method: http.MethodGet,
			URL:    "http://127.0.0.1:9999/events",
		},
		BusyEvents:    []string{"busy.evt"},
		AwaitingInput: []string{"ask.evt"},
		IdleEvents:    []string{"idle.evt"},
		ErrorEvents:   []string{"fail.evt"},
		Name:          "pi",
	}

	stop := startNotifyWatcher(
		context.Background(),
		msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
		notify.Config{Desktop: true, Audio: notify.AudioOff, OnInput: true, OnDone: true, OnError: true},
		ui,
		&spec,
		"slug",
	)
	err := stop()
	if err == nil || !strings.Contains(err.Error(), "watch boom") {
		t.Fatalf("stop() error = %v, want 'watch boom'", err)
	}
}

// activeNotifyConfig enables notifications on the desktop for every trigger.
func activeNotifyConfig() notify.Config {
	return notify.Config{Desktop: true, Audio: notify.AudioOff, OnInput: true, OnDone: true, OnError: true}
}

// TestStartNotifyWatcherNeedsASandboxConfigAndSpec pins that the watcher
// starts only with a sandbox, an active notify config and an event stream
// spec; without any of them the returned stop does nothing.
func TestStartNotifyWatcherNeedsASandboxConfigAndSpec(t *testing.T) {
	spec := &agent.EventStreamSpec{Name: "pi"}
	cases := []struct {
		name string
		sb   msb.Sandbox
		cfg  notify.Config
		spec *agent.EventStreamSpec
	}{
		{"no sandbox", nil, activeNotifyConfig(), spec},
		{"inactive config", msbtest.NewMockSandbox(msbtest.SandboxOpts{}), notify.Config{}, spec},
		{"no spec", msbtest.NewMockSandbox(msbtest.SandboxOpts{}), activeNotifyConfig(), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			origWatch := notifyWatch
			t.Cleanup(func() { notifyWatch = origWatch })
			notifyWatch = func(context.Context, notify.StreamOpener, agent.EventStreamSpec, notify.Backend) error {
				t.Error("the notify watcher started")
				return nil
			}

			stop := startNotifyWatcher(context.Background(), tc.sb, tc.cfg, &termiotest.Mock{}, tc.spec, "slug")
			if err := stop(); err != nil {
				t.Errorf("stop() = %v, want nil", err)
			}
		})
	}
}

// TestStartNotifyWatcherDedupsForAKnownProject pins that a watcher for a known
// project slug notifies through the cross-client dedup, so two clients of one
// project do not both alert, and that stop cancels the running watch.
func TestStartNotifyWatcherDedupsForAKnownProject(t *testing.T) {
	for _, tc := range []struct {
		slug      string
		wantDedup bool
	}{{"slug", true}, {"", false}} {
		t.Run("slug="+tc.slug, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			origWatch := notifyWatch
			t.Cleanup(func() { notifyWatch = origWatch })
			backends := make(chan notify.Backend, 1)
			notifyWatch = func(ctx context.Context, _ notify.StreamOpener, _ agent.EventStreamSpec, b notify.Backend) error {
				backends <- b
				<-ctx.Done()
				return nil
			}

			stop := startNotifyWatcher(context.Background(), msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
				activeNotifyConfig(), &termiotest.Mock{}, &agent.EventStreamSpec{Name: "pi"}, tc.slug)
			_, isDedup := (<-backends).(*notify.Dedup)
			stopped := make(chan error, 1)
			go func() { stopped <- stop() }()
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("stop() did not cancel the watch")
			}
			if isDedup != tc.wantDedup {
				t.Errorf("dedup backend = %v, want %v", isDedup, tc.wantDedup)
			}
		})
	}
}

func TestStartNotifyWatcherUsesSpec(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	origWatch := notifyWatch
	defer func() { notifyWatch = origWatch }()
	got := make(chan agent.EventStreamSpec, 1)
	notifyWatch = func(_ context.Context, _ notify.StreamOpener, spec agent.EventStreamSpec, _ notify.Backend) error {
		got <- spec
		return nil
	}
	spec := agent.EventStreamSpec{
		StreamRequest: guest.HTTPRequest{
			Method: http.MethodGet,
			URL:    "http://127.0.0.1:9999/events",
		},
		BusyEvents:    []string{"busy.evt"},
		AwaitingInput: []string{"ask.evt"},
		IdleEvents:    []string{"idle.evt"},
		ErrorEvents:   []string{"fail.evt"},
		Name:          "pi",
	}
	stop := startNotifyWatcher(
		context.Background(),
		msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
		notify.Config{
			Desktop: true,
			Audio:   notify.AudioOff,
			OnInput: true,
			OnDone:  true,
			OnError: true,
		},
		ui,
		&spec,
		"slug",
	)
	defer stop()
	select {
	case received := <-got:
		if !reflect.DeepEqual(received.StreamRequest, spec.StreamRequest) || received.Name != spec.Name {
			t.Errorf("notifyWatch spec = %+v, want %+v", received, spec)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notifyWatch was not called")
	}
}

func TestBuildAttachCommand(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	got := buildAttachCommand(agent.Resolve(a), "/workspace", []string{"foo"})
	if !strings.Contains(got, "opencode2 --server") {
		t.Errorf("expected 'opencode2 --server' in command, got %q", got)
	}
	if !strings.Contains(got, "http://127.0.0.1:4096") {
		t.Errorf("expected daemon URL in command, got %q", got)
	}
	if !strings.Contains(got, "'/workspace'") {
		t.Errorf("expected positional '/workspace' in command, got %q", got)
	}
	if strings.Contains(got, "--auto") {
		t.Errorf("did not expect --auto flag (removed by human), got %q", got)
	}
	if !strings.Contains(got, "foo") {
		t.Errorf("expected forwarded args in command, got %q", got)
	}
}

func TestBuildAttachCommandWorktreeTarget(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	got := buildAttachCommand(agent.Resolve(a), "/home/dev/.local/share/opencode/worktree/abc/feat", nil)
	if !strings.Contains(got, "'/home/dev/.local/share/opencode/worktree/abc/feat'") {
		t.Errorf("expected worktree dir in command, got %q", got)
	}
}

func TestBuildAttachCommandQuotesTargetWithSpaces(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	got := buildAttachCommand(agent.Resolve(a), "/workspace/my notes", nil)
	if !strings.Contains(got, "'/workspace/my notes'") {
		t.Errorf("expected the quoted target to keep the space, got %q", got)
	}
}

func TestBuildAttachCommandOpencode(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	got := buildAttachCommand(agent.Resolve(a), "/workspace/x", nil)
	want := "opencode2 --server http://127.0.0.1:4096 '/workspace/x'"
	if got != want {
		t.Errorf("attach = %q, want %q", got, want)
	}
}

func TestBuildAttachCommandNoAttachRunner(t *testing.T) {
	got := buildAttachCommand(agent.Resolve(nonAttachAgent{}), "/workspace/x", nil)
	if got != "" {
		t.Errorf("attach = %q, want empty string for non-AttachRunner agent", got)
	}
}

// TestServeOnlyMessagePinsStopHint pins the exact serve-only message for both
// stop paths: Ctrl-D when an interactive stdin is watched for EOF, Ctrl-C when
// it is not (the message must not promise a key that cannot work).
func TestServeOnlyMessagePinsStopHint(t *testing.T) {
	opencode, _ := agent.Lookup("opencode2")
	resolved := agent.Resolve(opencode)
	const auth = "The server requires basic auth: connect as user \"opencode\" with password \"opencode\" (baked into the image).\n"
	tests := []struct {
		name         string
		stdinWatched bool
		want         string
	}{
		{
			name:         "watched stdin stops on Ctrl-D",
			stdinWatched: true,
			want:         "Connect a client to: http://127.0.0.1:4096\n\n" + auth + "Press Ctrl-D to stop serving.",
		},
		{
			name:         "unwatched stdin stops on Ctrl-C",
			stdinWatched: false,
			want:         "Connect a client to: http://127.0.0.1:4096\n\n" + auth + "Press Ctrl-C to stop serving (stdin is not a terminal).",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := serveOnlyMessage(resolved, "4096", false, tc.stdinWatched); got != tc.want {
				t.Errorf("serveOnlyMessage = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestServeOnlyMessageDefersChangedPort covers the kept-VM deferral: when the
// running VM has no reachable serve binding, the message must state the agent
// server is unreachable and must not hand out a URL the VM cannot serve.
func TestServeOnlyMessageDefersChangedPort(t *testing.T) {
	opencode, _ := agent.Lookup("opencode2")
	want := "The agent server is not reachable from the host: the running VM has no serve binding to keep.\n\n" +
		"Stop the attached clients and re-run to recreate the VM, then connect a client again."
	msg := serveOnlyMessage(agent.Resolve(opencode), "4096", true, true)
	if msg != want {
		t.Errorf("serveOnlyMessage(deferred) = %q, want %q", msg, want)
	}
}

// TestServeOnlyMessageOpencode2StatesCredential verifies the serve-only guidance
// tells an external client how to authenticate to opencode2: its basic auth is
// mandatory with a baked credential, so the old opt-in/env wording would be
// wrong and would leave the client unable to connect.
func TestServeOnlyMessageOpencode2StatesCredential(t *testing.T) {
	opencode2, _ := agent.Lookup("opencode2")
	msg := serveOnlyMessage(agent.Resolve(opencode2), "4096", false, true)
	for _, want := range []string{"http://127.0.0.1:4096", `user "opencode"`, `password "opencode"`} {
		if !strings.Contains(msg, want) {
			t.Errorf("serveOnlyMessage(opencode2) missing %q in:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "Optional:") {
		t.Errorf("serveOnlyMessage(opencode2) must not offer optional auth:\n%s", msg)
	}
}

func TestRunServeOnlyBlocksUntilCancel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	ui := &termiotest.Mock{}
	go func() {
		got <- runServeOnly(
			ctx, opencodeResolved(t), state.Key{}, sb, options.RunOptions{}, resourceSupervision{},
			ui, 4096, options.DefaultVMIdleTimeout, true,
		)
	}()
	cancel()
	select {
	case err := <-got:
		if err == nil {
			t.Error("expected ctx.Err from completed runServeOnly")
		}
	case <-time.After(2 * time.Second):
		t.Error("runServeOnly did not return after ctx cancel")
	}
	if want := serveOnlyMessage(opencodeResolved(t), "4096", false, true); len(ui.InfoCalls) != 1 ||
		ui.InfoCalls[0] != want {
		t.Errorf("info calls = %q, want the single connect message %q", ui.InfoCalls, want)
	}
}

func TestRunServeOnlyClientLeaseFailureWarns(t *testing.T) {
	key := state.Key{Slug: "serveonlyleasefail", Agent: "opencode2"}
	blockClientLease(t, key.Slug)
	ui := &termiotest.Mock{}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Key: key}, nil
	}
	defer func() { prepareSandbox = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, resolvedRunOptions(t, options.RunOptions{ServeOnly: true}), options.ModeRun, ui)
	}()
	cancel()

	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run serve-only did not return after cancel")
	}
	if err == nil {
		t.Fatal("expected ExitError from serve-only path")
	}
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 0 {
		t.Errorf("err = %v, want ExitError code 0", err)
	}
	found := false
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "client lease failed") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected client lease warning, got %v", ui.WarnCalls)
	}
}

// terminalStdoutUI is a termiotest.Mock whose stdout is a pty, so the attach path
// sees a real terminal and emits its reset.
type terminalStdoutUI struct {
	*termiotest.Mock

	stdout *os.File
}

func (u terminalStdoutUI) StdOut() io.Writer { return u.stdout }

// newTerminalStdoutUI returns a UI writing stdout to a pty and a function that
// closes the terminal side and returns everything written to it.
func newTerminalStdoutUI(t *testing.T) (terminalStdoutUI, func() string) {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return terminalStdoutUI{Mock: &termiotest.Mock{}, stdout: slave}, func() string {
		_ = slave.Close()
		written, _ := io.ReadAll(master)
		return string(written)
	}
}

// TestRunAttachEmitsTerminalResetAfterAbnormalEnd pins that a killed harness
// (exit code -1) leaves no emulator-mode residue: the reset reaches the terminal.
func TestRunAttachEmitsTerminalResetAfterAbnormalEnd(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	// A pty-backed stdout exercises the production TTY predicate end to end;
	// the forced-true seam path is covered by TestResetTerminalWritesSequenceToTerminal.
	ui, written := newTerminalStdoutUI(t)
	sb := &msbtest.MockSandbox{AttachCode: -1}

	release, err := state.AcquireClientLease(state.Key{Slug: "resetattach", Agent: "opencode2"})
	if err != nil {
		t.Fatalf("state.AcquireClientLease: %v", err)
	}
	release()

	_ = runAttach(
		context.Background(),
		state.Key{Slug: "resetattach", Agent: "opencode2"},
		sb,
		"/workspace/sub",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if got := written(); !strings.Contains(got, termio.TerminalResetSequence) {
		t.Fatalf("terminal received %q, want the terminal reset sequence", got)
	}
}

// TestRunAttachSkipsTerminalResetAfterCleanExit pins that a harness that exits
// normally restored its own terminal modes, so no reset is sent: leaving the
// alternate screen restores a saved cursor (DECRC) on xterm-family terminals,
// which could move the cursor over earlier output.
func TestRunAttachSkipsTerminalResetAfterCleanExit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui, written := newTerminalStdoutUI(t)
	sb := &msbtest.MockSandbox{AttachCode: 0}

	if err := runAttach(
		context.Background(),
		state.Key{Slug: "resetclean", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	); err != nil {
		t.Fatalf("runAttach failed: %v", err)
	}
	if got := written(); strings.Contains(got, termio.TerminalResetSequence) {
		t.Fatalf("terminal received the reset %q after a clean exit, want none", got)
	}
}

// TestRunAttachSkipsTerminalResetForNonTerminal pins the Greptile fix at the
// attach boundary: when stdout is not a terminal (a piped or captured run) the
// attach path must not write raw escape bytes into it.
func TestRunAttachSkipsTerminalResetForNonTerminal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: -1}

	_ = runAttach(
		context.Background(),
		state.Key{Slug: "resetpipe", Agent: "opencode2"},
		sb,
		"/workspace/sub",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if got := ui.StdOutBuffer.String(); got != "" {
		t.Fatalf("StdOut = %q, want no reset for a non-terminal", got)
	}
}

// TestRunUsesSessionKeyForLease pins the session-key wiring: Run keys the client
// lease (and therefore the reap) off the key PrepareSandbox prepared instead of
// re-resolving identity from the cwd, so the lease lands under the session's
// checkout slug. The lease file is removed on release, but its clients/
// directory remains, which is what the assertion observes.
func TestRunUsesSessionKeyForLease(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "sessionkeyslug", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: key}, nil
	}
	defer func() { prepareSandbox = orig }()

	if err := Run(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if _, statErr := os.Stat(filepath.Join(state.KeyDir(key), "clients")); statErr != nil {
		t.Errorf("client lease did not land under the session key dir %s: %v", state.KeyDir(key), statErr)
	}

	ambientSlug := git.MustCheckoutSlug()
	if ambientSlug == key.Slug {
		t.Fatalf("fixture session slug %q must differ from the ambient slug", key.Slug)
	}
	ambientKeyDir := filepath.Join(state.KeyDir(state.Key{Slug: ambientSlug, Agent: "opencode2"}), "clients")
	if _, statErr := os.Stat(ambientKeyDir); statErr == nil {
		t.Errorf("client lease landed under the ambient checkout slug %q; Run re-resolved identity", ambientSlug)
	}
}

// TestRunLearnStartsChannelBeforePrepareAndBaselinesBeforeAttach pins the learn
// wiring order: Begin (and the overlay applied to the options) before
// prepareSandbox, CaptureBaseline between prepare and attach, and Stop at
// teardown.
func TestRunLearnStartsChannelBeforePrepareAndBaselinesBeforeAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnslug", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}

	var events []string
	overlay := network.Policy{Profiles: []network.Profile{network.ProfileNone}, InterceptTLS: network.InterceptOn}
	secret := msb.SecretEntry{
		EnvVar: "TOKEN", Value: "secret", Placeholder: "${TOKEN}",
		Substitution: msb.SecretSubstitution{
			HeaderFields: []string{"authorization"}, Query: false, Body: false,
		},
	}
	var fakeLearn *fakeLearnRun

	origPrepare := prepareSandbox
	prepareSandbox = func(_ context.Context, opts options.RunOptions, _ bool, _ prepare.UI) (*prepare.Session, error) {
		events = append(events, "prepare")
		if opts.Network.Fingerprint() != overlay.Fingerprint() {
			t.Errorf("prepareSandbox saw policy %q, want the learn overlay", opts.Network.Fingerprint())
		}
		opts.SecretsLoaded([]msb.SecretEntry{secret})
		return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) {
		events = append(events, "begin")
		fakeLearn = &fakeLearnRun{overlay: overlay, events: &events}
		return fakeLearn, nil
	}
	t.Cleanup(func() { learnBegin = origBegin })

	err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeRun,
		ui,
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	want := []string{"begin", "prepare", "set-credentials", "baseline", "finish", "stop"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("learn event order = %v, want %v (-want +got):\n%s", events, want, diff)
	}
	if diff := cmp.Diff([]msb.SecretEntry{secret}, fakeLearn.secrets); diff != "" {
		t.Errorf(
			"learn credentials = %+v, want %+v (-want +got):\n%s",
			fakeLearn.secrets,
			[]msb.SecretEntry{secret},
			diff,
		)
	}
}

// TestRunLearnMarksTheRecording pins that an active channel's overlay is marked
// as the recording the VM will be created with: the launcher records the user
// policy as the VM's displayed network setting, so the next ordinary run can
// present the overlay's removal without recognising the proxy. A passive
// fallback records nothing.
func TestRunLearnMarksTheRecording(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnslug", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}

	base := network.Policy{EgressAllow: []string{"used.example"}}
	for _, tc := range []struct {
		name string
		// overlay is the policy the fake returns from Overlay: for a passive
		// Run that is the user policy itself, so the options keep it.
		overlay             network.Policy
		passive             bool
		wantRecording       bool
		wantBaseFingerprint string
	}{
		{
			name:    "active channel",
			overlay: network.Policy{InterceptTLS: network.InterceptOn},
			passive: false, wantRecording: true, wantBaseFingerprint: base.Fingerprint(),
		},
		{
			name:    "passive fallback",
			overlay: base,
			passive: true, wantRecording: false, wantBaseFingerprint: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requested options.RunOptions
			origPrepare := prepareSandbox
			prepareSandbox = func(_ context.Context, opts options.RunOptions, _ bool, _ prepare.UI) (*prepare.Session, error) {
				requested = opts
				return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: key}, nil
			}
			t.Cleanup(func() { prepareSandbox = origPrepare })

			origBegin := learnBegin
			learnBegin = func(network.Policy) (learnSession, error) {
				return &fakeLearnRun{overlay: tc.overlay, passive: tc.passive}, nil
			}
			t.Cleanup(func() { learnBegin = origBegin })

			if err := Run(
				context.Background(),
				resolvedRunOptions(t, options.RunOptions{Learn: true, Agent: "opencode2", Network: base}),
				options.ModeSkipVM,
				ui,
			); err != nil {
				t.Fatalf("Run: %v", err)
			}

			if requested.NetworkRecording != tc.wantRecording {
				t.Errorf("RunOptions.NetworkRecording = %v, want %v", requested.NetworkRecording, tc.wantRecording)
			}
			if requested.Network.Fingerprint() != tc.overlay.Fingerprint() {
				t.Errorf("RunOptions.Network is not the overlay the run prepared")
			}
			if tc.passive {
				if !requested.NetworkBase.Empty() {
					t.Errorf("RunOptions.NetworkBase = %+v, want it unset for a passive run", requested.NetworkBase)
				}
				return
			}
			if requested.NetworkBase.Fingerprint() != base.Fingerprint() {
				t.Errorf(
					"RunOptions.NetworkBase fingerprint = %q, want the user policy %q",
					requested.NetworkBase.Fingerprint(), tc.wantBaseFingerprint,
				)
			}
		})
	}
}

// TestRunRecordsTheManagedBaselineBeforeAttach pins the strict write-back's
// baseline wiring: with the strict transfer on, a run of an agent with a
// reviewed policy records the files it provisioned right after the session
// baseline, before the agent attaches.
func TestRunRecordsTheManagedBaselineBeforeAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnslug", Agent: "opencode2"}
	launcherFiles := map[string][]byte{"/home/dev/.config/opencode/opencode.jsonc": []byte(`{"share":"manual"}`)}
	var events []string
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		events = append(events, "prepare")
		return &prepare.Session{
			Sandbox:                learnRunSandbox(),
			Target:                 "/workspace",
			Key:                    key,
			LauncherHomeFiles:      launcherFiles,
			HomeProvisioned:        true,
			ProvisioningGeneration: 7,
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })
	fakeLearn := &fakeLearnRun{events: &events}
	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fakeLearn, nil }
	t.Cleanup(func() { learnBegin = origBegin })

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Learn: true, Agent: "opencode2", StrictConfigTransferEnabled: true,
	}), options.ModeRun, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	want := []string{"prepare", "baseline", "managed-baseline", "finish", "stop"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("learn event order = %v, want %v (-want +got):\n%s", events, want, diff)
	}
	if diff := cmp.Diff(launcherFiles, fakeLearn.managedBaseline); diff != "" {
		t.Errorf(
			"managed baseline = %q, want the launcher's home files %q (-want +got):\n%s",
			fakeLearn.managedBaseline,
			launcherFiles,
			diff,
		)
	}
	if fakeLearn.baselineGeneration != 7 {
		t.Errorf("baseline generation = %d, want the prepared session's 7", fakeLearn.baselineGeneration)
	}
	if !fakeLearn.finishInput.StrictTransfer {
		t.Error("the after-run did not get the strict transfer switch")
	}
	if !fakeLearn.finishInput.ProvisionHostConfig {
		t.Error("the after-run did not get the provision-host-config switch")
	}
}

func TestRecordManagedBaselineOnlyUnderTheStrictTransferWithAPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		agent  string
		strict bool
		want   bool
	}{
		"strict with a policy":   {agent: "opencode2", strict: true, want: true},
		"strict off":             {agent: "opencode2", strict: false, want: false},
		"pi with a write-back":   {agent: "pi", strict: true, want: true},
		"agent without a policy": {agent: "claude", strict: true, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			fakeLearn := &fakeLearnRun{}
			ui := &termiotest.Mock{}

			recordManagedBaseline(fakeLearn, state.Key{Slug: "s", Agent: tc.agent}, "s", &prepare.Session{},
				tc.strict, ui)

			if recorded := fakeLearn.recordedBaseline; recorded != tc.want {
				t.Errorf("recorded = %v, want %v", recorded, tc.want)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("warnings = %v, want none", ui.WarnCalls)
			}
		})
	}
}

// The VM still holds the old content of such a file, which a baseline without it
// would report as the session's change.
func TestRecordManagedBaselineRefusesAnUnappliedHomeFileOfTheUnit(t *testing.T) {
	for path, want := range map[string]bool{
		"/home/dev/.config/opencode/opencode.json": false,
		"/home/dev/.gitconfig":                     true,
	} {
		t.Run(path, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			fakeLearn := &fakeLearnRun{}
			ui := &termiotest.Mock{}

			recordManagedBaseline(fakeLearn, state.Key{Slug: "s", Agent: "opencode2"}, "s",
				&prepare.Session{UnappliedHomeFiles: []string{path}}, true, ui)

			if recorded := fakeLearn.recordedBaseline; recorded != want {
				t.Errorf("recorded = %v, want %v", recorded, want)
			}
			if warned := warnContains(ui, "agents-sandbox stop"); warned == want {
				t.Errorf("warnings = %v, want the restart advice only for a unit file", ui.WarnCalls)
			}
		})
	}
}

func TestRecordManagedBaselineWarnsWhenRecordingFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	fakeLearn := &fakeLearnRun{managedBaselineErr: errors.New("disk full")}
	ui := &termiotest.Mock{}

	recordManagedBaseline(fakeLearn, state.Key{Slug: "s", Agent: "opencode2"}, "s", &prepare.Session{}, true, ui)

	if !warnContains(ui, "recording the managed config baseline failed: disk full") {
		t.Errorf("warnings = %v, want the recording failure", ui.WarnCalls)
	}
}

// learnRunSandbox returns a mock sandbox whose attach and reap probes succeed, so
// a full Run reaches the learn after-run.
func learnRunSandbox() *msbtest.MockSandbox {
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	return sb
}

// warnContains reports whether any warning contains want.
func warnContains(ui *termiotest.Mock, want string) bool {
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, want) {
			return true
		}
	}
	return false
}

// TestLearnSeamsUseTheProductionChannel calls the production learnBegin and
// learnPassive seams directly: Begin starts a real in-process channel (active,
// overlay changes the fingerprint) and Passive builds an inactive Run.
func TestLearnSeamsUseTheProductionChannel(t *testing.T) {
	base := network.Policy{Profiles: []network.Profile{network.ProfileNone}}

	active, err := learnBegin(base)
	if err != nil {
		t.Fatalf("learnBegin: %v", err)
	}
	defer active.Stop()
	if active.Passive() {
		t.Error("learnBegin returned a passive Run, want an active channel")
	}
	if active.Overlay().Fingerprint() == base.Fingerprint() {
		t.Error("learnBegin's overlay must change the policy fingerprint")
	}

	passive := learnPassive(base)
	if !passive.Passive() {
		t.Error("learnPassive returned an active Run, want a passive one")
	}
	passive.Stop()
}

// TestRunLearnBeginFailureFallsBackToPassive pins that an unavailable channel is
// a warning and a passive fallback, not a run failure.
func TestRunLearnBeginFailureFallsBackToPassive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return nil, errors.New("channel unavailable") }
	t.Cleanup(func() { learnBegin = origBegin })

	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeSkipVM,
		ui,
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !warnContains(ui, "observation channel is unavailable") {
		t.Errorf("WarnCalls = %v, want the passive-fallback warning", ui.WarnCalls)
	}
}

func TestRunLearnRejectsSOCKS4BeforeStartingOrPreparing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var beginCalled, prepareCalled bool

	originalBegin, originalPrepare := learnBegin, prepareSandbox
	learnBegin = func(network.Policy) (learnSession, error) {
		beginCalled = true
		return nil, errors.New("unexpected observation start")
	}
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		prepareCalled = true
		return nil, errors.New("unexpected VM preparation")
	}
	t.Cleanup(func() { learnBegin, prepareSandbox = originalBegin, originalPrepare })

	err := Run(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{
			Learn: true,
			Agent: "opencode2",
			Network: network.Policy{
				Profiles: []network.Profile{network.ProfileNone},
				Proxy: network.Proxy{
					Protocol: network.ProxySOCKS4,
					Address:  "127.0.0.1:1080",
				},
			},
		}),
		options.ModeRun,
		&termiotest.Mock{},
	)
	if err == nil || !strings.Contains(err.Error(), "socks4") {
		t.Fatalf("Run error = %v, want the unsupported SOCKS4 message", err)
	}
	if beginCalled || prepareCalled {
		t.Errorf("learnBegin called = %v, prepareSandbox called = %v; want both false", beginCalled, prepareCalled)
	}
}

func TestRunOnlyPreflightsProxyForActiveLearning(t *testing.T) {
	t.Run("regular run keeps runtime SOCKS4 support", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		prepareErr := errors.New("stop after verifying preflight")
		prepareCalled := false
		originalPrepare := prepareSandbox
		prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
			prepareCalled = true
			return nil, prepareErr
		}
		t.Cleanup(func() { prepareSandbox = originalPrepare })

		err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
			Agent: "opencode2",
			Network: network.Policy{
				Profiles: []network.Profile{network.ProfileNone},
				Proxy: network.Proxy{
					Protocol: network.ProxySOCKS4,
					Address:  "127.0.0.1:1080",
				},
			},
		}), options.ModeRun, &termiotest.Mock{})
		if !errors.Is(err, prepareErr) {
			t.Fatalf("Run error = %v, want prepare failure", err)
		}
		if !prepareCalled {
			t.Error("ordinary run was refused by the learn-only proxy preflight")
		}
	})

	t.Run("learning preview does not start a channel", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		previewCalled := false
		originalPreview, originalPrepare := previewSandbox, prepareSandbox
		previewSandbox = func(context.Context, options.RunOptions, termio.Logger) (prepare.Preview, error) {
			previewCalled = true
			return prepare.Preview{}, nil
		}
		prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
			t.Error("preview prepared a VM")
			return nil, errors.New("unexpected VM preparation")
		}
		t.Cleanup(func() { previewSandbox, prepareSandbox = originalPreview, originalPrepare })

		err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
			Learn: true,
			Agent: "opencode2",
			Network: network.Policy{
				Profiles: []network.Profile{network.ProfileNone},
				Proxy: network.Proxy{
					Protocol: network.ProxySOCKS4,
					Address:  "127.0.0.1:1080",
				},
			},
		}), options.ModePreview, &termiotest.Mock{})
		if err != nil {
			t.Fatalf("Run preview: %v", err)
		}
		if !previewCalled {
			t.Error("Run did not render the learning preview")
		}
	})
}

// TestRunLearnBaselineFailureWarns pins that a failed baseline capture is a
// warning; the run still attaches.
func TestRunLearnBaselineFailureWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnbaseline", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{baselineErr: errors.New("baseline boom")}

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })

	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: learnRunSandbox(), Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	if err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !warnContains(ui, "capturing the session baseline failed") {
		t.Errorf("WarnCalls = %v, want the baseline-failure warning", ui.WarnCalls)
	}
	if !fake.closed {
		t.Error("the learn run was not closed, so its session ownership would outlive the run")
	}
}

func TestRunSetupRequiresABaselineBeforeAttach(t *testing.T) {
	baselineErr := errors.New("baseline unavailable")
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "captured"},
		{name: "failed", err: baselineErr},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "setup", Agent: "opencode2"}
			seedSessionHomeState(t, key)
			reservation, err := learn.ReserveSetup(key)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(reservation.Release)

			assertOwnership := func(phase string) {
				t.Helper()
				release, err := learn.ClaimSession(key)
				if release != nil {
					release()
				}
				if !errors.Is(err, learn.ErrSessionOwned) {
					t.Errorf("setup should own the session during %s, got %v", phase, err)
				}
			}
			fake := &fakeLearnRun{baselineErr: test.err, onFinish: func(learn.FinishInput) {
				assertOwnership("the after-run")
			}}
			originalBegin, originalPrepare := learnBegin, prepareSandbox
			t.Cleanup(func() { learnBegin, prepareSandbox = originalBegin, originalPrepare })
			learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
			sandbox := learnRunSandbox()
			cleanedUp := false
			sandbox.DetachFn = func(context.Context) error {
				cleanedUp = true
				return nil
			}
			prepared := &prepare.Session{Sandbox: sandbox, Target: "/workspace", Key: key}
			prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
				assertOwnership("VM preparation")
				return prepared, nil
			}

			ui := &termiotest.Mock{}
			opts := resolvedRunOptions(t, options.RunOptions{Setup: true, Learn: true, Agent: key.Agent})
			if err := Run(reservation.Context(t.Context()), opts, options.ModeRun, ui); !errors.Is(err, test.err) {
				t.Fatalf("setup run error = %v, want %v", err, test.err)
			}
			if !fake.closed {
				t.Error("setup run did not close the learning session")
			}
			if !cleanedUp {
				t.Error("setup run did not clean up preparation")
			}
			if warnContains(ui, "capturing the session baseline failed") {
				t.Error("setup must return a baseline failure as an error")
			}
			if wantAttach := test.err == nil; (sandbox.AttachCmd != "") != wantAttach || fake.finished != wantAttach {
				t.Errorf(
					"attached = %v, after-run finished = %v; want both %v",
					sandbox.AttachCmd != "",
					fake.finished,
					wantAttach,
				)
			}
			if test.err == nil && fake.finishInput.Home != "/home/vol" {
				t.Errorf("the after-run received home %q, want /home/vol", fake.finishInput.Home)
			}
		})
	}
}

// TestRunLearnFinishFailureWarns pins that a failed after-run is a warning; the
// attach's result is still returned.
func TestRunLearnFinishFailureWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnfinisherr", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{finishErr: errors.New("finish boom")}

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })

	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: learnRunSandbox(), Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	if err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !warnContains(ui, "the after-run failed") {
		t.Errorf("WarnCalls = %v, want the after-run warning", ui.WarnCalls)
	}
}

// TestRunLearnFinishReceivesCapturedHomeAndBase pins the after-run's inputs: the
// captured home volume, the session key, and the pre-overlay base policy.
func TestRunLearnFinishReceivesCapturedHomeAndBase(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnfinishin", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{}
	base := network.Policy{Profiles: []network.Profile{network.ProfileNone}}

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })

	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: learnRunSandbox(), Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	if err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{
				Learn:   true,
				Agent:   "opencode2",
				Network: base,
			},
		),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !fake.finished {
		t.Fatal("Finish did not run")
	}
	if fake.finishInput.Home != "/home/vol" {
		t.Errorf("FinishInput.Home = %q, want /home/vol", fake.finishInput.Home)
	}
	if fake.finishInput.Key != key {
		t.Errorf("FinishInput.Key = %+v, want %+v", fake.finishInput.Key, key)
	}
	if fake.finishInput.Agent != "opencode2" {
		t.Errorf("FinishInput.Agent = %q, want opencode2", fake.finishInput.Agent)
	}
	if fake.finishInput.Base.Fingerprint() != base.Fingerprint() {
		t.Errorf("FinishInput.Base = %q, want the pre-overlay base", fake.finishInput.Base.Fingerprint())
	}
}

// TestRunLearnPreservesTheCaptureOnCancelledContext pins that cancellation skips
// the interactive after-run but leaves its observation available to config learn.
func TestRunLearnPreservesTheCaptureOnCancelledContext(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learncancel", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{}

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })

	ctx, cancel := context.WithCancel(context.Background())
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		cancel()
		return &prepare.Session{Sandbox: learnRunSandbox(), Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	if err := Run(
		ctx,
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if fake.finished {
		t.Error("Finish ran on a cancelled context; the record must be left for config learn")
	}
	if !fake.preserved {
		t.Error("the cancelled run did not preserve its observation for config learn")
	}
	if !fake.stopped {
		t.Error("Stop did not run")
	}
}

// runLearnWith drives a learn run over sb and fake.
func runLearnWith(t *testing.T, sb msb.Sandbox, fake *fakeLearnRun, ui termio.UI) error {
	t.Helper()
	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })
	// A wait nothing ends must fail the test, not hang it. The bound covers the
	// whole run, which takes many times longer on a loaded host.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	return runWith(ctx, t, sb, ui, options.RunOptions{Learn: true})
}

// runWith drives Run over sb for a seeded opencode session.
func runWith(ctx context.Context, t *testing.T, sb msb.Sandbox, ui termio.UI, opts options.RunOptions) error {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "interrupted", Agent: "opencode2"}
	seedSessionHomeState(t, key)
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })
	opts.Agent = "opencode2"
	return Run(ctx, resolvedRunOptions(t, opts), options.ModeRun, ui)
}

// TestRunLearnHoldsInterruptsUntilTheExitPrompt pins the end of the guarded
// part: an interrupt while Finish saves the capture is held back, one at the
// exit prompt is not.
func TestRunLearnHoldsInterruptsUntilTheExitPrompt(t *testing.T) {
	interrupt := surviveInterrupts(t)
	t.Run("while the capture is saved", func(t *testing.T) {
		ui := newNoticeUI()
		noticed := false
		fake := &fakeLearnRun{onFinish: func(learn.FinishInput) {
			interrupt()
			noticed = ui.noticedWithin(absorbWait)
		}}
		if err := runLearnWith(t, learnRunSandbox(), fake, ui); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !fake.finished {
			t.Fatal("Finish did not run")
		}
		if !noticed {
			t.Error("the interrupt was not held back")
		}
	})
	t.Run("at the exit prompt", func(t *testing.T) {
		ui := newNoticeUI()
		noticed := true
		fake := &fakeLearnRun{onFinish: func(in learn.FinishInput) {
			in.BeforePrompt()
			interrupt()
			noticed = ui.noticedWithin(ignoreWait)
		}}
		if err := runLearnWith(t, learnRunSandbox(), fake, ui); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !fake.finished {
			t.Fatal("Finish did not run")
		}
		if noticed {
			t.Error("the interrupt at the prompt was held back")
		}
	})
}

// TestRunLearnReleasesTheInterruptsAtItsEnd pins that a learn run whose Finish
// never reached its prompt leaves no interrupt held back.
func TestRunLearnReleasesTheInterruptsAtItsEnd(t *testing.T) {
	interrupt := surviveInterrupts(t)
	ui := newNoticeUI()
	fake := &fakeLearnRun{finishErr: errors.New("save boom")}
	if err := runLearnWith(t, learnRunSandbox(), fake, ui); err != nil {
		t.Fatalf("Run: %v", err)
	}
	interrupt()
	if ui.noticedWithin(ignoreWait) {
		t.Error("the finished run still holds interrupts back")
	}
}

// TestRunLearnRaiseOffersKeepTheDefaultInterrupt pins that Ctrl-C at the memory
// and the disk offer is not held back.
func TestRunLearnRaiseOffersKeepTheDefaultInterrupt(t *testing.T) {
	interrupt := surviveInterrupts(t)
	ui := newNoticeUI()
	ui.IsInteractiveResult = true
	offers := 0
	ui.SelectFn = func(prompt string, _ []termio.Choice, defaultKey string) (string, error) {
		offers++
		interrupt()
		if ui.noticedWithin(ignoreWait) {
			t.Errorf("the interrupt at %q was held back", prompt)
		}
		return defaultKey, nil
	}
	sb := learnRunSandbox()
	sb.AttachCode = -1
	sb.LogsResult = []msb.LogEntry{sessionOOMLogLine(time.Now())}
	sb.MetricsResult = &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20}
	sb.ExecOut[diskProbeKey()] = msbtest.NewTestResult(true, 0, diskProbeFullTmp, "", nil)

	_ = runLearnWith(t, sb, &fakeLearnRun{}, ui)

	if offers != 2 {
		t.Errorf("%d offers, want the memory and the disk offer", offers)
	}
}

// diskProbeSandbox runs onProbe with the context of the disk probe.
type diskProbeSandbox struct {
	*msbtest.MockSandbox

	onProbe func(ctx context.Context)
}

func (s *diskProbeSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command+" "+strings.Join(args, " ") == diskProbeKey() {
		s.onProbe(ctx)
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

// TestRunLearnInterruptLeavesThePostAttachProbesAlone pins that a held interrupt
// cuts only the reaper's wait short: the post-attach probes run on.
func TestRunLearnInterruptLeavesThePostAttachProbesAlone(t *testing.T) {
	interrupt := surviveInterrupts(t)
	ui := newNoticeUI()
	probed := false
	sb := &diskProbeSandbox{MockSandbox: learnRunSandbox(), onProbe: func(ctx context.Context) {
		probed = true
		interrupt()
		if !ui.noticedWithin(absorbWait) {
			t.Error("the interrupt was not held back")
		}
		if isCancelledSoon(ctx, ignoreWait) {
			t.Error("the interrupt cancelled the disk probe")
		}
	}}

	if err := runLearnWith(t, sb, &fakeLearnRun{}, ui); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if !probed {
		t.Error("the disk probe did not run")
	}
}

func TestFinishLearnAfterRunWarnsWhenPreservingTheCaptureFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{preserveErr: errors.New("preserve boom")}

	finishLearnAfterRun(ctx, fake, learn.FinishInput{UI: ui})

	if fake.finished {
		t.Error("Finish ran on a cancelled context")
	}
	if !fake.preserved {
		t.Error("PreserveForReplay did not run")
	}
	if !warnContains(ui, "preserving the session for config learn failed") {
		t.Errorf("WarnCalls = %v, want the preservation failure warning", ui.WarnCalls)
	}
}

// TestRunLearnReturnsAttachErrorAfterFinish pins that the attach error is
// returned while a successful after-run still runs.
func TestRunLearnReturnsAttachErrorAfterFinish(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learnattacherr", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{}

	sb := learnRunSandbox()
	sb.AttachCode = 1
	sb.AttachErr = errors.New("attach boom")

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })

	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeRun,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "attach boom") {
		t.Fatalf("Run error = %v, want the attach failure", err)
	}
	if !fake.finished {
		t.Error("Finish did not run despite a successful baseline")
	}
}

func TestRunServeOnlyReturnsDeadlineExceeded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, ServeHostPort: 4096}, nil
	}
	defer func() { prepareSandbox = orig }()

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(100*time.Millisecond))
	defer cancel()

	err := Run(
		ctx,
		resolvedRunOptions(t, options.RunOptions{ServeOnly: true}),
		options.ModeRun,
		ui,
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestRunDryRunRendersPreview(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		AgentVersion: "1.0.0",
		ImageTag:     "agents-sandbox-runner-x",
		BuildImage:   true,
		BuildReasons: []string{"runner image not present locally"},
		CreateHome:   true,
	})

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version 1.0.0",
		"dry-run: would build runner image agents-sandbox-runner-x (runner image not present locally)",
		"dry-run: would create home volume",
		"dry-run: would start agent session",
	})
}

func TestRunDryRunRendersReusePreview(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		AgentVersion: "1.2.3",
		ImageTag:     "agents-sandbox-runner-y",
		HomeVolume:   "agents-sandbox-home-abc",
	})

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version 1.2.3",
		"dry-run: would reuse runner image agents-sandbox-runner-y",
		"dry-run: would reuse home volume agents-sandbox-home-abc",
		"dry-run: would start agent session",
	})
}

func TestRunDryRunRendersUpgradeCheckSkippedSuffix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		AgentVersion:        "1.0.0",
		UpgradeCheckSkipped: true,
		ImageTag:            "agents-sandbox-runner-y",
		HomeVolume:          "agents-sandbox-home-abc",
	})

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version 1.0.0 (upgrade check not run)",
		"dry-run: would reuse runner image agents-sandbox-runner-y",
		"dry-run: would reuse home volume agents-sandbox-home-abc",
		"dry-run: would start agent session",
	})
}

func TestRunDryRunResolveAtBuildMessage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		ResolveVersionAtBuild: true,
		ImageTag:              "agents-sandbox-runner-z",
		HomeVolume:            "agents-sandbox-home-abc",
	})

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version resolved at build time",
		"dry-run: would reuse runner image agents-sandbox-runner-z",
		"dry-run: would reuse home volume agents-sandbox-home-abc",
		"dry-run: would start agent session",
	})
}

func TestRunDryRunJoinsMultipleBuildReasons(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		AgentVersion: "1.0.0",
		ImageTag:     "agents-sandbox-runner-x",
		BuildImage:   true,
		BuildReasons: []string{"runner image not present locally", "agent version changed"},
		HomeVolume:   "agents-sandbox-home-abc",
	})

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version 1.0.0",
		"dry-run: would build runner image agents-sandbox-runner-x (runner image not present locally; agent version changed)",
		"dry-run: would reuse home volume agents-sandbox-home-abc",
		"dry-run: would start agent session",
	})
}

func TestRunDryRunDoesNotPrepareSandbox(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{AgentVersion: "1.0.0", ImageTag: "tag", HomeVolume: "vol"})
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		t.Error("prepareSandbox must not run in dry-run mode")
		return &prepare.Session{}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	if err := Run(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModePreview,
		ui,
	); err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
}

func TestRunDryRunPropagatesPreviewError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := previewSandbox
	previewSandbox = func(context.Context, options.RunOptions, termio.Logger) (prepare.Preview, error) {
		return prepare.Preview{}, errors.New("preview boom")
	}
	t.Cleanup(func() { previewSandbox = orig })

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err == nil || !strings.Contains(err.Error(), "preview boom") {
		t.Errorf("err = %v, want preview error", err)
	}
}

func TestRunDryRunVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	var gotSkipVM bool
	orig := prepareSandbox
	prepareSandbox = func(_ context.Context, _ options.RunOptions, skipVM bool, _ prepare.UI) (*prepare.Session, error) {
		gotSkipVM = skipVM
		return &prepare.Session{}, nil
	}
	defer func() { prepareSandbox = orig }()

	trace := &lifecycle.Trace{}
	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{Trace: trace}), options.ModeSkipVM, ui)
	if err != nil {
		t.Fatalf("Run dry-run-vm: %v", err)
	}
	if !gotSkipVM {
		t.Error("prepareSandbox got skipVM=false under --dry-run-vm, want true")
	}
	if len(ui.InfoCalls) == 0 || ui.InfoCalls[0] != "dry-run: Would start agent session in VM" {
		t.Errorf("info = %v, want dry-run-vm message", ui.InfoCalls)
	}
	if got := trace.Stages(); len(got) != 0 {
		t.Errorf("trace = %v, want no Attach stage on a skip-VM run", got)
	}
}

func TestRunServeOnlyPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{})}, nil
	}
	defer func() { prepareSandbox = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, resolvedRunOptions(t, options.RunOptions{ServeOnly: true}), options.ModeRun, ui)
	}()
	cancel()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run serve-only did not return after cancel")
	}
	if err == nil {
		t.Fatal("expected ExitError from serve-only path")
	}
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 0 {
		t.Errorf("err = %v, want ExitError code 0", err)
	}
}

func TestRunServeOnlyUsesSessionServeHostPort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox:       msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
			ServeHostPort: 4099,
		}, nil
	}
	defer func() { prepareSandbox = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, resolvedRunOptions(t, options.RunOptions{ServeOnly: true}), options.ModeRun, ui)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run serve-only did not return after cancel")
	}
	found := false
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, "http://127.0.0.1:4099") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected connect URL with session port 4099 in info output, got %v", ui.InfoCalls)
	}
}

// TestRunServeOnlyMessageReflectsStdinWatch pins the plumbing from the CLI
// boundary's stdin-watch decision into the served message: a watched stdin
// offers Ctrl-D, an unwatched one offers Ctrl-C.
func TestRunServeOnlyMessageReflectsStdinWatch(t *testing.T) {
	tests := []struct {
		name         string
		stdinWatched bool
		want         string
	}{
		{"watched stdin offers Ctrl-D", true, "Press Ctrl-D to stop serving."},
		{"unwatched stdin offers Ctrl-C", false, "Press Ctrl-C to stop serving (stdin is not a terminal)."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := &termiotest.Mock{}
			orig := prepareSandbox
			prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
				return &prepare.Session{
					Sandbox:       msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
					ServeHostPort: 4099,
				}, nil
			}
			defer func() { prepareSandbox = orig }()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- Run(ctx, resolvedRunOptions(t, options.RunOptions{
					Agent:                 "opencode2",
					ServeOnly:             true,
					ServeOnlyStdinWatched: tc.stdinWatched,
				}), options.ModeRun, ui)
			}()
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run serve-only did not return after cancel")
			}
			if !slices.ContainsFunc(ui.InfoCalls, func(call string) bool { return strings.Contains(call, tc.want) }) {
				t.Errorf("expected %q in info output, got %v", tc.want, ui.InfoCalls)
			}
		})
	}
}

// TestRunServeOnlyDefersChangedPort covers the kept-VM path end to end: when the
// session reports the serve port deferred, the serve-only message states the
// agent server is unreachable and does not print a connect URL.
func TestRunServeOnlyDefersChangedPort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox:           msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
			ServeHostPort:     4099,
			ServePortDeferred: true,
		}, nil
	}
	defer func() { prepareSandbox = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, resolvedRunOptions(t, options.RunOptions{ServeOnly: true}), options.ModeRun, ui)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run serve-only did not return after cancel")
	}

	warned := false
	for _, call := range ui.WarnCalls {
		if strings.Contains(call, "The agent server is not reachable from the host") {
			warned = true
			break
		}
	}
	if !warned {
		t.Errorf("expected an unreachable-serve-binding warning, got %v", ui.WarnCalls)
	}
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, "http://") {
			t.Errorf("deferred serve-only must not print a connect URL, got %v", ui.InfoCalls)
			break
		}
	}
}

// TestRunServeOnlyDeferredReturnsCleanly pins that a deferred keep ends the
// serve-only run on its own with a clean exit (#677). A deferred keep has no
// reachable serve binding, so it must neither start a VM keeper nor run the
// last-client reaper — the reaper's quiescence wait starts its own keeper and
// holds the VM, defeating the warning's own remedy ("stop the attached clients
// and re-run to recreate"). It uses the production default reap policy and a
// resolved agent with session-status endpoints, plus a busy session, so the
// reaper's keeper/block is reachable if the deferred path takes the client
// session path.
func TestRunServeOnlyDeferredReturnsCleanly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	var execCalls []string
	sb := &msbtest.MockSandbox{
		Name_:     "test-vm",
		ExecCalls: &execCalls,
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
				true,
				0,
				`{"s1":{"type":"busy"}}`,
				"",
				nil,
			),
		},
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox:           sb,
			ServeHostPort:     4099,
			ServePortDeferred: true,
		}, nil
	}
	defer func() { prepareSandbox = orig }()

	// No cancel: a deferred serve-only must return without one.
	done := make(chan error, 1)
	go func() {
		done <- Run(
			context.Background(),
			resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", ServeOnly: true}),
			options.ModeRun,
			ui,
		)
	}()

	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deferred serve-only Run blocked instead of returning")
	}
	if err != nil {
		t.Fatalf("Run = %v, want a clean nil exit", err)
	}
	for _, call := range execCalls {
		if strings.HasPrefix(call, "sleep ") {
			t.Errorf("deferred serve-only started a VM keeper (%q); it must not hold the VM", call)
		}
	}
	if got := state.CountActiveClients(state.Key{}); got != 0 {
		t.Errorf("CountActiveClients = %d, want 0 after the deferred run returns", got)
	}
}

func TestRunPrepareSandboxError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return nil, errors.New("prepare boom")
	}
	defer func() { prepareSandbox = orig }()

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModeRun, ui)
	if err == nil || !strings.Contains(err.Error(), "prepare boom") {
		t.Errorf("err = %v, want prepareSandbox error", err)
	}
}

// TestRunPrepareErrorDoesNotEmitTerminalReset pins that the reset is scoped to
// the attach path: a failure before any attach ran must not write control bytes
// into captured output (e.g. serve-only or a piped run).
func TestRunPrepareErrorDoesNotEmitTerminalReset(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return nil, errors.New("prepare boom")
	}
	defer func() { prepareSandbox = orig }()

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModeRun, ui)
	if err == nil || !strings.Contains(err.Error(), "prepare boom") {
		t.Errorf("err = %v, want prepareSandbox error", err)
	}
	if got := ui.StdOutBuffer.String(); got != "" {
		t.Fatalf("StdOut = %q, want no terminal reset before any attach", got)
	}
}

// TestShellAttachEmitsTerminalReset pins that Shell shares the attach path's
// reset emission after an abnormal end with Run.
func TestShellAttachEmitsTerminalReset(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui, written := newTerminalStdoutUI(t)
	sb := &msbtest.MockSandbox{AttachCode: -1, Name_: "test-vm"}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace"}, nil
	}
	defer func() { prepareSandbox = orig }()

	err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModeRun,
		ui,
	)
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != -1 {
		t.Fatalf("Shell = %v, want ExitError code -1", err)
	}
	if got := written(); !strings.Contains(got, termio.TerminalResetSequence) {
		t.Fatalf("terminal received %q, want the terminal reset sequence", got)
	}
}

// TestRunServeOnlyWarnsAboutContainersAfterCancel covers the canceled exit path
// end to end: serve-only exits by canceling ctx, and the last-client reaper must
// still probe for running containers (and warn) rather than let the canceled
// context suppress the probe. Without the probe's own context this yields no
// warning, which is the regression greptile flagged.
func TestRunServeOnlyWarnsAboutContainersAfterCancel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := canceledContextSandbox{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	})}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Key: state.Key{Slug: "warncontainers", Agent: "opencode2"}}, nil
	}
	defer func() { prepareSandbox = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, resolvedRunOptions(t, options.RunOptions{
			Agent:     "opencode2",
			ServeOnly: true,
		}), options.ModeRun, ui)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run serve-only did not return after cancel")
	}
	found := false
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "container") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a running-container warning on serve-only exit, got %v", ui.WarnCalls)
	}
}

func TestRunNormalCallsRunAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	orig := prepareSandbox
	var gotSkipVM bool
	prepareSandbox = func(_ context.Context, _ options.RunOptions, skipVM bool, _ prepare.UI) (*prepare.Session, error) {
		gotSkipVM = skipVM
		return &prepare.Session{
			Sandbox: sb,
			Target:  "/workspace",
			Key:     state.Key{Slug: "normalattach", Agent: "opencode2"},
		}, nil
	}
	defer func() { prepareSandbox = orig }()

	trace := &lifecycle.Trace{}
	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Agent: "opencode2",
		Trace: trace,
	}), options.ModeRun, ui)
	if err != nil {
		t.Fatalf("Run normal: %v", err)
	}
	if gotSkipVM {
		t.Error("prepareSandbox got skipVM=true on a real run, want false")
	}
	if hasDryRunMessage(ui.InfoCalls) {
		t.Errorf("a real run must not take the dry-run-vm path, got info calls %v", ui.InfoCalls)
	}
	found := false
	for _, v := range ui.VerboseCalls {
		if strings.Contains(v, "opencode2 --server") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected attach command in verbose output, got %v", ui.VerboseCalls)
	}
	pressureReported := false
	for _, v := range ui.VerboseCalls {
		if strings.Contains(v, "memory pressure during attach") {
			pressureReported = true
			break
		}
	}
	if !pressureReported {
		t.Errorf("expected the pressure summary in verbose output, got %v", ui.VerboseCalls)
	}
	if got, want := trace.Stages(), []lifecycle.StageID{lifecycle.Attach}; !slices.Equal(got, want) {
		t.Errorf("trace = %v, want %v (attach recorded once)", got, want)
	}
}

// TestRunPrintsTheHostResumeCommand pins that a session that ends, however it
// ends, prints the host command continuing it in the sandbox for an agent with
// a resume command, since the agent's own resume line only works inside the VM,
// and that an agent without one prints none.
func TestRunPrintsTheHostResumeCommand(t *testing.T) {
	for _, tc := range []struct {
		name       string
		agent      string
		attachCode int
		attachErr  error
		relaunch   []string
		want       string
	}{
		{"claude-code", "claude-code", 0, nil, nil, "agents-sandbox --agent claude-code -- --continue"},
		{"codex", "codex", 0, nil, nil, "agents-sandbox --agent codex -- resume --last"},
		{
			"launcher flags repeated", "codex", 0, nil,
			[]string{"--nested-virt", "--port=3000"},
			"agents-sandbox --agent codex --nested-virt --port=3000 -- resume --last",
		},
		{"agent exited non-zero", "codex", 3, nil, nil, "agents-sandbox --agent codex -- resume --last"},
		{"agent without resume command", "pi", 0, nil, nil, ""},
		{
			"session cut short", "codex", 1, errors.New("vm stopped"), nil,
			"agents-sandbox --agent codex -- resume --last",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := &termiotest.Mock{}
			sb := &msbtest.MockSandbox{AttachCode: tc.attachCode, AttachErr: tc.attachErr, Name_: "test-vm"}
			key := state.Key{Slug: "resumehint", Agent: tc.agent}
			orig := prepareSandbox
			prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
				return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: key}, nil
			}
			t.Cleanup(func() { prepareSandbox = orig })

			_ = Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
				Agent:         tc.agent,
				RelaunchFlags: tc.relaunch,
			}), options.ModeRun, ui)

			var hints []string
			for _, info := range ui.InfoCalls {
				if strings.Contains(info, "in the sandbox") {
					hints = append(hints, info)
				}
			}
			if tc.want == "" {
				if len(hints) != 0 {
					t.Errorf("resume hints = %q, want none", hints)
				}
				return
			}
			if len(hints) != 1 || !strings.HasSuffix(hints[0], tc.want) {
				t.Errorf("resume hints = %q, want one ending in %q", hints, tc.want)
			}
		})
	}
}

func TestRunStartsNotifyWatcher(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{AttachCode: 0})}, nil
	}
	defer func() { prepareSandbox = origPrepare }()

	origWatch := notifyWatch
	defer func() { notifyWatch = origWatch }()
	started := make(chan struct{})
	notifyWatch = func(_ context.Context, _ notify.StreamOpener, _ agent.EventStreamSpec, _ notify.Backend) error {
		close(started)
		return nil
	}

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Notify: notify.Config{
			Desktop: true, Audio: notify.AudioOff,
			OnInput: true, OnDone: true, OnError: true,
		},
	}), options.ModeRun, ui)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("notify watcher was not started for active notify config")
	}
}

func TestRunDoesNotStartNotifyWatcherWhenInactive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{AttachCode: 0})}, nil
	}
	defer func() { prepareSandbox = origPrepare }()

	origWatch := notifyWatch
	defer func() { notifyWatch = origWatch }()
	called := false
	notifyWatch = func(_ context.Context, _ notify.StreamOpener, _ agent.EventStreamSpec, _ notify.Backend) error {
		called = true
		return nil
	}

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModeRun, ui)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if called {
		t.Error("notify watcher should not start when notify config is inactive")
	}
}

func TestRunLogsNotifyWatcherErrorAfterStop(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{AttachCode: 0})}, nil
	}
	defer func() { prepareSandbox = origPrepare }()

	origWatch := notifyWatch
	defer func() { notifyWatch = origWatch }()
	notifyWatch = func(_ context.Context, _ notify.StreamOpener, _ agent.EventStreamSpec, _ notify.Backend) error {
		return errors.New("watch boom")
	}

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Notify: notify.Config{
			Desktop: true, Audio: notify.AudioOff,
			OnInput: true, OnDone: true, OnError: true,
		},
	}), options.ModeRun, ui)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	found := false
	for _, v := range ui.VerboseCalls {
		if strings.Contains(v, "notify watcher") && strings.Contains(v, "watch boom") {
			found = true
		}
	}
	if !found {
		t.Fatal("expected notify watcher error logged via Verbosef after stop")
	}
}

func TestRunDoesNotStartNotifyWatcherWithoutEventStreamProvider(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{AttachCode: 0})}, nil
	}
	defer func() { prepareSandbox = origPrepare }()

	origWatch := notifyWatch
	defer func() { notifyWatch = origWatch }()
	called := false
	notifyWatch = func(_ context.Context, _ notify.StreamOpener, _ agent.EventStreamSpec, _ notify.Backend) error {
		called = true
		return nil
	}

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Agent: "pi",
		Notify: notify.Config{
			Desktop: true, Audio: notify.AudioOff,
			OnInput: true, OnDone: true, OnError: true,
		},
	}), options.ModeRun, ui)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if called {
		t.Error("notify watcher should not start for an agent without EventStreamProvider")
	}
}

func TestRunDryRunRendersNoRebuildReuseWithSkippedReasons(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		AgentVersion: "1.2.3",
		ImageTag:     "agents-sandbox-runner-y",
		BuildReasons: []string{"project Dockerfile changed"},
		HomeVolume:   "agents-sandbox-home-abc",
	})

	err := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version 1.2.3",
		"dry-run: would reuse runner image agents-sandbox-runner-y despite changes (--no-rebuild): project Dockerfile changed",
		"dry-run: would reuse home volume agents-sandbox-home-abc",
		"dry-run: would start agent session",
	})
}

func TestWithClientSessionHandsResolvedAgentToBody(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	var got string
	err := withClientSession(
		context.Background(),
		state.Key{Slug: "withsessionagent", Agent: "opencode2"},
		&msbtest.MockSandbox{Name_: "test-vm"},
		ui,
		alwaysReap,
		opencodeResolved(t),
		func(a agent.Resolved) error {
			got = a.Profile.Name()
			return nil
		},
	)
	if err != nil {
		t.Fatalf("withClientSession: %v", err)
	}
	if got != "opencode2" {
		t.Errorf("body agent = %q, want %q", got, "opencode2")
	}
}

// TestWithClientSessionReleasesLeaseBeforeReaping pins the rule that the lease is
// released before the last-client reap, so state.CountActiveClients reflects only
// OTHER live clients while the reaper decides. The container probe is the reaper's
// first observable step and runs only when no client is active, so its warning
// proves this session's own lease was already gone.
func TestWithClientSessionReleasesLeaseBeforeReaping(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "withsessionrelease", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	}

	err := withClientSession(
		context.Background(),
		k,
		sb,
		ui,
		alwaysReap,
		opencodeResolved(t),
		func(agent.Resolved) error {
			if got := state.CountActiveClients(k); got != 1 {
				t.Errorf("body ran with %d active clients, want 1 (its own lease)", got)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("withClientSession: %v", err)
	}
	if got := state.CountActiveClients(k); got != 0 {
		t.Errorf("CountActiveClients after withClientSession = %d, want 0", got)
	}
	if !containerProbeWarn(ui) {
		t.Errorf("expected the last-client reap to probe containers (lease released first), got %v", ui.WarnCalls)
	}
}

// TestWithClientSessionReturnsBodyErrorAfterReaping pins that a body error is
// returned unchanged and the reap still runs: the attach path reaps even when the
// attach itself fails.
func TestWithClientSessionReturnsBodyErrorAfterReaping(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "withsessionbodyerr", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	}
	sentinel := errors.New("body boom")

	err := withClientSession(
		context.Background(),
		k,
		sb,
		ui,
		alwaysReap,
		opencodeResolved(t),
		func(agent.Resolved) error {
			return sentinel
		},
	)
	if !errors.Is(err, sentinel) {
		t.Fatalf("withClientSession = %v, want the body error", err)
	}
	if got := state.CountActiveClients(k); got != 0 {
		t.Errorf("CountActiveClients = %d, want 0 after the deferred release", got)
	}
	if !containerProbeWarn(ui) {
		t.Errorf("expected the reap to run despite the body error, got %v", ui.WarnCalls)
	}
}

// TestWithClientSessionLeaseFailureStillRunsBody pins that a failed lease
// acquisition only warns: the session still runs and the reap still fires (the
// running-container probe proves it), with no lease of its own to release.
func TestWithClientSessionLeaseFailureStillRunsBody(t *testing.T) {
	slug := "withsessionleasefail"
	blockClientLease(t, slug)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	}
	ran := false

	err := withClientSession(
		context.Background(),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		ui,
		alwaysReap,
		opencodeResolved(t),
		func(agent.Resolved) error {
			ran = true
			return nil
		},
	)
	if err != nil {
		t.Fatalf("withClientSession: %v", err)
	}
	if !ran {
		t.Error("body must run even when the client lease cannot be acquired")
	}
	found := false
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "client lease failed") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a client lease warning, got %v", ui.WarnCalls)
	}
	if !containerProbeWarn(ui) {
		t.Errorf("expected the reap to probe containers despite the lease failure, got %v", ui.WarnCalls)
	}
}

// TestWithClientSessionReleasesLeaseOnPanic covers the deferred release: a
// panicking body unwinds past the explicit release, so only the deferred
// best-effort release drops the lease.
func TestWithClientSessionReleasesLeaseOnPanic(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "withsessionpanic", Agent: "opencode2"}
	ui := &termiotest.Mock{}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected the body panic to propagate")
			}
		}()
		_ = withClientSession(
			context.Background(),
			k,
			&msbtest.MockSandbox{Name_: "test-vm"},
			ui,
			alwaysReap,
			opencodeResolved(t),
			func(agent.Resolved) error {
				panic("body boom")
			},
		)
	}()

	if got := state.CountActiveClients(k); got != 0 {
		t.Errorf("CountActiveClients after a panicking body = %d, want 0 (deferred release)", got)
	}
}

// TestServeOnlyShouldReap pins the serve-only predicate directly, including the
// nil clean-exit case the runServeOnlySession path cannot reach: runServeOnly
// always returns its ctx.Err(), so no session error observed through it is nil,
// and the deferred path returns without consulting the predicate.
func TestServeOnlyShouldReap(t *testing.T) {
	cases := []struct {
		name       string
		sessionErr error
		want       bool
	}{
		{"clean exit", nil, true},
		{"canceled", context.Canceled, true},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"other error", errors.New("boom"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := serveOnlyShouldReap(tc.sessionErr); got != tc.want {
				t.Errorf("serveOnlyShouldReap(%v) = %v, want %v", tc.sessionErr, got, tc.want)
			}
		})
	}
}

// TestRunServeOnlySessionSkipsReapOnNonCanceledError pins the serve-only reap
// predicate: a payload error other than context.Canceled (here a deadline) is
// returned without reaping, so the VM is left to its idle timeout. Only a clean
// or canceled exit reaps.
func TestRunServeOnlySessionSkipsReapOnNonCanceledError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "serveonlyskipreap", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	}

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(50*time.Millisecond))
	defer cancel()

	err := runServeOnlySession(
		ctx,
		opencodeResolved(t),
		k,
		sb,
		ui,
		4096,
		options.DefaultVMIdleTimeout,
		false,
		true,
		options.RunOptions{},
		resourceSupervision{},
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runServeOnlySession = %v, want context.DeadlineExceeded", err)
	}
	if containerProbeWarn(ui) {
		t.Errorf("serve-only must not reap on a non-canceled error, got %v", ui.WarnCalls)
	}
	if got := state.CountActiveClients(k); got != 0 {
		t.Errorf("CountActiveClients = %d, want 0 after the deferred release", got)
	}
}

// TestShellAndRunServeHostOpenerWhileAttached covers the wiring: both session
// kinds start the host opener for the session's home volume when open-links is
// on, and stop it when the session ends.
func TestShellAndRunServeHostOpenerWhileAttached(t *testing.T) {
	for _, session := range []struct {
		name  string
		start func(context.Context, options.RunOptions, options.Mode, UI) error
	}{{"shell", Shell}, {"run", Run}} {
		t.Run(session.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			watched := stubHostOpener(t, "/host/volumes/home-vol", opener.Report{}, nil)
			sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
			sb.ShellOut = map[string]msb.ShellResult{
				"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(true, 0, `{}`, "", nil),
			}
			sb.ExecOut = map[string]msb.ShellResult{"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil)}
			original := prepareSandbox
			prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
				return &prepare.Session{Sandbox: sb, Target: "/workspace", HomeVolume: "home-vol"}, nil
			}
			t.Cleanup(func() { prepareSandbox = original })

			opts := options.RunOptions{OpenLinks: true}
			if err := session.start(context.Background(), opts, options.ModeRun, &termiotest.Mock{}); err != nil {
				t.Fatalf("%s: %v", session.name, err)
			}
			if len(*watched) != 1 {
				t.Fatalf("host opener started %d times, want 1", len(*watched))
			}
		})
	}
}

func TestShellPrepareSandboxError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return nil, errors.New("prepare boom")
	}
	defer func() { prepareSandbox = orig }()

	err := Shell(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModeRun, ui)
	if err == nil || !strings.Contains(err.Error(), "prepare boom") {
		t.Errorf("err = %v, want prepareSandbox error", err)
	}
}

func TestShellDryRunRendersPreview(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{
		AgentVersion: "1.0.0",
		ImageTag:     "agents-sandbox-runner-x",
		BuildImage:   true,
		BuildReasons: []string{"runner image not present locally"},
		HomeVolume:   "agents-sandbox-home-abc",
	})

	err := Shell(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err != nil {
		t.Fatalf("Shell dry-run: %v", err)
	}
	assertInfoCalls(t, ui, []string{
		"dry-run: agent version 1.0.0",
		"dry-run: would build runner image agents-sandbox-runner-x (runner image not present locally)",
		"dry-run: would reuse home volume agents-sandbox-home-abc",
		"dry-run: would start interactive shell session",
	})
}

func TestShellDryRunDoesNotPrepareSandbox(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	stubPreviewSandbox(t, prepare.Preview{AgentVersion: "1.0.0", ImageTag: "tag", HomeVolume: "vol"})
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		t.Error("prepareSandbox must not run in dry-run mode")
		return &prepare.Session{}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	if err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModePreview,
		ui,
	); err != nil {
		t.Fatalf("Shell dry-run: %v", err)
	}
}

func TestShellDryRunPropagatesPreviewError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := previewSandbox
	previewSandbox = func(context.Context, options.RunOptions, termio.Logger) (prepare.Preview, error) {
		return prepare.Preview{}, errors.New("preview boom")
	}
	t.Cleanup(func() { previewSandbox = orig })

	err := Shell(context.Background(), resolvedRunOptions(t, options.RunOptions{}), options.ModePreview, ui)
	if err == nil || !strings.Contains(err.Error(), "preview boom") {
		t.Errorf("err = %v, want preview error", err)
	}
}

func TestShellDryRunVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	var gotSkipVM bool
	orig := prepareSandbox
	prepareSandbox = func(_ context.Context, _ options.RunOptions, skipVM bool, _ prepare.UI) (*prepare.Session, error) {
		gotSkipVM = skipVM
		return &prepare.Session{}, nil
	}
	defer func() { prepareSandbox = orig }()

	trace := &lifecycle.Trace{}
	err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Trace: trace}),
		options.ModeSkipVM,
		ui,
	)
	if err != nil {
		t.Fatalf("Shell dry-run-vm: %v", err)
	}
	if !gotSkipVM {
		t.Error("prepareSandbox got skipVM=false under --dry-run-vm, want true")
	}
	if len(ui.InfoCalls) == 0 || ui.InfoCalls[0] != "dry-run: Would start interactive shell session" {
		t.Errorf("info = %v, want dry-run shell message", ui.InfoCalls)
	}
	if got := trace.Stages(); len(got) != 0 {
		t.Errorf("trace = %v, want no Attach stage on a skip-VM shell", got)
	}
}

func TestShellNormalCallsRunAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace"}, nil
	}
	defer func() { prepareSandbox = orig }()

	trace := &lifecycle.Trace{}
	err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Trace: trace}),
		options.ModeRun,
		ui,
	)
	if err != nil {
		t.Fatalf("Shell normal: %v", err)
	}
	if hasDryRunMessage(ui.InfoCalls) {
		t.Errorf("a real shell run must not take the dry-run-vm path, got info calls %v", ui.InfoCalls)
	}
	if got, want := trace.Stages(), []lifecycle.StageID{lifecycle.Attach}; !slices.Equal(got, want) {
		t.Errorf("trace = %v, want %v (attach recorded once)", got, want)
	}
}

func TestShellUsesGuestCWD(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0, Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace", GuestCWD: "/workspace/sub"}, nil
	}
	defer func() { prepareSandbox = orig }()

	err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModeRun,
		ui,
	)
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if sb.AttachCwd != "/workspace/sub" {
		t.Errorf("AttachCwd = %q, want %q", sb.AttachCwd, "/workspace/sub")
	}
}

func TestFinalizeRun(t *testing.T) {
	if err := finalizeRun(nil, 0); err != nil {
		t.Errorf("finalizeRun(nil, 0) = %v, want nil", err)
	}
	boom := errors.New("boom")
	if err := finalizeRun(boom, 1); !errors.Is(err, boom) || !strings.Contains(err.Error(), "agent session failed") {
		t.Errorf("finalizeRun error = %v, want the session failure wrapping %v", err, boom)
	}
	err := finalizeRun(nil, 3)
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 3 {
		t.Errorf("finalizeRun(nil, 3) = %v, want ExitError code 3", err)
	}
}

func TestRunAttachClientLeaseFailureWarns(t *testing.T) {
	slug := "attachleasefail"
	blockClientLease(t, slug)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0}

	err := runAttach(
		context.Background(),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if err != nil {
		t.Fatalf("runAttach: expected success despite lease failure, got %v", err)
	}

	found := false
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "client lease failed") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected client lease warning, got %v", ui.WarnCalls)
	}
}

func TestRunAttachUsesAttachWithForRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0}

	release, err := state.AcquireClientLease(state.Key{Slug: "roottest", Agent: "opencode2"})
	if err != nil {
		t.Fatalf("state.AcquireClientLease: %v", err)
	}
	release()

	err = runAttach(
		context.Background(),
		state.Key{Slug: "roottest", Agent: "opencode2"},
		sb,
		"/workspace/sub",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{Root: true}),
		"-l",
	)
	if err != nil {
		t.Fatalf("runAttach failed: %v", err)
	}
	if sb.AttachUser != "root" {
		t.Errorf("AttachUser = %q, want %q", sb.AttachUser, "root")
	}
	if sb.AttachCwd != "/workspace/sub" {
		t.Errorf("AttachCwd = %q, want %q", sb.AttachCwd, "/workspace/sub")
	}
}

func TestRunAttachDefaultDoesNotUseRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0}

	release, err := state.AcquireClientLease(state.Key{Slug: "defaulttest", Agent: "opencode2"})
	if err != nil {
		t.Fatalf("state.AcquireClientLease: %v", err)
	}
	release()

	err = runAttach(
		context.Background(),
		state.Key{Slug: "defaulttest", Agent: "opencode2"},
		sb,
		"/workspace/sub",
		"",
		ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if err != nil {
		t.Fatalf("runAttach failed: %v", err)
	}
	if sb.AttachUser != "" {
		t.Errorf("AttachUser = %q, want empty for default (non-root) attach", sb.AttachUser)
	}
	if sb.AttachCwd != "/workspace/sub" {
		t.Errorf("AttachCwd = %q, want %q", sb.AttachCwd, "/workspace/sub")
	}
}

func TestRunAttachPropagatesAttachError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachErr: errors.New("attach boom")}

	err := runAttach(
		context.Background(),
		state.Key{Slug: "errproj", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if err == nil {
		t.Fatal("expected error when attach fails")
	}
	if !strings.Contains(err.Error(), "agent session failed") {
		t.Errorf("err = %q, want wrapped attach failure", err.Error())
	}
}

func TestRunAttachReturnsExitErrorForNonZeroCode(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 3}

	err := runAttach(
		context.Background(),
		state.Key{Slug: "exitproj", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 3 {
		t.Errorf("err = %v, want ExitError code 3", err)
	}
}

// TestPrepareSandboxSeamDelegatesToVM calls the real, unstubbed prepareSandbox
// so its delegation to prepare.PrepareSandbox is covered. An unknown agent name
// makes the real path fail deterministically before it can touch host state,
// the mocked config paths, or the fail-fast msb client.
func TestPrepareSandboxSeamDelegatesToVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(t.TempDir())

	_, err := prepareSandbox(
		context.Background(),
		options.RunOptions{Agent: "no-such-agent"},
		false,
		&termiotest.Mock{},
	)
	if err == nil {
		t.Fatal("expected the real PrepareSandbox to error for an unknown agent")
	}
	if !strings.Contains(err.Error(), "unknown agent") {
		t.Fatalf("error = %v, want an unknown-agent error from the real path", err)
	}
}

// blockClientLease makes state.AcquireClientLease fail for slug by placing a
// regular file where the slug's state directory would live, so MkdirAll of the
// nested clients dir fails.
func blockClientLease(t *testing.T, slug string) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	root := configpaths.Get().UserStateDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, slug), nil, 0o600); err != nil {
		t.Fatalf("block client lease for %q: %v", slug, err)
	}
}

// resolvedRunOptions returns opts with ResolvedAgent set as runoptions.Build
// would: the profile named by opts.Agent (the default when empty), with its
// capabilities resolved. Tests that construct RunOptions directly use it so the
// session layer reads the run boundary's resolved agent.
func resolvedRunOptions(t *testing.T, opts options.RunOptions) options.RunOptions {
	t.Helper()
	a, ok := agent.Lookup(opts.Agent)
	if !ok {
		return opts
	}
	opts.ResolvedAgent = agent.Resolve(a)
	return opts
}

// stubPreviewSandbox swaps the preview seam for a fixed preview and restores it
// on cleanup. Tests that run with options.ModePreview must use it so the real
// PreviewSandbox never touches host state.
func stubPreviewSandbox(t *testing.T, preview prepare.Preview) {
	t.Helper()
	orig := previewSandbox
	previewSandbox = func(context.Context, options.RunOptions, termio.Logger) (prepare.Preview, error) {
		return preview, nil
	}
	t.Cleanup(func() { previewSandbox = orig })
}

func assertInfoCalls(t *testing.T, ui *termiotest.Mock, want []string) {
	t.Helper()
	if len(ui.InfoCalls) != len(want) {
		t.Fatalf("info calls = %v, want %v", ui.InfoCalls, want)
	}
	for i, line := range want {
		if ui.InfoCalls[i] != line {
			t.Errorf("info call %d = %q, want %q", i, ui.InfoCalls[i], line)
		}
	}
}

// hasDryRunMessage reports whether any info line is the skip-VM dry-run notice
// that Run and Shell print only for a skip-VM mode.
func hasDryRunMessage(infoCalls []string) bool {
	for _, line := range infoCalls {
		if strings.HasPrefix(line, "dry-run: Would start") {
			return true
		}
	}
	return false
}

// containerProbeWarn reports whether the last-client reap probed for running
// containers, which it only does once this session's own lease is gone.
func containerProbeWarn(ui *termiotest.Mock) bool {
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "running container") {
			return true
		}
	}
	return false
}

// --- Post-attach memory detection ---

// seedSessionHomeState creates the key's state file (empty) so the marker
// writers, which no-op without one, take effect.
func seedSessionHomeState(t *testing.T, k state.Key) {
	t.Helper()
	if err := state.RecoverHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
		*hs = state.HomeState{}
		return true, nil
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}
}

// sessionOOMLogLine builds a system-log entry carrying a parseable OOM kill.
func sessionOOMLogLine(at time.Time) msb.LogEntry {
	return msb.LogEntry{
		Source:    msb.LogSourceSystem,
		Timestamp: at,
		Data:      []byte("Out of memory: Killed process 7 (opencode) total-vm:1kB"),
	}
}

// TestRunPostAttachOOMOffersAndDeclineRecords pins the post-attach path: an
// abnormal end (signal death) with an OOM line prompts once, and a decline
// records the answered marker before the lease is released.
func TestRunPostAttachOOMOffersAndDeclineRecords(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "postattachoom", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	sb := &msbtest.MockSandbox{
		AttachCode:    -1,
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
	}

	err := runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != -1 {
		t.Fatalf("runAttach = %v, want ExitError code -1", err)
	}
	if selects != 1 {
		t.Fatalf("Select called %d times, want 1", selects)
	}
	hs, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if hs.ResourcePressure == nil || hs.ResourcePressure.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want an answered offer recorded", hs.ResourcePressure)
	}
}

// TestRunAttachSignalSkipsTheOfferAndStillReaps pins the signal scope around
// the attach: SIGINT/SIGTERM during the attach ends it, skips the memory offer
// (the user asked to stop), and the reap still runs on an uncanceled context.
func TestRunAttachSignalSkipsTheOfferAndStillReaps(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	// Keep the test process alive should the signal escape the attach scope.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	defer signal.Stop(guard)
	k := state.Key{Slug: "signalattach", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
		AttachFn: func(ctx context.Context) (int, error) {
			//testenv:allow sends SIGINT to this process to exercise the signal scope
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return 0, err
			}
			<-ctx.Done()
			return -1, nil
		},
	}

	_ = runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	if selects != 0 {
		t.Errorf("Select called %d times, want no offer after an interrupted attach", selects)
	}
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, "reap failed") {
			t.Errorf("reap ran on a canceled context: %q", warning)
		}
	}
}

// samplingSandbox signals when the pressure watcher takes its second Metrics
// sample. The second call happens only after the first sample was folded into
// the summary, so a test that receives on sampled and then reads the watcher's
// output observes the post-sample state rather than a sample still in flight.
type samplingSandbox struct {
	*msbtest.MockSandbox

	sampled chan struct{}
	samples int
}

func (s *samplingSandbox) Metrics(context.Context) (*msb.Metrics, error) {
	s.samples++
	if s.samples >= 2 {
		select {
		case s.sampled <- struct{}{}:
		default:
		}
	}
	return nil, errors.New("metrics unsupported")
}

// TestRunAttachReportsWatcherReadErrorsAfterTheAttach pins that a failing
// metrics read is reported once after the attach returns, never while the
// agent's full-screen TUI owns the terminal.
func TestRunAttachReportsWatcherReadErrorsAfterTheAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPressureWatchInterval(t)
	k := state.Key{Slug: "watchererrors", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{}
	watcherLines := func() int {
		count := 0
		for _, call := range ui.VerboseCalls {
			if strings.Contains(call, "metrics read failed") {
				count++
			}
		}
		return count
	}
	linesDuringAttach := -1
	sb := &samplingSandbox{MockSandbox: &msbtest.MockSandbox{}, sampled: make(chan struct{}, 1)}
	sb.AttachFn = func(context.Context) (int, error) {
		select {
		case <-sb.sampled:
		case <-time.After(2 * time.Second):
			t.Fatal("the pressure watcher did not sample twice during the attach")
		}
		linesDuringAttach = watcherLines()
		return 0, nil
	}

	_ = runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	if linesDuringAttach != 0 {
		t.Errorf("%d watcher lines written during the attach, want none", linesDuringAttach)
	}
	if got := watcherLines(); got != 1 {
		t.Errorf("%d watcher lines after the attach, want one", got)
	}
}

// TestRunAttachPromptsOutsideTheSignalScope pins that the post-attach prompt
// runs after the attach's signal handling is released, so Ctrl-C at the prompt
// ends the launcher as usual: the attach context, which the signal scope cancels
// when it is released, is already done when the prompt runs.
func TestRunAttachPromptsOutsideTheSignalScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "promptscope", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var attachDone <-chan struct{}
	promptedInsideScope := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			select {
			case <-attachDone:
			default:
				promptedInsideScope = true
			}
			return "keep", nil
		},
	}
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
		AttachFn: func(ctx context.Context) (int, error) {
			attachDone = ctx.Done()
			return -1, nil
		},
	}

	_ = runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	if attachDone == nil {
		t.Fatal("attach did not run")
	}
	if promptedInsideScope {
		t.Error("the memory prompt ran while the attach's signal handling was still active")
	}
}

// TestRunPostAttachCleanExitNoOffer pins the anti-false-positive rule: a clean
// exit does not prompt even when the system log carries an OOM line.
func TestRunPostAttachCleanExitNoOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "postattachclean", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	sb := &msbtest.MockSandbox{
		AttachCode:    0,
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
	}

	err := runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")
	if err != nil {
		t.Fatalf("runAttach = %v, want nil", err)
	}
	if selects != 0 {
		t.Fatalf("Select called %d times on a clean exit, want 0", selects)
	}
}

// TestRunAttachResetsTheTerminalAfterASignal pins that a signal-ended attach
// resets the terminal even when the guest reports a clean exit code.
func TestRunAttachResetsTheTerminalAfterASignal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	defer signal.Stop(guard)
	ui, written := newTerminalStdoutUI(t)
	sb := &msbtest.MockSandbox{AttachFn: func(ctx context.Context) (int, error) {
		//testenv:allow sends SIGINT to this process to exercise the signal scope
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			return 0, err
		}
		<-ctx.Done()
		return 0, nil
	}}

	_ = runAttach(
		context.Background(),
		state.Key{Slug: "signalreset", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)

	if got := written(); !strings.Contains(got, termio.TerminalResetSequence) {
		t.Fatalf("terminal received %q, want the reset after a signal", got)
	}
}

// TestRunAttachProbesDiskAfterEveryEndButASignal pins when the disk probe runs:
// after a clean exit too (disk pressure rarely ends a session), never after a
// signal ended the attach.
func TestRunAttachProbesDiskAfterEveryEndButASignal(t *testing.T) {
	t.Run("clean exit", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		var execs []string
		sb := &msbtest.MockSandbox{AttachCode: 0, ExecCalls: &execs}
		_ = runAttach(
			context.Background(),
			state.Key{Slug: "diskclean", Agent: "opencode2"},
			sb,
			"/workspace",
			"",
			&termiotest.Mock{}, resourceSupervision{},
			resolvedRunOptions(t, options.RunOptions{}),
			"-l",
		)
		if !slices.Contains(execs, diskProbeKey()) {
			t.Errorf("execs %q, want the disk probe after a clean exit", execs)
		}
	})
	t.Run("signal", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		guard := make(chan os.Signal, 1)
		signal.Notify(guard, os.Interrupt)
		defer signal.Stop(guard)
		var execs []string
		sb := &msbtest.MockSandbox{ExecCalls: &execs, AttachFn: func(ctx context.Context) (int, error) {
			//testenv:allow sends SIGINT to this process to exercise the signal scope
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return 0, err
			}
			<-ctx.Done()
			return -1, nil
		}}
		_ = runAttach(
			context.Background(),
			state.Key{Slug: "disksignal", Agent: "opencode2"},
			sb,
			"/workspace",
			"",
			&termiotest.Mock{}, resourceSupervision{},
			resolvedRunOptions(t, options.RunOptions{}),
			"-l",
		)
		if slices.Contains(execs, diskProbeKey()) {
			t.Errorf("execs %q, want no disk probe after a signal", execs)
		}
	})
}

// TestRunAttachCanceledParentIsNotASignal pins that an attach ended by its
// parent context, not by a signal to the launcher, is no interruption: the
// memory offer for the abnormal end still runs.
func TestRunAttachCanceledParentIsNotASignal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "parentcancel", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
		AttachFn: func(context.Context) (int, error) {
			cancel()
			return -1, nil
		},
	}

	_ = runAttach(ctx, k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	if selects != 1 {
		t.Fatalf("Select called %d times, want the offer after a parent-canceled abnormal end", selects)
	}
}

// TestRunPostAttachLogReadErrorDoesNotFail pins best-effort detection: a system
// log read failure does not prompt and does not change the session's result.
func TestRunPostAttachLogReadErrorDoesNotFail(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "postattachlogerr", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	sb := &msbtest.MockSandbox{AttachCode: -1, LogsErr: errors.New("logs boom")}

	err := runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != -1 {
		t.Fatalf("runAttach = %v, want the normal ExitError code -1", err)
	}
	if selects != 0 {
		t.Fatalf("Select called %d times after a log read failure, want 0", selects)
	}
	if !verboseContainsSession(ui) {
		t.Errorf("verbose calls %v do not report the log read failure", ui.VerboseCalls)
	}
}

// TestRunPostAttachReadStateErrorLogsAndContinues pins the state-read failure
// path: when no marker can be read the detection logs and continues, leaving
// the session result unchanged.
func TestRunPostAttachReadStateErrorLogsAndContinues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "postattachstateerr", Agent: "opencode2"}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	sb := &msbtest.MockSandbox{AttachCode: -1}

	err := runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != -1 {
		t.Fatalf("runAttach = %v, want the normal ExitError code -1", err)
	}
	if selects != 0 {
		t.Fatalf("Select called %d times, want 0", selects)
	}
	found := false
	for _, call := range ui.VerboseCalls {
		if strings.Contains(call, "reading home state for memory detection failed") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("verbose calls %v do not report the state read failure", ui.VerboseCalls)
	}
}

// verboseContainsSession reports whether any verbose call reports the system-log
// read failure, which is the observable best-effort log message.
func verboseContainsSession(ui *termiotest.Mock) bool {
	for _, call := range ui.VerboseCalls {
		if strings.Contains(call, "reading VM system log failed") {
			return true
		}
	}
	return false
}

// TestShellPostAttachOffer pins that Shell shares the post-attach detection
// path: an OOM-killed shell also prompts once.
func TestShellPostAttachOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "shellpostattach", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	sb := &msbtest.MockSandbox{
		AttachCode:    -1,
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: sb, Target: "/workspace", Key: k}, nil
	}
	defer func() { prepareSandbox = orig }()

	err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModeRun,
		ui,
	)

	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != -1 {
		t.Fatalf("Shell = %v, want ExitError code -1", err)
	}
	if selects != 1 {
		t.Fatalf("Select called %d times from Shell, want 1", selects)
	}
}

// TestRunServeOnlyPassesIdleTimeoutToKeeper pins that serve-only derives the
// keeper interval from the configured idle timeout.
func TestRunServeOnlyPassesIdleTimeoutToKeeper(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	got := make(chan time.Duration, 1)
	orig := keepVMAlive
	keepVMAlive = func(_ context.Context, _ msb.SandboxActivity, idleTimeout time.Duration) func() error {
		got <- idleTimeout
		return func() error { return nil }
	}
	defer func() { keepVMAlive = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = runServeOnly(
		ctx, opencodeResolved(t), state.Key{}, &msbtest.MockSandbox{}, options.RunOptions{},
		resourceSupervision{}, &termiotest.Mock{}, 4096, 90*time.Second, false,
	)
	if d := <-got; d != 90*time.Second {
		t.Errorf("keeper idle timeout = %v, want 90s", d)
	}
}

// TestRunServeOnlyLogsKeeperError pins that runServeOnly reports a keeper whose
// stop func returned an error, so a keepalive that stopped working is visible.
func TestRunServeOnlyLogsKeeperError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	boom := errors.New("keeper stop boom")
	orig := keepVMAlive
	keepVMAlive = func(context.Context, msb.SandboxActivity, time.Duration) func() error {
		return func() error { return boom }
	}
	defer func() { keepVMAlive = orig }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ui := &termiotest.Mock{}
	if err := runServeOnly(
		ctx,
		opencodeResolved(t),
		state.Key{},
		&msbtest.MockSandbox{},
		options.RunOptions{},
		resourceSupervision{},
		ui,
		4096,
		90*time.Second,
		false,
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("runServeOnly = %v, want context.Canceled", err)
	}
	found := false
	for _, v := range ui.VerboseCalls {
		if strings.Contains(v, boom.Error()) {
			found = true
		}
	}
	if !found {
		t.Errorf("keeper error not logged; verbose = %v", ui.VerboseCalls)
	}
}

// deadlineRecordingObserver records the deadline the post-session scan runs
// under. The reads fail immediately; only the bound is under test.
type deadlineRecordingObserver struct {
	*msbtest.MockSandbox

	logsDeadline    time.Time
	metricsDeadline time.Time
}

func (s *deadlineRecordingObserver) Logs(ctx context.Context, _ msb.LogQuery) ([]msb.LogEntry, error) {
	s.logsDeadline, _ = ctx.Deadline()
	return nil, errors.New("logs refused")
}

func (s *deadlineRecordingObserver) Metrics(ctx context.Context) (*msb.Metrics, error) {
	s.metricsDeadline, _ = ctx.Deadline()
	return nil, errors.New("metrics refused")
}

// TestRunServeOnlyBoundsThePostSessionScan pins that the end-of-serve OOM and
// metrics scan carries its own timeout: the serve context is already cancelled,
// so without a bound a wedged read could not be escaped by another interrupt.
func TestRunServeOnlyBoundsThePostSessionScan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	orig := keepVMAlive
	keepVMAlive = func(context.Context, msb.SandboxActivity, time.Duration) func() error {
		return func() error { return nil }
	}
	defer func() { keepVMAlive = orig }()

	sb := &deadlineRecordingObserver{MockSandbox: &msbtest.MockSandbox{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	_ = runServeOnly(
		ctx, opencodeResolved(t), state.Key{}, sb, options.RunOptions{},
		resourceSupervision{}, &termiotest.Mock{}, 4096, 90*time.Second, false,
	)

	const wantTimeout = 10 * time.Second
	for name, deadline := range map[string]time.Time{
		"logs":    sb.logsDeadline,
		"metrics": sb.metricsDeadline,
	} {
		if deadline.IsZero() || deadline.Before(started.Add(wantTimeout)) ||
			deadline.After(started.Add(wantTimeout+time.Second)) {
			t.Errorf("%s deadline = %v, want %v after the call", name, deadline, wantTimeout)
		}
	}
}

// TestRunDryRunVMReportsMaxLifetime pins the positive lifetime report and its
// literal boundary on the would-start-line's path: only a bound greater than
// zero is reported, including the smallest one.
func TestRunDryRunVMReportsMaxLifetime(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{}, nil
	}
	defer func() { prepareSandbox = orig }()

	for _, tc := range []struct {
		name          string
		maxLifetime   time.Duration
		wantSubstring string
	}{
		{"unset is not reported", 0, ""},
		{"one nanosecond is reported", time.Nanosecond, "dry-run: max lifetime 1ns"},
		{"two hours is reported", 2 * time.Hour, "dry-run: max lifetime 2h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			opts := resolvedRunOptions(t, options.RunOptions{MaxLifetime: tc.maxLifetime})
			if err := Run(context.Background(), opts, options.ModeSkipVM, ui); err != nil {
				t.Fatalf("Run dry-run-vm: %v", err)
			}
			assertMaxLifetimeReport(t, ui.InfoCalls, tc.wantSubstring)
		})
	}
}

// TestShellDryRunVMReportsMaxLifetime mirrors the Run boundary on Shell's
// dry-run-vm path: only a bound greater than zero is reported.
func TestShellDryRunVMReportsMaxLifetime(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{}, nil
	}
	defer func() { prepareSandbox = orig }()

	for _, tc := range []struct {
		name          string
		maxLifetime   time.Duration
		wantSubstring string
	}{
		{"unset is not reported", 0, ""},
		{"one nanosecond is reported", time.Nanosecond, "dry-run: max lifetime 1ns"},
		{"two hours is reported", 2 * time.Hour, "dry-run: max lifetime 2h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			opts := resolvedRunOptions(t, options.RunOptions{MaxLifetime: tc.maxLifetime})
			if err := Shell(context.Background(), opts, options.ModeSkipVM, ui); err != nil {
				t.Fatalf("Shell dry-run-vm: %v", err)
			}
			assertMaxLifetimeReport(t, ui.InfoCalls, tc.wantSubstring)
		})
	}
}

// assertMaxLifetimeReport asserts the max-lifetime line names the configured
// value (wantSubstring is a substring of the rendered duration) when set, and
// that no such line is emitted when wantSubstring is empty.
func assertMaxLifetimeReport(t *testing.T, infoCalls []string, wantSubstring string) {
	t.Helper()
	joined := strings.Join(infoCalls, "\n")
	if wantSubstring == "" {
		if strings.Contains(joined, "dry-run: max lifetime") {
			t.Errorf("info = %v, want no max-lifetime report", infoCalls)
		}
		return
	}
	if !strings.Contains(joined, wantSubstring) {
		t.Errorf("info = %v, want %q", infoCalls, wantSubstring)
	}
}

// TestEffectiveIdleTimeout pins the single idle-timeout default: a
// non-positive configured timeout falls back to the default, and a positive
// one passes through. The 1ns row is the smallest positive value, so it pins
// the positive side of the boundary.
func TestEffectiveIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		configured time.Duration
		want       time.Duration
	}{
		{0, options.DefaultVMIdleTimeout},
		{-time.Second, options.DefaultVMIdleTimeout},
		{time.Nanosecond, time.Nanosecond},
		{45 * time.Second, 45 * time.Second},
	} {
		if got := effectiveIdleTimeout(tc.configured); got != tc.want {
			t.Errorf("effectiveIdleTimeout(%v) = %v, want %v", tc.configured, got, tc.want)
		}
	}
}

func TestRunAttachUsesTheResolvedLoginShell(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		AttachCode: 0,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
		)}),
	}

	err := runAttach(
		context.Background(),
		state.Key{Slug: "shelltest", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if err != nil {
		t.Fatalf("runAttach: %v", err)
	}
	if sb.AttachCmd != "/usr/bin/zsh" {
		t.Errorf("AttachCmd = %q, want /usr/bin/zsh", sb.AttachCmd)
	}
	if diff := cmp.Diff([]string{"-l"}, sb.AttachArgs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("AttachArgs = %v, want [-l] (-want +got):\n%s", sb.AttachArgs, diff)
	}
}

func TestRunAttachUsesTheResolvedShellForRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		AttachCode: 0,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/dash\n" +
				"root:x:0:0:root:/root:/usr/sbin/nologin\n",
		)}),
	}

	err := runAttach(
		context.Background(),
		state.Key{Slug: "rootshell", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui,
		resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{Root: true}),
		"-l",
	)
	if err != nil {
		t.Fatalf("runAttach: %v", err)
	}
	if sb.AttachCmd != "/bin/dash" {
		t.Errorf("AttachCmd = %q, want the dev account's /bin/dash", sb.AttachCmd)
	}
}

func TestRunAttachFallsBackToShWhenTheShellCannotBeResolved(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("boom")
	sb := &msbtest.MockSandbox{AttachCode: 0, FSValue_: fs}

	err := runAttach(
		context.Background(),
		state.Key{Slug: "shellfallback", Agent: "opencode2"},
		sb,
		"/workspace",
		"",
		ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}),
		"-l",
	)
	if err != nil {
		t.Fatalf("runAttach: %v", err)
	}
	if sb.AttachCmd != "/bin/sh" {
		t.Errorf("AttachCmd = %q, want /bin/sh", sb.AttachCmd)
	}
}

func TestRunStartsMaintenanceAfterPrepare(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepared := false
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		prepared = true
		return &prepare.Session{}, nil
	}
	defer func() { prepareSandbox = orig }()

	started := false
	opts := resolvedRunOptions(t, options.RunOptions{
		StartMaintenance: func(context.Context) {
			if !prepared {
				t.Error("StartMaintenance ran before prepare completed")
			}
			started = true
		},
	})

	if err := Run(context.Background(), opts, options.ModeSkipVM, ui); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !started {
		t.Error("StartMaintenance was not called")
	}
}

func TestRunDoesNotStartMaintenanceWhenPrepareFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return nil, errors.New("prepare failed")
	}
	defer func() { prepareSandbox = orig }()

	started := false
	opts := resolvedRunOptions(t, options.RunOptions{
		StartMaintenance: func(context.Context) { started = true },
	})

	if err := Run(context.Background(), opts, options.ModeSkipVM, ui); err == nil {
		t.Fatal("Run error = nil, want the prepare failure")
	}
	if started {
		t.Error("StartMaintenance ran after a failed prepare")
	}
}

func TestShellStartsMaintenanceAfterPrepare(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{}, nil
	}
	defer func() { prepareSandbox = orig }()

	started := false
	opts := resolvedRunOptions(t, options.RunOptions{
		StartMaintenance: func(context.Context) { started = true },
	})

	if err := Shell(context.Background(), opts, options.ModeSkipVM, ui); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if !started {
		t.Error("Shell did not call StartMaintenance")
	}
}

// TestRunReportsAContinuedLearnSession pins that a learning run says it took
// over an unfinished session once its baseline did.
func TestRunReportsAContinuedLearnSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "learncontinued", Agent: "opencode2"}
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{continuedFrom: time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)}

	origBegin := learnBegin
	learnBegin = func(network.Policy) (learnSession, error) { return fake, nil }
	t.Cleanup(func() { learnBegin = origBegin })
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{Sandbox: learnRunSandbox(), Target: "/workspace", Key: key}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	if err := Run(
		context.Background(),
		resolvedRunOptions(
			t,
			options.RunOptions{Learn: true, Agent: "opencode2"},
		),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.ContainsFunc(ui.InfoCalls, func(line string) bool {
		return strings.Contains(line, "continuing the unfinished opencode2 learning session")
	}) {
		t.Errorf("InfoCalls = %v, want the continuation line", ui.InfoCalls)
	}
}

// TestReportContinuedSessionStaysQuietForAFreshSession pins that a learning
// run that started its own session reports no continuation.
func TestReportContinuedSessionStaysQuietForAFreshSession(t *testing.T) {
	ui := &termiotest.Mock{}

	reportTakenOverSession(&fakeLearnRun{}, "opencode", ui)

	if len(ui.InfoCalls) != 0 {
		t.Errorf("InfoCalls = %v, want none", ui.InfoCalls)
	}
}

// TestReportTakenOverSessionWarnsOnAReplacedSavedSession pins that a learning
// run whose record replaced a session saved for review says so.
func TestReportTakenOverSessionWarnsOnAReplacedSavedSession(t *testing.T) {
	ui := &termiotest.Mock{}

	reportTakenOverSession(
		&fakeLearnRun{replacedSaved: time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)}, "codex", ui,
	)

	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "replaced the codex session") {
		t.Errorf("WarnCalls = %v, want the replacement warning", ui.WarnCalls)
	}
}

// TestRunReleasesStartupKeepAliveBeforeAttach pins the startup-handoff order:
// the keeper started by prepare is released after setup/directory load and
// before the attach opens.
func TestRunReleasesStartupKeepAliveBeforeAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	var events []string
	sb := learnRunSandbox()
	sb.AttachFn = func(context.Context) (int, error) {
		events = append(events, "attach")
		return 0, nil
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		events = append(events, "prepare")
		return &prepare.Session{
			Sandbox: sb,
			Target:  "/workspace",
			StartupKeepAlive: func() error {
				events = append(events, "release-keepalive")
				return nil
			},
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	if err := Run(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{"prepare", "release-keepalive", "attach"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", events, want, diff)
	}
}

// TestShellReleasesStartupKeepAliveBeforeAttach pins the Shell handoff order:
// release the startup keeper before opening the login shell attach.
func TestShellReleasesStartupKeepAliveBeforeAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	var events []string
	sb := learnRunSandbox()
	sb.AttachFn = func(context.Context) (int, error) {
		events = append(events, "attach")
		return 0, nil
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		events = append(events, "prepare")
		return &prepare.Session{
			Sandbox: sb,
			Target:  "/workspace",
			StartupKeepAlive: func() error {
				events = append(events, "release-keepalive")
				return nil
			},
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	if err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	want := []string{"prepare", "release-keepalive", "attach"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", events, want, diff)
	}
}

// TestRunServeOnlyReleasesStartupKeepAliveBeforeServeKeeper pins the serve-only
// handoff: release the startup keeper, then start the serve-only keeper.
func TestRunServeOnlyReleasesStartupKeepAliveBeforeServeKeeper(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	var events []string
	origKeep := keepVMAlive
	keepVMAlive = func(context.Context, msb.SandboxActivity, time.Duration) func() error {
		events = append(events, "serve-keeper")
		return func() error { return nil }
	}
	t.Cleanup(func() { keepVMAlive = origKeep })
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		events = append(events, "prepare")
		return &prepare.Session{
			Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
			Target:  "/workspace",
			StartupKeepAlive: func() error {
				events = append(events, "release-keepalive")
				return nil
			},
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Run(ctx, resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", ServeOnly: true}), options.ModeRun, ui)
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 0 {
		t.Fatalf("Run serve-only = %v, want ExitError code 0", err)
	}
	want := []string{"prepare", "release-keepalive", "serve-keeper"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", events, want, diff)
	}
}

// TestShellLogsStartupKeepAliveReleaseError pins that a failed keeper release is
// visible at Verbose instead of silently dropped.
func TestShellLogsStartupKeepAliveReleaseError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := learnRunSandbox()
	boom := errors.New("release boom")
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox: sb,
			Target:  "/workspace",
			StartupKeepAlive: func() error {
				return boom
			},
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	if err := Shell(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		options.ModeRun,
		ui,
	); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	found := false
	for _, call := range ui.VerboseCalls {
		if strings.Contains(call, "vm keepalive touch failed: "+boom.Error()) {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("verbose calls = %v, want the keepalive release failure", ui.VerboseCalls)
	}
}

// TestRunLearnWithAPendingReviewAttachesWithoutLearning pins that a run which
// would replace a saved review attaches without a baseline or an after-run.
func TestRunLearnWithAPendingReviewAttachesWithoutLearning(t *testing.T) {
	ui := &termiotest.Mock{}
	fake := &fakeLearnRun{
		baselineErr: fmt.Errorf("%w; review it", learn.ErrPendingReview),
		finishErr:   errors.New("the after-run must not run"),
	}

	require.NoError(t, runLearnWith(t, learnRunSandbox(), fake, ui))

	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], learn.ErrPendingReview.Error())
	require.NotContains(t, ui.WarnCalls[0], "capturing the session baseline failed")
}
