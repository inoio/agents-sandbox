//go:build msb

package msb

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest/runtime"
)

// cleanupRealSandbox destroys the named sandbox with a bounded context.
func cleanupRealSandbox(t *testing.T, name string) {
	t.Helper()
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), runtime.DestroyTimeout)
	defer cleanupCancel()
	if handle, err := msbSdk.GetSandbox(cleanupCtx, name); err == nil {
		_ = handle.Destroy(cleanupCtx)
	}
}

// TestLiveEnvModifyUpdatesFutureExec proves the real runtime contract behind
// the env live path: a NoRestart Modify updates the persisted env and a later
// Shell command sees the new value.
func TestLiveEnvModifyUpdatesFutureExec(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	name := "agents-sandbox-msb-test-live-env-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	if _, err := msbSdk.CreateSandbox(
		ctx,
		name,
		msbSdk.WithImage("alpine:3.20"),
		msbSdk.WithReplace(),
		msbSdk.WithDetached(),
		msbSdk.WithIdleTimeout(runtime.TestIdleTimeout),
		msbSdk.WithEnv(map[string]string{
			"LIVE_ENV":      "old",
			"UNTOUCHED_ENV": "stay",
			"DROPPED_ENV":   "dropped",
		}),
	); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	t.Cleanup(func() { cleanupRealSandbox(t, name) })

	raw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox: %v", err)
	}
	handle, err := sandboxHandleFrom(ctx, raw)
	if err != nil {
		t.Fatalf("resolve handle: %v", err)
	}
	before, err := handle.ConfigEnv()
	if err != nil {
		t.Fatalf("ConfigEnv before modify: %v", err)
	}
	if before["LIVE_ENV"] != "old" {
		t.Fatalf("ConfigEnv before modify [LIVE_ENV] = %q, want old", before["LIVE_ENV"])
	}
	if before["UNTOUCHED_ENV"] != "stay" {
		t.Fatalf("ConfigEnv before modify [UNTOUCHED_ENV] = %q, want stay", before["UNTOUCHED_ENV"])
	}
	if before["DROPPED_ENV"] != "dropped" {
		t.Fatalf("ConfigEnv before modify [DROPPED_ENV] = %q, want dropped", before["DROPPED_ENV"])
	}

	plan, err := handle.Modify(ctx, ModifyOptions{
		Env:       map[string]string{"LIVE_ENV": "new"},
		EnvRemove: []string{"DROPPED_ENV"},
		Policy:    ModificationPolicyNoRestart,
	})
	if err != nil {
		t.Fatalf("Modify: %v", err)
	}
	if plan != nil && len(plan.Conflicts) != 0 {
		t.Fatalf("Modify conflicts = %+v, want none", plan.Conflicts)
	}

	freshRaw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox after modify: %v", err)
	}
	freshHandle, err := sandboxHandleFrom(ctx, freshRaw)
	if err != nil {
		t.Fatalf("resolve handle after modify: %v", err)
	}
	after, err := freshHandle.ConfigEnv()
	if err != nil {
		t.Fatalf("ConfigEnv after modify: %v", err)
	}
	if after["LIVE_ENV"] != "new" {
		t.Errorf("ConfigEnv after modify [LIVE_ENV] = %q, want new", after["LIVE_ENV"])
	}
	if after["UNTOUCHED_ENV"] != "stay" {
		t.Errorf("ConfigEnv after modify [UNTOUCHED_ENV] = %q, want stay", after["UNTOUCHED_ENV"])
	}
	if _, ok := after["DROPPED_ENV"]; ok {
		t.Errorf("ConfigEnv after modify still contains DROPPED_ENV: %q", after["DROPPED_ENV"])
	}

	sb, err := freshHandle.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = sb.Detach(context.Background()) }()
	result, err := sb.Shell(
		ctx,
		`printf '%s\n%s\n%s\n%s' "$LIVE_ENV" "$UNTOUCHED_ENV" "${DROPPED_ENV+set}" "$PATH"`,
		ExecRequest{},
	)
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if !result.Success() {
		t.Fatalf(
			"Shell exited %d (stderr=%q), want success",
			result.ExitCode(),
			result.Stderr(),
		)
	}
	fields := strings.Split(result.Stdout(), "\n")
	if len(fields) != 4 {
		t.Fatalf("Shell output = %q, want 4 fields (env, untouched env, dropped marker, PATH)", result.Stdout())
	}
	if fields[0] != "new" {
		t.Errorf("Shell LIVE_ENV = %q, want new", fields[0])
	}
	if fields[1] != "stay" {
		t.Errorf("Shell UNTOUCHED_ENV = %q, want stay", fields[1])
	}
	if fields[2] != "" {
		t.Errorf("Shell DROPPED_ENV marker = %q, want empty (absent)", fields[2])
	}
	if fields[3] == "" {
		t.Error("Shell PATH is empty; want the image-provided PATH to survive")
	}
}

