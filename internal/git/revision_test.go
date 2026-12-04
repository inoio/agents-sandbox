package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5"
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
	require.NoError(t, ResolveCommit(root, "@{U}"))
	require.NoError(t, ResolveCommit(root, "@{UPSTREAM}"))
	require.NoError(t, ResolveCommit(root, "main@{u}"))
	require.NoError(t, ResolveCommit(root, "HEAD@{u}"))
}

func TestResolveCommitUsesTheExactHeadNameForABranch(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	setReference(t, repo, plumbing.NewBranchReferenceName("head"), head.Hash())
	configureUpstream(t, repo, "main", "origin", plumbing.NewBranchReferenceName("main"))
	configureUpstream(t, repo, "head", "origin", plumbing.NewBranchReferenceName("head"))
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "main"), head.Hash())
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "head"), head.Hash())

	resolved, err := resolveRevision(repo, "head@{u}")
	require.NoError(t, err)
	require.Equal(t, "refs/remotes/origin/head", resolved)
	resolved, err = resolveRevision(repo, "HEAD@{u}")
	require.NoError(t, err)
	require.Equal(t, "refs/remotes/origin/main", resolved)
	require.ErrorIs(t, ResolveCommit(root, "Head@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitResolvesANamedBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	setReference(t, repo, plumbing.NewBranchReferenceName("topic"), head.Hash())
	configureUpstream(t, repo, "topic", "origin", plumbing.NewBranchReferenceName("release"))
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "release"), head.Hash())

	require.NoError(t, ResolveCommit(root, "topic@{u}"))
	require.ErrorIs(t, ResolveCommit(root, "refs/heads/topic@{u}"), ErrRevisionNotFound)
	require.ErrorIs(t, ResolveCommit(root, "heads/topic@{u}"), ErrRevisionNotFound)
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
		"+refs/tags/*:refs/tags/*",
		"+refs/heads/*:refs/remotes/company/*",
	)
	setReference(t, repo, plumbing.NewRemoteReferenceName("company", "release"), head.Hash())

	require.NoError(t, ResolveCommit(root, "@{u}"))
}

func TestResolveCommitReportsAMissingRemote(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	setRepoConfig(t, repo, func(cfg *gogitconfig.Config) {
		cfg.Branches["main"] = branchConfig("main", "origin", plumbing.NewBranchReferenceName("release"))
	})

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsANonMatchingFetchRefspec(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	configureUpstreamWithFetch(
		t, repo, "main", "origin", plumbing.NewBranchReferenceName("release"),
		"+refs/tags/*:refs/tags/*",
	)

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsAnUpstreamBranchWithoutItsRef(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	configureUpstream(t, repo, "ghost", "origin", plumbing.NewBranchReferenceName("release"))
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "release"), requireHead(t, repo).Hash())

	require.ErrorIs(t, ResolveCommit(root, "ghost@{u}"), ErrRevisionNotFound)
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

// TestResolveCommitResolvesBranchReflogDepths pins that @{n} reads the current
// branch's reflog, not logs/HEAD: the HEAD reflog here stops one entry short, so
// a resolver reading it would fail at @{1}.
func TestResolveCommitResolvesBranchReflogDepths(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	initial := requireHead(t, repo).Hash()
	second := commitFile(t, root, repo, "second.txt")

	writeBranchReflog(t, repo, "main",
		reflogLine(plumbing.ZeroHash, initial, "commit (initial): initial"),
		reflogLine(initial, second, "commit: second"),
	)
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, initial, "commit (initial): initial"),
	)

	resolved, err := resolveRevision(repo, "@{2}")
	require.Error(t, err)
	require.Empty(t, resolved)
	resolved, err = resolveRevision(repo, "@{1}")
	require.NoError(t, err)
	require.Equal(t, initial.String(), resolved)
	require.NoError(t, ResolveCommit(root, "@{0}"))
	require.NoError(t, ResolveCommit(root, "@{1}"))
	require.ErrorIs(t, ResolveCommit(root, "@{2}"), ErrRevisionNotFound)
}

func TestResolveCommitResolvesHeadReflogDepthsWhenDetached(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	initial := requireHead(t, repo).Hash()
	second := commitFile(t, root, repo, "second.txt")
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, second)))

	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, initial, "commit (initial): initial"),
		reflogLine(initial, second, "commit: second"),
	)

	resolved, err := resolveRevision(repo, "@{1}")
	require.NoError(t, err)
	require.Equal(t, initial.String(), resolved)
	require.NoError(t, ResolveCommit(root, "@{1}"))
}

func TestResolveCommitReportsAShortReflog(t *testing.T) {
	root := testutil.InitRepo(t)

	require.ErrorIs(t, ResolveCommit(root, "@{0}"), ErrRevisionNotFound)
}

