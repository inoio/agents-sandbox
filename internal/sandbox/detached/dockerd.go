package detached

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	dockerdBinaryCheckCmd = "command -v dockerd >/dev/null 2>&1"

	// dockerdBinary is the engine executable whose presence enables Docker in
	// the VM.
	dockerdBinary = "dockerd"
	// dockerdRootlessBinary is the rootless entrypoint the engine is launched
	// through as a runtime-owned detached job: it starts rootlesskit, which runs
	// dockerd as dev inside dev's own user namespace.
	dockerdRootlessBinary   = "dockerd-rootless.sh"
	dockerdRootlessCheckCmd = "command -v " + dockerdRootlessBinary + " >/dev/null 2>&1"

	// dockerdRuntimeDir is the engine's XDG_RUNTIME_DIR: it holds the socket,
	// rootlesskit's state, and pid files. It is a fixed dev-owned path because
	// the guest has no logind to provide /run/user/<uid>, and dev's uid is the
	// base image's choice.
	dockerdRuntimeDir = "/run/agents-sandbox/docker"
	// dockerdDataRoot keeps the engine data on the VM root disk, with the same
	// lifecycle as the rootful /var/lib/docker it replaces, instead of the
	// rootless default under the home volume.
	dockerdDataRoot = "/var/lib/agents-sandbox/docker"
	// dockerdDefaultSocket is where clients look when DOCKER_HOST is unset; it
	// links to the rootless socket so they need no configuration.
	dockerdDefaultSocket = guest.DockerSocketPath

	// dockerdReadyURL is the Docker API readiness endpoint queried over the
	// default Unix socket. The host name is only the Host header; the helper
	// dials the socket, never the network.
	dockerdReadyURL = "http://localhost/_ping"
	// dockerdReadyProbeTimeout bounds one dockerd reuse pre-check request so an
	// unresponsive daemon times out and retries within the readiness window. A
	// fresh-start readiness probe instead budgets each request to the configured
	// window, so a slow but working engine can answer before setup fails.
	dockerdReadyProbeTimeout = 2 * time.Second

	// dockerdTunCheckCmd verifies the rootless engine's networking device before
	// the helper prepares its directories and default socket. It needs no device
	// setup: the runtime's guest agent sets /dev/net/tun and /dev/fuse to 0666
	// on every boot, and opening either grants nothing without the capability in
	// a user namespace dev owns.
	dockerdTunCheckCmd = "[ -c /dev/net/tun ] || " +
		"{ echo 'error: /dev/net/tun is missing; the rootless engine needs it for container networking' >&2; exit 1; }"

	// dockerdDaemonConfigPath is the image's dockerd configuration file. The
	// rootless engine would read ~/.config/docker/daemon.json instead, so the
	// launcher names this file explicitly when it exists, and never forces a
	// directive both in the file and on the command line, which dockerd
	// rejects.
	dockerdDaemonConfigPath = "/etc/docker/daemon.json"
	vfsStorageDriver        = "vfs"

	// fuseOverlayfsStorageDriver is the copy-on-write driver the launcher
	// prefers when the guest provides it. The kernel rejects overlay2 here (an
	// overlay upper on the guest overlay, or on virtiofs), but fuse-overlayfs
	// merges in userspace and exposes its own FUSE mount, so neither
	// restriction applies. The tarball's dockerd compiles the driver in.
	fuseOverlayfsStorageDriver = "fuse-overlayfs"

	// fuseOverlayfsProbeCmd reports whether the runner image provides the
	// fuse-overlayfs binary and a /dev/fuse the engine can use. It runs as dev,
	// the user the rootless engine runs as.
	fuseOverlayfsProbeCmd = "command -v fuse-overlayfs >/dev/null 2>&1 && " +
		"[ -c /dev/fuse ] && [ -r /dev/fuse ] && [ -w /dev/fuse ]"
)

// dockerdHelperProcesses are the helper processes a killed engine job can leave
// behind. Killing the job tears down rootlesskit and dockerd, but not these, so
// they are cleared explicitly before a restart.
var dockerdHelperProcesses = []string{"containerd", "slirp4netns"}

