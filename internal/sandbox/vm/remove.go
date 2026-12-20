package vm

import (
	"context"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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

// removeVMKey derives the state key whose project-VM lock serializes the
// removal of the named project VM. The sandbox's labels are authoritative: a
// prefix-free name that begins with a legacy prefix is ambiguous to parse, and
// the startup path locks the key its labels name, so the removal must lock the
// same key. SandboxIdentity already falls back to the name parse when the
// labels carry no slug, which is unambiguous for a legacy name and for a
// prefix-free name without one. ok is false for a task sandbox or a name that
// resolves to no slug: neither is a project VM.
func removeVMKey(name string, labels map[string]string) (state.Key, bool) {
	identity := naming.SandboxIdentity(name, labels)
	if identity.Task || identity.Slug == "" {
		return state.Key{}, false
	}
	return state.Key{Slug: identity.Slug, Agent: identity.Agent}, true
}

// RemoveUI is the surface RemoveSandbox needs: the confirmation prompter and
// the logger for the verbose destroy notes.
type RemoveUI interface {
	termio.Confirmer
	termio.Logger
}

// handleLabels reads a sandbox's labels. readErr is non-nil when the config
// read failed, and the caller decides whether the name heuristic is a safe
// fallback for that. A successful read with no config or no labels yields a
// nil map: the pre-label shape the name heuristic exists for.
func handleLabels(handle msb.SandboxHandle) (map[string]string, error) {
	cfg, err := handle.Config()
	if err != nil {
		return nil, err
	}
	var labels map[string]string
	if cfg != nil {
		labels = cfg.Labels
	}
	return labels, nil
}

// RemoveSandbox removes a project VM by name, or a task sandbox when force is
// set. It refuses a VM that is not stopped unless force is set, confirms before
// mutating, and leaves the persisted project state intact so the next run
// reuses the recorded home volume. A task sandbox is removable only with force:
// it is the leftover of a prefill, copy, or edit whose run never cleaned it up,
// so a maintenance sweep is its only remover and the project-preserving default
// does not apply to it.
//
// A project VM's destroy happens under the VM key's project-VM lock, taken
// after the confirmation: without force it is taken without waiting, so a VM
// being created or started elsewhere fails the removal, and with force the
// removal waits for the lock. The key comes from the sandbox's labels — the
// same key the startup path locks — falling back to the name parse for a
// sandbox without labels. A name whose legacy-prefix and whole-name parses
// disagree could lock a key the startup path never locks, so a config read
// that fails for such a name refuses the removal instead of guessing. Under
// the lock the VM's status is read again — the confirmation prompt can outlast
// any earlier check — and a VM that started by then is refused unless force.
// One that vanished is already gone. The stop and the removal go through the
// handle the earlier read resolved, whose identity-bearing operations refuse a
// same-name replacement instead of acting on the stranger's VM.
func RemoveSandbox(ctx context.Context, name string, force bool, ui RemoveUI) error {
	if err := removalRefusal(name, force); err != nil {
		return err
	}
	handle, err := msb.Get().GetSandbox(ctx, name)
	if err != nil {
		return fmt.Errorf("remove sandbox %q: %w", name, err)
	}
	labels, cfgErr := handleLabels(handle)
	if cfgErr != nil && naming.LegacyNameParseIsAmbiguous(name) {
		return fmt.Errorf(
			"cannot read sandbox %q's labels and its name does not pin down its project key; retry, or remove it through the msb CLI",
			name,
		)
	}
	key, isVM := removeVMKey(name, labels)
	if !isVM {
		if !naming.SandboxIdentity(name, labels).Task {
			return fmt.Errorf("%q is not an agents-sandbox project VM", name)
		}
		if !force {
			return fmt.Errorf("%q is a task sandbox; pass --force to remove it", name)
		}
		return removeTaskSandbox(ctx, handle, name, ui)
	}
	return destroyProjectVMUnderItsLock(ctx, handle, key, name, force, ui)
}

// destroyProjectVMUnderItsLock runs the confirmed project-VM removal: it stops
// a running VM under --force, takes the key's project-VM lock, re-reads the
// VM's status under it and removes through the resolved handle.
func destroyProjectVMUnderItsLock(
	ctx context.Context,
	handle msb.SandboxHandle,
	key state.Key,
	name string,
	force bool,
	ui RemoveUI,
) error {
	stopped := msb.IsSandboxInactive(handle.Status())
	if !stopped && !force {
		return fmt.Errorf("sandbox %q is not stopped; stop it first or pass --force", name)
	}
	err := termio.ConfirmAction(ui, fmt.Sprintf("Remove sandbox %q?", name))
	if err != nil {
		return err
	}

	release, err := lockProjectVM(key, name, force, true)
	if err != nil {
		return err
	}
	defer release()

	current, err := msb.Get().GetSandbox(ctx, name)
	if msb.IsNotFound(err) {
		ui.Verbosef("sandbox %s was already removed", name)
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove sandbox %q: %w", name, err)
	}
	if current.ID() != handle.ID() {
		return errors.New(replacedRemovalRefusal(name))
	}
	if !force && !msb.IsSandboxInactive(current.Status()) {
		return fmt.Errorf(
			"sandbox %q started while the removal was being confirmed; stop it first or pass --force",
			name,
		)
	}
	if !msb.IsSandboxInactive(current.Status()) {
		// Bounded: a VM that ignores the shutdown must not pin the lock.
		if err := handle.Stop(ctx, msb.LifecycleOptions{Timeout: options.SandboxStopTimeout}); err != nil {
			if msb.IsReplaced(err) {
				return fmt.Errorf("%s: %w", replacedRemovalRefusal(name), err)
			}
			return fmt.Errorf("stop sandbox %q: %w", name, err)
		}
	}
	if err := handle.Remove(ctx); err != nil {
		if msb.IsReplaced(err) {
			return fmt.Errorf("%s: %w", replacedRemovalRefusal(name), err)
		}
		return fmt.Errorf("remove sandbox %q: %w", name, err)
	}
	return nil
}

// replacedRemovalRefusal is the refusal for a name that now refers to a sandbox
// the user did not confirm.
func replacedRemovalRefusal(name string) string {
	return fmt.Sprintf(
		"sandbox %q was replaced by a different sandbox while the removal was being confirmed; it was left in place",
		name,
	)
}

// removeTaskSandbox removes a task sandbox the name or the labels classified as
// one. It takes no project-VM lock — a task holds no project state the lock
// serializes — and follows the maintenance-sweep shape: confirm, stop a
// running sandbox, remove.
func removeTaskSandbox(ctx context.Context, handle msb.SandboxHandle, name string, ui termio.Confirmer) error {
	if err := termio.ConfirmAction(ui, fmt.Sprintf("Remove sandbox %q?", name)); err != nil {
		return err
	}
	if !msb.IsSandboxInactive(handle.Status()) {
		if err := handle.Stop(ctx, msb.LifecycleOptions{}); err != nil {
			return fmt.Errorf("stop sandbox %q: %w", name, err)
		}
	}
	if err := handle.Remove(ctx); err != nil {
		return fmt.Errorf("remove sandbox %q: %w", name, err)
	}
	return nil
}
