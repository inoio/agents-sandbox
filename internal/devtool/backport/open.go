package backport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/release"
)

const gitCleanupTimeout = 5 * time.Second

// OpenOptions are the resolved inputs for porting one pull request.
type OpenOptions struct {
	Repo          string
	ReleaseBranch string
	BranchPrefix  string
	TrackerIssue  string
}

// RunOpenContext ports one merged pull request onto the newest release line,
// opens the backport pull request, threads cancellation through its gh calls,
// and returns the script-compatible exit status.
func RunOpenContext(
	ctx context.Context,
	options OpenOptions,
	pullRequest int,
	stdout, stderr io.Writer,
) int {
	resolvedRepo, err := filepath.EvalSymlinks(options.Repo)
	if err != nil || !git.IsRepositoryContext(ctx, gitRunner, resolvedRepo) {
		fmt.Fprintf(stderr, "open-backport-pr: not a git repository: %s\n", options.Repo)
		return 1
	}
	options.Repo = resolvedRepo
	releaseName, status := resolveOpenRelease(ctx, options, stderr)
	if status != 0 {
		return status
	}
	line := strings.TrimPrefix(releaseName, "release/")
	mergeOID, status := resolveMergeOID(ctx, pullRequest, stderr)
	if status != 0 {
		return status
	}
	commits, err := git.LogHashesContext(
		ctx, gitRunner, options.Repo, mergeOID+"^1.."+mergeOID,
	)
	if err != nil {
		writeGitFailure(stderr, err)
		return proc.ExitStatus(err)
	}
	if len(commits) == 0 {
		fmt.Fprintf(stderr, "open-backport-pr: PR #%d has no commits to port\n", pullRequest)
		return 1
	}
	portable, status := selectPortableCommits(
		ctx, options.Repo, commits, releaseName, stdout, stderr,
	)
	if status != 0 {
		return status
	}
	if len(portable) == 0 {
		fmt.Fprintf(
			stdout,
			"open-backport-pr: PR #%d is already fully ported onto %s; nothing to do\n",
			pullRequest, releaseName,
		)
		return 3
	}
	backportBranch := BranchName(options.BranchPrefix, pullRequest, line)
	subjects, status := cherryPickCommits(
		ctx, options.Repo, portable, releaseName, backportBranch, stdout, stderr,
	)
	if status != 0 {
		return status
	}
	if len(subjects) == 0 {
		fmt.Fprintf(
			stdout,
			"open-backport-pr: PR #%d is already fully ported onto %s; nothing to do\n",
			pullRequest, releaseName,
		)
		return 3
	}
	if _, status := runGit(ctx, options.Repo, stderr, "push", "-u", "origin", backportBranch); status != 0 {
		return status
	}
	body := PullRequestBody(subjects, pullRequest, options.TrackerIssue)
	url, err := ghRunner.Run(ctx,
		"pr", "create", "--base", releaseName, "--head", backportBranch,
		"--title", PullRequestTitle(pullRequest, line), "--body", body,
	)
	if err != nil {
		return writeGHFailure(stderr, err)
	}
	fmt.Fprintf(stdout, "open-backport-pr: %s\n", url)

	backportNumber := BackportNumber(url)
	if backportNumber == "" {
		return 0
	}
	return renameFragments(ctx, options, pullRequest, backportNumber, line, backportBranch, stderr)
}

func resolveOpenRelease(ctx context.Context, options OpenOptions, stderr io.Writer) (string, int) {
	if options.ReleaseBranch != "" {
		return options.ReleaseBranch, 0
	}
	output, err := gitRunner.Run(
		ctx,
		options.Repo,
		"for-each-ref",
		"--format=%(refname)",
		"refs/heads/release/*",
		"refs/remotes/origin/release/*",
	)
	if err != nil {
		writeGitFailure(stderr, err)
		return "", proc.ExitStatus(err)
	}
	branch, found := release.LatestBranchFromOutput(output)
	if !found {
		fmt.Fprintln(stderr, "open-backport-pr: no release branch to port onto")
		return "", 1
	}
	return branch.Name, 0
}

func resolveMergeOID(ctx context.Context, pullRequest int, stderr io.Writer) (string, int) {
	output, err := ghRunner.Run(ctx,
		"pr", "view", strconv.Itoa(pullRequest),
		"--json", "mergeCommit", "-q", ".mergeCommit.oid",
	)
	if err != nil {
		return "", writeGHFailure(stderr, err)
	}
	mergeOID := strings.TrimSpace(output)
	if mergeOID == "" || mergeOID == "null" {
		fmt.Fprintf(stderr, "open-backport-pr: PR #%d has no merge commit (unknown or unmerged)\n", pullRequest)
		return "", 1
	}
	return mergeOID, 0
}

func selectPortableCommits(
	ctx context.Context,
	repo string,
	commits []string,
	releaseName string,
	stdout, stderr io.Writer,
) ([]string, int) {
	if _, status := runGit(ctx, repo, stderr, "fetch", "origin", releaseName); status != 0 {
		return nil, status
	}
	branchIDs, err := git.PatchIDsContext(ctx, gitRunner, repo, "origin/"+releaseName)
	if err != nil {
		writeGitFailure(stderr, err)
		return nil, proc.ExitStatus(err)
	}
	var portable []string
	for _, sha := range commits {
		patchID, err := git.PatchIDContext(ctx, gitRunner, repo, sha)
		if err != nil {
			writeGitFailure(stderr, err)
			return nil, proc.ExitStatus(err)
		}
		if patchID == "" {
			fmt.Fprintf(stdout, "open-backport-pr: skipping %s (empty commit; nothing to port)\n", sha)
			continue
		}
		if _, landed := branchIDs[patchID]; landed {
			continue
		}
		portable = append(portable, sha)
	}
	return portable, 0
}