// killDockerdHelpersCmd kills the named processes using only the shell. It
// replaces pkill, which a custom base need not provide: the loop reads each
// process's exact name from /proc and uses the shell's kill builtin.
func killDockerdHelpersCmd(names []string) string {
	return "for comm in /proc/[0-9]*/comm; do " +
		"read -r name < \"$comm\" 2>/dev/null || continue; " +
		"case \"$name\" in " + strings.Join(names, "|") + ") " +
		"pid=${comm#/proc/}; kill -KILL \"${pid%%/*}\" 2>/dev/null || true ;; esac; " +
		"done"
}

// The readiness window must exceed dockerd's 15s containerd start timeout, so a
// restart has time to come up before the poll gives up.
const (
	dockerdReadyTimeoutDefault = 30 * time.Second
	dockerdPollIntervalDefault = time.Second
)

var (
	dockerdReadyTimeout = dockerdReadyTimeoutDefault
	dockerdPollInterval = dockerdPollIntervalDefault
)

// dockerdArgs builds the rootless engine's arguments and returns the storage
// driver it selected: fuse-overlayfs when usable, vfs otherwise (the
// microsandbox filesystem cannot back overlay2). The image's daemon.json, when
// present, is the engine's configuration, and a launcher flag is dropped when
// the file sets the same key, because dockerd refuses a directive set both
// ways. Any other driver in daemon.json is an error.
func dockerdArgs(ctx context.Context, sb msb.Sandbox) ([]string, string, error) {
	config, err := readGuestDaemonConfig(ctx, sb)
	if err != nil {
		return nil, "", err
	}
	var args []string
	if config.present {
		args = append(args, "--config-file", dockerdDaemonConfigPath)
	}
	if config.dataRoot == "" {
		args = append(args, "--data-root="+dockerdDataRoot)
	}
	driver := config.storageDriver
	if driver == "" {
		driver = defaultGuestStorageDriver(ctx, sb)
		args = append(args, "--storage-driver="+driver)
	}
	switch driver {
	case fuseOverlayfsStorageDriver, vfsStorageDriver:
	default:
		return nil, "", fmt.Errorf(
			"%s sets storage-driver=%q, but the microsandbox filesystem supports only %q or %q; "+
				"remove the storage-driver entry or set it to one of them",
			dockerdDaemonConfigPath, driver, fuseOverlayfsStorageDriver, vfsStorageDriver,
		)
	}
	return args, driver, nil
}

// defaultGuestStorageDriver returns the driver to request when the image's
// daemon.json sets none: fuse-overlayfs, whose copy-on-write layers cut both
// build time and data-root disk use, when the guest provides the binary and a
// usable /dev/fuse, and vfs otherwise.
func defaultGuestStorageDriver(ctx context.Context, sb msb.Sandbox) string {
	if guestSupportsFuseOverlayfs(ctx, sb) {
		return fuseOverlayfsStorageDriver
	}
	return vfsStorageDriver
}

// guestSupportsFuseOverlayfs probes the guest for the fuse-overlayfs binary and
// a usable /dev/fuse. A probe failure is treated as unsupported so a transport
// hiccup falls back to vfs rather than failing the VM start.
func guestSupportsFuseOverlayfs(ctx context.Context, sb msb.Sandbox) bool {
	out, err := sb.Shell(ctx, fuseOverlayfsProbeCmd, msb.ExecRequest{User: guest.DefaultUser})
	if err != nil {
		return false
	}
	return out.Success()
}

// guestDaemonConfig is what the launcher needs from the image's daemon.json:
// whether the file exists, and the launcher-owned directives it already sets
// ("" when unset).
type guestDaemonConfig struct {
	present       bool
	storageDriver string
	dataRoot      string
}

