package vm

import (
	"context"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// nestedVirtPrepareCmd opens the KVM device to the sandbox user. The guest is
// Linux on every host platform: a Linux host exposes VMX/SVM and Apple Silicon
// uses libkrun on Hypervisor.framework to expose EL2, and in both cases the
// guest's own kernel creates /dev/kvm as 0600 root:root on every boot. The
// in-VM runtime opens the device as the sandbox user, and the microsandbox
// guest agent opens only /dev/fuse and /dev/net/tun to non-root users, so the
// launcher opens /dev/kvm itself.
const nestedVirtPrepareCmd = "chmod 0666 /dev/kvm"

// ensureGuestKVM opens the guest KVM device to the sandbox user when nested
// virtualization is enabled. A missing device or a failed chmod is a warning:
// creation already failed if the host cannot nest, and an agent may not use KVM.
func ensureGuestKVM(ctx context.Context, sb msb.Sandbox, ui termio.Logger) {
	out, err := sb.Shell(ctx, nestedVirtPrepareCmd, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		ui.Warnf("could not open /dev/kvm for nested virtualization: %v", err)
		return
	}
	if !out.Success() {
		ui.Warnf("could not open /dev/kvm for nested virtualization: %s", strings.TrimSpace(out.Stderr()+out.Stdout()))
	}
}
