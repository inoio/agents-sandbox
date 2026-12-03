//go:build darwin

package vm

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ensureGuestKVM is a no-op on Apple Silicon, where nesting uses
// Hypervisor.framework and there is no in-guest device to open.
func ensureGuestKVM(_ context.Context, _ msb.Sandbox, _ termio.Logger) {}
