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

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest/runtime"
)

// TestRealClientFileRoundTrip drives realSandbox.FS's transfer methods against a
// real sandbox: a host file copied in reads back, a nested guest destination's
// parent is created by the caller (CopyFromHost itself does not), and a file
// copied out matches the original.
func TestRealClientFileRoundTrip(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	client := realMsbClient{}
	name := "agents-sandbox-msb-cp-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), runtime.DestroyTimeout)
		defer cleanupCancel()
		if handle, err := client.GetSandbox(cleanupCtx, name); err == nil {
			_ = handle.Destroy(cleanupCtx, LifecycleOptions{})
		}
	})

	sb, err := client.CreateSandbox(ctx, name, SandboxSpec{
		Image:       "alpine:3.20",
		Detached:    true,
		IdleTimeout: runtime.TestIdleTimeout,
	})
	if err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	fs := sb.FS()

	hostIn := filepath.Join(t.TempDir(), "payload.txt")
	want := []byte("round-trip payload\n")
	if err := os.WriteFile(hostIn, want, 0o644); err != nil {
		t.Fatalf("write host input: %v", err)
	}
	if err := fs.Mkdir(ctx, "/tmp/cp-test/nested"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := fs.CopyFromHost(ctx, hostIn, "/tmp/cp-test/nested/payload.txt"); err != nil {
		t.Fatalf("CopyFromHost: %v", err)
	}
	got, err := fs.ReadString(ctx, "/tmp/cp-test/nested/payload.txt")
	if err != nil || got != string(want) {
		t.Fatalf("ReadString after CopyFromHost = (%q, %v), want %q", got, err, want)
	}

	hostOut := filepath.Join(t.TempDir(), "out.txt")
	if err := fs.CopyToHost(ctx, "/tmp/cp-test/nested/payload.txt", hostOut); err != nil {
		t.Fatalf("CopyToHost: %v", err)
	}
	roundTripped, err := os.ReadFile(hostOut)
	if err != nil || string(roundTripped) != string(want) {
		t.Fatalf("round-tripped host file = (%q, %v), want %q", roundTripped, err, want)
	}
}

// TestRealClientReadsTheGuestMountTable covers what provisioning relies on to
// keep out of bind mounts: the transfer API reads /proc/mounts, whose size is
// reported as zero, and it names a mount below another one.
func TestRealClientReadsTheGuestMountTable(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	client := realMsbClient{}
	name := "agents-sandbox-msb-mounts-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), runtime.DestroyTimeout)
		defer cleanupCancel()
		if handle, err := client.GetSandbox(cleanupCtx, name); err == nil {
			_ = handle.Destroy(cleanupCtx, LifecycleOptions{})
		}
	})

	sb, err := client.CreateSandbox(ctx, name, SandboxSpec{
		Image:       "alpine:3.20",
		Detached:    true,
		IdleTimeout: runtime.TestIdleTimeout,
		Mounts: map[string]MountConfig{
			"/home/dev/.config/open code": {Kind: MountKindBind, Bind: t.TempDir()},
		},
	})
	if err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	mounts, err := sb.FS().ReadString(ctx, "/proc/mounts")
	if err != nil || !strings.Contains(mounts, ` /home/dev/.config/open\040code `) {
		t.Fatalf("ReadString(/proc/mounts) = (%q, %v), want the bind mount", mounts, err)
	}
	if exists, err := sb.FS().Exists(ctx, "/proc/mounts"); err != nil || !exists {
		t.Fatalf("Exists(/proc/mounts) = (%v, %v), want true", exists, err)
	}
}