// TestLiveEnvModifyRemovesHostKeyKeepingSecretPlaceholder proves the real
// runtime contract for an env key shared between host env and a secret: a live
// removal drops the host value from persisted spec.env while future execs keep
// the secret placeholder (and never the real secret value).
func TestLiveEnvModifyRemovesHostKeyKeepingSecretPlaceholder(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	name := "agents-sandbox-msb-test-live-env-secret-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	if _, err := msbSdk.CreateSandbox(
		ctx,
		name,
		msbSdk.WithImage("alpine:3.20"),
		msbSdk.WithReplace(),
		msbSdk.WithDetached(),
		msbSdk.WithIdleTimeout(runtime.TestIdleTimeout),
		msbSdk.WithEnv(map[string]string{
			"TOKEN": "host-value",
			"KEEP":  "1",
		}),
		msbSdk.WithSecrets(msbSdk.Secret.Env("TOKEN", "secret-value", msbSdk.SecretEnvOptions{
			Allow:               []string{"api.example.com"},
			AllowPlaceholderFor: []string{"*"},
			Placeholder:         "$CUSTOM_TOKEN_PLACEHOLDER",
		})),
	); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	t.Cleanup(func() { cleanupRealSandbox(t, name) })

	raw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox: %v", err)
	}
	handle, err := sandboxHandleFrom(ctx, raw)
	if err != nil {
		t.Fatalf("resolve handle: %v", err)
	}
	plan, err := handle.Modify(ctx, ModifyOptions{
		EnvRemove: []string{"TOKEN"},
		Policy:    ModificationPolicyNoRestart,
	})
	if err != nil {
		t.Fatalf("Modify: %v", err)
	}
	if plan != nil && len(plan.Conflicts) != 0 {
		t.Fatalf("Modify conflicts = %+v, want none", plan.Conflicts)
	}

	freshRaw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox after modify: %v", err)
	}
	freshHandle, err := sandboxHandleFrom(ctx, freshRaw)
	if err != nil {
		t.Fatalf("resolve handle after modify: %v", err)
	}
	after, err := freshHandle.ConfigEnv()
	if err != nil {
		t.Fatalf("ConfigEnv after modify: %v", err)
	}
	if _, ok := after["TOKEN"]; ok {
		t.Errorf(
			"ConfigEnv after modify still contains TOKEN = %q, want the host key removed from spec.env",
			after["TOKEN"],
		)
	}
	if after["KEEP"] != "1" {
		t.Errorf("ConfigEnv after modify [KEEP] = %q, want 1", after["KEEP"])
	}

	sb, err := freshHandle.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = sb.Detach(context.Background()) }()
	result, err := sb.Shell(
		ctx,
		`printf '%s\n%s' "$TOKEN" "$KEEP"`,
		ExecRequest{},
	)
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if !result.Success() {
		t.Fatalf(
			"Shell exited %d (stderr=%q), want success",
			result.ExitCode(),
			result.Stderr(),
		)
	}
	fields := strings.Split(result.Stdout(), "\n")
	if len(fields) != 2 {
		t.Fatalf("Shell output = %q, want 2 fields (placeholder, KEEP)", result.Stdout())
	}
	if fields[0] != "$CUSTOM_TOKEN_PLACEHOLDER" {
		t.Errorf("Shell TOKEN = %q, want the secret placeholder", fields[0])
	}
	if strings.Contains(fields[0], "secret-value") {
		t.Error("Shell TOKEN leaked the real secret value")
	}
	if fields[1] != "1" {
		t.Errorf("Shell KEEP = %q, want 1", fields[1])
	}
}