func TestResolveCommitResolvesPreviousCheckoutDepth(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	setReference(t, repo, plumbing.NewBranchReferenceName("feature"), head.Hash())
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, head.Hash(), "checkout: moving from main to feature"),
		reflogLine(head.Hash(), head.Hash(), "checkout: moving from feature to main"),
	)

	resolved, err := resolveRevision(repo, "@{-1}")
	require.NoError(t, err)
	require.Equal(t, "feature", resolved)
	resolved, err = resolveRevision(repo, "@{-2}")
	require.NoError(t, err)
	require.Equal(t, "main", resolved)
}

func TestResolveCommitResolvesAPreviousDetachedHead(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, head.Hash(), "checkout: moving from "+head.Hash().String()+" to main"),
	)

	resolved, err := resolveRevision(repo, "@{-1}")
	require.NoError(t, err)
	require.Equal(t, head.Hash().String(), resolved)
	require.NoError(t, ResolveCommit(root, "@{-1}"))
}

// TestResolveCommitCountsDeletedPreviousBranchesAtDepth pins git's depth rule:
// a since-deleted checkout source still occupies its slot, so @{-1} fails on
// the missing branch while @{-2} resolves the older checkout.
func TestResolveCommitCountsDeletedPreviousBranchesAtDepth(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	head := requireHead(t, repo)
	writeHeadReflog(t, repo,
		reflogLine(plumbing.ZeroHash, head.Hash(), "checkout: moving from main to temp"),
		reflogLine(head.Hash(), head.Hash(), "checkout: moving from temp to main"),
	)

	require.ErrorIs(t, ResolveCommit(root, "@{-1}"), ErrRevisionNotFound)
	resolved, err := resolveRevision(repo, "@{-2}")
	require.NoError(t, err)
	require.Equal(t, "main", resolved)
	require.NoError(t, ResolveCommit(root, "@{-2}"))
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

func TestResolveCommitToleratesANegativeFetchRefspec(t *testing.T) {
	root := testutil.InitRepo(t)
	writeRepoConfig(t, root, `
[remote "origin"]
	url = https://example.invalid/repo.git
	fetch = +refs/heads/*:refs/remotes/origin/*
	fetch = ^refs/heads/archive/*
`)

	require.NoError(t, ResolveCommit(root, "main"))
}

func TestResolveCommitToleratesANegativeFetchRefspecWithAnUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	setReference(t, repo, plumbing.NewRemoteReferenceName("origin", "release"), requireHead(t, repo).Hash())
	replaceRepoConfig(t, root, `
[core]
	repositoryformatversion = 0
	filemode = true
	bare = false
	logallrefupdates = true
[user]
	name = Test User
	email = test@example.com
[branch "main"]
	remote = origin
	merge = refs/heads/release
[remote "origin"]
	url = https://example.invalid/repo.git
	fetch = +refs/heads/*:refs/remotes/origin/*
	fetch = ^refs/heads/archive/*
`)

	require.NoError(t, ResolveCommit(root, "main"))
	require.NoError(t, ResolveCommit(root, "@{u}"))
}

func TestResolveCommitRejectsNonCommitObjectSelectors(t *testing.T) {
	root := testutil.InitRepo(t)

	require.NoError(t, ResolveCommit(root, "main^{commit}"))
	for _, revision := range []string{
		"main^{}",
		"main^{commit}^{}",
	} {
		t.Run("accepted "+revision, func(t *testing.T) {
			require.NoError(t, ResolveCommit(root, revision))
		})
	}
	for _, revision := range []string{
		"main^{tree}",
		"main^{blob}",
		"main^{tag}",
		"main^{object}",
		"main^{tree}^{commit}",
		"main^{}^{tree}",
		"main^{}^{}",
	} {
		t.Run(revision, func(t *testing.T) {
			require.ErrorIs(t, ResolveCommit(root, revision), ErrRevisionNotFound)
		})
	}
}

func TestResolveCommitReportsANonRepository(t *testing.T) {
	err := ResolveCommit(t.TempDir(), "main")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRevisionNotFound)
}

func TestBranchUpstreamRefReportsConfigAndHeadErrors(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		cause := errors.New("config boom")
		repo := &gogit.Repository{Storer: configOnlyStorer{configErr: cause}}

		_, err := branchUpstreamRef(repo, "main")
		require.ErrorIs(t, err, cause)
	})

	t.Run("head", func(t *testing.T) {
		repo := &gogit.Repository{Storer: referenceErrorStorer{config: gogitconfig.NewConfig()}}

		_, err := branchUpstreamRef(repo, "")
		require.Error(t, err)
	})
}

func TestDepthReflogReportsHeadError(t *testing.T) {
	repo := &gogit.Repository{Storer: referenceErrorStorer{config: gogitconfig.NewConfig()}}

	_, err := depthReflog(repo)
	require.Error(t, err)
}

func TestResolveReflogSelectorReportsMissingHeadReflog(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)

	_, err := resolveReflogSelector(repo, reflogSelector{depth: 1, checkout: true})
	require.Error(t, err)
}

