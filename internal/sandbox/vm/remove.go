package vm

import (
	"context"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// isProjectVMName reports whether name is a project VM under either scheme: a
// prefixed legacy name, or a name that parses to a key and is not a task
// sandbox.
func isProjectVMName(name string) bool {
	if naming.IsLegacyProjectSandbox(name) {
		return true
	}
	info := naming.ParseVMName(name)
	return info.Slug != "" && !info.Task
}

// isTaskSandboxName reports whether name is in the task shape: a legacy task
// prefix, or a project body with a trailing counter. Like isProjectVMName it
// classifies the name rather than proving the artifact's ownership.
func isTaskSandboxName(name string) bool {
	return naming.ParseVMName(name).Task
}

// removalRefusal reports why RemoveSandbox may not destroy name, or nil when it
// may: a project VM always, a task sandbox only with force, and a name in neither
// shape never. It classifies the name, not the artifact, so a name that also
// spells a volume or an image is accepted when it parses as a project VM; the
// runtime lookup, which finds no sandbox under such a name, is what keeps it
// safe.
func removalRefusal(name string, force bool) error {
	if isProjectVMName(name) {
		return nil
	}
	if !isTaskSandboxName(name) {
		return fmt.Errorf("%q is not an agents-sandbox project VM", name)
	}
	if !force {
		return fmt.Errorf("%q is a task sandbox; pass --force to remove it", name)
	}
	return nil
}

// RemoveSandbox removes a project VM by name, or a task sandbox when force is
// set. It refuses a VM that is not stopped unless force is set, confirms before
// mutating, and leaves the persisted project state intact so the next run reuses
// the recorded home volume. A forced removal stops the VM after the confirmation
// succeeds, immediately before removing. A task sandbox is removable only with
// force: it is the leftover of a prefill, copy, or edit whose run never cleaned it
// up, so a maintenance sweep is its only remover and the project-preserving
// default does not apply to it.
func RemoveSandbox(ctx context.Context, name string, force bool, ui termio.Prompter) error {
	if err := removalRefusal(name, force); err != nil {
		return err
	}
	handle, err := msb.Get().GetSandbox(ctx, name)
	if err != nil {
		return fmt.Errorf("remove sandbox %q: %w", name, err)
	}
	stopped := msb.IsSandboxInactive(handle.Status())
	if !stopped && !force {
		return fmt.Errorf("sandbox %q is not stopped; stop it first or pass --force", name)
	}
	if err := termio.ConfirmAction(ui, fmt.Sprintf("Remove sandbox %q?", name)); err != nil {
		return err
	}
	if !stopped {
		if err := handle.Stop(ctx, msb.LifecycleOptions{}); err != nil {
			return fmt.Errorf("stop sandbox %q: %w", name, err)
		}
	}
	if err := handle.Remove(ctx); err != nil {
		return fmt.Errorf("remove sandbox %q: %w", name, err)
	}
	return nil
}
