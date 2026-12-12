//go:build msb

package msb

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest/runtime"
)

// TestRealClientNestedVirtOpensGuestKVM pins the agentd contract the launcher
// relies on after retiring its own chmod: a nested-virt sandbox gets a
// /dev/kvm node that a non-root guest user can open.
func TestRealClientNestedVirtOpensGuestKVM(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	client := &realMsbClient{}
	ctx := context.Background()
	name := "agents-sandbox-msb-nested-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	created, err := client.CreateSandbox(ctx, name, SandboxSpec{
		Image:      "alpine:3.20",
		CPUs:       1,
		MemoryMiB:  512,
		NestedVirt: true,
	})
	if err != nil {
		t.Fatalf("CreateSandbox(%q) with nested-virt error = %v", name, err)
	}
	t.Cleanup(func() { _ = created.Destroy(context.Background(), LifecycleOptions{}) })

	present, err := created.Shell(ctx, "test -e /dev/kvm", ExecRequest{})
	if err != nil {
		t.Fatalf("Shell(test -e /dev/kvm) error = %v", err)
	}
	if !present.Success() {
		t.Fatalf(
			"CreateSandbox with nested-virt succeeded but the guest has no /dev/kvm; an unsupported host must fail the create",
		)
	}

	mode, err := created.Shell(ctx, "stat -c '%a %u %g' /dev/kvm", ExecRequest{})
	if err != nil {
		t.Fatalf("Shell(stat /dev/kvm) error = %v", err)
	}
	if got := strings.TrimSpace(mode.Stdout()); got != "666 0 0" {
		t.Fatalf("/dev/kvm mode/owner = %q, want %q (microsandbox runtime %s)", got, "666 0 0", runtime.Version())
	}

	opened, err := created.Shell(ctx, "exec 3<>/dev/kvm", ExecRequest{User: "nobody"})
	if err != nil {
		t.Fatalf("Shell(open /dev/kvm as nobody) error = %v", err)
	}
	if !opened.Success() {
		t.Fatalf(
			"non-root /dev/kvm open failed: exit=%d stderr=%q (microsandbox runtime %s)",
			opened.ExitCode(), opened.Stderr(), runtime.Version(),
		)
	}
}
