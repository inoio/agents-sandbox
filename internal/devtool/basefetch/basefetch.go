// Package basefetch fetches a Git base branch into its remote-tracking ref
// with hooks disabled and resolves base refs for devtool commands.
package basefetch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Runner executes git in a repository with an explicit environment overlay.
type Runner interface {
	Run(ctx context.Context, repo string, env map[string]string, args ...string) (proc.Output, error)
}

// Resolved is the normalized base name and the full commit it resolves to.
type Resolved struct {
	Base string
	Tip  string
}

// FetchError reports a failed fetch of one remote branch.
type FetchError struct {
	Remote string
	Branch string
	Err    error
}

// Error returns the stable fetch failure message.
func (e *FetchError) Error() string {
	return fmt.Sprintf("git fetch %s %s failed", e.Remote, e.Branch)
}

// Unwrap returns the underlying Git process error.
func (e *FetchError) Unwrap() error { return e.Err }

// ResolveError reports a base name that does not resolve to a commit.
type ResolveError struct {
	Base string
	Err  error
}

// Error returns the stable resolution failure message.
//
//deadcode:ignore reason="base resolution is consumed by the stacked coverage-patch and check-base-merge devtool ports"
func (e *ResolveError) Error() string {
	return "cannot resolve base ref: " + e.Base
}

// Unwrap returns the underlying Git process error.
//
//deadcode:ignore reason="base resolution is consumed by the stacked coverage-patch and check-base-merge devtool ports"
func (e *ResolveError) Unwrap() error { return e.Err }

var (
	procRun = proc.Run
	environ = os.Environ
)

var strippedEnvironment = map[string]struct{}{
	"GIT_DIR":               {},
	"GIT_WORK_TREE":         {},
	"GIT_COMMON_DIR":        {},
	"GIT_INDEX_FILE":        {},
	"GIT_OBJECT_DIRECTORY":  {},
	"GIT_LITERAL_PATHSPECS": {},
	"GIT_NOGLOB_PATHSPECS":  {},
	"GIT_GLOB_PATHSPECS":    {},
	"GIT_ICASE_PATHSPECS":   {},
}

// Environment returns the caller's environment with inherited Git location
// and pathspec overrides removed and extra overlaid.
func Environment(extra map[string]string) []string {
	var filtered []string
	index := map[string]int{}
	for _, entry := range environ() {
		name, _, _ := strings.Cut(entry, "=")
		if _, stripped := strippedEnvironment[name]; stripped {
			continue
		}
		index[name] = len(filtered)
		filtered = append(filtered, entry)
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		value := key + "=" + extra[key]
		if position, exists := index[key]; exists {
			filtered[position] = value
			continue
		}
		filtered = append(filtered, value)
	}
	return filtered
}

type processRunner struct{}

// DefaultRunner returns the production Git runner.
func DefaultRunner() Runner { return processRunner{} }

func (processRunner) Run(
	ctx context.Context,
	repo string,
	env map[string]string,
	args ...string,
) (proc.Output, error) {
	argv := append([]string{"git", "-C", repo}, args...)
	return procRun(ctx, argv, proc.Options{
		Dir:   "",
		Env:   Environment(env),
		Stdin: nil,
		Grace: 0,
		// Keep git in the caller's process group so terminal credential
		// prompts inherit the foreground group instead of stopping on SIGTTIN.
		Interactive: true,
	})
}

// IsRepository reports whether repo is inside a Git work tree.
func IsRepository(ctx context.Context, runner Runner, repo string) bool {
	_, err := runner.Run(ctx, repo, nil, "rev-parse", "--git-dir")
	return err == nil
}

// Fetch fetches refs/heads/branch from remote into
// refs/remotes/remote/branch with repository hooks disabled and automatic
// maintenance suppressed, then returns the fully qualified tracking ref.
func Fetch(ctx context.Context, runner Runner, repo, remote, branch string) (string, error) {
	scratch, err := os.MkdirTemp("", "fetch-base-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	hooksDir := filepath.Join(scratch, "hooks")
	_ = os.Mkdir(hooksDir, 0o700)

	refspec := fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", branch, remote, branch)
	_, err = runner.Run(
		ctx,
		repo,
		nil,
		"-c",
		"core.hooksPath="+hooksDir,
		"fetch",
		"--quiet",
		"--no-auto-maintenance",
		"--",
		remote,
		refspec,
	)
	if err != nil {
		return "", &FetchError{Remote: remote, Branch: branch, Err: err}
	}
	return fmt.Sprintf("refs/remotes/%s/%s", remote, branch), nil
}

// Resolve normalizes base and resolves it to a full commit SHA, fetching its
// origin branch first unless skipFetch is set or the base names another ref.
//
//deadcode:ignore reason="base resolution is consumed by the stacked coverage-patch and check-base-merge devtool ports"
func Resolve(
	ctx context.Context,
	runner Runner,
	repo, base string,
	skipFetch bool,
) (Resolved, error) {
	normalized := normalizeBase(ctx, runner, repo, base)
	baseRef := normalized
	if !skipFetch && strings.HasPrefix(normalized, "origin/") {
		branch := strings.TrimPrefix(normalized, "origin/")
		output, err := runner.Run(
			ctx,
			repo,
			nil,
			"symbolic-ref",
			"--quiet",
			"refs/remotes/origin/"+branch,
		)
		if err == nil {
			target := strings.TrimSpace(output.Stdout)
			if targetBranch, found := strings.CutPrefix(target, "refs/remotes/origin/"); found {
				branch = targetBranch
			}
		}
		fetchedRef, fetchErr := Fetch(ctx, runner, repo, "origin", branch)
		if fetchErr != nil {
			return Resolved{Base: normalized, Tip: ""}, fetchErr
		}
		baseRef = fetchedRef
	}
	output, err := runner.Run(
		ctx,
		repo,
		nil,
		"rev-parse",
		"--verify",
		"--quiet",
		baseRef+"^{commit}",
	)
	if err != nil {
		return Resolved{Base: normalized, Tip: ""}, &ResolveError{Base: normalized, Err: err}
	}
	return Resolved{Base: normalized, Tip: strings.TrimSpace(output.Stdout)}, nil
}

//deadcode:ignore reason="base resolution is consumed by the stacked coverage-patch and check-base-merge devtool ports"
func normalizeBase(ctx context.Context, runner Runner, repo, base string) string {
	if isCommitSHA(base) || strings.HasPrefix(base, "refs/") {
		return base
	}
	if _, err := runner.Run(ctx, repo, nil, "remote", "get-url", "origin"); err != nil {
		return base
	}
	remotes, err := runner.Run(ctx, repo, nil, "remote")
	if err == nil {
		for remote := range strings.SplitSeq(remotes.Stdout, "\n") {
			if remote != "" && strings.HasPrefix(base, remote+"/") {
				return base
			}
		}
	}
	return "origin/" + base
}

//deadcode:ignore reason="base resolution is consumed by the stacked coverage-patch and check-base-merge devtool ports"
func isCommitSHA(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for i := range len(value) {
		character := value[i]
		isDigit := character >= '0' && character <= '9'
		isLower := character >= 'a' && character <= 'f'
		isUpper := character >= 'A' && character <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}
