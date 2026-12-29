package detached

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// dockerdReadyExecKey is the exact guest-helper invocation the dockerd
// readiness probe makes: GET /_ping over the default Docker Unix socket with a
// bounded timeout and non-2xx treated as failure.
const dockerdReadyExecKey = "/opt/agents-sandbox/libexec/agents-sandbox-guest " +
	"http --method GET --unix-socket /var/run/docker.sock --timeout 2s " +
	"--fail-on-status http://localhost/_ping"

func dockerdReadyExecKeyWithTimeout(timeout time.Duration) string {
	return strings.Replace(dockerdReadyExecKey, "--timeout 2s", "--timeout "+timeout.String(), 1)
}

func TestProbeDockerdReadyUsesUnixSocketHTTPRequest(t *testing.T) {
	tests := []struct {
		name       string
		result     msb.ShellResult
		wantDetail string
	}{
		{
			name:   "2xx answered",
			result: msbtest.NewTestResult(true, guest.ExitOK, "OK", "", nil),
		},
		{
			name:       "missing daemon is unhealthy",
			result:     msbtest.NewTestResult(false, guest.ExitConnect, "", "could not connect", nil),
			wantDetail: "could not connect",
		},
		{
			name:       "timed out is unhealthy",
			result:     msbtest.NewTestResult(false, guest.ExitTimeout, "", "timed out", nil),
			wantDetail: "timed out",
		},
		{
			name:       "non-2xx is unhealthy",
			result:     msbtest.NewTestResult(false, guest.ExitHTTPStatus, "", "HTTP status 503", nil),
			wantDetail: "HTTP status 503",
		},
	}
	const probeTimeout = time.Second
	readyKey := dockerdReadyExecKeyWithTimeout(probeTimeout)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var execCalls, shellCalls []string
			sb := &msbtest.MockSandbox{
				ExecCalls:  &execCalls,
				ShellCalls: &shellCalls,
				ExecOut:    map[string]msb.ShellResult{readyKey: tt.result},
			}

			healthy, detail := probeDockerdReady(context.Background(), sb, probeTimeout)
			if healthy != (tt.wantDetail == "") {
				t.Fatalf("healthy = %v (detail %q), want detail %q", healthy, detail, tt.wantDetail)
			}
			if tt.wantDetail == "" {
				if detail != "" {
					t.Errorf("detail = %q, want empty", detail)
				}
			} else if !strings.Contains(detail, tt.wantDetail) {
				t.Errorf("detail = %q, want it to contain %q", detail, tt.wantDetail)
			}
			if diff := cmp.Diff([]string{readyKey}, execCalls, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("Exec calls = %v, want the dockerd readiness request (-want +got):\n%s", execCalls, diff)
			}
			if len(shellCalls) != 0 {
				t.Errorf("Shell calls = %v, want none for the readiness probe", shellCalls)
			}
		})
	}
}

// TestDockerdArgsSelectsTheStorageDriver pins the storage driver dockerd is
// started with. Without a driver in the image's daemon.json it is
// fuse-overlayfs when the guest supports it (its copy-on-write layers beat
// vfs's full copy per layer, #489) and vfs otherwise, passed as a flag; a probe
// that cannot run falls back to vfs. A driver daemon.json sets is honored
// without the flag, since dockerd refuses a directive set both ways (#287). Any
// other driver, a non-string value, or an unreadable daemon.json fails.
func TestDockerdArgsSelectsTheStorageDriver(t *testing.T) {
	readErr := errors.New("read boom")
	cases := []struct {
		name       string
		sb         func() *msbtest.MockSandbox
		wantDriver string
		wantFlag   bool
		wantErr    func(error) bool
	}{
		{
			name:       "no daemon.json, no fuse",
			sb:         func() *msbtest.MockSandbox { return daemonJSONSandbox("") },
			wantDriver: vfsStorageDriver,
			wantFlag:   true,
		},
		{
			name:       "no daemon.json, fuse available",
			sb:         func() *msbtest.MockSandbox { return daemonJSONSandboxWithFuse("", true) },
			wantDriver: fuseOverlayfsStorageDriver,
			wantFlag:   true,
		},
		{
			name: "fuse probe fails",
			sb: func() *msbtest.MockSandbox {
				return &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(nil), ShellErr: errors.New("probe boom")}
			},
			wantDriver: vfsStorageDriver,
			wantFlag:   true,
		},
		{
			name: "unrelated keys",
			sb: func() *msbtest.MockSandbox {
				return daemonJSONSandbox(`{"registry-mirrors":["https://mirror.example"]}`)
			},
			wantDriver: vfsStorageDriver,
			wantFlag:   true,
		},
		{
			name:       "malformed daemon.json",
			sb:         func() *msbtest.MockSandbox { return daemonJSONSandbox(`{"storage-driver":`) },
			wantDriver: vfsStorageDriver,
			wantFlag:   true,
		},
		{
			name:       "null driver",
			sb:         func() *msbtest.MockSandbox { return daemonJSONSandbox(`{"storage-driver":null}`) },
			wantDriver: vfsStorageDriver,
			wantFlag:   true,
		},
		{
			name:       "daemon.json sets vfs",
			sb:         func() *msbtest.MockSandbox { return daemonJSONSandbox(`{"storage-driver":"vfs"}`) },
			wantDriver: vfsStorageDriver,
		},
		{
			name: "daemon.json sets fuse-overlayfs",
			sb: func() *msbtest.MockSandbox {
				return daemonJSONSandboxWithFuse(`{"storage-driver":"fuse-overlayfs"}`, false)
			},
			wantDriver: fuseOverlayfsStorageDriver,
		},
		{
			name: "daemon.json sets another driver",
			sb:   func() *msbtest.MockSandbox { return daemonJSONSandbox(`{"storage-driver":"overlay2"}`) },
			wantErr: func(err error) bool {
				return strings.Contains(err.Error(), "overlay2") &&
					strings.Contains(err.Error(), vfsStorageDriver) &&
					strings.Contains(err.Error(), fuseOverlayfsStorageDriver)
			},
		},
		{
			name:    "non-string driver",
			sb:      func() *msbtest.MockSandbox { return daemonJSONSandbox(`{"storage-driver":42}`) },
			wantErr: func(err error) bool { return strings.Contains(err.Error(), "storage-driver") },
		},
		{
			name: "unreadable daemon.json",
			sb: func() *msbtest.MockSandbox {
				fs := msbtest.NewTestFS(map[string][]byte{dockerdDaemonConfigPath: []byte(`{}`)})
				fs.ReadErr = readErr
				return &msbtest.MockSandbox{FSValue_: fs}
			},
			wantErr: func(err error) bool { return errors.Is(err, readErr) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, driver, err := dockerdArgs(context.Background(), tc.sb())
			if tc.wantErr != nil {
				if err == nil || !tc.wantErr(err) {
					t.Fatalf("dockerdArgs error = %v, want the driver rejected", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("dockerdArgs: %v", err)
			}
			if driver != tc.wantDriver {
				t.Errorf("driver = %q, want %q", driver, tc.wantDriver)
			}
			hasFlag := slices.ContainsFunc(
				args,
				func(arg string) bool { return strings.HasPrefix(arg, "--storage-driver") },
			)
			if hasFlag != tc.wantFlag || (tc.wantFlag && !slices.Contains(args, "--storage-driver="+tc.wantDriver)) {
				t.Errorf("args = %v, want the --storage-driver=%s flag: %v", args, tc.wantDriver, tc.wantFlag)
			}
			if !slices.Contains(args, "--data-root="+dockerdDataRoot) {
				t.Errorf("args = %v, want the engine data on the VM root disk", args)
			}
			if slices.Contains(args, "-H") {
				t.Errorf("args = %v, want the rootless default socket, not a -H override", args)
			}
		})
	}
}

// TestDockerdArgsKeepsTheImageDaemonJSON pins that the image's daemon.json stays
// the engine's configuration: rootless dockerd reads ~/.config/docker by
// default, so the launcher names /etc/docker/daemon.json explicitly when it
// exists, and drops a launcher flag the file already sets, since dockerd
// refuses a directive set both ways (#287).
func TestDockerdArgsKeepsTheImageDaemonJSON(t *testing.T) {
	cases := []struct {
		name           string
		content        string
		wantConfigFile bool
		wantDataRoot   bool
	}{
		{name: "no daemon.json", content: "", wantConfigFile: false, wantDataRoot: true},
		{name: "unrelated keys", content: `{"registry-mirrors":[]}`, wantConfigFile: true, wantDataRoot: true},
		{name: "daemon.json sets data-root", content: `{"data-root":"/srv/docker"}`, wantConfigFile: true},
		{name: "malformed daemon.json", content: `{"data-root":`, wantConfigFile: true, wantDataRoot: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, _, err := dockerdArgs(context.Background(), daemonJSONSandbox(tc.content))
			if err != nil {
				t.Fatalf("dockerdArgs: %v", err)
			}
			configFileAt := slices.Index(args, "--config-file")
			hasConfigFile := configFileAt >= 0 && configFileAt+1 < len(args) &&
				args[configFileAt+1] == dockerdDaemonConfigPath
			if hasConfigFile != tc.wantConfigFile {
				t.Errorf("args = %v, want --config-file %s: %v", args, dockerdDaemonConfigPath, tc.wantConfigFile)
			}
			hasDataRoot := slices.ContainsFunc(
				args,
				func(arg string) bool { return strings.HasPrefix(arg, "--data-root") },
			)
			if hasDataRoot != tc.wantDataRoot {
				t.Errorf("args = %v, want the --data-root flag: %v", args, tc.wantDataRoot)
			}
		})
	}
}

