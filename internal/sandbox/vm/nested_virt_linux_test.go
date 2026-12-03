//go:build linux

package vm

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestEnsureGuestKVMOpensTheDeviceAsRoot pins that enabling nested-virt opens
// the boot-recreated /dev/kvm to the sandbox user the way the rootless Docker
// engine opens /dev/net/tun, and that a failure is a warning, not fatal.
func TestEnsureGuestKVMOpensTheDeviceAsRoot(t *testing.T) {
	t.Run("opens the device as root", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sb := &userRecordingSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "vm"}}

		ensureGuestKVM(context.Background(), sb, &ui)

		if len(sb.commands) != 1 || sb.commands[0] != nestedVirtPrepareCmd {
			t.Fatalf("commands = %v, want [%s]", sb.commands, nestedVirtPrepareCmd)
		}
		if sb.users[0] != RootUser {
			t.Errorf("ran as %q, want %q", sb.users[0], RootUser)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("warnings = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("a shell error warns", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sb := &msbtest.MockSandbox{Name_: "vm", ShellErr: context.DeadlineExceeded}

		ensureGuestKVM(context.Background(), sb, &ui)

		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "nested virtualization") {
			t.Errorf("warnings = %v, want one naming nested virtualization", ui.WarnCalls)
		}
	})

	t.Run("a non-zero chmod warns", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sb := &msbtest.MockSandbox{
			Name_: "vm",
			ShellOut: map[string]msb.ShellResult{
				nestedVirtPrepareCmd: msbtest.NewTestResult(
					false,
					1,
					"",
					"chmod: cannot access '/dev/kvm': No such file or directory",
					nil,
				),
			},
		}

		ensureGuestKVM(context.Background(), sb, &ui)

		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "nested virtualization") {
			t.Errorf("warnings = %v, want one naming nested virtualization", ui.WarnCalls)
		}
	})
}

// TestSetUpSandboxOpensKVMOnlyWhenNestedVirtIsEnabled pins the call-site gate:
// the device step runs on a boot with nested-virt on, and not without it.
func TestSetUpSandboxOpensKVMOnlyWhenNestedVirtIsEnabled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		nested bool
		boot   VMBoot
		want   bool
	}{
		{name: "nested-virt on, a boot", nested: true, boot: VMBootStarted, want: true},
		{name: "nested-virt off, a boot", nested: false, boot: VMBootStarted, want: false},
		{name: "nested-virt on, a connected VM", nested: true, boot: VMBootConnected, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			sb := &userRecordingSandbox{
				MockSandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
			}

			if _, err := SetUpSandbox(context.Background(), testVMKey(), sb, opencodeResolved(t),
				options.RunOptions{Agent: "opencode", NestedVirt: tc.nested}, healthyOpencodeDaemon(t),
				&reprovision.ConfigFiles{}, &ui, false, tc.boot, mounts.WorkspaceMountPath); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}

			got := slices.Contains(sb.commands, nestedVirtPrepareCmd)
			if got != tc.want {
				t.Errorf("ran %s = %v, want %v (commands: %v)", nestedVirtPrepareCmd, got, tc.want, sb.commands)
			}
		})
	}
}
