package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestResolveCommitFromTheRepositoryRoot(t *testing.T) {
	root := testutil.InitRepo(t)

	require.NoError(t, ResolveCommit(root, "main"))
}

func TestResolveCommitFromASubdirectory(t *testing.T) {
	root := testutil.InitRepo(t)
	sub := filepath.Join(root, "nested")
	require.NoError(t, os.MkdirAll(sub, 0o755))

	require.NoError(t, ResolveCommit(sub, "main"))
}

// TestResolveCommitResolvesTheCurrentBranchUpstream pins that the bare upstream
// shorthand maps through the branch's remote: the tracked branch is release,
// which has no local ref, so only refs/remotes/origin/release can satisfy it.
func TestResolveCommitResolvesTheCurrentBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	configureUpstream(t, repo, "main", "origin", plumbing.NewBranchReferenceName("release"))
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "release"), head.Hash())

	require.NoError(t, ResolveCommit(root, "@{u}"))
	require.NoError(t, ResolveCommit(root, "@{upstream}"))
	require.NoError(t, ResolveCommit(root, "main@{u}"))
}

func TestResolveCommitResolvesANamedBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	setReference(t, repo, plumbing.NewBranchReferenceName("topic"), head.Hash())
	configureUpstream(t, repo, "topic", "origin", plumbing.NewBranchReferenceName("release"))
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "release"), head.Hash())

	require.NoError(t, ResolveCommit(root, "topic@{u}"))
	require.NoError(t, ResolveCommit(root, "refs/heads/topic@{u}"))
}

func TestResolveCommitReportsANamedBranchWithoutUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	setReference(t, repo, plumbing.NewBranchReferenceName("topic"), requireHead(t, repo).Hash())

	require.ErrorIs(t, ResolveCommit(root, "topic@{u}"), ErrRevisionNotFound)
	require.ErrorIs(t, ResolveCommit(root, "main@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsANonBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	setReference(t, repo, plumbing.NewTagReferenceName("v1"), requireHead(t, repo).Hash())

	require.ErrorIs(t, ResolveCommit(root, "v1@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitResolvesALocalBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	configureUpstream(t, repo, "main", ".", plumbing.NewBranchReferenceName("main"))

	require.NoError(t, ResolveCommit(root, "@{u}"))
}

func TestResolveCommitResolvesARemappedRemoteUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	configureUpstreamWithFetch(
		t, repo, "main", "origin", plumbing.NewBranchReferenceName("release"),
		"+refs/heads/*:refs/remotes/company/*",
	)
	setReference(t, repo, plumbing.NewRemoteReferenceName("company", "release"), head.Hash())

	require.NoError(t, ResolveCommit(root, "@{u}"))
}

func TestResolveCommitReportsAMissingUpstreamTrackingRef(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	configureUpstream(t, repo, "main", "origin", plumbing.NewBranchReferenceName("release"))

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsABareUpstreamOnADetachedHead(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, head.Hash())))

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsABareUpstreamWithoutConfiguration(t *testing.T) {
	root := testutil.InitRepo(t)

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitResolvesHeadReflogDepths(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	initial := requireHead(t, repo).Hash()
	second := commitFile(t, root, repo, "second.txt")

	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, initial, "commit (initial): initial"),
		reflogLine(initial, second, "commit: second"),
	)

	resolved, err := resolveRevision(repo, "@{1}")
	require.NoError(t, err)
	require.Equal(t, initial.String(), resolved)
	require.NoError(t, ResolveCommit(root, "@{0}"))
	require.NoError(t, ResolveCommit(root, "@{1}"))
	require.ErrorIs(t, ResolveCommit(root, "@{2}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsAShortReflog(t *testing.T) {
	root := testutil.InitRepo(t)

	require.ErrorIs(t, ResolveCommit(root, "@{0}"), ErrRevisionNotFound)
}

func TestResolveCommitResolvesThePreviousBranch(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	setReference(t, repo, plumbing.NewBranchReferenceName("feature"), head.Hash())
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, head.Hash(), "checkout: moving from feature to main"),
	)

	require.NoError(t, ResolveCommit(root, "@{-1}"))
}

func TestResolveCommitReportsAPreviousBranchFromADetachedHead(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, head.Hash(), "checkout: moving from "+head.Hash().String()+" to main"),
	)

	require.ErrorIs(t, ResolveCommit(root, "@{-1}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsAMissingPreviousBranch(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, requireHead(t, repo).Hash(), "checkout: moving from gone to main"),
	)

	require.ErrorIs(t, ResolveCommit(root, "@{-1}"), ErrRevisionNotFound)
}