// TestDockerdArgsRejectsANonStringDataRoot pins that a data-root dockerd could
// not read as a path fails before the launch, like a non-string driver.
func TestDockerdArgsRejectsANonStringDataRoot(t *testing.T) {
	_, _, err := dockerdArgs(context.Background(), daemonJSONSandbox(`{"data-root":42}`))
	if err == nil || !strings.Contains(err.Error(), "data-root") {
		t.Fatalf("dockerdArgs error = %v, want the non-string data-root rejected", err)
	}
}

// TestReadGuestDaemonConfigExistsErrorWrapsCause pins that daemon.json that
// cannot be checked for aborts with its cause, rather than being treated as
// absent.
func TestReadGuestDaemonConfigExistsErrorWrapsCause(t *testing.T) {
	sentinel := errors.New("exists boom")
	sb := &msbtest.MockSandbox{FSValue_: existsErrorFS{TestFS: msbtest.NewTestFS(nil), err: sentinel}}

	config, err := readGuestDaemonConfig(context.Background(), sb)
	if err == nil {
		t.Fatalf("expected an Exists failure to abort, got %+v", config)
	}
	if config != (guestDaemonConfig{}) {
		t.Errorf("config = %+v, want empty on error", config)
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want it to wrap the Exists cause", err)
	}
}

// TestStartDockerdTreatsAMissingProbeResultAsNotReady pins that a readiness
// probe returning no result counts as not ready: startup times out rather than
// panicking.
func TestStartDockerdTreatsAMissingProbeResultAsNotReady(t *testing.T) {
	origTimeout, origInterval := dockerdReadyTimeout, dockerdPollInterval
	t.Cleanup(func() {
		dockerdReadyTimeout = origTimeout
		dockerdPollInterval = origInterval
	})
	dockerdReadyTimeout = 50 * time.Millisecond
	dockerdPollInterval = time.Millisecond

	ui := termiotest.NewTestMock(t)
	sb := &nilResultDockerd{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{})}

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("error = %v, want dockerd reported as not ready", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
}

func TestStartDockerdUsesConfigDrivenArgsWhenDaemonJSONSetsVFS(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb, detached := newDockerdStartSandbox(`{"storage-driver":"vfs"}`)

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if len(*detached) != 1 {
		t.Fatalf("ExecDetached calls = %+v, want one dockerd launch", *detached)
	}
	for _, arg := range (*detached)[0].Args {
		if strings.HasPrefix(arg, "--storage-driver") {
			t.Errorf("must not pass --storage-driver when daemon.json sets vfs; got %v", (*detached)[0].Args)
		}
	}
}

func TestStartDockerdFailsOnOtherStorageDriver(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb, detached := newDockerdStartSandbox(`{"storage-driver":"overlay2"}`)

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil {
		t.Fatal("expected StartDockerdIfPresent to fail for a non-vfs driver")
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !strings.Contains(err.Error(), "overlay2") {
		t.Errorf("error should name the offending driver, got: %v", err)
	}
	if len(*detached) != 0 {
		t.Errorf("dockerd must not be started when the driver conflicts, got %+v", *detached)
	}
}

// TestStartDockerdStopsWhenCancelled pins that a cancelled context ends the
// dockerd readiness wait with the cancellation.
func TestStartDockerdStopsWhenCancelled(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(true, 0, "", "", nil),
		},
		ExecOut: map[string]msb.ShellResult{
			dockerdReadyExecKeyWithTimeout(dockerdReadyTimeout): msbtest.NewTestResult(
				false, guest.ExitConnect, "", "could not connect", nil,
			),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	present, err := StartDockerdIfPresent(ctx, sb, &ui, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the cancellation", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
}

// TestStartDockerdIfPresentBinaryCheckErrorWrapsCause pins the binary-probe
// failure: a Shell error checking for dockerd aborts with its cause preserved,
// rather than being read as "not present".
func TestStartDockerdIfPresentBinaryCheckErrorWrapsCause(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sentinel := errors.New("shell boom")
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{ShellErr: sentinel})

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil {
		t.Fatal("expected a binary-check Shell failure to abort")
	}
	if present {
		t.Error("present = true, want false when the binary check fails")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want it to wrap the Shell cause", err)
	}
}

func TestStartDockerdIfPresentNoDockerdBinary(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	})

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("expected no-op when dockerd absent, got: %v", err)
	}
	if present {
		t.Error("present = true, want false when dockerd is absent")
	}
	if !slices.Contains(ui.VerboseCalls, "/usr/bin/dockerd not present, skipping Docker startup") {
		t.Errorf("expected the absent-dockerd verbose note, got %v", ui.VerboseCalls)
	}
}

func TestStartDockerdIfPresentAlreadyRunning(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(0)

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent (already running): %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if sb.execCalls != 0 {
		t.Errorf("expected no detach when already running, got %d", sb.execCalls)
	}
	if !slices.Contains(ui.VerboseCalls, "using already running dockerd") {
		t.Errorf("expected the already-running verbose note, got %v", ui.VerboseCalls)
	}
}

func TestStartDockerdIfPresentStartsAndBecomesReady(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(1)

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent should detach and become ready, got: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if sb.execCalls != 1 {
		t.Errorf("expected one detach attempt, got %d", sb.execCalls)
	}
	if !slices.Contains(ui.VerboseCalls, "starting rootless dockerd with fuse-overlayfs storage driver") {
		t.Errorf("expected a verbose start note naming the selected driver, got %v", ui.VerboseCalls)
	}
	if !slices.Contains(ui.VerboseCalls, "dockerd is ready") {
		t.Errorf("expected a verbose ready note, got %v", ui.VerboseCalls)
	}
	// countingSandbox reports fuse-overlayfs as available (#489).
	if sb.execArgs == nil || !slices.Contains(*sb.execArgs, "--storage-driver="+fuseOverlayfsStorageDriver) {
		t.Errorf("dockerd launched with %v, want the fuse-overlayfs driver", sb.execArgs)
	}
}

func TestStartDockerdIfPresentExecError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(1 << 30)
	wantErr := errors.New("connection lost")
	sb.execErr = wantErr

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil {
		t.Fatal("expected error when ExecDetached fails")
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("StartDockerdIfPresent() = %v, want it to wrap %v", err, wantErr)
	}
	if sb.execCalls != 1 {
		t.Errorf("expected 1 detach attempt, got %d", sb.execCalls)
	}
}