// readGuestDaemonConfig reads the image's daemon.json. An absent file, or one
// that is not parseable as JSON, sets no directive; dockerd reports the parse
// error itself. A directive that is set but not a string is an error, since
// dockerd could not read it either.
func readGuestDaemonConfig(ctx context.Context, sb msb.Sandbox) (guestDaemonConfig, error) {
	exists, err := sb.FS().Exists(ctx, dockerdDaemonConfigPath)
	if err != nil {
		return guestDaemonConfig{}, fmt.Errorf("inspect %s: %w", dockerdDaemonConfigPath, err)
	}
	if !exists {
		return guestDaemonConfig{}, nil
	}
	raw, err := sb.FS().Read(ctx, dockerdDaemonConfigPath)
	if err != nil {
		return guestDaemonConfig{}, fmt.Errorf("read %s: %w", dockerdDaemonConfigPath, err)
	}
	var directives map[string]json.RawMessage
	// json.Unmarshal pre-validates the whole document before decoding into the
	// map, and a map of RawMessage cannot raise a type error, so an unparseable
	// document always leaves directives empty, which the lookups below read as
	// unset. dockerd reports the parse error itself.
	_ = json.Unmarshal(raw, &directives)
	storageDriver, err := stringDirective(directives, "storage-driver")
	if err != nil {
		return guestDaemonConfig{}, err
	}
	dataRoot, err := stringDirective(directives, "data-root")
	if err != nil {
		return guestDaemonConfig{}, err
	}
	return guestDaemonConfig{present: true, storageDriver: storageDriver, dataRoot: dataRoot}, nil
}

// stringDirective returns a string directive from daemon.json, or "" when it is
// absent or null.
func stringDirective(directives map[string]json.RawMessage, key string) (string, error) {
	rawValue, ok := directives[key]
	if !ok {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(rawValue, &value); err != nil {
		return "", fmt.Errorf("%s has a non-string %s value", dockerdDaemonConfigPath, key)
	}
	return value, nil
}

// StartDockerdIfPresent starts the Docker engine inside the VM, rootless as
// dev, as a runtime-owned detached job if the docker image is in use, or does
// nothing otherwise. It returns whether the image contains dockerd, plus any
// startup error: an absent binary is (false, nil), while a binary present in an
// image whose startup or readiness fails is (true, err). It is safe to call on
// every VM bootstrap because it checks for the dockerd binary and handles the
// case where the engine is already running. An image with dockerd but without
// the rootless entrypoint predates the rootless engine and must be rebuilt; the
// launcher never falls back to a root-equivalent engine. The launch/readiness
// sequence is the shared ensureDetachedService recipe. readyTimeout overrides
// the readiness window (docker-ready-timeout); zero uses
// dockerdReadyTimeoutDefault.
func StartDockerdIfPresent(
	ctx context.Context,
	sb msb.Sandbox,
	ui termio.Logger,
	readyTimeout time.Duration,
) (bool, error) {
	out, checkErr := sb.Shell(ctx, dockerdBinaryCheckCmd, msb.ExecRequest{User: guest.RootUser})
	if checkErr != nil {
		return false, fmt.Errorf("while checking dockerd binary: %w", checkErr)
	}
	if !out.Success() {
		ui.Verbosef("/usr/bin/dockerd not present, skipping Docker startup")
		return false, nil
	}

	resolvedTimeout := resolvedReadyTimeout(readyTimeout, dockerdReadyTimeout)
	err := ensureDetachedService(ctx, sb, ui, detachedService{
		helper: dockerdHelper(),
		probe: func(probeCtx context.Context) (bool, string) {
			return probeDockerdReady(probeCtx, sb, resolvedTimeout)
		},
		preCheckProbe: func(probeCtx context.Context) (bool, string, error) {
			return probeDockerdReadyForReuse(probeCtx, sb, resolvedTimeout, dockerdPollInterval)
		},
		onUnhealthy: func(detail string) {
			ui.Verbosef("dockerd not ready: %s", detail)
		},
		label:      dockerdBinary,
		startLabel: dockerdBinary,
		launchArgs: func(launchCtx context.Context) ([]string, string, error) {
			if err := prepareRootlessDockerd(launchCtx, sb); err != nil {
				return nil, "", err
			}
			args, driver, err := dockerdArgs(launchCtx, sb)
			if err != nil {
				return nil, "", err
			}
			return args, fmt.Sprintf("starting rootless dockerd with %s storage driver", driver), nil
		},
		execUser: guest.DefaultUser,
		env:      map[string]string{"XDG_RUNTIME_DIR": dockerdRuntimeDir},
		// Killing the engine job does not necessarily clear its helper
		// processes and runtime state, so clear the residue before the fresh
		// launch. Best-effort: a failure is reported and the readiness probe
		// decides.
		cleanup: func(cleanupCtx context.Context) error {
			return cleanDockerdResidue(cleanupCtx, sb)
		},
		timeout:            resolvedTimeout,
		pollInterval:       dockerdPollInterval,
		alreadyHealthyNote: "using already running dockerd",
		readyNote:          "dockerd is ready",
		closeNote:          "closing dockerd job handle failed: %v",
		cleanupNote:        "dockerd residue cleanup failed (continuing): %v",
	})
	return true, err
}

// dockerdReadyRequest is the Docker API readiness probe: GET /_ping over the
// default Docker Unix socket, with any non-2xx response treated as unhealthy.
func dockerdReadyRequest(timeout time.Duration) guest.HTTPRequest {
	return guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            dockerdReadyURL,
		Header:         nil,
		Body:           nil,
		Timeout:        timeout,
		FailOnStatus:   true,
		Include:        false,
		JSONArrayCount: false,
		UnixSocket:     dockerdDefaultSocket,
	}
}

