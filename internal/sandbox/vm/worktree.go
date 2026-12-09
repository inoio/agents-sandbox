package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const defaultTargetDir = mounts.WorkspaceMountPath

// resolveWorktreeBase resolves a worktree base in the host checkout. The guest
// /workspace bind is the same repository, so resolving on the host keeps git out
// of the guest. The launch directory is the process working directory: callers
// carry only the guest CWD this far, and threading the host directory through
// them would widen every SetUpSandbox/ResolveTarget call for no behavioural
// change. It is a test seam.
var resolveWorktreeBase = func(base string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return git.ResolveCommit(cwd, base)
}

// validateWorktreeBase confirms the base ref resolves among the checkout's
// existing local refs. It never fetches: the ref must already be present
// locally.
func validateWorktreeBase(base string) error {
	err := resolveWorktreeBase(base)
	if errors.Is(err, git.ErrRevisionNotFound) {
		return fmt.Errorf("base %q does not resolve locally (no fetch is performed)", base)
	}
	if err != nil {
		return fmt.Errorf("check base %q: %w", base, err)
	}
	return nil
}

// findWorktreeDir returns the first directory whose base name matches slug.
func findWorktreeDir(dirs []string, slug string) (string, bool) {
	for _, dir := range dirs {
		if filepath.Base(dir) == slug {
			return dir, true
		}
	}
	return "", false
}

// worktreeResolveDeadline is the total time the resolve step waits for a daemon
// that is still loading the project. It is this step's own bound, sized to the
// project-load window the launch waits for next, so a slow load is not retried
// beyond it. It is a test seam.
var worktreeResolveDeadline = 15 * time.Second

// worktreeResolveRetryDelay is the pause before another resolve attempt. It is a
// test seam, so a test does not spend its budget sleeping.
var worktreeResolveRetryDelay = 200 * time.Millisecond

// isTransientResolveExitCode reports whether an exit code means "the daemon is
// not ready yet" rather than "the request is wrong": curl's 7 (cannot connect),
// 22 (an HTTP error, which is what the daemon's 503 becomes), and 28 (the
// request timed out). A 4xx also lands in 22, so it spends the whole deadline
// before the deadline cause is appended to the daemon's message.
func isTransientResolveExitCode(code int) bool {
	switch code {
	case 7, 22, 28:
		return true
	default:
		return false
	}
}

// transientResolveError marks a resolve failure another attempt can recover
// from, so the retry loop can tell a daemon that is still loading apart from a
// request it will keep rejecting.
type transientResolveError struct{ err error }

func (e transientResolveError) Error() string { return e.err.Error() }

func (e transientResolveError) Unwrap() error { return e.err }

// resolveWorktreeProject resolves the launch directory to the daemon project the
// worktree routes are scoped to. An agent whose routes are global has no resolve
// command and returns the zero project without shelling out. A transient daemon
// failure is retried until worktreeResolveDeadline, because the daemon can be
// ready for its health route while it still rejects the project registration.
func resolveWorktreeProject(
	ctx context.Context, sb msb.Sandbox, provider agent.WorktreeProvider, target string,
) (agent.WorktreeProject, error) {
	command := provider.WorktreeResolveCmd(target)
	if command == "" {
		return agent.WorktreeProject{}, nil
	}
	resolveCtx, cancel := context.WithTimeout(ctx, worktreeResolveDeadline)
	defer cancel()

	var lastErr error
	for {
		if err := resolveCtx.Err(); err != nil {
			return agent.WorktreeProject{}, resolveCancellationError(target, lastErr, err)
		}
		project, err := attemptWorktreeProjectResolve(resolveCtx, sb, provider, command, target)
		if err == nil {
			return project, nil
		}
		if _, ok := errors.AsType[transientResolveError](err); !ok {
			if resolveCtx.Err() != nil && lastErr != nil {
				return agent.WorktreeProject{}, resolveCancellationError(target, lastErr, resolveCtx.Err())
			}
			return agent.WorktreeProject{}, err
		}
		lastErr = err
		select {
		case <-resolveCtx.Done():
			return agent.WorktreeProject{}, resolveCancellationError(target, lastErr, resolveCtx.Err())
		case <-time.After(worktreeResolveRetryDelay):
		}
	}
}

// resolveCancellationError reports why resolution stopped, keeping the last
// daemon failure when a retry was already under way.
func resolveCancellationError(target string, lastErr, cause error) error {
	if lastErr != nil {
		return fmt.Errorf("%w: %w", lastErr, cause)
	}
	return fmt.Errorf("resolve project for %q: %w", target, cause)
}