func TestStartDockerdIfPresentNeverReady(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	// A huge threshold means the ready check can never become healthy within
	// the (shortened) poll window, forcing the timeout path.
	sb := newCountingSandbox(1 << 30)

	origTimeout, origInterval := dockerdReadyTimeout, dockerdPollInterval
	t.Cleanup(func() {
		dockerdReadyTimeout = origTimeout
		dockerdPollInterval = origInterval
	})
	dockerdReadyTimeout = 100 * time.Millisecond
	dockerdPollInterval = time.Millisecond

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("error = %v, want dockerd reported as not ready", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if sb.execCalls != 1 {
		t.Errorf("expected 1 detach attempt before timeout, got %d", sb.execCalls)
	}
}

// TestStartDockerdIfPresentUsesReadyTimeoutOverride pins that a positive
// override reaches the readiness wait: with dockerdReadyTimeout left at its
// test default (200ms), a 50ms override must be the budget the failure names,
// so a swapped resolvedReadyTimeout argument cannot pass this test.
func TestStartDockerdIfPresentUsesReadyTimeoutOverride(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(1 << 30)

	origInterval := dockerdPollInterval
	t.Cleanup(func() { dockerdPollInterval = origInterval })
	dockerdPollInterval = time.Millisecond

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "50ms") {
		t.Fatalf("error = %v, want it to name the 50ms override", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
}

func TestStartDockerdIfPresentProbesBeforeWaiting(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	// The pre-detach check fails once; the first post-detach probe is healthy.
	// A long poll interval proves that probe happens immediately, not after the
	// interval.
	sb := newCountingSandbox(1)

	origTimeout, origInterval := dockerdReadyTimeout, dockerdPollInterval
	t.Cleanup(func() {
		dockerdReadyTimeout = origTimeout
		dockerdPollInterval = origInterval
	})
	dockerdReadyTimeout = time.Second
	dockerdPollInterval = time.Second

	start := time.Now()
	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("StartDockerdIfPresent waited %v before its first readiness probe, want immediate", elapsed)
	}
}

func TestStartDockerdIfPresentKillsStaleJobWithChangedArgs(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	stale := &msbtest.MockJob{}
	running := &msbtest.MockJob{}
	sb := newCountingSandbox(1)
	// The stale job is the rootful dockerd an older release launched under the
	// legacy dockerd marker: its binary and arguments differ from this release's,
	// which is exactly the case a binary+args matcher missed (#343).
	sb.Jobs = []msb.JobInfo{{
		ID:      "stale-dockerd",
		Command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=dockerd", "dockerd", "-H", "unix:///var/run/docker.sock"},
	}}
	sb.GetJobFn = func(context.Context, string) (msb.Job, error) { return stale, nil }
	sb.Job_ = running

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !stale.DidKill {
		t.Error("stale dockerd job was not killed before restart")
	}
}

// TestStartDockerdIfPresentLaunchesDirectly pins the launch shape: the job runs
// the rootless entrypoint as its own argv[0], with no env(1) and no marker, so
// the guest needs no env and a later release targets it by that binary whatever
// arguments it uses.
func TestStartDockerdIfPresentLaunchesDirectly(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(1)
	calls := &[]msbtest.MockDetachedCall{}
	sb.ExecDetachedCalls = calls

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	assertDetachedHelperLaunch(t, *calls, "dockerd-rootless.sh")
	// The engine runs rootless as dev, never as root: the launch carries dev
	// explicitly and the runtime directory that holds its socket and state.
	spec := (*calls)[0].Spec
	if spec.User != "dev" {
		t.Errorf("dockerd launch exec user = %q, want %q", spec.User, "dev")
	}
	if got := spec.Env["XDG_RUNTIME_DIR"]; got != "/run/agents-sandbox/docker" {
		t.Errorf("dockerd launch XDG_RUNTIME_DIR = %q, want %q", got, "/run/agents-sandbox/docker")
	}
}

// TestStartDockerdPreparesTheRootlessRuntimeAsRoot pins the root-side setup the
// rootless engine needs on every launch, in order: the launcher checks for
// /dev/net/tun, then the guest helper creates the dev-only runtime and data
// directories, sets their owner, sets the runtime mode, and replaces the
// default socket link. All of it runs as root before the fuse-overlayfs probe
// (which runs as dev), and it leaves the device modes to the runtime, which
// sets both devices to 0666.
func TestStartDockerdPreparesTheRootlessRuntimeAsRoot(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &userRecordingSandbox{MockSandbox: &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			dockerdReadyExecKeyWithTimeout(time.Millisecond): msbtest.NewTestResult(
				false, guest.ExitConnect, "", "could not connect", nil,
			),
		},
	}}
	origTimeout, origInterval := dockerdReadyTimeout, dockerdPollInterval
	t.Cleanup(func() { dockerdReadyTimeout, dockerdPollInterval = origTimeout, origInterval })
	dockerdReadyTimeout, dockerdPollInterval = time.Millisecond, time.Millisecond

	_, _ = StartDockerdIfPresent(context.Background(), sb, &ui, 0)

	tunAt := slices.Index(sb.commands, dockerdTunCheckCmd)
	probeAt := slices.Index(sb.commands, fuseOverlayfsProbeCmd)
	if tunAt < 0 || probeAt < 0 || tunAt > probeAt {
		t.Fatalf("commands = %v, want the /dev/net/tun check before the fuse-overlayfs probe", sb.commands)
	}
	if sb.users[tunAt] != guest.RootUser {
		t.Errorf("/dev/net/tun check ran as %q, want %q", sb.users[tunAt], guest.RootUser)
	}
	if sb.users[probeAt] != "dev" {
		t.Errorf("fuse-overlayfs probe ran as %q, want %q (the engine's user)", sb.users[probeAt], "dev")
	}
	if !strings.Contains(dockerdTunCheckCmd, "/dev/net/tun") ||
		!strings.Contains(
			dockerdTunCheckCmd,
			"error: /dev/net/tun is missing; the rootless engine needs it for container networking",
		) {
		t.Errorf("dockerdTunCheckCmd = %q, want the preserved /dev/net/tun check and message", dockerdTunCheckCmd)
	}
	if strings.Contains(dockerdTunCheckCmd, "/dev/fuse") ||
		strings.Contains(dockerdTunCheckCmd, "chmod 0666") {
		t.Errorf("check = %q, want the device modes left to the runtime", dockerdTunCheckCmd)
	}

	wantExecs := [][]string{
		{"mkdir", dockerdRuntimeDir, dockerdDataRoot},
		{"chown", "dev:dev", dockerdRuntimeDir, dockerdDataRoot},
		{"chmod", "0700", dockerdRuntimeDir},
		{"ln", dockerdRuntimeDir + "/docker.sock", dockerdDefaultSocket},
	}
	prepareCalls := slices.DeleteFunc(slices.Clone(sb.execCalls), func(call recordedExec) bool {
		return call.command == guest.HelperPath && len(call.args) > 0 && call.args[0] == "http"
	})
	if len(prepareCalls) != len(wantExecs) {
		t.Fatalf("helper exec calls = %+v, want %d prepare calls", prepareCalls, len(wantExecs))
	}
	for index, want := range wantExecs {
		call := prepareCalls[index]
		if call.command != guest.HelperPath {
			t.Errorf("exec %d command = %q, want %q", index, call.command, guest.HelperPath)
		}
		if diff := cmp.Diff(want, call.args, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("exec %d args = %v, want %v (-want +got):\n%s", index, call.args, want, diff)
		}
		if call.user != guest.RootUser {
			t.Errorf("exec %d ran as %q, want %q", index, call.user, guest.RootUser)
		}
	}
}

