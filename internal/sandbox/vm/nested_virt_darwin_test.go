//go:build darwin

package vm

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestEnsureGuestKVMIsANoOpOnDarwin pins that nesting on Apple Silicon uses
// Hypervisor.framework and runs no in-guest device command.
func TestEnsureGuestKVMIsANoOpOnDarwin(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{Name_: "vm", ShellCalls: &[]string{}}

	ensureGuestKVM(context.Background(), sb, &ui)

	if len(*sb.ShellCalls) != 0 {
		t.Errorf("shell calls = %v, want none on darwin", *sb.ShellCalls)
	}
}