func cherryPickCommits(
	ctx context.Context,
	repo string,
	portable []string,
	releaseName, backportBranch string,
	stdout, stderr io.Writer,
) ([]string, int) {
	if _, status := runGit(
		ctx, repo, stderr, "checkout", "-b", backportBranch, "origin/"+releaseName,
	); status != 0 {
		return nil, status
	}
	var subjects []string
	for _, sha := range portable {
		output, err := gitRunner.Run(ctx, repo, "cherry-pick", "-x", sha)
		if err != nil {
			cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), gitCleanupTimeout)
			_, _ = gitRunner.Run(cleanupCtx, repo, "cherry-pick", "--abort")
			cancelCleanup()
			if ctxErr := ctx.Err(); ctxErr != nil {
				fmt.Fprintf(stderr, "open-backport-pr: %v\n", ctxErr)
				return nil, 1
			}
			combined := output + proc.Stderr(err)
			if strings.Contains(strings.ToLower(combined), "is now empty") {
				fmt.Fprintf(
					stdout,
					"open-backport-pr: skipping %s (cherry pick is now empty; nothing to port)\n",
					sha,
				)
				continue
			}
			fmt.Fprintf(
				stderr,
				"open-backport-pr: cherry-pick of %s onto %s conflicts; nothing was pushed. Port it by hand and rerun.\n",
				sha,
				releaseName,
			)
			return nil, 1
		}
		subject, status := runGit(ctx, repo, stderr, "log", "-1", "--format=%s", sha)
		if status != 0 {
			return nil, status
		}
		subjects = append(subjects, subject)
	}
	if len(subjects) == 0 {
		if _, status := runGit(ctx, repo, stderr, "checkout", "--quiet", "-"); status != 0 {
			return nil, status
		}
		// gomutants:disable-next-line INTEGER_DECREMENT reason="runGit returns 0 or at least 1, and on 0 the early return is (nil, 0), the same empty result as the fall-through"
		if _, status := runGit(ctx, repo, stderr, "branch", "-D", backportBranch); status != 0 {
			return nil, status
		}
	}
	return subjects, 0
}

func runGit(ctx context.Context, repo string, stderr io.Writer, args ...string) (string, int) {
	output, err := gitRunner.Run(ctx, repo, args...)
	if err != nil {
		writeGitFailure(stderr, err)
		return "", proc.ExitStatus(err)
	}
	return output, 0
}

func renameFragments(
	ctx context.Context,
	options OpenOptions,
	pullRequest int,
	backportNumber, line, backportBranch string,
	stderr io.Writer,
) int {
	entries, err := readDir(filepath.Join(options.Repo, "changelog.d"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(
			stderr,
			"open-backport-pr: could not read the changelog fragments for #%d; the PR is open but unrenamed\n",
			pullRequest,
		)
		return 4
	}
	prefix := fmt.Sprintf("%d.", pullRequest)
	var fragmentNames []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".md") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			fmt.Fprintf(
				stderr,
				"open-backport-pr: refusing non-regular changelog fragment %s for #%d; the PR is open but unrenamed\n",
				name,
				pullRequest,
			)
			return 4
		}
		fragmentNames = append(fragmentNames, name)
	}
	renamed := false
	for _, fragmentName := range fragmentNames {
		suffix := strings.TrimPrefix(fragmentName, prefix)
		destination := fmt.Sprintf("%s.%s", backportNumber, suffix)
		if _, status := runGit(
			ctx,
			options.Repo,
			stderr,
			"mv",
			"changelog.d/"+fragmentName,
			"changelog.d/"+destination,
		); status != 0 {
			return status
		}
		if status := appendBackportNote(options.Repo, destination, pullRequest, line, stderr); status != 0 {
			return status
		}
		renamed = true
	}
	if !renamed {
		return 0
	}
	if _, status := runGit(ctx, options.Repo, stderr, "add", "changelog.d"); status != 0 {
		return status
	}
	if _, status := runGit(
		ctx,
		options.Repo,
		stderr,
		"commit", "-q", "-m", "chore(changelog): name the backported fragment for this PR",
	); status != 0 {
		fmt.Fprintf(
			stderr,
			"open-backport-pr: could not commit the renamed fragment for #%d; the PR is open but unrenamed\n",
			pullRequest,
		)
		return 4
	}
	if _, status := runGit(ctx, options.Repo, stderr, "push", "origin", backportBranch); status != 0 {
		fmt.Fprintf(
			stderr,
			"open-backport-pr: could not push the renamed fragment for #%d; the PR is open but unrenamed\n",
			pullRequest,
		)
		return 4
	}
	return 0
}

var (
	readDir          = os.ReadDir
	openFragmentFile = func(path string) (io.WriteCloser, error) {
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="os.OpenFile ignores the mode argument without O_CREATE, so its value is unobservable"
		return os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	}
)

func appendBackportNote(repo, destination string, pullRequest int, line string, stderr io.Writer) int {
	path := filepath.Join(repo, "changelog.d", destination)
	info, statErr := os.Lstat(path)
	if statErr == nil && info.Mode().IsRegular() {
		file, err := openFragmentFile(path)
		if err == nil {
			_, writeErr := fmt.Fprintln(file, BackportNote(pullRequest, line))
			closeErr := file.Close()
			if writeErr == nil && closeErr == nil {
				return 0
			}
		}
	}
	fmt.Fprintf(
		stderr,
		"open-backport-pr: could not write the renamed fragment for #%d; the PR is open but unrenamed\n",
		pullRequest,
	)
	return 4
}