// TestStartDockerdFailsWhenThePrepareStepFails pins that a rootless runtime the
// launcher cannot set up stops before the launch with the cause, instead of
// surfacing as the readiness timeout.
func TestStartDockerdFailsWhenThePrepareStepFails(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	detached := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		ExecDetachedCalls: detached,
		ExecOut: map[string]msb.ShellResult{
			dockerdReadyExecKeyWithTimeout(dockerdReadyTimeout): msbtest.NewTestResult(
				false, guest.ExitConnect, "", "could not connect", nil,
			),
		},
		ShellOut: map[string]msb.ShellResult{
			dockerdTunCheckCmd: msbtest.NewTestResult(
				false,
				1,
				"",
				"error: /dev/net/tun is missing; the rootless engine needs it for container networking",
				nil,
			),
		},
	}

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil || !strings.Contains(err.Error(), "/dev/net/tun") {
		t.Fatalf("error = %v, want the prepare failure with its output", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if len(*detached) != 0 {
		t.Errorf("the engine must not launch after a failed prepare, got %+v", *detached)
	}
}

// TestStartDockerdWrapsARootlessSetupTransportError pins that a shell or helper
// transport failure while checking for or preparing the rootless engine aborts
// with its cause and launches nothing, rather than reading as a missing
// entrypoint or a readiness timeout.
func TestStartDockerdWrapsARootlessSetupTransportError(t *testing.T) {
	for _, failing := range []string{dockerdRootlessCheckCmd, dockerdTunCheckCmd} {
		t.Run(failing, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			sentinel := errors.New("transport boom")
			detached := &[]msbtest.MockDetachedCall{}
			sb := &commandErrorSandbox{
				MockSandbox: &msbtest.MockSandbox{
					ExecDetachedCalls: detached,
					ExecOut: map[string]msb.ShellResult{
						dockerdReadyExecKeyWithTimeout(dockerdReadyTimeout): msbtest.NewTestResult(
							false,
							guest.ExitConnect,
							"",
							"could not connect",
							nil,
						),
					},
				},
				failing: failing,
				err:     sentinel,
			}

			present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
			if !errors.Is(err, sentinel) {
				t.Fatalf("error = %v, want it to wrap the transport cause", err)
			}
			if !present {
				t.Error("present = false, want true for an image with dockerd")
			}
			if len(*detached) != 0 {
				t.Errorf("the engine must not launch after a setup failure, got %+v", *detached)
			}
		})
	}

	t.Run("helper", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sentinel := errors.New("helper transport boom")
		detached := &[]msbtest.MockDetachedCall{}
		sb := &msbtest.MockSandbox{
			ExecDetachedCalls: detached,
			ExecErr:           sentinel,
		}

		present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
		if !errors.Is(err, sentinel) {
			t.Fatalf("error = %v, want it to wrap the helper transport cause", err)
		}
		if !present {
			t.Error("present = false, want true for an image with dockerd")
		}
		if len(*detached) != 0 {
			t.Errorf("the engine must not launch after a helper failure, got %+v", *detached)
		}
	})
}

// TestStartDockerdWrapsARootlessPrepareCommandFailure pins that a failing
// helper command names the rootless prepare step and preserves the helper's
// sanitized diagnostic for every prepare call in the sequence.
func TestStartDockerdWrapsARootlessPrepareCommandFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command string
		detail  string
	}{
		{
			name:    "mkdir",
			command: guest.HelperPath + " mkdir " + dockerdRuntimeDir + " " + dockerdDataRoot,
			detail:  "mkdir failed: permission denied",
		},
		{
			name:    "chown",
			command: guest.HelperPath + " chown " + guest.DefaultUser + ":" + guest.DefaultUser + " " + dockerdRuntimeDir + " " + dockerdDataRoot,
			detail:  "chown failed: permission denied",
		},
		{
			name:    "chmod",
			command: guest.HelperPath + " chmod 0700 " + dockerdRuntimeDir,
			detail:  "chmod failed: permission denied",
		},
		{
			name:    "ln",
			command: guest.HelperPath + " ln " + dockerdRuntimeDir + "/docker.sock " + dockerdDefaultSocket,
			detail:  "ln failed: permission denied",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			detached := &[]msbtest.MockDetachedCall{}
			sb := &msbtest.MockSandbox{
				ExecDetachedCalls: detached,
				ExecOut: map[string]msb.ShellResult{
					dockerdReadyExecKeyWithTimeout(dockerdReadyTimeout): msbtest.NewTestResult(
						false, guest.ExitConnect, "", "could not connect", nil,
					),
					tc.command: msbtest.NewTestResult(false, 1, "", tc.detail+"\n", nil),
				},
			}

			present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
			if err == nil || !strings.Contains(err.Error(), "prepare the rootless Docker engine") ||
				!strings.Contains(err.Error(), tc.detail) {
				t.Fatalf("error = %v, want the rootless prepare failure with %q", err, tc.detail)
			}
			if !errors.Is(err, guesthelper.ErrFailed) {
				t.Fatalf("error = %v, want the helper failure cause preserved", err)
			}
			if !present {
				t.Error("present = false, want true for an image with dockerd")
			}
			if len(*detached) != 0 {
				t.Errorf("the engine must not launch after a failed prepare, got %+v", *detached)
			}
		})
	}
}

// TestStartDockerdRequiresTheRootlessEntrypoint pins the stale-image case: an
// image that has dockerd but predates the rootless engine fails with a rebuild
// hint rather than starting a root-equivalent engine.
func TestStartDockerdRequiresTheRootlessEntrypoint(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	detached := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		ExecDetachedCalls: detached,
		ExecOut: map[string]msb.ShellResult{
			dockerdReadyExecKeyWithTimeout(dockerdReadyTimeout): msbtest.NewTestResult(
				false, guest.ExitConnect, "", "could not connect", nil,
			),
		},
		ShellOut: map[string]msb.ShellResult{
			dockerdRootlessCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil || !strings.Contains(err.Error(), "dockerd-rootless.sh") ||
		!strings.Contains(err.Error(), "--rebuild") {
		t.Fatalf("error = %v, want the missing entrypoint named with a --rebuild hint", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if len(*detached) != 0 {
		t.Errorf("no engine may start without the rootless entrypoint, got %+v", *detached)
	}
}

func TestStartDockerdIfPresentContinuesAfterCleanupError(t *testing.T) {
	original := cleanDockerdResidue
	t.Cleanup(func() { cleanDockerdResidue = original })
	cleanDockerdResidue = func(context.Context, msb.Sandbox) error { return errors.New("residue boom") }

	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(1)

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("residue cleanup failure must be non-fatal, got: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "residue cleanup failed") {
		t.Errorf("expected a verbose cleanup failure, got %v", ui.VerboseCalls)
	}
}

func TestStartDockerdIfPresentReportsCloseFailure(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := newCountingSandbox(1)
	sb.Job_ = &msbtest.MockJob{CloseErr: errors.New("close boom")}

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "closing dockerd job handle") {
		t.Errorf("expected a verbose close failure, got %v", ui.VerboseCalls)
	}
}

func TestTimeoutErrorIncludesJobLog(t *testing.T) {
	origTimeout, origInterval := dockerdReadyTimeout, dockerdPollInterval
	t.Cleanup(func() {
		dockerdReadyTimeout = origTimeout
		dockerdPollInterval = origInterval
	})
	dockerdReadyTimeout = 50 * time.Millisecond
	dockerdPollInterval = time.Millisecond

	const sentinel = "failed to start containerd: timeout waiting for containerd to start"
	sb := newCountingSandbox(1 << 30)
	sb.Job_ = &msbtest.MockJob{
		Logs_: []msb.JobLogEntry{{Data: []byte(sentinel)}},
	}
	ui := termiotest.NewTestMock(t)

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if err == nil {
		t.Fatal("expected error when dockerd never becomes ready")
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !strings.Contains(err.Error(), sentinel) {
		t.Errorf("timeout error should embed the job log, got: %v", err)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "dockerd not ready:") {
		t.Errorf("expected a verbose not-ready probe detail, got %v", ui.VerboseCalls)
	}
}

// TestProbeDockerdReadyForReuseReturnsNonTimeoutFailureDetail pins that a
// connection or HTTP-status failure confirms the engine is unhealthy at once
// and keeps its diagnostic detail.
func TestProbeDockerdReadyForReuseReturnsNonTimeoutFailureDetail(t *testing.T) {
	tests := []struct {
		name       string
		result     msb.ShellResult
		wantDetail string
	}{
		{
			name:       "connection failure",
			result:     msbtest.NewTestResult(false, guest.ExitConnect, "", "could not connect", nil),
			wantDetail: "could not connect",
		},
		{
			name:       "HTTP status failure",
			result:     msbtest.NewTestResult(false, guest.ExitHTTPStatus, "", "HTTP status 503", nil),
			wantDetail: "HTTP status 503",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb := &scriptedReadySandbox{
				MockSandbox: &msbtest.MockSandbox{},
				results:     []msb.ShellResult{tt.result},
			}

			healthy, detail, err := probeDockerdReadyForReuse(context.Background(), sb, time.Second)
			if err != nil {
				t.Fatalf("probeDockerdReadyForReuse() error = %v, want none", err)
			}
			if healthy {
				t.Error("healthy = true, want unhealthy")
			}
			if !strings.Contains(detail, tt.wantDetail) {
				t.Errorf("detail = %q, want it to contain %q", detail, tt.wantDetail)
			}
			if sb.calls != 1 {
				t.Errorf("probes = %d, want one probe", sb.calls)
			}
		})
	}
}

// TestProbeDockerdReadyForReuseTreatsUnclassifiedFailuresAsInconclusive pins
// that observer failures do not confirm the engine is unhealthy: a helper exit
// such as 137 or an Exec error returns an error wrapping the cause, preserves
// the detail, and never describes the failure as a timeout.
func TestProbeDockerdReadyForReuseTreatsUnclassifiedFailuresAsInconclusive(t *testing.T) {
	execErr := errors.New("exec boom")
	tests := []struct {
		name      string
		result    msb.ShellResult
		execErr   error
		wantCause error
	}{
		{
			name:      "helper exit 137",
			result:    msbtest.NewTestResult(false, 137, "", "killed", nil),
			wantCause: guesthelper.ErrFailed,
		},
		{
			name:      "exec error",
			result:    msbtest.NewTestResult(false, guest.ExitOK, "", "", nil),
			execErr:   execErr,
			wantCause: execErr,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb := &scriptedReadySandbox{
				MockSandbox: &msbtest.MockSandbox{},
				results:     []msb.ShellResult{tt.result},
				errs:        []error{tt.execErr},
			}

			healthy, detail, err := probeDockerdReadyForReuse(context.Background(), sb, time.Second)
			if healthy {
				t.Error("healthy = true, want false on an inconclusive probe failure")
			}
			if err == nil || !errors.Is(err, tt.wantCause) {
				t.Fatalf("probeDockerdReadyForReuse() error = %v, want cause %v", err, tt.wantCause)
			}
			if !strings.Contains(err.Error(), "leaving the running engine untouched") {
				t.Errorf("error = %v, want the engine-untouched refusal", err)
			}
			if strings.Contains(err.Error(), "timed out") {
				t.Errorf("error = %v, must not describe an observer failure as a timeout", err)
			}
			if detail == "" {
				t.Error("detail is empty, want the probe failure detail")
			}
			if sb.calls != 1 {
				t.Errorf("probes = %d, want one probe", sb.calls)
			}
		})
	}
}

// TestProbeDockerdReadyForReuseRefusesUsageError pins that a retained VM's
// helper rejecting --unix-socket refuses the pre-check rather than reporting
// the engine healthy or replacing it.
func TestProbeDockerdReadyForReuseRefusesUsageError(t *testing.T) {
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitUsage, "", "flag provided but not defined: -unix-socket", nil),
		},
	}

	healthy, detail, err := probeDockerdReadyForReuse(context.Background(), sb, time.Second)
	if !errors.Is(err, guesthelper.ErrUsage) {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want ErrUsage", err)
	}
	if healthy {
		t.Error("healthy = true, want false on a helper usage error")
	}
	if detail != "" {
		t.Errorf("detail = %q, want empty", detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one probe", sb.calls)
	}
}