// TestRestartMountModifyPreservesSandboxAndRootDisk proves the real runtime
// contract behind the mount live path: a Restart Modify replaces/adds/removes
// mounts on the same sandbox (same ID), and the root disk survives the
// stop/start.
func TestRestartMountModifyPreservesSandboxAndRootDisk(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	name := "agents-sandbox-msb-test-live-mount-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	oldDir := t.TempDir()
	newDir := t.TempDir()
	addedDir := t.TempDir()
	removedDir := t.TempDir()
	writeHostFile(t, oldDir, "old-mount.txt", "old-content")
	writeHostFile(t, newDir, "new-mount.txt", "new-content")
	writeHostFile(t, addedDir, "added-mount.txt", "added-content")
	writeHostFile(t, removedDir, "removed-mount.txt", "removed-content")

	volumeName := "agents-sandbox-msb-test-live-mount-vol-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	volume, err := msbSdk.CreateVolume(ctx, volumeName)
	if err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), runtime.DestroyTimeout)
		defer cleanupCancel()
		_ = volume.Destroy(cleanupCtx)
	})

	raw, err := msbSdk.CreateSandbox(
		ctx,
		name,
		msbSdk.WithImage("alpine:3.20"),
		msbSdk.WithReplace(),
		msbSdk.WithDetached(),
		msbSdk.WithIdleTimeout(runtime.TestIdleTimeout),
		msbSdk.WithMounts(map[string]msbSdk.MountConfig{
			"/data":     msbSdk.Mount.Bind(oldDir, msbSdk.MountOptions{}),
			"/removed":  msbSdk.Mount.Bind(removedDir, msbSdk.MountOptions{}),
			"/home/dev": msbSdk.Mount.Named(volumeName, msbSdk.MountOptions{}),
		}),
	)
	if err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	t.Cleanup(func() { cleanupRealSandbox(t, name) })

	handle, err := sandboxHandleFrom(ctx, raw)
	if err != nil {
		t.Fatalf("resolve handle: %v", err)
	}
	originalID := handle.ID()
	if originalID == "" {
		t.Fatal("sandbox ID is empty")
	}

	sentinel, err := raw.Exec(
		ctx,
		"sh",
		[]string{"-c", "mkdir -p /persist && printf 'root-sentinel' > /persist/sentinel && sync"},
		msbSdk.WithExecUser("root"),
	)
	if err != nil {
		t.Fatalf("write root-disk sentinel: %v", err)
	}
	if !sentinel.Success() {
		t.Fatalf(
			"write root-disk sentinel exited %d: %s",
			sentinel.ExitCode(),
			sentinel.Stderr(),
		)
	}
	homeSentinel, err := raw.Exec(
		ctx,
		"sh",
		[]string{"-c", "mkdir -p /home/dev && printf 'home-sentinel' > /home/dev/sentinel && sync"},
		msbSdk.WithExecUser("root"),
	)
	if err != nil {
		t.Fatalf("write home-volume sentinel: %v", err)
	}
	if !homeSentinel.Success() {
		t.Fatalf(
			"write home-volume sentinel exited %d: %s",
			homeSentinel.ExitCode(),
			homeSentinel.Stderr(),
		)
	}

	plan, err := handle.Modify(ctx, ModifyOptions{
		Mounts: map[string]MountConfig{
			"/data":  Mount.Bind(newDir, MountOptions{}),
			"/added": Mount.Bind(addedDir, MountOptions{}),
		},
		MountsRemove: []string{"/removed"},
		Policy:       ModificationPolicyRestart,
	})
	if err != nil {
		t.Fatalf("Modify: %v", err)
	}
	if plan != nil && len(plan.Conflicts) != 0 {
		t.Fatalf("Modify conflicts = %+v, want none", plan.Conflicts)
	}

	freshRaw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox after modify: %v", err)
	}
	freshHandle, err := sandboxHandleFrom(ctx, freshRaw)
	if err != nil {
		t.Fatalf("resolve handle after modify: %v", err)
	}
	if got := freshHandle.ID(); got != originalID {
		t.Errorf("sandbox ID after modify = %q, want the original %q", got, originalID)
	}

	liveMounts, err := freshHandle.ConfigMounts()
	if err != nil {
		t.Fatalf("ConfigMounts after modify: %v", err)
	}
	if _, ok := liveMounts["/removed"]; ok {
		t.Error("ConfigMounts still contains /removed after Modify")
	}
	if got := liveMounts["/data"].Bind; got != newDir {
		t.Errorf("ConfigMounts /data bind = %q, want %q", got, newDir)
	}
	if got := liveMounts["/added"].Bind; got != addedDir {
		t.Errorf("ConfigMounts /added bind = %q, want %q", got, addedDir)
	}
	assertMountRuntimeDefaults(t, liveMounts, "/data")

	sb, err := freshHandle.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect after modify: %v", err)
	}
	defer func() { _ = sb.Detach(context.Background()) }()

	if got := shellOutput(t, ctx, sb, "cat /data/new-mount.txt"); got != "new-content" {
		t.Errorf("new mount content = %q, want new-content", got)
	}
	if got := shellOutput(t, ctx, sb, "cat /added/added-mount.txt"); got != "added-content" {
		t.Errorf("added mount content = %q, want added-content", got)
	}
	if exists := shellSucceeds(t, ctx, sb, "test ! -e /data/old-mount.txt"); !exists {
		t.Error("old /data mount content is still visible after the replacement")
	}
	if exists := shellSucceeds(t, ctx, sb, "test ! -e /removed/removed-mount.txt"); !exists {
		t.Error("removed /removed mount content is still visible after Modify")
	}
	survived, err := sb.Exec(ctx, "cat", []string{"/persist/sentinel"}, ExecRequest{User: "root"})
	if err != nil {
		t.Fatalf("read root-disk sentinel: %v", err)
	}
	if !survived.Success() || survived.Stdout() != "root-sentinel" {
		t.Errorf(
			"root-disk sentinel = %q (success=%v, exit=%d, stderr=%q), want root-sentinel",
			survived.Stdout(),
			survived.Success(),
			survived.ExitCode(),
			survived.Stderr(),
		)
	}
	homeSurvived, err := sb.Exec(ctx, "cat", []string{"/home/dev/sentinel"}, ExecRequest{User: "root"})
	if err != nil {
		t.Fatalf("read home-volume sentinel: %v", err)
	}
	if !homeSurvived.Success() || homeSurvived.Stdout() != "home-sentinel" {
		t.Errorf(
			"home-volume sentinel = %q (success=%v, exit=%d, stderr=%q), want home-sentinel",
			homeSurvived.Stdout(),
			homeSurvived.Success(),
			homeSurvived.ExitCode(),
			homeSurvived.Stderr(),
		)
	}
}

