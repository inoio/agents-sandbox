package vm

import (
	"context"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestEnsureGuestKVMOpensTheDeviceAsRoot pins that enabling nested-virt opens
// the boot-recreated /dev/kvm to the sandbox user the way the rootless Docker
// engine opens /dev/net/tun, on every host platform (the command runs in the
// Linux guest), and that a failure is a warning, not fatal.
func TestEnsureGuestKVMOpensTheDeviceAsRoot(t *testing.T) {
	t.Run("opens the device as root", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sb := &userRecordingSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "vm"}}

		ensureGuestKVM(context.Background(), sb, &ui)

		if len(sb.commands) != 1 || sb.commands[0] != nestedVirtPrepareCmd {
			t.Fatalf("commands = %v, want [%s]", sb.commands, nestedVirtPrepareCmd)
		}
		if sb.users[0] != guest.RootUser {
			t.Errorf("ran as %q, want %q", sb.users[0], guest.RootUser)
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