// TestStartDockerdIfPresentRefusesHelperWithoutUnixSocket pins that a retained
// VM whose guest helper rejects --unix-socket fails with recreation guidance
// before its dockerd job is stopped or replaced.
func TestStartDockerdIfPresentRefusesHelperWithoutUnixSocket(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	calls := &[]msbtest.MockDetachedCall{}
	stale := &msbtest.MockJob{}
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{
			ExecDetachedCalls: calls,
			Jobs:              []msb.JobInfo{{ID: "dockerd", Command: []string{"dockerd-rootless.sh"}}},
			GetJobFn:          func(context.Context, string) (msb.Job, error) { return stale, nil },
		},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitUsage, "", "flag provided but not defined: -unix-socket", nil),
		},
	}

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 0)
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if !errors.Is(err, guesthelper.ErrUsage) {
		t.Fatalf("StartDockerdIfPresent() error = %v, want ErrUsage", err)
	}
	if !strings.Contains(err.Error(), "recreate the VM") {
		t.Errorf("error = %v, want recreation guidance", err)
	}
	if stale.DidKill {
		t.Error("an incompatible helper must not stop the running dockerd job")
	}
	if len(*calls) != 0 {
		t.Errorf("detached calls = %+v, want no replacement launch", *calls)
	}
}

// TestProbeDockerdReadyForReuseRefusesReplacementOnTimeout pins that a timeout
// stays inconclusive: the pre-check keeps the diagnostic detail, returns an
// error instead of unhealthy, and never reports healthy.
func TestProbeDockerdReadyForReuseRefusesReplacementWhenWindowExpiresWithTimeouts(t *testing.T) {
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitTimeout, "", "timed out", nil),
		},
	}

	healthy, detail, err := probeDockerdReadyForReuse(context.Background(), sb, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "leaving the running engine untouched") {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want an inconclusive timeout refusal", err)
	}
	if healthy {
		t.Error("healthy = true, want unhealthy on an inconclusive timeout")
	}
	if !strings.Contains(detail, "timed out") {
		t.Errorf("detail = %q, want the timed-out detail preserved", detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one timed-out probe", sb.calls)
	}
}

// TestProbeDockerdReadyForReuseSkipsProbeAfterExpiredWindow pins that no probe
// starts once the readiness window has already expired, and the timeout is
// still refused as inconclusive.
func TestProbeDockerdReadyForReuseSkipsProbeAfterExpiredWindow(t *testing.T) {
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitTimeout, "", "timed out", nil),
		},
	}

	healthy, detail, err := probeDockerdReadyForReuse(context.Background(), sb, 0)
	if err == nil || !strings.Contains(err.Error(), "leaving the running engine untouched") {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want an inconclusive timeout refusal", err)
	}
	if healthy || detail != "" {
		t.Errorf("probe = (%v, %q), want unhealthy with no detail", healthy, detail)
	}
	if sb.calls != 0 {
		t.Errorf("probes = %d, want none after the window expired", sb.calls)
	}
}

// TestStartDockerdIfPresentReadinessProbesGetTheWholeWindow pins that both the
// reuse pre-check and the fresh-start probe requests are budgeted to the
// configured readiness window.
func TestStartDockerdIfPresentReadinessProbesGetTheWholeWindow(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitConnect, "", "could not connect", nil),
			msbtest.NewTestResult(true, guest.ExitOK, "OK", "", nil),
		},
	}
	const window = 17 * time.Second

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, window)
	if err != nil {
		t.Fatalf("StartDockerdIfPresent: %v", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if len(sb.readyArgs) != 2 {
		t.Fatalf("readiness requests = %d, want one pre-check and one fresh probe", len(sb.readyArgs))
	}
	assertTimeoutArg := func(index int, want string) {
		t.Helper()
		args := sb.readyArgs[index]
		at := slices.Index(args, "--timeout")
		if at < 0 || at+1 >= len(args) || args[at+1] != want {
			t.Errorf("request %d args = %v, want --timeout %s", index, args, want)
		}
	}
	assertTimeoutArg(0, "17s")
	assertTimeoutArg(1, "17s")
}

// TestProbeDockerdReadyForReuseBudgetsRequestToReadinessWindow pins that the
// reuse pre-check sends one probe whose request timeout is the readiness window,
// so an engine slower than two seconds can still answer and be reused.
func TestProbeDockerdReadyForReuseBudgetsRequestToReadinessWindow(t *testing.T) {
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(true, guest.ExitOK, "OK", "", nil),
		},
	}

	healthy, detail, err := probeDockerdReadyForReuse(context.Background(), sb, 17*time.Second)
	if err != nil {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want none", err)
	}
	if !healthy || detail != "" {
		t.Errorf("probe = (%v, %q), want healthy", healthy, detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one probe", sb.calls)
	}
	if len(sb.readyArgs) != 1 {
		t.Fatalf("readiness requests = %d, want one", len(sb.readyArgs))
	}
	args := sb.readyArgs[0]
	at := slices.Index(args, "--timeout")
	if at < 0 || at+1 >= len(args) || args[at+1] != "17s" {
		t.Errorf("args = %v, want --timeout 17s", args)
	}
}