func TestReadReflogReportsUnsupportedStorage(t *testing.T) {
	repo := &gogit.Repository{Storer: configOnlyStorer{}}

	_, err := readReflog(repo, "logs/HEAD")
	require.Error(t, err)
}

func TestReadReflogReportsScannerError(t *testing.T) {
	root := testutil.InitRepo(t)
	repo := openRepo(t, root)
	original := openRepositoryFile
	openRepositoryFile = func(billy.Filesystem, string) (billy.File, error) {
		return failingReaderFile{}, nil
	}
	t.Cleanup(func() { openRepositoryFile = original })

	_, err := readReflog(repo, "logs/HEAD")
	require.Error(t, err)
}

func TestParseReflogEntryRejectsMalformedLines(t *testing.T) {
	for _, line := range []string{
		"",
		"only-one-field",
		"0000000000000000000000000000000000000000 not-a-hash",
	} {
		t.Run(line, func(t *testing.T) {
			_, ok := parseReflogEntry(line)
			require.False(t, ok)
		})
	}
}

func TestPreviousBranchSkipsNonCheckoutMessages(t *testing.T) {
	entries := []reflogEntry{
		{message: "commit: second"},
		{message: "checkout: moving from feature to main"},
	}

	got, err := previousBranch(entries, 1)
	require.NoError(t, err)
	require.Equal(t, "feature", got)
}

func TestPreviousBranchReportsMissingDepth(t *testing.T) {
	_, err := previousBranch([]reflogEntry{{message: "commit: second"}}, 1)
	require.Error(t, err)
}

func TestCheckoutSourceRejectsMalformedMessages(t *testing.T) {
	for _, message := range []string{
		"commit: second",
		"checkout: moving from feature",
		"checkout: moving from  to main",
	} {
		t.Run(message, func(t *testing.T) {
			_, ok := checkoutSource(message)
			require.False(t, ok)
		})
	}
}

type failingReaderFile struct {
	billy.File
}

func (failingReaderFile) Read([]byte) (int, error) {
	return 0, errors.New("read boom")
}

func (failingReaderFile) Close() error {
	return nil
}

func openRepo(t *testing.T, root string) *gogit.Repository {
	t.Helper()
	repo, err := gogit.PlainOpenWithOptions(root, &gogit.PlainOpenOptions{
		DetectDotGit:          true,
		EnableDotGitCommonDir: true,
	})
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
	fetch ...string,
) {
	t.Helper()
	setRepoConfig(t, repo, func(cfg *gogitconfig.Config) {
		cfg.Branches[branchName] = branchConfig(branchName, remote, merge)
		if remote == "." {
			return
		}
		refspecs := make([]gogitconfig.RefSpec, len(fetch))
		for i, spec := range fetch {
			refspecs[i] = gogitconfig.RefSpec(spec)
		}
		cfg.Remotes[remote] = &gogitconfig.RemoteConfig{
			Name:   remote,
			URLs:   []string{"https://example.invalid/repo.git"},
			Mirror: false,
			Fetch:  refspecs,
		}
	})
}

func branchConfig(name, remote string, merge plumbing.ReferenceName) *gogitconfig.Branch {
	return &gogitconfig.Branch{
		Name:        name,
		Remote:      remote,
		Merge:       merge,
		Rebase:      "",
		Description: "",
	}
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

func writeRepoConfig(t *testing.T, root, extra string) {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(root, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteString(extra)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func replaceRepoConfig(t *testing.T, root, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, ".git", "config"), []byte(content), 0o600))
}

func writeHeadReflog(t *testing.T, repo *gogit.Repository, lines ...string) {
	t.Helper()
	writeReflog(t, repo, "logs/HEAD", lines...)
}

func writeBranchReflog(t *testing.T, repo *gogit.Repository, branch string, lines ...string) {
	t.Helper()
	writeReflog(t, repo, "logs/refs/heads/"+branch, lines...)
}

func writeReflog(t *testing.T, repo *gogit.Repository, path string, lines ...string) {
	t.Helper()
	storage, ok := repo.Storer.(*filesystem.Storage)
	require.True(t, ok, "test repository must use filesystem storage")
	fs := storage.Filesystem()
	require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0o755))
	file, err := fs.Create(path)
	require.NoError(t, err)
	_, err = file.Write([]byte(strings.Join(lines, "\n") + "\n"))
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// resolvedHash returns the commit a revision resolves to through the same
// mapping ResolveCommit applies.
func resolvedHash(t *testing.T, root, revision string) plumbing.Hash {
	t.Helper()
	repo := openRepo(t, root)
	resolved, err := resolveRevision(repo, revision)
	require.NoError(t, err)
	hash, err := repo.ResolveRevision(plumbing.Revision(resolved))
	require.NoError(t, err)
	return *hash
}

func reflogLine(previous, next plumbing.Hash, message string) string {
	return fmt.Sprintf("%s %s Test <test@example.com> 1700000000 +0000\t%s", previous, next, message)
}
