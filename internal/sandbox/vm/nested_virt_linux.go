//go:build linux

package vm

import (
	"context"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// nestedVirtPrepareCmd opens the KVM device to the sandbox user. microsandbox
// creates /dev/kvm as 0600 root:root on every boot, and the in-VM runtime opens
// it as the sandbox user, so it is opened the way the rootless Docker engine's
// /dev/net/tun and /dev/fuse are (dockerdRootlessPrepareCmd).
const nestedVirtPrepareCmd = "chmod 0666 /dev/kvm"

// ensureGuestKVM opens the guest KVM device to the sandbox user when nested
// virtualization is enabled. A missing device or a failed chmod is a warning:
// creation already failed if the host cannot nest, and an agent may not use KVM.
func ensureGuestKVM(ctx context.Context, sb msb.Sandbox, ui termio.Logger) {
	out, err := sb.Shell(ctx, nestedVirtPrepareCmd, msb.ExecRequest{User: RootUser})
	if err != nil {
		ui.Warnf("could not open /dev/kvm for nested virtualization: %v", err)
		return
	}
	if !out.Success() {
		ui.Warnf("could not open /dev/kvm for nested virtualization: %s", strings.TrimSpace(out.Stderr()+out.Stdout()))
	}
}