// TestProbeDockerdReadyForReuseCanceledContextReturnsContextError pins that a
// canceled context surfaces the cancellation instead of classifying the engine.
func TestProbeDockerdReadyForReuseCanceledContextReturnsContextError(t *testing.T) {
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitTimeout, "", "timed out", nil),
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	healthy, detail, err := probeDockerdReadyForReuse(ctx, sb, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want context.Canceled", err)
	}
	if healthy {
		t.Error("healthy = true, want unhealthy after caller cancellation")
	}
	if !strings.Contains(detail, "timed out") {
		t.Errorf("detail = %q, want the timed-out probe detail", detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one probe", sb.calls)
	}
}

// TestProbeDockerdReadyForReuseDeadlineExpiryDuringProbeIsInconclusive pins
// that a probe cut off by the readiness deadline is inconclusive rather than
// unhealthy, so the running engine is left untouched.
func TestProbeDockerdReadyForReuseDeadlineExpiryDuringProbeIsInconclusive(t *testing.T) {
	sb := &contextReadySandbox{MockSandbox: &msbtest.MockSandbox{}}

	healthy, detail, err := probeDockerdReadyForReuse(
		context.Background(),
		sb,
		20*time.Millisecond,
	)
	if err == nil || !strings.Contains(err.Error(), "leaving the running engine untouched") {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want an inconclusive deadline refusal", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want an inconclusive refusal, not the raw deadline error", err)
	}
	if healthy {
		t.Error("healthy = true, want unhealthy on an inconclusive deadline")
	}
	if !strings.Contains(detail, "context deadline exceeded") {
		t.Errorf("detail = %q, want the context deadline detail", detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one probe cut off by the deadline", sb.calls)
	}
}

// TestProbeDockerdReadyForReuseCancellationBeatsUsageGuidance pins that a
// caller canceled while the helper returns exit 2 gets the context error
// rather than recreation guidance from the helper-usage branch.
func TestProbeDockerdReadyForReuseCancellationBeatsUsageGuidance(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitUsage, "", "flag provided but not defined: -unix-socket", nil),
		},
		onExec: func(context.Context) { cancel() },
	}

	healthy, detail, err := probeDockerdReadyForReuse(ctx, sb, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want context.Canceled", err)
	}
	if errors.Is(err, guesthelper.ErrUsage) {
		t.Errorf("probeDockerdReadyForReuse() error = %v, must not carry helper-usage guidance", err)
	}
	if healthy {
		t.Error("healthy = true, want unhealthy on caller cancellation")
	}
	if !strings.Contains(detail, "flag provided but not defined") {
		t.Errorf("detail = %q, want the helper usage detail preserved", detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one probe before cancellation", sb.calls)
	}
}

// TestProbeDockerdReadyForReuseCallerCancellationDuringProbeReturnsContextError
// pins that caller cancellation during the probe surfaces the context error
// rather than classifying the engine unhealthy.
func TestProbeDockerdReadyForReuseCallerCancellationDuringProbeReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sb := &contextReadySandbox{
		MockSandbox: &msbtest.MockSandbox{},
		onExec:      func(context.Context) { cancel() },
	}

	healthy, detail, err := probeDockerdReadyForReuse(ctx, sb, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("probeDockerdReadyForReuse() error = %v, want context.Canceled", err)
	}
	if healthy {
		t.Error("healthy = true, want unhealthy on caller cancellation")
	}
	if !strings.Contains(detail, "context canceled") {
		t.Errorf("detail = %q, want the cancellation detail", detail)
	}
	if sb.calls != 1 {
		t.Errorf("probes = %d, want one probe before cancellation", sb.calls)
	}
}

// TestStartDockerdIfPresentPreservesEngineWhenPreCheckContextEnds pins that
// deadline expiry and caller cancellation during the reuse probe both refuse
// the pre-check before killing or replacing the running engine.
func TestStartDockerdIfPresentPreservesEngineWhenPreCheckContextEnds(t *testing.T) {
	tests := []struct {
		name         string
		readyTimeout time.Duration
		cancelDuring bool
		wantErr      func(error) bool
	}{
		{
			name:         "deadline expiry",
			readyTimeout: 20 * time.Millisecond,
			wantErr: func(err error) bool {
				return err != nil && strings.Contains(err.Error(), "leaving the running engine untouched")
			},
		},
		{
			name:         "caller cancellation",
			readyTimeout: time.Second,
			cancelDuring: true,
			wantErr:      func(err error) bool { return errors.Is(err, context.Canceled) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			calls := &[]msbtest.MockDetachedCall{}
			stale := &msbtest.MockJob{}
			ctx := context.Background()
			var cancel context.CancelFunc
			var onExec func(context.Context)
			if tt.cancelDuring {
				ctx, cancel = context.WithCancel(context.Background())
				defer cancel()
				onExec = func(context.Context) { cancel() }
			}
			sb := &contextReadySandbox{
				MockSandbox: &msbtest.MockSandbox{
					ExecDetachedCalls: calls,
					Jobs:              []msb.JobInfo{{ID: "dockerd", Command: []string{dockerdRootlessBinary}}},
					GetJobFn:          func(context.Context, string) (msb.Job, error) { return stale, nil },
				},
				onExec: onExec,
			}

			present, err := StartDockerdIfPresent(ctx, sb, &ui, tt.readyTimeout)
			if !tt.wantErr(err) {
				t.Fatalf("StartDockerdIfPresent() error = %v, want the pre-check refusal", err)
			}
			if !present {
				t.Error("present = false, want true for an image with dockerd")
			}
			if stale.DidKill {
				t.Error("an ended pre-check must not stop the running dockerd job")
			}
			if len(*calls) != 0 {
				t.Errorf("detached calls = %+v, want none", *calls)
			}
			if sb.calls != 1 {
				t.Errorf("probes = %d, want one probe ended by the context", sb.calls)
			}
		})
	}
}

// TestDockerdReuseInconclusiveError pins the inconclusive refusal message and
// that the underlying probe failure stays wrapped for errors.Is.
func TestDockerdReuseInconclusiveError(t *testing.T) {
	cause := errors.New("probe detail")
	err := dockerdReuseInconclusiveError(cause)
	want := "dockerd readiness probe inconclusive; leaving the running engine untouched: probe detail"
	if got := err.Error(); got != want {
		t.Errorf("dockerdReuseInconclusiveError() = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Errorf("dockerdReuseInconclusiveError() = %v, want it to wrap the cause", err)
	}
}

// TestStartDockerdIfPresentPreservesEngineWhenPreCheckTimesOut pins that
// a pre-check timeout is an inconclusive error, leaving the running engine and
// its job untouched rather than replacing it.
func TestStartDockerdIfPresentPreservesEngineWhenPreCheckTimesOut(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	calls := &[]msbtest.MockDetachedCall{}
	stale := &msbtest.MockJob{}
	sb := &scriptedReadySandbox{
		MockSandbox: &msbtest.MockSandbox{
			ExecDetachedCalls: calls,
			Jobs:              []msb.JobInfo{{ID: "dockerd", Command: []string{"dockerd-rootless.sh"}}},
			GetJobFn:          func(context.Context, string) (msb.Job, error) { return stale, nil },
		},
		results: []msb.ShellResult{
			msbtest.NewTestResult(false, guest.ExitTimeout, "", "timed out", nil),
		},
	}

	present, err := StartDockerdIfPresent(context.Background(), sb, &ui, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "leaving the running engine untouched") {
		t.Fatalf("error = %v, want an inconclusive timeout refusal", err)
	}
	if !present {
		t.Error("present = false, want true for an image with dockerd")
	}
	if stale.DidKill {
		t.Error("a timed-out pre-check must not stop the running dockerd job")
	}
	if sb.execCalls != 0 || len(*calls) != 0 {
		t.Errorf("detached launches = %d (%+v), want none", sb.execCalls, *calls)
	}
}

// TestStartDockerdIfPresentPreservesEngineOnUnclassifiedProbeFailure pins that
// a helper failure such as exit 137 or an Exec error does not stop the running
// dockerd job or launch a replacement.
func TestStartDockerdIfPresentPreservesEngineOnUnclassifiedProbeFailure(t *testing.T) {
	execErr := errors.New("exec boom")
	tests := []struct {
		name    string
		result  msb.ShellResult
		execErr error
	}{
		{
			name:   "helper exit 137",
			result: msbtest.NewTestResult(false, 137, "", "killed", nil),
		},
		{
			name:    "exec error",
			result:  msbtest.NewTestResult(false, guest.ExitOK, "", "", nil),
			execErr: execErr,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			calls := &[]msbtest.MockDetachedCall{}
			stale := &msbtest.MockJob{}
			sb := &scriptedReadySandbox{
				MockSandbox: &msbtest.MockSandbox{
					ExecDetachedCalls: calls,
					Jobs:              []msb.JobInfo{{ID: "dockerd", Command: []string{"dockerd-rootless.sh"}}},
					GetJobFn:          func(context.Context, string) (msb.Job, error) { return stale, nil },
				},
				results: []msb.ShellResult{tt.result},
				errs:    []error{tt.execErr},
			}

			present, err := StartDockerdIfPresent(context.Background(), sb, &ui, time.Second)
			if err == nil || !strings.Contains(err.Error(), "leaving the running engine untouched") {
				t.Fatalf("error = %v, want an inconclusive probe refusal", err)
			}
			if !present {
				t.Error("present = false, want true for an image with dockerd")
			}
			if stale.DidKill {
				t.Error("an unclassified probe failure must not stop the running dockerd job")
			}
			if sb.execCalls != 0 || len(*calls) != 0 {
				t.Errorf("detached launches = %d (%+v), want none", sb.execCalls, *calls)
			}
		})
	}
}