// TestLiveModifyRefusalLeavesSandboxUnchanged proves the real runtime refusal
// path the launcher's recreate/defer fallback handles: an invalid modification
// comes back as an error or plan conflict before mutation, and the sandbox's
// persisted env and future exec environment stay unchanged.
func TestLiveModifyRefusalLeavesSandboxUnchanged(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	name := "agents-sandbox-msb-test-live-refusal-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	if _, err := msbSdk.CreateSandbox(
		ctx,
		name,
		msbSdk.WithImage("alpine:3.20"),
		msbSdk.WithReplace(),
		msbSdk.WithDetached(),
		msbSdk.WithIdleTimeout(runtime.TestIdleTimeout),
		msbSdk.WithEnv(map[string]string{"PROBE": "keep"}),
	); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	t.Cleanup(func() { cleanupRealSandbox(t, name) })

	raw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox: %v", err)
	}
	handle, err := sandboxHandleFrom(ctx, raw)
	if err != nil {
		t.Fatalf("resolve handle: %v", err)
	}
	plan, err := handle.Modify(ctx, ModifyOptions{
		MountsRemove: []string{"/home/dev"},
		Policy:       ModificationPolicyRestart,
	})
	if err == nil && (plan == nil || len(plan.Conflicts) == 0) {
		t.Fatalf(
			"Modify removing the sandbox-owned home mount was accepted (plan=%+v), want an error or conflict",
			plan,
		)
	}

	freshRaw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox after refusal: %v", err)
	}
	freshHandle, err := sandboxHandleFrom(ctx, freshRaw)
	if err != nil {
		t.Fatalf("resolve handle after refusal: %v", err)
	}
	after, err := freshHandle.ConfigEnv()
	if err != nil {
		t.Fatalf("ConfigEnv after refusal: %v", err)
	}
	if after["PROBE"] != "keep" {
		t.Errorf("ConfigEnv after refusal [PROBE] = %q, want keep", after["PROBE"])
	}
	sb, err := freshHandle.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect after refusal: %v", err)
	}
	defer func() { _ = sb.Detach(context.Background()) }()
	if got := shellOutput(t, ctx, sb, `printf '%s' "$PROBE"`); got != "keep" {
		t.Errorf("Shell PROBE after refusal = %q, want keep", got)
	}
}

func assertMountRuntimeDefaults(t *testing.T, liveMounts map[string]MountConfig, target string) {
	t.Helper()
	mount, ok := liveMounts[target]
	if !ok {
		t.Errorf("ConfigMounts missing %s", target)
		return
	}
	if mount.StatVirtualization != StatVirtualizationStrict {
		t.Errorf(
			"ConfigMounts %s stat virtualization = %q, want %q",
			target,
			mount.StatVirtualization,
			StatVirtualizationStrict,
		)
	}
	if mount.HostPermissions != HostPermissionsPrivate {
		t.Errorf(
			"ConfigMounts %s host permissions = %q, want %q",
			target,
			mount.HostPermissions,
			HostPermissionsPrivate,
		)
	}
}

func writeHostFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write host marker %s: %v", name, err)
	}
}

func shellOutput(t *testing.T, ctx context.Context, sb Sandbox, command string) string {
	t.Helper()
	result, err := sb.Shell(ctx, command, ExecRequest{})
	if err != nil {
		t.Fatalf("Shell(%q): %v", command, err)
	}
	if !result.Success() {
		t.Fatalf("Shell(%q) exited %d: %s", command, result.ExitCode(), result.Stderr())
	}
	return result.Stdout()
}

func shellSucceeds(t *testing.T, ctx context.Context, sb Sandbox, command string) bool {
	t.Helper()
	result, err := sb.Shell(ctx, command, ExecRequest{})
	if err != nil {
		t.Fatalf("Shell(%q): %v", command, err)
	}
	return result.Success()
}
