package vm

import (
	"context"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// stopOrKillProjectVM is the shared implementation for StopProjectVM and KillProjectVM.
// action is "stop" or "kill", actionVerb is used in user-facing messages.
//
// Outside a dry run it holds the key's project-VM lock, taken without waiting,
// across the lookup and the stop, kill or removal: a VM being created or
// started elsewhere holds the lock and fails the command with a retry hint
// instead of being acted on mid-start. The flock auto-releases when its holder
// exits, so the contention is always transient.
func stopOrKillProjectVM(
	ctx context.Context,
	remove bool,
	dryRun bool,
	ui termio.UI,
	k state.Key,
	action, actionVerb string,
	client msb.Client,
	stopFn func(msb.SandboxHandle, context.Context) error,
) error {
	name := ProjectVMName(k)

	if !dryRun {
		release, lockErr := lockProjectVM(k, name, false, false)
		if lockErr != nil {
			return lockErr
		}
		defer release()
	}

	handle, found, err := FindProjectVM(ctx, client, k)
	if err != nil {
		return err
	}
	if !found {
		ui.Infof("no project VM found: %s", name)
		return nil
	}
	name = handle.Name()

	pastTense := action + "ed"
	if action == "stop" {
		pastTense = "stopped"
	}

	status := handle.Status()
	if msb.IsSandboxInactive(status) {
		ui.Infof("project VM already %s: %s", pastTense, name)
		if !remove {
			return nil
		}
		if dryRun {
			ui.Infof("dry-run: Would remove persisted state of %s project VM: %s", pastTense, name)
			return nil
		}
		removePersistedState(ctx, handle, ui, name)
		return nil
	}
	if !msb.IsSandboxActive(status) {
		return fmt.Errorf("cannot %s sandbox %q with unexpected status %q", action, name, status)
	}
	if status == msb.SandboxStatusPaused {
		return fmt.Errorf("cannot %s paused sandbox %q: resume is not supported", action, name)
	}

	if dryRun {
		reportControlDryRun(ui, action, name, remove)
		return nil
	}

	spin := ui.Spinnerf("%s project VM", actionVerb)
	if err := stopFn(handle, ctx); err != nil {
		spin.StopError(err)
		return fmt.Errorf("%s sandbox %q: %w", action, name, err)
	}
	spin.Stop()
	ui.Infof("%s project VM: %s", pastTense, name)

	if remove {
		removePersistedState(ctx, handle, ui, name)
	}
	return nil
}

// reportControlDryRun prints what a dry-run stop or kill would do.
func reportControlDryRun(ui termio.UI, action, name string, remove bool) {
	actionWord := "Would stop"
	if action == "kill" {
		actionWord = "Would kill"
	}
	if remove {
		ui.Infof("dry-run: %s project VM: %s (also would remove persisted state)", actionWord, name)
		return
	}
	ui.Infof("dry-run: %s project VM: %s", actionWord, name)
}

// removePersistedState deletes a sandbox's persisted state, warning rather than
// failing the command when the removal does not succeed.
func removePersistedState(ctx context.Context, handle msb.SandboxHandle, ui termio.Logger, name string) {
	if err := handle.Remove(ctx); err != nil {
		ui.Warnf("failed to remove sandbox state: %v", err)
		return
	}
	ui.Verbosef("persisted state removed: %s", name)
}

// StopProjectVM gracefully stops the project VM for the current directory and
// agent. If remove is true, it also removes the VM's persisted state; an
// inactive VM is not stopped, only removed. mclient is resolved at the command
// boundary and threaded, never read from the process global here.
func StopProjectVM(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	mclient msb.Client,
	remove, dryRun bool,
	ui termio.UI,
	agentName string,
) error {
	a, ok := agent.Lookup(agentName)
	if !ok {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return err
	}
	adoption, err := AdoptLegacyIdentity(ctx, paths, mclient, identity, a.Name(), !dryRun, ui)
	if err != nil {
		return err
	}
	k := state.Key{Slug: adoption.Slug, Agent: a.Name()}
	return stopOrKillProjectVM(ctx, remove, dryRun, ui, k, "stop", "Stopping", mclient,
		func(h msb.SandboxHandle, c context.Context) error {
			// Bounded: the stop runs under the project-VM lock, which kill needs.
			return h.Stop(c, msb.LifecycleOptions{Timeout: options.SandboxStopTimeout})
		})
}

// KillProjectVM force-kills the project VM for the current directory and agent.
// If remove is true, it also removes the VM's persisted state; an inactive VM
// is not killed, only removed. mclient is resolved at the command boundary and
// threaded, never read from the process global here.
func KillProjectVM(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	mclient msb.Client,
	remove, dryRun bool,
	ui termio.UI,
	agentName string,
) error {
	a, ok := agent.Lookup(agentName)
	if !ok {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return err
	}
	adoption, err := AdoptLegacyIdentity(ctx, paths, mclient, identity, a.Name(), !dryRun, ui)
	if err != nil {
		return err
	}
	k := state.Key{Slug: adoption.Slug, Agent: a.Name()}
	return stopOrKillProjectVM(ctx, remove, dryRun, ui, k, "kill", "Force-killing", mclient,
		func(h msb.SandboxHandle, c context.Context) error { return h.Kill(c, msb.LifecycleOptions{}) })
}