// TestDockerdHelperKillCmdUsesShellBuiltins pins that the helper kill needs only
// the shell: a custom base provides no pkill.
func TestDockerdHelperKillCmdUsesShellBuiltins(t *testing.T) {
	cmd := killDockerdHelpersCmd(dockerdHelperProcesses)
	for _, want := range []string{"/proc/[0-9]*/comm", "containerd", "slirp4netns", "kill -KILL"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("killDockerdHelpersCmd missing %q:\n%s", want, cmd)
		}
	}
	for _, unwanted := range []string{"pkill", "killall", "find "} {
		if strings.Contains(cmd, unwanted) {
			t.Errorf("killDockerdHelpersCmd must not invoke %q:\n%s", unwanted, cmd)
		}
	}
}

// TestClearDockerdResidueRemovesTheRuntimeDirectoryEntries pins the residue a
// killed engine job may leave: the job kill owns the engine itself, while helper
// processes are killed and the runtime directory's sockets, pid files, and state
// are removed so the fresh launch starts clean. The directory itself stays: it
// is dev-owned with mode 0700, and launch preparation creates it only when
// missing.
func TestClearDockerdResidueRemovesTheRuntimeDirectoryEntries(t *testing.T) {
	fs := msbtest.NewTestFS(map[string][]byte{dockerdRuntimeDir: nil})
	fs.Entries = map[string][]msb.FsEntry{
		dockerdRuntimeDir: {
			{Path: dockerdRuntimeDir + "/rootlesskit", Kind: msb.FsEntryKindDirectory},
			{Path: dockerdRuntimeDir + "/docker.sock", Kind: msb.FsEntryKindFile},
		},
	}
	sb := &userRecordingSandbox{MockSandbox: &msbtest.MockSandbox{FSValue_: fs}}

	if err := clearDockerdResidue(context.Background(), sb); err != nil {
		t.Fatalf("clearDockerdResidue: %v", err)
	}
	if diff := cmp.Diff(
		[]string{dockerdRuntimeDir + "/rootlesskit"},
		fs.RemovedDirs,
		cmpopts.EquateEmpty(),
	); diff != "" {
		t.Errorf("removed dirs = %v, want the runtime directory's subdirectory (-want +got):\n%s", fs.RemovedDirs, diff)
	}
	if diff := cmp.Diff([]string{dockerdRuntimeDir + "/docker.sock"}, fs.Removed, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("removed = %v, want the runtime directory's socket (-want +got):\n%s", fs.Removed, diff)
	}
	if len(sb.commands) != 1 || sb.users[0] != guest.RootUser {
		t.Fatalf("kill ran as %v via %v, want one root command", sb.users, sb.commands)
	}
	if !strings.Contains(sb.commands[0], "containerd") {
		t.Errorf("kill command = %q, want the helper names", sb.commands[0])
	}
}

// TestClearDockerdResidueLeavesAMissingRuntimeDirectory pins that an absent
// runtime directory is not an error. It also pins the early return: a listing
// that would fail must not be attempted for a directory that does not exist.
func TestClearDockerdResidueLeavesAMissingRuntimeDirectory(t *testing.T) {
	fs := msbtest.NewTestFS(nil)
	fs.ListErr = errors.New("list boom")
	sb := &msbtest.MockSandbox{FSValue_: fs}

	if err := clearDockerdResidue(context.Background(), sb); err != nil {
		t.Fatalf("clearDockerdResidue: %v", err)
	}
	if len(fs.RemovedDirs) != 0 {
		t.Errorf("removed dirs = %v, want none for a missing runtime directory", fs.RemovedDirs)
	}
}

// TestClearDockerdResidueReportsAFailedRemoval pins that a removal failure is
// surfaced for the caller's verbose note rather than silently leaving residue.
func TestClearDockerdResidueReportsAFailedRemoval(t *testing.T) {
	fs := msbtest.NewTestFS(map[string][]byte{dockerdRuntimeDir: nil})
	fs.Entries = map[string][]msb.FsEntry{
		dockerdRuntimeDir: {{Path: dockerdRuntimeDir + "/rootlesskit", Kind: msb.FsEntryKindDirectory}},
	}
	fs.RemoveDirErr = errors.New("remove boom")
	sb := &msbtest.MockSandbox{FSValue_: fs}

	if err := clearDockerdResidue(context.Background(), sb); !errors.Is(err, fs.RemoveDirErr) {
		t.Errorf("clearDockerdResidue = %v, want %v", err, fs.RemoveDirErr)
	}
}

// TestClearDockerdResidueReportsAFileRemovalFailure pins that a failed removal
// of a plain file is not dropped: the socket or pid file must be reported.
func TestClearDockerdResidueReportsAFileRemovalFailure(t *testing.T) {
	fs := &fileRemoveErrorFS{
		TestFS: msbtest.NewTestFS(map[string][]byte{dockerdRuntimeDir: nil}),
		err:    errors.New("remove boom"),
	}
	fs.Entries = map[string][]msb.FsEntry{
		dockerdRuntimeDir: {{Path: dockerdRuntimeDir + "/docker.sock", Kind: msb.FsEntryKindFile}},
	}
	sb := &msbtest.MockSandbox{FSValue_: fs}

	if err := clearDockerdResidue(context.Background(), sb); !errors.Is(err, fs.err) {
		t.Errorf("clearDockerdResidue = %v, want %v", err, fs.err)
	}
}

// TestClearDockerdResidueContinuesAfterAFailedRemoval pins that one entry that
// cannot be removed does not abandon the rest, matching the replaced
// `find -delete` traversal.
func TestClearDockerdResidueContinuesAfterAFailedRemoval(t *testing.T) {
	fs := msbtest.NewTestFS(map[string][]byte{dockerdRuntimeDir: nil})
	fs.Entries = map[string][]msb.FsEntry{
		dockerdRuntimeDir: {
			{Path: dockerdRuntimeDir + "/rootlesskit", Kind: msb.FsEntryKindDirectory},
			{Path: dockerdRuntimeDir + "/docker.sock", Kind: msb.FsEntryKindFile},
		},
	}
	fs.RemoveDirErr = errors.New("remove dir boom")
	sb := &msbtest.MockSandbox{FSValue_: fs}

	err := clearDockerdResidue(context.Background(), sb)
	if !errors.Is(err, fs.RemoveDirErr) {
		t.Errorf("clearDockerdResidue = %v, want %v", err, fs.RemoveDirErr)
	}
	if diff := cmp.Diff([]string{dockerdRuntimeDir + "/docker.sock"}, fs.Removed, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("removed = %v, want the entry after the failed one (-want +got):\n%s", fs.Removed, diff)
	}
}