// attemptWorktreeProjectResolve runs the resolve command once and marks the
// failures the retry loop may run again.
func attemptWorktreeProjectResolve(
	ctx context.Context, sb msb.Sandbox, provider agent.WorktreeProvider, command, target string,
) (agent.WorktreeProject, error) {
	out, err := sb.Shell(ctx, command, msb.ExecRequest{})
	if err != nil {
		return agent.WorktreeProject{}, fmt.Errorf("resolve project for %q: %w", target, err)
	}
	if !out.Success() {
		failure := fmt.Errorf(
			"resolve project for %q failed (exit %d): %s", target, out.ExitCode(), out.Stderr(),
		)
		if isTransientResolveExitCode(out.ExitCode()) {
			return agent.WorktreeProject{}, transientResolveError{err: failure}
		}
		return agent.WorktreeProject{}, failure
	}
	project, ok := provider.WorktreeParseProject(out.Stdout())
	if !ok {
		return agent.WorktreeProject{}, fmt.Errorf("resolve project for %q returned an unexpected payload", target)
	}
	return project, nil
}

// worktreeDetachedNote is the parenthetical appended to the create message for
// agents whose daemon leaves a new worktree on a detached HEAD (v2), naming the
// recovery; it is empty for agents that keep a branch (v1). It is deliberately
// not used on reuse: a reused worktree's checkout state is unknown, so claiming
// one there would be wrong as soon as the user runs the suggested `git switch`.
func worktreeDetachedNote(a agent.Resolved) string {
	if a.DetachedWorktree == nil || !a.DetachedWorktree.WorktreeCreatesDetachedHead() {
		return ""
	}
	return " (detached HEAD; run `git switch -c <branch>` to keep your commits)"
}

// ResolveTarget returns the --dir target for attach. An empty spec → defaultDir.
// With a name → reuse an existing worktree via the provider's HTTP API when one
// already exists for that name, otherwise create a new one, and return its
// directory path. The daemon project is resolved first and threaded through the
// list and create calls. When a base is present on an existing (reused) worktree
// the base is silently ignored with a warning. When a base is present on a fresh
// create the base is validated against the launch directory (no fetch) before
// the create, so an unresolvable base aborts without creating a worktree. An
// agent without a worktree provider falls back to defaultDir. defaultDir is the
// launch directory (the guest CWD, e.g. `/workspace/<sub>`).
func ResolveTarget(
	ctx context.Context,
	a agent.Resolved,
	sb msb.Sandbox,
	spec options.WorktreeSpec,
	defaultDir string,
	ui termio.Logger,
) (string, error) {
	provider := a.Worktree
	if provider == nil {
		return defaultDir, nil
	}

	if spec.Name == "" {
		return defaultDir, nil
	}

	project, err := resolveWorktreeProject(ctx, sb, provider, defaultDir)
	if err != nil {
		return "", fmt.Errorf("worktree %q: %w", spec.Name, err)
	}

	ui.Verbosef("checking for an existing worktree %q", spec.Name)
	listOut, err := sb.Shell(ctx, provider.WorktreeListCmd(project), msb.ExecRequest{})
	if err != nil {
		return "", fmt.Errorf("list worktrees for %q: %w", spec.Name, err)
	}
	// A failed list must abort rather than fall through to create: silently
	// treating it as "no worktrees" would abandon an existing worktree for a new
	// server-suffixed one and hide a daemon route or field rename.
	if !listOut.Success() {
		return "", fmt.Errorf(
			"list worktrees for %q failed (exit %d): %s",
			spec.Name,
			listOut.ExitCode(),
			listOut.Stderr(),
		)
	}
	dirs, listOK := provider.WorktreeParseList(listOut.Stdout(), project)
	if !listOK {
		return "", fmt.Errorf("list worktrees for %q returned an unexpected payload", spec.Name)
	}
	if dir, ok := findWorktreeDir(dirs, spec.Name); ok {
		if spec.Base != "" {
			ui.Warnf("worktree %q already exists; ignoring base %q", spec.Name, spec.Base)
		}
		ui.Infof("reusing existing worktree %q: %s", spec.Name, dir)
		return dir, nil
	}

	if spec.Base != "" {
		if err = validateWorktreeBase(spec.Base); err != nil {
			return "", fmt.Errorf("worktree %q: %w", spec.Name, err)
		}
	}

	ui.Verbosef("creating worktree %q", spec.Name)
	createSpec := agent.WorktreeSpec{Name: spec.Name, Base: spec.Base}
	out, err := sb.Shell(ctx, provider.WorktreeCreateCmd(createSpec, project), msb.ExecRequest{})
	if err != nil {
		return "", fmt.Errorf("create worktree %q: %w", spec.Name, err)
	}
	if !out.Success() {
		return "", fmt.Errorf(
			"create worktree %q failed (exit %d): %s (a timed-out request may still have created it)",
			spec.Name,
			out.ExitCode(),
			out.Stderr(),
		)
	}

	dir, ok := provider.WorktreeParseDir(out.Stdout())
	if !ok {
		return "", fmt.Errorf("parse worktree response for %q", spec.Name)
	}

	ui.Infof("created worktree %q: %s%s", spec.Name, dir, worktreeDetachedNote(a))
	ui.Warnf(
		"worktree %q is registered in the host repository's git dir (\u2026/worktrees/); a host `git worktree prune` removes every guest worktree's registration at once, so don't run it while any guest worktree exists",
		spec.Name,
	)
	if filepath.Base(dir) != spec.Name {
		ui.Warnf("requested worktree name %q was already taken; the daemon created %s", spec.Name, dir)
	}
	return dir, nil
}
