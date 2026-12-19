//go:build msb

package msb

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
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
		msbSdk.WithEnv(map[string]string{"LIVE_ENV": "old"}),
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

	plan, err := handle.Modify(ctx, ModifyOptions{
		Env:    map[string]string{"LIVE_ENV": "new"},
		Policy: ModificationPolicyNoRestart,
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

	sb, err := freshHandle.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = sb.Detach(context.Background()) }()
	result, err := sb.Shell(ctx, `printf '%s' "$LIVE_ENV"`, ExecRequest{})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if !result.Success() || result.Stdout() != "new" {
		t.Errorf(
			"Shell LIVE_ENV = %q (success=%v, exit=%d, stderr=%q), want new",
			result.Stdout(),
			result.Success(),
			result.ExitCode(),
			result.Stderr(),
		)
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

	raw, err := msbSdk.CreateSandbox(
		ctx,
		name,
		msbSdk.WithImage("alpine:3.20"),
		msbSdk.WithReplace(),
		msbSdk.WithDetached(),
		msbSdk.WithIdleTimeout(runtime.TestIdleTimeout),
		msbSdk.WithMounts(map[string]msbSdk.MountConfig{
			"/data":    msbSdk.Mount.Bind(oldDir, msbSdk.MountOptions{}),
			"/removed": msbSdk.Mount.Bind(removedDir, msbSdk.MountOptions{}),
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