// probeDockerdReady reports whether the Docker API answers its readiness
// endpoint within timeout. A missing socket or unresponsive daemon is unhealthy
// with a diagnostic detail, never a fatal error.
func probeDockerdReady(
	ctx context.Context,
	sb msb.Sandbox,
	timeout time.Duration,
) (bool, string) {
	_, err := guesthelper.Do(ctx, sb, dockerdReadyRequest(timeout))
	return classifyDockerdProbe(err)
}

// probeDockerdReadyForReuse is the idempotency pre-check: the short per-probe
// bound means one timeout can be transient, so retry timed-out probes within
// the readiness window. A connection or HTTP-status failure confirms the
// engine is not serving and lets the caller replace it. Persistent timeouts
// and a probe cut off by the readiness deadline stay inconclusive and refuse
// the pre-check with an error, so a consistently slow engine is left running
// instead of being stopped and replaced; caller cancellation returns its
// context error. A retained VM whose guest helper predates --unix-socket is
// refused with recreation guidance rather than treated as unhealthy, so a
// working engine is never stopped.
func probeDockerdReadyForReuse(
	ctx context.Context,
	sb msb.Sandbox,
	timeout, pollInterval time.Duration,
) (bool, string, error) {
	deadline := time.Now().Add(timeout)
	readyCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var detail string
	for {
		if !time.Now().Before(deadline) {
			return false, detail, dockerdReuseInconclusiveError(timeout, detail)
		}
		_, err := guesthelper.Do(readyCtx, sb, dockerdReadyRequest(dockerdReadyProbeTimeout))
		if errors.Is(err, guesthelper.ErrUsage) {
			return false, "", fmt.Errorf(
				"project VM's guest helper lacks Unix-socket probe support; "+
					"recreate the VM to adopt the current runner image: %w", err,
			)
		}
		if err == nil {
			return true, "", nil
		}
		_, detail = classifyDockerdProbe(err)
		if ctx.Err() != nil || readyCtx.Err() != nil {
			return false, detail, dockerdReuseInterruptionError(ctx, timeout, detail)
		}
		if !errors.Is(err, guesthelper.ErrTimeout) {
			return false, detail, nil
		}
		select {
		case <-readyCtx.Done():
			return false, detail, dockerdReuseInterruptionError(ctx, timeout, detail)
		case <-time.After(pollInterval):
		}
	}
}

// dockerdReuseInterruptionError returns the caller's context error when the
// caller canceled, otherwise the inconclusive readiness-window refusal.
func dockerdReuseInterruptionError(ctx context.Context, timeout time.Duration, detail string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return dockerdReuseInconclusiveError(timeout, detail)
}