func TestResolveCommitRejectsMalformedReflogSelectors(t *testing.T) {
	root := testutil.InitRepo(t)

	for _, revision := range []string{
		"@{x}", "@{}", "@{", "@{-}", "@{-0}", "@{1.5}", "@{-1x}",
		"@{+1}", "@{ 1}", "@{1 }", "@{999999999999999999999999}",
	} {
		t.Run(revision, func(t *testing.T) {
			require.ErrorIs(t, ResolveCommit(root, revision), ErrRevisionNotFound)
		})
	}
}

func TestResolveCommitReportsAnUnknownRevision(t *testing.T) {
	root := testutil.InitRepo(t)

	require.ErrorIs(t, ResolveCommit(root, "nope"), ErrRevisionNotFound)
}

func TestResolveCommitReportsANonRepository(t *testing.T) {
	err := ResolveCommit(t.TempDir(), "main")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRevisionNotFound)
}

func openRepo(t *testing.T, root string) *gogit.Repository {
	t.Helper()
	repo, err := gogit.PlainOpen(root)
	require.NoError(t, err)
	return repo
}

func requireHead(t *testing.T, repo *gogit.Repository) *plumbing.Reference {
	t.Helper()
	head, err := repo.Head()
	require.NoError(t, err)
	return head
}

func setReference(t *testing.T, repo *gogit.Repository, name plumbing.ReferenceName, hash plumbing.Hash) {
	t.Helper()
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(name, hash)))
}

func setRepoConfig(t *testing.T, repo *gogit.Repository, mutate func(*gogitconfig.Config)) {
	t.Helper()
	cfg, err := repo.Config()
	require.NoError(t, err)
	mutate(cfg)
	require.NoError(t, repo.Storer.SetConfig(cfg))
}

func configureUpstream(
	t *testing.T, repo *gogit.Repository, branchName, remote string, merge plumbing.ReferenceName,
) {
	t.Helper()
	configureUpstreamWithFetch(t, repo, branchName, remote, merge, "+refs/heads/*:refs/remotes/origin/*")
}

func configureUpstreamWithFetch(
	t *testing.T,
	repo *gogit.Repository,
	branchName, remote string,
	merge plumbing.ReferenceName,
	fetch string,
) {
	t.Helper()
	setRepoConfig(t, repo, func(cfg *gogitconfig.Config) {
		cfg.Branches[branchName] = &gogitconfig.Branch{
			Name:        branchName,
			Remote:      remote,
			Merge:       merge,
			Rebase:      "",
			Description: "",
		}
		if remote == "." {
			return
		}
		cfg.Remotes[remote] = &gogitconfig.RemoteConfig{
			Name:   remote,
			URLs:   []string{"https://example.invalid/repo.git"},
			Mirror: false,
			Fetch:  []gogitconfig.RefSpec{gogitconfig.RefSpec(fetch)},
		}
	})
}

func commitFile(t *testing.T, root string, repo *gogit.Repository, name string) plumbing.Hash {
	t.Helper()
	testutil.WriteFile(t, root, name, name)
	worktree, err := repo.Worktree()
	require.NoError(t, err)
	_, err = worktree.Add(name)
	require.NoError(t, err)
	hash, err := worktree.Commit("add "+name, &gogit.CommitOptions{
		Author: &object.Signature{
			Name:  "Test User",
			Email: "test@example.com",
			When:  time.Now(),
		},
		Committer:         nil,
		Parents:           nil,
		SignKey:           nil,
		Signer:            nil,
		All:               false,
		AllowEmptyCommits: false,
		Amend:             false,
	})
	require.NoError(t, err)
	return hash
}

func writeHeadReflog(t *testing.T, repo *gogit.Repository, lines ...string) {
	t.Helper()
	storage, ok := repo.Storer.(*filesystem.Storage)
	require.True(t, ok, "test repository must use filesystem storage")
	fs := storage.Filesystem()
	require.NoError(t, fs.MkdirAll("logs", 0o755))
	file, err := fs.Create("logs/HEAD")
	require.NoError(t, err)
	_, err = file.Write([]byte(strings.Join(lines, "\n") + "\n"))
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func reflogLine(previous, next plumbing.Hash, message string) string {
	return fmt.Sprintf("%s %s Test <test@example.com> 1700000000 +0000\t%s", previous, next, message)
}