// TestClearDockerdResidueJoinsEveryRemovalFailure pins that every failure
// reaches the caller: reporting only the first would hide independently failed
// removals from the verbose note.
func TestClearDockerdResidueJoinsEveryRemovalFailure(t *testing.T) {
	dirErr := errors.New("remove dir boom")
	fileErr := errors.New("remove file boom")
	fs := &fileRemoveErrorFS{
		TestFS: msbtest.NewTestFS(map[string][]byte{dockerdRuntimeDir: nil}),
		err:    fileErr,
	}
	fs.RemoveDirErr = dirErr
	fs.Entries = map[string][]msb.FsEntry{
		dockerdRuntimeDir: {
			{Path: dockerdRuntimeDir + "/rootlesskit", Kind: msb.FsEntryKindDirectory},
			{Path: dockerdRuntimeDir + "/docker.sock", Kind: msb.FsEntryKindFile},
		},
	}
	sb := &msbtest.MockSandbox{FSValue_: fs}

	err := clearDockerdResidue(context.Background(), sb)
	if !errors.Is(err, dirErr) || !errors.Is(err, fileErr) {
		t.Errorf("clearDockerdResidue = %v, want both %v and %v", err, dirErr, fileErr)
	}
}

// TestClearDockerdResidueReportsTheHelperKillFailure pins that a failing helper
// kill stops the cleanup with its cause (a transport error) or its output (a
// non-zero command), instead of being read as success.
func TestClearDockerdResidueReportsTheHelperKillFailure(t *testing.T) {
	killCmd := killDockerdHelpersCmd(dockerdHelperProcesses)

	t.Run("transport error", func(t *testing.T) {
		sentinel := errors.New("shell boom")
		sb := &msbtest.MockSandbox{ShellErr: sentinel, FSValue_: msbtest.NewTestFS(nil)}

		if err := clearDockerdResidue(context.Background(), sb); !errors.Is(err, sentinel) {
			t.Errorf("clearDockerdResidue = %v, want %v", err, sentinel)
		}
	})

	t.Run("command failed", func(t *testing.T) {
		sb := &msbtest.MockSandbox{
			FSValue_: msbtest.NewTestFS(nil),
			ShellOut: map[string]msb.ShellResult{
				killCmd: msbtest.NewTestResult(false, 1, "", "cannot kill", nil),
			},
		}

		err := clearDockerdResidue(context.Background(), sb)
		if err == nil || !strings.Contains(err.Error(), "kill dockerd helpers") ||
			!strings.Contains(err.Error(), "cannot kill") {
			t.Errorf("clearDockerdResidue = %v, want the kill failure and its output", err)
		}
	})

	t.Run("no result", func(t *testing.T) {
		fs := msbtest.NewTestFS(nil)
		sb := &msbtest.MockSandbox{
			FSValue_: fs,
			ShellOut: map[string]msb.ShellResult{killCmd: nil},
		}

		if err := clearDockerdResidue(context.Background(), sb); err != nil {
			t.Fatalf("a missing shell result must not fail the cleanup: %v", err)
		}
	})
}

// TestClearDockerdResidueWrapsInspectionFailures pins that a runtime directory
// that cannot be inspected or listed aborts with its cause instead of being
// read as empty.
func TestClearDockerdResidueWrapsInspectionFailures(t *testing.T) {
	t.Run("exists", func(t *testing.T) {
		sentinel := errors.New("exists boom")
		sb := &msbtest.MockSandbox{
			FSValue_: existsErrorFS{TestFS: msbtest.NewTestFS(nil), err: sentinel},
		}

		if err := clearDockerdResidue(context.Background(), sb); !errors.Is(err, sentinel) {
			t.Errorf("clearDockerdResidue = %v, want %v", err, sentinel)
		}
	})

	t.Run("list", func(t *testing.T) {
		sentinel := errors.New("list boom")
		fs := msbtest.NewTestFS(map[string][]byte{dockerdRuntimeDir: nil})
		fs.ListErr = sentinel
		sb := &msbtest.MockSandbox{FSValue_: fs}

		if err := clearDockerdResidue(context.Background(), sb); !errors.Is(err, sentinel) {
			t.Errorf("clearDockerdResidue = %v, want %v", err, sentinel)
		}
	})
}

// fileRemoveErrorFS returns err from Remove so a residue test can exercise a
// failed plain-file deletion, which TestFS models only for directories.
type fileRemoveErrorFS struct {
	*msbtest.TestFS

	err error
}

func (f fileRemoveErrorFS) Remove(context.Context, string) error {
	return f.err
}

func TestDockerdReadyTimeoutAllowsFailOver(t *testing.T) {
	// The invariant is on the production default: TestMain shortens the var, so
	// assert the default the var is initialised from.
	if dockerdReadyTimeoutDefault < 25*time.Second {
		t.Fatalf(
			"dockerdReadyTimeoutDefault=%v must exceed dockerd's 15s containerd start timeout",
			dockerdReadyTimeoutDefault,
		)
	}
	// Pin the exact value too: the "< 25s" floor alone lets a decrement or
	// increment of the literal through, and the readiness window is a contract.
	if dockerdReadyTimeoutDefault != 30*time.Second {
		t.Errorf("dockerdReadyTimeoutDefault = %s, want 30s", dockerdReadyTimeoutDefault)
	}
}

// daemonJSONSandbox returns a MockSandbox whose guest has the given
// /etc/docker/daemon.json contents (omitted when content is empty) and reports
// fuse-overlayfs as unavailable, exercising the vfs fallback.
func daemonJSONSandbox(content string) *msbtest.MockSandbox {
	return daemonJSONSandboxWithFuse(content, false)
}

// daemonJSONSandboxWithFuse returns a MockSandbox with the given daemon.json
// contents whose guest probe reports the fuse-overlayfs binary and /dev/fuse as
// available or not.
func daemonJSONSandboxWithFuse(content string, fuseAvailable bool) *msbtest.MockSandbox {
	files := map[string][]byte{}
	if content != "" {
		files[dockerdDaemonConfigPath] = []byte(content)
	}
	return &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(files),
		ShellOut: map[string]msb.ShellResult{
			fuseOverlayfsProbeCmd: msbtest.NewTestResult(fuseAvailable, 0, "", "", nil),
		},
	}
}

func newDockerdStartSandbox(content string) (*dockerdStartSandbox, *[]msbtest.MockDetachedCall) {
	files := map[string][]byte{}
	if content != "" {
		files[dockerdDaemonConfigPath] = []byte(content)
	}
	detachedCalls := &[]msbtest.MockDetachedCall{}
	mock := &msbtest.MockSandbox{
		FSValue_:          msbtest.NewTestFS(files),
		ExecDetachedCalls: detachedCalls,
	}
	return &dockerdStartSandbox{Sandbox: mock}, detachedCalls
}

func newCountingSandbox(readyCallsBeforeHealthy int) *countingSandbox {
	return &countingSandbox{
		MockSandbox:             &msbtest.MockSandbox{},
		readyCallsBeforeHealthy: readyCallsBeforeHealthy,
	}
}

// scriptedReadySandbox replays a sequence of guest-helper readiness results,
// repeating the last one after the script ends.
type scriptedReadySandbox struct {
	*msbtest.MockSandbox

	results   []msb.ShellResult
	errs      []error
	readyArgs [][]string
	calls     int
	execCalls int
	onExec    func(context.Context)
}

func (s *scriptedReadySandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == "http" {
		s.calls++
		s.readyArgs = append(s.readyArgs, slices.Clone(args))
		if s.onExec != nil {
			s.onExec(ctx)
		}
		index := s.calls - 1
		if index < len(s.errs) && s.errs[index] != nil {
			return nil, s.errs[index]
		}
		if index >= len(s.results) {
			index = len(s.results) - 1
		}
		return s.results[index], nil
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

func (s *scriptedReadySandbox) ExecDetached(
	ctx context.Context,
	cmd string,
	args []string,
	spec msb.JobSpec,
) (msb.Job, error) {
	s.execCalls++
	return s.MockSandbox.ExecDetached(ctx, cmd, args, spec)
}

// contextReadySandbox models an SDK Exec that stays blocked until its context
// ends, returning the context error rather than a helper exit code.
type contextReadySandbox struct {
	*msbtest.MockSandbox

	calls  int
	onExec func(context.Context)
}

func (s *contextReadySandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == "http" {
		s.calls++
		if s.onExec != nil {
			s.onExec(ctx)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}