// dockerdReuseInconclusiveError reports that the reuse pre-check window expired
// with only timeouts, which cannot confirm the running engine is unhealthy.
func dockerdReuseInconclusiveError(timeout time.Duration, detail string) error {
	if detail == "" {
		return fmt.Errorf(
			"dockerd readiness probe timed out within %s; leaving the running engine untouched",
			timeout,
		)
	}
	return fmt.Errorf(
		"dockerd readiness probe timed out within %s; leaving the running engine untouched: %s",
		timeout,
		detail,
	)
}

// classifyDockerdProbe turns a Docker API probe error into the readiness
// outcome.
func classifyDockerdProbe(err error) (bool, string) {
	if err != nil {
		return false, fmt.Sprintf("dockerd readiness probe failed: %v", err)
	}
	return true, ""
}

// cleanDockerdResidue is a test seam for the best-effort cleanup before a
// restart.
var cleanDockerdResidue = clearDockerdResidue

// clearDockerdResidue removes what a killed engine job can leave behind: its
// helper processes and the runtime directory's sockets, pid files, and state.
// It keeps the directory itself, which launch preparation already created with
// the engine user's ownership and mode.
func clearDockerdResidue(ctx context.Context, sb msb.Sandbox) error {
	out, err := sb.Shell(ctx, killDockerdHelpersCmd(dockerdHelperProcesses), msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		return err
	}
	if out != nil && !out.Success() {
		return fmt.Errorf("kill dockerd helpers: %s", strings.TrimSpace(out.Stderr()))
	}
	fs := sb.FS()
	exists, err := fs.Exists(ctx, dockerdRuntimeDir)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	entries, err := fs.List(ctx, dockerdRuntimeDir)
	if err != nil {
		return err
	}
	// Clear every entry, as the replaced `find -delete` traversal did: one
	// stubborn socket or directory must not leave the rest of the runtime
	// state for the replacement engine.
	var removeErrs []error
	for _, entry := range entries {
		if entry.Kind == msb.FsEntryKindDirectory {
			err = fs.RemoveDir(ctx, entry.Path)
		} else {
			err = fs.Remove(ctx, entry.Path)
		}
		if err != nil {
			removeErrs = append(removeErrs, err)
		}
	}
	return errors.Join(removeErrs...)
}

// prepareRootlessDockerd verifies the image carries the rootless entrypoint and
// performs the root-side setup the rootless engine needs before each launch.
func prepareRootlessDockerd(ctx context.Context, sb msb.Sandbox) error {
	out, err := sb.Shell(ctx, dockerdRootlessCheckCmd, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		return fmt.Errorf("while checking %s: %w", dockerdRootlessBinary, err)
	}
	if !out.Success() {
		return fmt.Errorf(
			"the runner image has dockerd but not %s, so it predates the rootless Docker engine; "+
				"rebuild it with --rebuild",
			dockerdRootlessBinary,
		)
	}
	out, err = sb.Shell(ctx, dockerdTunCheckCmd, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		return fmt.Errorf("prepare the rootless Docker engine: %w", err)
	}
	if !out.Success() {
		return fmt.Errorf("prepare the rootless Docker engine: %s", strings.TrimSpace(out.Stderr()+out.Stdout()))
	}
	if err := guesthelper.MkdirAll(ctx, sb, dockerdRuntimeDir, dockerdDataRoot); err != nil {
		return fmt.Errorf("prepare the rootless Docker engine: %w", err)
	}
	owner := guest.DefaultUser + ":" + guest.DefaultUser
	if err := guesthelper.Chown(ctx, sb, owner, dockerdRuntimeDir, dockerdDataRoot); err != nil {
		return fmt.Errorf("prepare the rootless Docker engine: %w", err)
	}
	if err := guesthelper.Chmod(ctx, sb, 0o700, dockerdRuntimeDir); err != nil {
		return fmt.Errorf("prepare the rootless Docker engine: %w", err)
	}
	if err := guesthelper.SymlinkReplace(
		ctx,
		sb,
		dockerdRuntimeDir+"/docker.sock",
		dockerdDefaultSocket,
	); err != nil {
		return fmt.Errorf("prepare the rootless Docker engine: %w", err)
	}
	return nil
}
