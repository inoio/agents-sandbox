package cleanup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	nowUnix   int64 = 1_700_000_000
	shaMain         = "1111111111111111111111111111111111111111"
	shaOld          = "2222222222222222222222222222222222222222"
	shaUnique       = "3333333333333333333333333333333333333333"
	shaShared       = "4444444444444444444444444444444444444444"
)

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time { return c.now }

type fakeWorktree struct {
	path     string
	branch   string
	head     string
	bare     bool
	prunable bool
}

type fakeGH struct {
	repoSlug  string
	repoErr   error
	prRecords []string
	prErr     error
	protected map[string]bool
	calls     int
}

func newFakeGH() *fakeGH {
	return &fakeGH{
		repoSlug:  "inoio/agents-sandbox",
		protected: map[string]bool{},
	}
}

func (g *fakeGH) Run(_ context.Context, args ...string) (string, error) {
	g.calls++
	if len(args) == 0 {
		return "", errors.New("fake gh: no arguments")
	}
	switch args[0] {
	case "repo":
		if g.repoErr != nil {
			return "", g.repoErr
		}
		return g.repoSlug, nil
	case "pr":
		if g.prErr != nil {
			return "", g.prErr
		}
		return strings.Join(g.prRecords, "\n"), nil
	case "api":
		prefix := "repos/" + g.repoSlug + "/branches/"
		const suffix = "/protection"
		if len(args) < 3 || !strings.HasPrefix(args[len(args)-1], prefix) ||
			!strings.HasSuffix(args[len(args)-1], suffix) {
			return "", errors.New("fake gh: unexpected api call")
		}
		name := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], prefix), suffix)
		if g.protected[name] {
			return "", nil
		}
		return "", &proc.Error{ExitCode: 1, Stderr: "HTTP 404"}
	default:
		return "", errors.New("fake gh: unexpected call: " + strings.Join(args, " "))
	}
}

type fakeRepository struct {
	root            string
	commonDir       string
	defaultRef      string
	currentWorktree string
	currentBranch   string
	targets         []string
	releaseTargets  []string
	worktrees       []fakeWorktree
	localBranches   []string
	remoteBranches  []string
	ancestor        map[string]bool
	cherry          map[string]string
	merges          map[string][]string
	mergeTrees      map[string]string
	trees           map[string]string
	revParse        map[string]string
	commitTimes     map[string]string
	status          map[string]string
	reflogs         map[string]string
	upstream        map[string]string
	fail            map[string]error
}

func newFakeRepository(t *testing.T) *fakeRepository {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o750); err != nil {
		t.Fatalf("create .git: %v", err)
	}
	mainPath := filepath.Join(root, "main")
	if err := os.MkdirAll(mainPath, 0o750); err != nil {
		t.Fatalf("create main worktree: %v", err)
	}
	repository := &fakeRepository{
		root:            root,
		commonDir:       filepath.Join(root, ".git"),
		defaultRef:      "origin/main",
		currentWorktree: mainPath,
		currentBranch:   "main",
		targets:         []string{"origin/main"},
		ancestor:        map[string]bool{},
		cherry:          map[string]string{},
		merges:          map[string][]string{},
		mergeTrees:      map[string]string{},
		trees:           map[string]string{},
		revParse:        map[string]string{},
		commitTimes:     map[string]string{},
		status:          map[string]string{},
		reflogs:         map[string]string{},
		upstream:        map[string]string{},
		fail:            map[string]error{},
	}
	repository.worktrees = append(repository.worktrees, fakeWorktree{
		path:   mainPath,
		branch: "main",
		head:   shaMain,
	})
	return repository
}

func (f *fakeRepository) addWorktree(dir, branch, head string) string {
	path := filepath.Join(f.root, dir)
	if err := os.MkdirAll(path, 0o750); err != nil {
		panic(fmt.Sprintf("create worktree %s: %v", path, err))
	}
	f.worktrees = append(f.worktrees, fakeWorktree{path: path, branch: branch, head: head})
	return path
}

func (f *fakeRepository) addDetachedWorktree(dir, head string) string {
	return f.addWorktree(dir, "", head)
}

func (f *fakeRepository) addPrunableWorktree(dir, branch, head string) string {
	path := filepath.Join(f.root, dir)
	f.worktrees = append(f.worktrees, fakeWorktree{
		path:     path,
		branch:   branch,
		head:     head,
		prunable: true,
	})
	return path
}

func (f *fakeRepository) addLocalBranch(name string) {
	f.localBranches = append(f.localBranches, name)
}

func (f *fakeRepository) addRemoteBranch(name string) {
	f.remoteBranches = append(f.remoteBranches, name)
}

func (f *fakeRepository) addReleaseTarget(name string) {
	f.releaseTargets = append(f.releaseTargets, name)
	f.targets = append(f.targets, name)
}

func (f *fakeRepository) markMerged(ref string) {
	f.ancestor[ref+"\x00origin/main"] = true
}

func (f *fakeRepository) markRemoteMerged(name string) {
	f.markMerged("origin/" + name)
}

func (f *fakeRepository) markAheadOfDefault(ref string) {
	f.ancestor["main\x00"+ref] = true
}

func (f *fakeRepository) setRev(ref, sha string) {
	f.setRevIn(".", ref, sha)
}

func (f *fakeRepository) setRevIn(repo, ref, sha string) {
	f.revParse[repo+"\x00"+ref] = sha
}

func (f *fakeRepository) setCommitTime(repo, ref string, secondsAgo int64) {
	f.commitTimes[repo+"\x00"+ref] = strconv.FormatInt(nowUnix-secondsAgo, 10)
}

func (f *fakeRepository) setBranchTime(name string, secondsAgo int64) {
	f.setCommitTime(".", name, secondsAgo)
}

func (f *fakeRepository) setWorktreeTime(path string, secondsAgo int64) {
	f.setCommitTime(path, "HEAD", secondsAgo)
}

func (f *fakeRepository) setRemoteTime(name string, secondsAgo int64) {
	f.setCommitTime(".", "refs/remotes/origin/"+name, secondsAgo)
}

func (f *fakeRepository) setStatus(path, output string) {
	f.status[path] = output
}

func (f *fakeRepository) setReflogAge(path string, secondsAgo int64) {
	f.reflogs[path] = fmt.Sprintf("HEAD@{%d} checkout\n", nowUnix-secondsAgo)
}

func (f *fakeRepository) setCherry(ref, output string) {
	f.cherry["origin/main\x00"+ref] = output
}

func (f *fakeRepository) setMerge(target, ref, merge, mergedTree, actualTree string) {
	f.merges[target+".."+ref] = append(f.merges[target+".."+ref], merge)
	f.mergeTrees[merge] = mergedTree
	f.trees[merge] = actualTree
}

func (f *fakeRepository) setUpstream(branch, track string) {
	f.upstream[branch] = track
}

func (f *fakeRepository) setFail(command string, err error) {
	f.fail[command] = err
}

func (f *fakeRepository) Run(ctx context.Context, repo string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err, ok := f.fail[strings.Join(args, " ")]; ok {
		return "", err
	}
	if len(args) == 0 {
		return "", errors.New("fake git: no arguments")
	}
	switch args[0] {
	case "rev-parse":
		return f.revParseCommand(repo, args)
	case "symbolic-ref":
		if len(args) >= 4 && args[3] == "refs/remotes/origin/HEAD" {
			return f.defaultRef, nil
		}
		if len(args) >= 4 && args[3] == "HEAD" {
			return f.currentBranch, nil
		}
		return "", &proc.Error{ExitCode: 1}
	case "fetch", "remote":
		return "", nil
	case "for-each-ref":
		return f.forEachRef(args)
	case "worktree":
		if len(args) >= 2 && args[1] == "list" {
			return f.porcelain(), nil
		}
	}
	return f.runObjectCommand(repo, args)
}

func (f *fakeRepository) runObjectCommand(repo string, args []string) (string, error) {
	switch args[0] {
	case "log":
		if len(args) >= 4 && args[1] == "-1" {
			ref := args[len(args)-1]
			if value, ok := f.commitTimes[repo+"\x00"+ref]; ok {
				return value, nil
			}
			return "", &proc.Error{ExitCode: 128, Stderr: "fatal: bad revision"}
		}
	case "merge-base":
		if len(args) >= 4 && args[1] == "--is-ancestor" {
			if f.ancestor[args[2]+"\x00"+args[3]] {
				return "", nil
			}
			return "", &proc.Error{ExitCode: 1}
		}
	case "cherry":
		if len(args) >= 3 {
			return f.cherry[args[1]+"\x00"+args[2]], nil
		}
	case "rev-list":
		if len(args) >= 3 && args[1] == "--merges" {
			return strings.Join(f.merges[args[2]], "\n"), nil
		}
	case "merge-tree":
		if len(args) >= 4 && args[1] == "--write-tree" {
			merge := strings.TrimSuffix(args[2], "^1")
			if value, ok := f.mergeTrees[merge]; ok {
				return value, nil
			}
			return "", &proc.Error{ExitCode: 1}
		}
	case "status":
		if len(args) >= 2 && args[1] == "--porcelain" {
			return f.status[repo], nil
		}
	case "reflog":
		if len(args) >= 2 && args[1] == "show" {
			return f.reflogs[repo], nil
		}
	}
	return "", fmt.Errorf("fake git: unhandled %s %v", repo, args)
}

func (f *fakeRepository) RunInput(
	ctx context.Context,
	repo, _ string,
	args ...string,
) (string, error) {
	return f.Run(ctx, repo, args...)
}

type interactiveRepository struct {
	*fakeRepository

	regular     []string
	interactive []string
}

func (f *interactiveRepository) Run(
	ctx context.Context,
	repo string,
	args ...string,
) (string, error) {
	f.regular = append(f.regular, strings.Join(args, " "))
	return f.fakeRepository.Run(ctx, repo, args...)
}

func (f *interactiveRepository) RunInteractive(
	ctx context.Context,
	repo string,
	args ...string,
) (string, error) {
	f.interactive = append(f.interactive, strings.Join(args, " "))
	return f.fakeRepository.Run(ctx, repo, args...)
}

type cancelingGH struct {
	*fakeGH

	cancel    context.CancelFunc
	trigger   string
	triggered bool
}

func (g *cancelingGH) Run(ctx context.Context, args ...string) (string, error) {
	output, err := g.fakeGH.Run(ctx, args...)
	if !g.triggered && len(args) > 0 && args[0] == g.trigger {
		g.triggered = true
		g.cancel()
	}
	return output, err
}

type cancelingCommandGit struct {
	*fakeRepository

	cancel  context.CancelFunc
	command string
}

func (g *cancelingCommandGit) Run(
	ctx context.Context,
	repo string,
	args ...string,
) (string, error) {
	if strings.Join(args, " ") == g.command {
		g.cancel()
		return "", &proc.Error{ExitCode: 1, Stderr: "context canceled\n"}
	}
	return g.fakeRepository.Run(ctx, repo, args...)
}

func (g *cancelingCommandGit) RunInput(
	ctx context.Context,
	repo, _ string,
	args ...string,
) (string, error) {
	return g.Run(ctx, repo, args...)
}

func (f *fakeRepository) revParseCommand(repo string, args []string) (string, error) {
	if len(args) == 2 {
		switch args[1] {
		case "--git-dir":
			return ".git", nil
		case "--git-common-dir":
			return f.commonDir, nil
		case "--show-toplevel":
			return f.currentWorktree, nil
		}
	}
	if len(args) == 4 && args[1] == "--verify" && args[2] == "--quiet" {
		if slices.Contains(f.targets, args[3]) {
			return "verify-" + args[3], nil
		}
		return "", &proc.Error{ExitCode: 1}
	}
	if len(args) == 3 && args[1] == "--short" {
		revision, err := f.resolveRevision(repo, args[2])
		if err != nil {
			return "", err
		}
		if isHexSHA(revision) {
			return revision[:7], nil
		}
		return revision, nil
	}
	if len(args) != 2 {
		return "", fmt.Errorf("fake git: unhandled rev-parse %v", args)
	}
	return f.resolveRevision(repo, args[1])
}

func (f *fakeRepository) resolveRevision(repo, ref string) (string, error) {
	if commit, ok := strings.CutSuffix(ref, "^{tree}"); ok {
		if value, ok := f.trees[commit]; ok {
			return value, nil
		}
		return "tree-" + commit, nil
	}
	if value, ok := f.revParse[repo+"\x00"+ref]; ok {
		return value, nil
	}
	if ref == "HEAD" {
		for _, worktree := range f.worktrees {
			if worktree.path == repo && worktree.head != "" {
				return worktree.head, nil
			}
		}
	}
	if repo == "." {
		if slices.Contains(f.localBranches, ref) {
			return "sha-" + ref, nil
		}
		if name, ok := strings.CutPrefix(ref, "origin/"); ok && slices.Contains(f.remoteBranches, name) {
			return "sha-" + name, nil
		}
		if isHexSHA(ref) {
			return ref, nil
		}
	}
	return "", &proc.Error{ExitCode: 128, Stderr: "fatal: bad revision"}
}

func (f *fakeRepository) forEachRef(args []string) (string, error) {
	if len(args) >= 3 && args[1] == "--format=%(refname:short)" {
		switch args[2] {
		case "refs/remotes/origin/release/*":
			return strings.Join(f.releaseTargets, "\n"), nil
		case "refs/heads":
			return strings.Join(f.localBranches, "\n"), nil
		}
	}
	if len(args) >= 3 && args[1] == "--format=%(refname)" && args[2] == "refs/remotes/origin" {
		refs := make([]string, 0, len(f.remoteBranches))
		for _, name := range f.remoteBranches {
			refs = append(refs, "refs/remotes/origin/"+name)
		}
		return strings.Join(refs, "\n"), nil
	}
	if len(args) >= 3 && args[1] == "--format=%(upstream:track)" {
		branch, ok := strings.CutPrefix(args[2], "refs/heads/")
		if !ok {
			return "", fmt.Errorf("fake git: unexpected upstream ref %s", args[2])
		}
		return f.upstream[branch], nil
	}
	return "", fmt.Errorf("fake git: unhandled for-each-ref %v", args)
}

func (f *fakeRepository) porcelain() string {
	var builder strings.Builder
	for _, worktree := range f.worktrees {
		fmt.Fprintf(&builder, "worktree %s\n", worktree.path)
		fmt.Fprintf(&builder, "HEAD %s\n", worktree.head)
		if worktree.branch != "" {
			fmt.Fprintf(&builder, "branch refs/heads/%s\n", worktree.branch)
		}
		if worktree.bare {
			builder.WriteString("bare\n")
		}
		if worktree.prunable {
			builder.WriteString("prunable gitdir file points to non-existent location\n")
		}
		builder.WriteString("\n")
	}
	return builder.String()
}

func isHexSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func withBirthTime(fn func(string) (int64, bool)) func(*Deps) {
	return func(deps *Deps) { deps.readBirthTime = fn }
}

func testOptions() Options {
	return Options{
		DryRun:     true,
		Force:      false,
		AssumeYes:  false,
		LocalOnly:  false,
		RemoteOnly: false,
		NoGH:       false,
		NoFetch:    true,
		Quiet:      false,
		Configure:  false,
		OlderThan:  0,
		StaleAfter: 14 * 24 * time.Hour,
		FreshAfter: 0,
		Excludes:   nil,
		Color:      "never",
		Format:     "text",
	}
}

type planResult struct {
	plan   Plan
	stdout string
	stderr string
	status int
	ok     bool
}

func runBuildPlan(
	t *testing.T,
	repository *fakeRepository,
	ghRunner *fakeGH,
	options Options,
) planResult {
	t.Helper()
	return runBuildPlanWithDeps(t, repository, ghRunner, options, nil)
}

func runBuildPlanWithDeps(
	t *testing.T,
	repository *fakeRepository,
	ghRunner *fakeGH,
	options Options,
	configure func(*Deps),
) planResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	deps := Deps{
		Git:        repository,
		GH:         ghRunner,
		Clock:      fixedClock{now: time.Unix(nowUnix, 0)},
		IsTerminal: func() bool { return false },
	}
	if configure != nil {
		configure(&deps)
	}
	plan, status, ok := BuildPlan(context.Background(), options, deps, &stdout, &stderr)
	return planResult{
		plan:   plan,
		stdout: stdout.String(),
		stderr: stderr.String(),
		status: status,
		ok:     ok,
	}
}

func mustBuildPlan(
	t *testing.T,
	repository *fakeRepository,
	ghRunner *fakeGH,
	options Options,
) Plan {
	t.Helper()
	return mustBuildPlanWithDeps(t, repository, ghRunner, options, nil)
}

func mustBuildPlanWithDeps(
	t *testing.T,
	repository *fakeRepository,
	ghRunner *fakeGH,
	options Options,
	configure func(*Deps),
) Plan {
	t.Helper()
	result := runBuildPlanWithDeps(t, repository, ghRunner, options, configure)
	if !result.ok || result.status != 0 {
		t.Fatalf(
			"BuildPlan failed: ok=%v status=%d stderr=%q",
			result.ok,
			result.status,
			result.stderr,
		)
	}
	return result.plan
}

func findWorktreeEntry(t *testing.T, plan Plan, path string) Entry {
	t.Helper()
	for _, entry := range plan.Worktrees {
		if entry.Path == path {
			return entry
		}
	}
	t.Fatalf("worktree entry %s not found in %+v", path, plan.Worktrees)
	return Entry{}
}

func findLocalEntry(t *testing.T, plan Plan, branch string) Entry {
	t.Helper()
	for _, entry := range plan.Local {
		if entry.Branch == branch {
			return entry
		}
	}
	t.Fatalf("local entry %s not found in %+v", branch, plan.Local)
	return Entry{}
}

func findRemoteEntry(t *testing.T, plan Plan, branch string) Entry {
	t.Helper()
	for _, entry := range plan.Remote {
		if entry.Branch == branch {
			return entry
		}
	}
	t.Fatalf("remote entry %s not found in %+v", branch, plan.Remote)
	return Entry{}
}

//nolint:gocyclo,cyclop // plan scenarios are grouped under one test so -run TestBuildPlan covers them all
func TestBuildPlan(t *testing.T) {
	t.Run("merged worktree and branches are planned for removal", func(t *testing.T) {
		repository := newFakeRepository(t)
		oldWorkPath := repository.addWorktree("oldwork", "old-work", shaOld)
		repository.setWorktreeTime(oldWorkPath, 20*24*60*60)
		repository.markMerged("old-work")
		repository.addLocalBranch("old-work")
		repository.setBranchTime("old-work", 20*24*60*60)
		repository.addLocalBranch("stale-branch")
		repository.setBranchTime("stale-branch", 20*24*60*60)
		repository.markMerged("stale-branch")
		repository.addRemoteBranch("stale-branch")
		repository.setRemoteTime("stale-branch", 15*24*60*60)
		repository.markRemoteMerged("stale-branch")

		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		oldWork := findWorktreeEntry(t, plan, oldWorkPath)
		if !oldWork.Remove || oldWork.Reason != "" || !oldWork.Stale {
			t.Fatalf("old-work worktree = %+v, want planned removal", oldWork)
		}
		localOld := findLocalEntry(t, plan, "old-work")
		if !localOld.Remove {
			t.Fatalf("old-work local = %+v, want planned removal", localOld)
		}
		localStale := findLocalEntry(t, plan, "stale-branch")
		if !localStale.Remove {
			t.Fatalf("stale-branch local = %+v, want planned removal", localStale)
		}
		remoteStale := findRemoteEntry(t, plan, "stale-branch")
		if !remoteStale.Remove || remoteStale.Path != "origin/stale-branch" {
			t.Fatalf("stale-branch remote = %+v, want planned removal", remoteStale)
		}
	})

	t.Run("plan fields populate for removed entries", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addReleaseTarget("origin/release/1.0")
		cleanWorktree := repository.addWorktree("clean-work", "clean-work", shaOld)
		repository.setWorktreeTime(cleanWorktree, 20*24*60*60)
		repository.markMerged("clean-work")
		dirtyWorktree := repository.addWorktree("dirty-work", "dirty-work", shaOld)
		repository.setWorktreeTime(dirtyWorktree, 20*24*60*60)
		repository.markMerged("dirty-work")
		repository.setStatus(dirtyWorktree, "?? untracked.txt\n")
		repository.addLocalBranch("local-stale")
		repository.setBranchTime("local-stale", 20*24*60*60)
		repository.markMerged("local-stale")
		repository.setRev("local-stale", shaOld)
		repository.addRemoteBranch("remote-stale")
		repository.setRemoteTime("remote-stale", 20*24*60*60)
		repository.markRemoteMerged("remote-stale")
		repository.setRev("refs/remotes/origin/remote-stale", shaOld)

		options := testOptions()
		options.Force = true
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		wantTargets := []string{"origin/main", "origin/release/1.0"}
		if !slices.Equal(plan.Targets, wantTargets) {
			t.Fatalf("plan.Targets = %q, want %q", plan.Targets, wantTargets)
		}
		clean := findWorktreeEntry(t, plan, cleanWorktree)
		if !clean.Remove || clean.Force {
			t.Fatalf("clean worktree = %+v, want planned removal without force", clean)
		}
		dirty := findWorktreeEntry(t, plan, dirtyWorktree)
		if !dirty.Remove || !dirty.Force {
			t.Fatalf("dirty worktree = %+v, want forced planned removal", dirty)
		}
		local := findLocalEntry(t, plan, "local-stale")
		if !local.Remove || local.ShortSHA != "2222222" {
			t.Fatalf("local branch = %+v, want planned removal with short SHA", local)
		}
		remote := findRemoteEntry(t, plan, "remote-stale")
		if !remote.Remove || remote.SHA != shaOld {
			t.Fatalf("remote branch = %+v, want planned removal with lease SHA", remote)
		}
	})

	t.Run("gone upstream annotates retained local branch", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("gone-local")
		repository.setBranchTime("gone-local", 20*24*60*60)
		repository.setUpstream("gone-local", "[gone]\n")
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		entry := findLocalEntry(t, plan, "gone-local")
		if entry.Remove || entry.Reason != "unmerged, gone upstream" {
			t.Fatalf("gone local branch = %+v, want retained with gone suffix", entry)
		}
	})

	t.Run("config worktree and branch protection", func(t *testing.T) {
		cases := []struct {
			name    string
			dir     string
			branch  string
			symlink string
		}{
			{name: "named and symlinked", dir: "config", branch: "agents-sandbox-config", symlink: "relative"},
			{name: "other name relative symlink", dir: "mirror", branch: "cfg-mirror", symlink: "relative"},
			{name: "other name absolute symlink", dir: "mirror2", branch: "cfg-mirror", symlink: "absolute"},
			{name: "named without symlink", dir: "config", branch: "cfg-mirror", symlink: "none"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				repository, configPath := newConfigFixture(t, tc.dir, tc.branch, tc.symlink)
				options := testOptions()
				options.NoGH = true
				plan := mustBuildPlan(t, repository, newFakeGH(), options)

				config := findWorktreeEntry(t, plan, configPath)
				if config.Remove || config.Reason != "config mirror; protected" {
					t.Fatalf("config worktree = %+v, want protected", config)
				}
				if oldWork := findWorktreeEntry(t, plan, filepath.Join(repository.root, "oldwork")); !oldWork.Remove {
					t.Fatalf("merged worktree = %+v, want planned removal", oldWork)
				}
				if branch := findLocalEntry(t, plan, tc.branch); branch.Remove ||
					branch.Reason != "config mirror; protected" {
					t.Fatalf("config local branch = %+v, want protected", branch)
				}
				if branch := findRemoteEntry(t, plan, tc.branch); branch.Remove ||
					branch.Reason != "config mirror; protected" {
					t.Fatalf("config remote branch = %+v, want protected", branch)
				}
				if stale := findLocalEntry(t, plan, "stale-branch"); !stale.Remove {
					t.Fatalf("stale local branch = %+v, want planned removal", stale)
				}
			})
		}

		t.Run("mirror branch name is protected without a worktree", func(t *testing.T) {
			repository := newFakeRepository(t)
			repository.addLocalBranch("agents-sandbox-config")
			repository.setBranchTime("agents-sandbox-config", 20*24*60*60)
			repository.markMerged("agents-sandbox-config")
			repository.addRemoteBranch("agents-sandbox-config")
			repository.setRemoteTime("agents-sandbox-config", 20*24*60*60)
			repository.markRemoteMerged("agents-sandbox-config")
			options := testOptions()
			options.NoGH = true
			plan := mustBuildPlan(t, repository, newFakeGH(), options)

			if entry := findLocalEntry(t, plan, "agents-sandbox-config"); entry.Remove ||
				entry.Reason != "config mirror; protected" {
				t.Fatalf("mirror local branch = %+v, want protected", entry)
			}
			if entry := findRemoteEntry(t, plan, "agents-sandbox-config"); entry.Remove ||
				entry.Reason != "config mirror; protected" {
				t.Fatalf("mirror remote branch = %+v, want protected", entry)
			}
		})
	})

	t.Run("dirty config worktree kept under force", func(t *testing.T) {
		repository, configPath := newConfigFixture(
			t,
			"config",
			"agents-sandbox-config",
			"relative",
		)
		repository.setStatus(configPath, "?? untracked.txt\n")
		options := testOptions()
		options.NoGH = true
		options.Force = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		config := findWorktreeEntry(t, plan, configPath)
		if config.Remove || config.Reason != "config mirror; protected" {
			t.Fatalf("dirty config worktree = %+v, want protected", config)
		}
		if oldWork := findWorktreeEntry(t, plan, filepath.Join(repository.root, "oldwork")); !oldWork.Remove {
			t.Fatalf("merged worktree = %+v, want planned removal", oldWork)
		}
	})

	t.Run("content containment proofs", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("containment")
		repository.setBranchTime("containment", 20*24*60*60)
		repository.setCherry("containment", "- aaa\n")
		repository.setMerge("origin/main", "containment", "merge-auto", "tree-shared", "tree-shared")

		repository.addLocalBranch("containment-manual")
		repository.setBranchTime("containment-manual", 20*24*60*60)
		repository.setCherry("containment-manual", "- bbb\n")
		repository.setMerge(
			"origin/main",
			"containment-manual",
			"merge-manual",
			"tree-merged",
			"tree-actual",
		)

		repository.addLocalBranch("unique")
		repository.setBranchTime("unique", 20*24*60*60)
		repository.setCherry("unique", "+ aaa\n+ bbb\n")

		repository.addRemoteBranch("containment")
		repository.setRemoteTime("containment", 20*24*60*60)
		repository.setCherry("origin/containment", "- ccc\n")
		repository.setMerge(
			"origin/main",
			"origin/containment",
			"merge-remote",
			"tree-remote",
			"tree-remote",
		)

		repository.addRemoteBranch("unique-remote")
		repository.setRemoteTime("unique-remote", 20*24*60*60)
		repository.setCherry("origin/unique-remote", "+ ddd\n")

		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		if entry := findLocalEntry(t, plan, "containment"); !entry.Remove {
			t.Fatalf("auto-merge branch = %+v, want planned removal", entry)
		}
		manual := findLocalEntry(t, plan, "containment-manual")
		if manual.Remove || manual.Reason != "unmerged" {
			t.Fatalf("manual-merge branch = %+v, want retained unmerged", manual)
		}
		unique := findLocalEntry(t, plan, "unique")
		if unique.Remove || unique.Reason != "2 commits not in origin/main" {
			t.Fatalf("unique branch = %+v, want retained with commit count", unique)
		}
		if entry := findRemoteEntry(t, plan, "containment"); !entry.Remove {
			t.Fatalf("remote contained branch = %+v, want planned removal", entry)
		}
		uniqueRemote := findRemoteEntry(t, plan, "unique-remote")
		if uniqueRemote.Remove || uniqueRemote.Reason != "1 commit not in origin/main" {
			t.Fatalf("remote unique branch = %+v, want retained", uniqueRemote)
		}
	})

	t.Run("detached worktrees", func(t *testing.T) {
		repository := newFakeRepository(t)
		containedPath := repository.addDetachedWorktree("detached-contained", shaOld)
		repository.setWorktreeTime(containedPath, 20*24*60*60)
		repository.markMerged(shaOld)

		uniquePath := repository.addDetachedWorktree("detached-unique", shaUnique)
		repository.setWorktreeTime(uniquePath, 20*24*60*60)
		repository.setCherry(shaUnique, "+ aaa\n+ bbb\n")

		currentPath := repository.addDetachedWorktree("detached-current", shaMain)
		repository.setWorktreeTime(currentPath, 20*24*60*60)
		repository.markMerged(shaMain)
		repository.markAheadOfDefault(shaMain)

		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		if entry := findWorktreeEntry(t, plan, containedPath); !entry.Remove {
			t.Fatalf("detached contained worktree = %+v, want planned removal", entry)
		}
		unique := findWorktreeEntry(t, plan, uniquePath)
		if unique.Remove || unique.Reason != "detached; 2 commits not in origin/main" {
			t.Fatalf("detached unique worktree = %+v, want retained", unique)
		}
		current := findWorktreeEntry(t, plan, currentPath)
		if current.Remove || current.Reason != "default branch or newer; kept" {
			t.Fatalf("detached current worktree = %+v, want retained default", current)
		}
		main := findWorktreeEntry(t, plan, repository.currentWorktree)
		if main.Remove || main.Reason != "current worktree" {
			t.Fatalf("current worktree = %+v, want retained current", main)
		}
	})

	t.Run("dirty detached worktree kept without force", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addDetachedWorktree("detached-contained", shaOld)
		repository.setWorktreeTime(path, 20*24*60*60)
		repository.markMerged(shaOld)
		repository.setStatus(path, "?? scratch.txt\n")

		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		kept := findWorktreeEntry(t, plan, path)
		if kept.Remove || kept.Reason != "dirty (merged); use --force" {
			t.Fatalf("dirty detached worktree = %+v, want retained dirty", kept)
		}

		options.Force = true
		forcedPlan := mustBuildPlan(t, repository, newFakeGH(), options)
		if forced := findWorktreeEntry(t, forcedPlan, path); !forced.Remove {
			t.Fatalf("dirty detached worktree under force = %+v, want planned removal", forced)
		}
	})

	t.Run("fresh detached worktree kept", func(t *testing.T) {
		repository := newFakeRepository(t)
		freshPath := repository.addDetachedWorktree("detached-fresh", shaShared)
		repository.setWorktreeTime(freshPath, 20*24*60*60)
		repository.markMerged(shaShared)
		repository.setReflogAge(freshPath, 60)

		options := testOptions()
		options.NoGH = true
		options.FreshAfter = 30 * time.Minute
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		fresh := findWorktreeEntry(t, plan, freshPath)
		if fresh.Remove || fresh.Reason != "fresh session; kept" || !fresh.Fresh {
			t.Fatalf("fresh detached worktree = %+v, want retained fresh", fresh)
		}
	})

	t.Run("fresh window thresholds", func(t *testing.T) {
		repository := newFakeRepository(t)
		exactPath := repository.addWorktree("fresh-exact", "fresh-exact", shaShared)
		repository.setWorktreeTime(exactPath, 20*24*60*60)
		repository.markMerged("fresh-exact")
		repository.setReflogAge(exactPath, 30*60)

		underPath := repository.addWorktree("fresh-under", "fresh-under", shaShared)
		repository.setWorktreeTime(underPath, 20*24*60*60)
		repository.markMerged("fresh-under")
		repository.setReflogAge(underPath, 30*60-1)

		unknownPath := repository.addDetachedWorktree("fresh-unknown", shaShared)
		repository.setWorktreeTime(unknownPath, 20*24*60*60)
		repository.markMerged(shaShared)
		options := testOptions()
		options.NoGH = true
		options.FreshAfter = 30 * time.Minute
		plan := mustBuildPlanWithDeps(
			t, repository, newFakeGH(), options,
			withBirthTime(func(string) (int64, bool) { return 0, false }),
		)

		if entry := findWorktreeEntry(t, plan, exactPath); !entry.Remove || entry.Fresh {
			t.Fatalf("fresh at exact boundary = %+v, want planned removal", entry)
		}
		under := findWorktreeEntry(t, plan, underPath)
		if under.Remove || under.Reason != "fresh session; kept" || !under.Fresh {
			t.Fatalf("fresh under boundary = %+v, want retained fresh", under)
		}
		unknown := findWorktreeEntry(t, plan, unknownPath)
		if unknown.Remove || unknown.Reason != "fresh session; kept" || !unknown.Fresh {
			t.Fatalf("fresh unknown creation time = %+v, want retained fresh", unknown)
		}
	})

	t.Run("no reflog uses birth time fallback", func(t *testing.T) {
		repository := newFakeRepository(t)
		oldPath := repository.addDetachedWorktree("birth-old", shaUnique)
		repository.setWorktreeTime(oldPath, 20*24*60*60)
		repository.markMerged(shaUnique)
		freshPath := repository.addDetachedWorktree("birth-fresh", shaShared)
		repository.setWorktreeTime(freshPath, 20*24*60*60)
		repository.markMerged(shaShared)
		options := testOptions()
		options.NoGH = true
		options.FreshAfter = 30 * time.Minute
		plan := mustBuildPlanWithDeps(
			t, repository, newFakeGH(), options,
			withBirthTime(func(path string) (int64, bool) {
				if path == oldPath {
					return nowUnix - 3600, true
				}
				return nowUnix - 60, true
			}),
		)

		if entry := findWorktreeEntry(t, plan, oldPath); !entry.Remove || entry.Fresh {
			t.Fatalf("old birth-time worktree = %+v, want planned removal", entry)
		}
		fresh := findWorktreeEntry(t, plan, freshPath)
		if fresh.Remove || fresh.Reason != "fresh session; kept" || !fresh.Fresh {
			t.Fatalf("fresh birth-time worktree = %+v, want retained fresh", fresh)
		}
	})

	t.Run("unknown birth time kept fresh", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addDetachedWorktree("birth-unknown", shaUnique)
		repository.setWorktreeTime(path, 20*24*60*60)
		repository.markMerged(shaUnique)
		options := testOptions()
		options.NoGH = true
		options.FreshAfter = 30 * time.Minute
		plan := mustBuildPlanWithDeps(
			t, repository, newFakeGH(), options,
			withBirthTime(func(string) (int64, bool) { return 0, false }),
		)

		entry := findWorktreeEntry(t, plan, path)
		if entry.Remove || entry.Reason != "fresh session; kept" || !entry.Fresh {
			t.Fatalf("unknown birth time worktree = %+v, want retained fresh", entry)
		}
	})

	t.Run("older-than and stale thresholds", func(t *testing.T) {
		repository := newFakeRepository(t)
		exactOlder := repository.addWorktree("older-exact", "older-exact", shaOld)
		repository.setWorktreeTime(exactOlder, 30*24*60*60)
		repository.addLocalBranch("older-exact")
		repository.setBranchTime("older-exact", 3600)
		repository.markMerged("older-exact")

		repository.addLocalBranch("too-young")
		repository.setBranchTime("too-young", 3599)
		repository.markMerged("too-young")

		repository.addLocalBranch("stale-exact")
		repository.setBranchTime("stale-exact", 14*24*60*60)
		repository.setCherry("stale-exact", "+ aaa\n")
		repository.addLocalBranch("stale-under")
		repository.setBranchTime("stale-under", 14*24*60*60-1)
		repository.setCherry("stale-under", "+ bbb\n")

		options := testOptions()
		options.NoGH = true
		options.OlderThan = time.Hour
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		if entry := findWorktreeEntry(t, plan, exactOlder); !entry.Remove {
			t.Fatalf("worktree at older-than boundary = %+v, want planned removal", entry)
		}
		if entry := findLocalEntry(t, plan, "older-exact"); !entry.Remove {
			t.Fatalf("branch at older-than boundary = %+v, want planned removal", entry)
		}
		young := findLocalEntry(t, plan, "too-young")
		if young.Remove || young.Reason != "younger than --older-than (merged)" || young.Stale {
			t.Fatalf("young branch = %+v, want retained younger", young)
		}
		staleExact := findLocalEntry(t, plan, "stale-exact")
		if !staleExact.Stale || staleExact.Remove {
			t.Fatalf("stale exact branch = %+v, want retained stale", staleExact)
		}
		staleUnder := findLocalEntry(t, plan, "stale-under")
		if staleUnder.Stale || staleUnder.Remove {
			t.Fatalf("stale under branch = %+v, want retained non-stale", staleUnder)
		}
	})

	t.Run("remote-only and local-only scope", func(t *testing.T) {
		setup := func(t *testing.T) (*fakeRepository, string) {
			t.Helper()
			repository := newFakeRepository(t)
			oldWorkPath := repository.addWorktree("oldwork", "old-work", shaOld)
			repository.setWorktreeTime(oldWorkPath, 20*24*60*60)
			repository.markMerged("old-work")
			repository.addLocalBranch("stale-branch")
			repository.setBranchTime("stale-branch", 20*24*60*60)
			repository.markMerged("stale-branch")
			repository.addRemoteBranch("stale-branch")
			repository.setRemoteTime("stale-branch", 20*24*60*60)
			repository.markRemoteMerged("stale-branch")
			return repository, oldWorkPath
		}

		t.Run("remote-only", func(t *testing.T) {
			repository, oldWorkPath := setup(t)
			options := testOptions()
			options.NoGH = true
			options.RemoteOnly = true
			plan := mustBuildPlan(t, repository, newFakeGH(), options)

			oldWork := findWorktreeEntry(t, plan, oldWorkPath)
			if oldWork.Remove || oldWork.Reason != "merged (--remote-only)" {
				t.Fatalf("worktree under remote-only = %+v, want retained", oldWork)
			}
			local := findLocalEntry(t, plan, "stale-branch")
			if local.Remove || local.Reason != "merged (--remote-only)" {
				t.Fatalf("local under remote-only = %+v, want retained", local)
			}
			if remote := findRemoteEntry(t, plan, "stale-branch"); !remote.Remove {
				t.Fatalf("remote under remote-only = %+v, want planned removal", remote)
			}
		})

		t.Run("local-only", func(t *testing.T) {
			repository, oldWorkPath := setup(t)
			options := testOptions()
			options.NoGH = true
			options.LocalOnly = true
			plan := mustBuildPlan(t, repository, newFakeGH(), options)

			if oldWork := findWorktreeEntry(t, plan, oldWorkPath); !oldWork.Remove {
				t.Fatalf("worktree under local-only = %+v, want planned removal", oldWork)
			}
			if local := findLocalEntry(t, plan, "stale-branch"); !local.Remove {
				t.Fatalf("local under local-only = %+v, want planned removal", local)
			}
			remote := findRemoteEntry(t, plan, "stale-branch")
			if remote.Remove || remote.Reason != "merged (--local-only)" {
				t.Fatalf("remote under local-only = %+v, want retained", remote)
			}
		})
	})

	t.Run("gh merged PR proof", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("pr-branch")
		repository.setBranchTime("pr-branch", 20*24*60*60)
		repository.setRev("pr-branch", shaUnique)
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{fmt.Sprintf("42 MERGED main pr-branch %s", shaUnique)}

		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		if entry := findLocalEntry(t, plan, "pr-branch"); !entry.Remove {
			t.Fatalf("merged PR branch = %+v, want planned removal", entry)
		}
	})

	t.Run("gh moved merged PR branch keeps context", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("moved")
		repository.setBranchTime("moved", 20*24*60*60)
		repository.setRev("moved", shaShared)
		repository.setCherry("moved", "+ aaa\n")
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{fmt.Sprintf("43 MERGED main moved %s", shaOld)}

		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findLocalEntry(t, plan, "moved")
		want := "1 commit not in origin/main; merged PR #43, branch moved since"
		if entry.Remove || entry.Reason != want {
			t.Fatalf("moved PR branch = %+v, want reason %q", entry, want)
		}
	})

	t.Run("gh closed unmerged PR is not removal proof", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addRemoteBranch("fix-issue-94")
		repository.setRemoteTime("fix-issue-94", 20*24*60*60)
		repository.setCherry("origin/fix-issue-94", "+ aaa\n")
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{
			"98 CLOSED main fix-issue-94 1111111111111111111111111111111111111111",
		}

		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findRemoteEntry(t, plan, "fix-issue-94")
		want := "1 commit not in origin/main; PR #98 closed, not merged"
		if entry.Remove || entry.Reason != want {
			t.Fatalf("closed PR branch = %+v, want reason %q", entry, want)
		}
	})

	t.Run("gh non-target base PR is not removal proof", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("unique")
		repository.setBranchTime("unique", 20*24*60*60)
		repository.setRev("unique", shaUnique)
		repository.setCherry("unique", "+ aaa\n+ bbb\n")
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{fmt.Sprintf("777 MERGED feature-base unique %s", shaUnique)}

		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findLocalEntry(t, plan, "unique")
		want := "2 commits not in origin/main; merged PR #777, branch moved since"
		if entry.Remove || entry.Reason != want {
			t.Fatalf("non-target base PR branch = %+v, want reason %q", entry, want)
		}
	})

	t.Run("gh protected origin branch kept", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addRemoteBranch("protected-branch")
		repository.setRemoteTime("protected-branch", 20*24*60*60)
		repository.markRemoteMerged("protected-branch")
		ghRunner := newFakeGH()
		ghRunner.protected["protected-branch"] = true

		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findRemoteEntry(t, plan, "protected-branch")
		if entry.Remove || entry.Reason != "protected on origin" {
			t.Fatalf("protected remote branch = %+v, want retained protected", entry)
		}
	})

	t.Run("no-gh mode skips gh and warns nothing", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("pr-branch")
		repository.setBranchTime("pr-branch", 20*24*60*60)
		repository.setRev("pr-branch", shaUnique)
		ghRunner := newFakeGH()
		ghRunner.repoErr = errors.New("gh must not be called")
		ghRunner.prRecords = []string{fmt.Sprintf("42 MERGED main pr-branch %s", shaUnique)}

		options := testOptions()
		options.NoGH = true
		result := runBuildPlan(t, repository, ghRunner, options)
		if !result.ok || result.status != 0 || result.stderr != "" {
			t.Fatalf("BuildPlan result = %+v, want clean success", result)
		}
		if ghRunner.calls != 0 {
			t.Fatalf("gh calls = %d, want 0", ghRunner.calls)
		}
		entry := findLocalEntry(t, result.plan, "pr-branch")
		if entry.Remove || entry.Reason != "unmerged" {
			t.Fatalf("no-gh PR branch = %+v, want retained unmerged", entry)
		}
	})

	t.Run("gh unavailable warns and continues", func(t *testing.T) {
		repository := newFakeRepository(t)
		ghRunner := newFakeGH()
		ghRunner.repoErr = errors.New("gh unavailable")

		options := testOptions()
		result := runBuildPlan(t, repository, ghRunner, options)
		if !result.ok || result.status != 0 {
			t.Fatalf("BuildPlan result = %+v, want success", result)
		}
		const want = "warning: gh merged-PR detection unavailable; squash-merges may be missed\n"
		if result.stderr != want {
			t.Fatalf("stderr = %q, want %q", result.stderr, want)
		}
	})

	t.Run("excluded globs keep matching entries", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("keep-me")
		repository.setBranchTime("keep-me", 20*24*60*60)
		repository.markMerged("keep-me")
		repository.addLocalBranch("feature/one")
		repository.setBranchTime("feature/one", 20*24*60*60)
		repository.markMerged("feature/one")
		repository.addLocalBranch("drop-me")
		repository.setBranchTime("drop-me", 20*24*60*60)
		repository.markMerged("drop-me")
		repository.addLocalBranch("escaped-a")
		repository.setBranchTime("escaped-a", 20*24*60*60)
		repository.markMerged("escaped-a")
		repository.addLocalBranch("posix-7")
		repository.setBranchTime("posix-7", 20*24*60*60)
		repository.markMerged("posix-7")
		repository.addRemoteBranch("keep-remote")
		repository.setRemoteTime("keep-remote", 20*24*60*60)
		repository.markRemoteMerged("keep-remote")
		keepWorktree := repository.addWorktree("keep-wt", "keep-wt", shaOld)
		repository.setWorktreeTime(keepWorktree, 20*24*60*60)
		repository.markMerged("keep-wt")
		keepDetached := repository.addDetachedWorktree("keep-detached", shaUnique)
		repository.setWorktreeTime(keepDetached, 20*24*60*60)
		repository.markMerged(shaUnique)
		repository.addLocalBranch("release-1")
		repository.setBranchTime("release-1", 20*24*60*60)
		repository.markMerged("release-1")
		repository.addLocalBranch("release-x")
		repository.setBranchTime("release-x", 20*24*60*60)
		repository.markMerged("release-x")
		repository.addLocalBranch("feature-é")
		repository.setBranchTime("feature-é", 20*24*60*60)
		repository.markMerged("feature-é")
		repository.addLocalBranch("feature-a")
		repository.setBranchTime("feature-a", 20*24*60*60)
		repository.markMerged("feature-a")

		options := testOptions()
		options.NoGH = true
		options.Excludes = []string{
			"keep-*", "feature/*", "*keep-detached*", "release-[0-9]",
			`escaped-\a`, "posix-[[:digit:]]", "feature-?",
		}
		plan := mustBuildPlan(t, repository, newFakeGH(), options)

		for _, branch := range []string{"keep-me", "feature/one", "escaped-a", "posix-7", "feature-é", "feature-a"} {
			entry := findLocalEntry(t, plan, branch)
			if entry.Remove || entry.Reason != "excluded (merged)" {
				t.Fatalf("excluded local branch %s = %+v, want retained excluded", branch, entry)
			}
		}
		if entry := findLocalEntry(t, plan, "drop-me"); !entry.Remove {
			t.Fatalf("non-excluded branch = %+v, want planned removal", entry)
		}
		if entry := findRemoteEntry(t, plan, "keep-remote"); entry.Remove ||
			entry.Reason != "excluded (merged)" {
			t.Fatalf("excluded remote branch = %+v, want retained excluded", entry)
		}
		if entry := findWorktreeEntry(t, plan, keepWorktree); entry.Remove ||
			entry.Reason != "excluded (merged)" {
			t.Fatalf("excluded worktree = %+v, want retained excluded", entry)
		}
		if entry := findWorktreeEntry(t, plan, keepDetached); entry.Remove ||
			entry.Reason != "excluded (merged)" {
			t.Fatalf("excluded detached worktree = %+v, want retained excluded", entry)
		}
		if entry := findLocalEntry(t, plan, "release-1"); entry.Remove ||
			entry.Reason != "excluded (merged)" {
			t.Fatalf("bracket-class excluded branch = %+v, want retained excluded", entry)
		}
		if entry := findLocalEntry(t, plan, "release-x"); !entry.Remove {
			t.Fatalf("non-matching bracket-class branch = %+v, want planned removal", entry)
		}
	})

	t.Run("fetch failure warns and continues without remote set-head failure", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.setFail(
			"fetch --prune --quiet origin",
			&proc.Error{ExitCode: 128, Stderr: "fatal: network down\n"},
		)
		repository.setFail(
			"remote set-head origin -a",
			&proc.Error{ExitCode: 128, Stderr: "fatal: no remote\n"},
		)
		options := testOptions()
		options.DryRun = false
		options.NoFetch = false
		options.NoGH = true

		result := runBuildPlan(t, repository, newFakeGH(), options)
		if !result.ok || result.status != 0 {
			t.Fatalf("BuildPlan result = %+v, want success", result)
		}
		const want = "warning: git fetch --prune origin failed; merge detection may be stale\n"
		if result.stderr != want {
			t.Fatalf("stderr = %q, want %q", result.stderr, want)
		}
	})

	t.Run("no-fetch skips fetch without warning", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.setFail(
			"fetch --prune --quiet origin",
			&proc.Error{ExitCode: 128, Stderr: "fatal: network down\n"},
		)
		options := testOptions()
		options.DryRun = false
		options.NoFetch = true
		options.NoGH = true

		result := runBuildPlan(t, repository, newFakeGH(), options)
		if !result.ok || result.status != 0 || result.stderr != "" {
			t.Fatalf("BuildPlan result = %+v, want clean success", result)
		}
	})

	t.Run("failing worktree list propagates stderr and status", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.setFail(
			"worktree list --porcelain",
			&proc.Error{ExitCode: 7, Stderr: "fatal: worktree list exploded\n"},
		)

		result := runBuildPlan(t, repository, newFakeGH(), testOptions())
		if result.ok || result.status != 7 {
			t.Fatalf("BuildPlan result = %+v, want failure status 7", result)
		}
		if result.stderr != "fatal: worktree list exploded\n" {
			t.Fatalf("stderr = %q, want propagated git stderr", result.stderr)
		}
	})

	t.Run("failing local branch list propagates stderr and status", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.setFail(
			"for-each-ref --format=%(refname:short) refs/heads",
			&proc.Error{ExitCode: 3, Stderr: "fatal: bad local refs\n"},
		)

		result := runBuildPlan(t, repository, newFakeGH(), testOptions())
		if result.ok || result.status != 3 {
			t.Fatalf("BuildPlan result = %+v, want failure status 3", result)
		}
		if result.stderr != "fatal: bad local refs\n" {
			t.Fatalf("stderr = %q, want propagated git stderr", result.stderr)
		}
	})

	t.Run("failing upstream for-each-ref propagates stderr and status", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("broken-upstream")
		repository.setBranchTime("broken-upstream", 20*24*60*60)
		repository.setFail(
			"for-each-ref --format=%(upstream:track) refs/heads/broken-upstream",
			&proc.Error{ExitCode: 9, Stderr: "fatal: bad upstream\n"},
		)
		options := testOptions()
		options.NoGH = true

		result := runBuildPlan(t, repository, newFakeGH(), options)
		if result.ok || result.status != 9 {
			t.Fatalf("BuildPlan result = %+v, want failure status 9", result)
		}
		if result.stderr != "fatal: bad upstream\n" {
			t.Fatalf("stderr = %q, want propagated git stderr", result.stderr)
		}
	})

	t.Run("failing origin for-each-ref propagates stderr and status", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.setFail(
			"for-each-ref --format=%(refname) refs/remotes/origin",
			&proc.Error{ExitCode: 11, Stderr: "fatal: bad origin refs\n"},
		)
		options := testOptions()
		options.NoGH = true

		result := runBuildPlan(t, repository, newFakeGH(), options)
		if result.ok || result.status != 11 {
			t.Fatalf("BuildPlan result = %+v, want failure status 11", result)
		}
		if result.stderr != "fatal: bad origin refs\n" {
			t.Fatalf("stderr = %q, want propagated git stderr", result.stderr)
		}
	})

	t.Run("not inside a git repository", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.setFail(
			"rev-parse --git-dir",
			&proc.Error{ExitCode: 128, Stderr: "fatal: not a git repository\n"},
		)

		result := runBuildPlan(t, repository, newFakeGH(), testOptions())
		if result.ok || result.status != 1 {
			t.Fatalf("BuildPlan result = %+v, want status 1 failure", result)
		}
		if result.stderr != "error: not inside a git repository\n" {
			t.Fatalf("stderr = %q, want not-a-repository error", result.stderr)
		}
	})

	t.Run("missing targets is an operational error", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.targets = nil
		options := testOptions()
		options.NoGH = true

		result := runBuildPlan(t, repository, newFakeGH(), options)
		if result.ok || result.status != 1 {
			t.Fatalf("BuildPlan result = %+v, want status 1 failure", result)
		}
		const want = "error: no origin/main or origin/release/* refs found (missing remote?)\n"
		if result.stderr != want {
			t.Fatalf("stderr = %q, want %q", result.stderr, want)
		}
	})

	t.Run("prunable worktree left for host", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addPrunableWorktree("gone", "gone-branch", shaOld)
		repository.setBranchTime("gone-branch", 20*24*60*60)
		options := testOptions()
		options.NoGH = true

		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		entry := findWorktreeEntry(t, plan, path)
		if entry.Remove || entry.Reason != "prunable; left for the host" {
			t.Fatalf("prunable worktree = %+v, want retained prunable", entry)
		}
	})

	t.Run("release target proves merge and release branch stays", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addReleaseTarget("origin/release/1.0")
		repository.addLocalBranch("backport")
		repository.setBranchTime("backport", 20*24*60*60)
		repository.ancestor["backport\x00origin/release/1.0"] = true
		repository.addRemoteBranch("release/1.0")
		repository.setRemoteTime("release/1.0", 20*24*60*60)
		repository.ancestor["origin/release/1.0\x00origin/release/1.0"] = true
		options := testOptions()
		options.NoGH = true

		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		if entry := findLocalEntry(t, plan, "backport"); !entry.Remove {
			t.Fatalf("release-target merged branch = %+v, want planned removal", entry)
		}
		release := findRemoteEntry(t, plan, "release/1.0")
		if release.Remove || release.Reason != "release branch" {
			t.Fatalf("release branch = %+v, want retained release branch", release)
		}
	})
}

func TestBuildPlanCancellation(t *testing.T) {
	t.Run("nil context uses background", func(t *testing.T) {
		repository := newFakeRepository(t)
		options := testOptions()
		options.NoGH = true
		deps := Deps{
			Git:        repository,
			GH:         newFakeGH(),
			Clock:      fixedClock{now: time.Unix(nowUnix, 0)},
			IsTerminal: func() bool { return false },
		}
		var stdout, stderr bytes.Buffer
		//nolint:staticcheck // nil context exercises the default background context
		plan, status, ok := BuildPlan(nil, options, deps, &stdout, &stderr)
		if !ok || status != 0 {
			t.Fatalf(
				"BuildPlan = (plan %+v, status %d, ok %v), want success",
				plan,
				status,
				ok,
			)
		}
	})

	t.Run("pre-canceled context fails silently", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var stdout, stderr bytes.Buffer
		plan, status, ok := BuildPlan(ctx, testOptions(), Deps{}, &stdout, &stderr)
		if ok || status != 1 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf(
				"BuildPlan = (plan %+v, status %d, ok %v, stdout %q, stderr %q), "+
					"want silent failure status 1",
				plan,
				status,
				ok,
				stdout.String(),
				stderr.String(),
			)
		}
	})

	cases := []struct {
		name    string
		command string
		options func() Options
	}{
		{
			name:    "during fetch",
			command: "fetch --prune --quiet origin",
			options: func() Options {
				options := testOptions()
				options.DryRun = false
				options.NoFetch = false
				options.NoGH = true
				return options
			},
		},
		{
			name:    "during planning",
			command: "for-each-ref --format=%(refname:short) refs/heads",
			options: func() Options {
				options := testOptions()
				options.NoGH = true
				return options
			},
		},
		{
			name:    "during git dir check",
			command: "rev-parse --git-dir",
			options: func() Options {
				options := testOptions()
				options.NoGH = true
				return options
			},
		},
		{
			name:    "during origin head lookup",
			command: "symbolic-ref --quiet --short refs/remotes/origin/HEAD",
			options: func() Options {
				options := testOptions()
				options.NoGH = true
				return options
			},
		},
		{
			name:    "during release refs lookup",
			command: "for-each-ref --format=%(refname:short) refs/remotes/origin/release/*",
			options: func() Options {
				options := testOptions()
				options.NoGH = true
				return options
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository := newFakeRepository(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			git := &cancelingCommandGit{
				fakeRepository: repository,
				cancel:         cancel,
				command:        tc.command,
			}
			deps := Deps{
				Git:        git,
				GH:         newFakeGH(),
				Clock:      fixedClock{now: time.Unix(nowUnix, 0)},
				IsTerminal: func() bool { return false },
			}
			var stdout, stderr bytes.Buffer
			plan, status, ok := BuildPlan(
				ctx, tc.options(), deps, &stdout, &stderr,
			)
			if ok || status != 1 {
				t.Fatalf(
					"BuildPlan = (plan %+v, status %d, ok %v), want silent failure status 1",
					plan,
					status,
					ok,
				)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf(
					"BuildPlan stdout=%q stderr=%q, want no diagnostics",
					stdout.String(),
					stderr.String(),
				)
			}
		})
	}
}

type cancelingAfterCommandGit struct {
	*fakeRepository

	cancel    context.CancelFunc
	command   string
	triggered bool
}

func (g *cancelingAfterCommandGit) Run(
	ctx context.Context,
	repo string,
	args ...string,
) (string, error) {
	output, err := g.fakeRepository.Run(ctx, repo, args...)
	if !g.triggered && strings.Join(args, " ") == g.command {
		g.triggered = true
		g.cancel()
	}
	return output, err
}

func (g *cancelingAfterCommandGit) RunInput(
	ctx context.Context,
	repo string,
	_ string,
	args ...string,
) (string, error) {
	return g.Run(ctx, repo, args...)
}

func TestBuildPlanCancellationStopsPlanningLoops(t *testing.T) {
	cases := []struct {
		name    string
		command string
		setup   func(*testing.T) *fakeRepository
	}{
		{
			name:    "worktree loop",
			command: "log -1 --format=%ct HEAD",
			setup: func(t *testing.T) *fakeRepository {
				repository := newFakeRepository(t)
				oldWorkPath := repository.addWorktree("oldwork", "old-work", shaOld)
				repository.setWorktreeTime(oldWorkPath, 20*24*60*60)
				repository.markMerged("old-work")
				return repository
			},
		},
		{
			name:    "local branch loop",
			command: "for-each-ref --format=%(upstream:track) refs/heads/first",
			setup: func(t *testing.T) *fakeRepository {
				repository := newFakeRepository(t)
				repository.addLocalBranch("first")
				repository.addLocalBranch("second")
				return repository
			},
		},
		{
			name:    "remote branch loop",
			command: "log -1 --format=%ct refs/remotes/origin/first",
			setup: func(t *testing.T) *fakeRepository {
				repository := newFakeRepository(t)
				repository.addRemoteBranch("first")
				repository.addRemoteBranch("second")
				return repository
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository := tc.setup(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			git := &cancelingAfterCommandGit{
				fakeRepository: repository,
				cancel:         cancel,
				command:        tc.command,
			}
			deps := Deps{
				Git:        git,
				GH:         newFakeGH(),
				Clock:      fixedClock{now: time.Unix(nowUnix, 0)},
				IsTerminal: func() bool { return false },
			}
			options := testOptions()
			options.NoGH = true
			var stdout, stderr bytes.Buffer
			plan, status, ok := BuildPlan(ctx, options, deps, &stdout, &stderr)
			if ok || status != 1 {
				t.Fatalf(
					"BuildPlan = (plan %+v, status %d, ok %v), want silent failure status 1",
					plan,
					status,
					ok,
				)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf(
					"BuildPlan stdout=%q stderr=%q, want no diagnostics",
					stdout.String(),
					stderr.String(),
				)
			}
		})
	}
}

func TestBuildPlanCancellationDuringPullRequests(t *testing.T) {
	for _, trigger := range []string{"repo", "pr"} {
		t.Run(trigger, func(t *testing.T) {
			repository := newFakeRepository(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ghRunner := &cancelingGH{
				fakeGH:  newFakeGH(),
				cancel:  cancel,
				trigger: trigger,
			}
			deps := Deps{
				Git:        repository,
				GH:         ghRunner,
				Clock:      fixedClock{now: time.Unix(nowUnix, 0)},
				IsTerminal: func() bool { return false },
			}
			var stdout, stderr bytes.Buffer
			plan, status, ok := BuildPlan(
				ctx, testOptions(), deps, &stdout, &stderr,
			)
			if ok || status != 1 {
				t.Fatalf(
					"BuildPlan = (plan %+v, status %d, ok %v), want silent failure status 1",
					plan,
					status,
					ok,
				)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf(
					"BuildPlan stdout=%q stderr=%q, want no diagnostics",
					stdout.String(),
					stderr.String(),
				)
			}
		})
	}
}

func TestBuildPlanCancellationAfterCommands(t *testing.T) {
	cases := []struct {
		name    string
		command string
		setup   func(*fakeRepository)
	}{
		{
			name:    "after common dir lookup",
			command: "rev-parse --git-common-dir",
			setup:   func(*fakeRepository) {},
		},
		{
			name:    "after final worktree",
			command: "log -1 --format=%ct HEAD",
			setup:   func(*fakeRepository) {},
		},
		{
			name:    "after final local branch",
			command: "for-each-ref --format=%(upstream:track) refs/heads/last",
			setup: func(repository *fakeRepository) {
				repository.addLocalBranch("last")
			},
		},
		{
			name:    "after final remote branch",
			command: "cherry origin/main origin/last",
			setup: func(repository *fakeRepository) {
				repository.addRemoteBranch("last")
			},
		},
		{
			name:    "during target candidate loop",
			command: "rev-parse --verify --quiet origin/main",
			setup:   func(*fakeRepository) {},
		},
		{
			name:    "after target candidate loop",
			command: "rev-parse --verify --quiet origin/trunk",
			setup: func(repository *fakeRepository) {
				repository.defaultRef = "origin/trunk"
				repository.targets = append(repository.targets, "origin/trunk")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository := newFakeRepository(t)
			tc.setup(repository)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			git := &cancelingAfterCommandGit{
				fakeRepository: repository,
				cancel:         cancel,
				command:        tc.command,
			}
			deps := Deps{
				Git:        git,
				GH:         newFakeGH(),
				Clock:      fixedClock{now: time.Unix(nowUnix, 0)},
				IsTerminal: func() bool { return false },
			}
			options := testOptions()
			options.NoGH = true
			var stdout, stderr bytes.Buffer
			plan, status, ok := BuildPlan(ctx, options, deps, &stdout, &stderr)
			if ok || status != 1 {
				t.Fatalf(
					"BuildPlan = (plan %+v, status %d, ok %v), want silent failure status 1",
					plan,
					status,
					ok,
				)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf(
					"BuildPlan stdout=%q stderr=%q, want no diagnostics",
					stdout.String(),
					stderr.String(),
				)
			}
		})
	}
}

func TestPlannerBuildRejectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	planner := &planner{ctx: ctx, options: testOptions()}
	if _, status, ok := planner.build(); ok || status != 1 {
		t.Fatalf("build() = ok %v status %d, want false/1", ok, status)
	}
}

func TestBuildPlanWorktreeEdgeCases(t *testing.T) {
	t.Run("missing origin HEAD defaults to origin/main", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.defaultRef = ""
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		if !slices.Contains(plan.Targets, originMain) {
			t.Fatalf("plan.Targets = %q, want origin/main", plan.Targets)
		}
	})

	t.Run("bare worktree is skipped", func(t *testing.T) {
		repository := newFakeRepository(t)
		barePath := filepath.Join(repository.root, "bare.git")
		repository.worktrees = append(repository.worktrees, fakeWorktree{
			path: barePath,
			bare: true,
		})
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		for _, entry := range plan.Worktrees {
			if entry.Path == barePath {
				t.Fatalf("bare worktree appeared in plan: %+v", entry)
			}
		}
	})

	t.Run("worktree with missing directory becomes prunable", func(t *testing.T) {
		repository := newFakeRepository(t)
		missingPath := filepath.Join(repository.root, "missing-worktree")
		repository.worktrees = append(repository.worktrees, fakeWorktree{
			path:   missingPath,
			branch: "missing",
			head:   shaOld,
		})
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		entry := findWorktreeEntry(t, plan, missingPath)
		if entry.Remove || entry.Reason != reasonPrunable {
			t.Fatalf("missing worktree = %+v, want retained prunable", entry)
		}
	})

	t.Run("detached worktree without directory is retained", func(t *testing.T) {
		planner := &planner{options: testOptions()}
		entry := planner.planWorktree(worktree{
			path: filepath.Join(t.TempDir(), "missing"),
		})
		if entry.Remove || entry.Reason != reasonDetached || entry.Ref != "" {
			t.Fatalf("detached missing worktree = %+v, want retained detached", entry)
		}
	})

	t.Run("current worktree falls back to working directory", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.currentWorktree = ""
		options := testOptions()
		options.NoGH = true
		result := runBuildPlan(t, repository, newFakeGH(), options)
		if !result.ok || result.status != 0 {
			t.Fatalf("BuildPlan result = %+v, want success", result)
		}
		mainEntry := findWorktreeEntry(
			t, result.plan, filepath.Join(repository.root, "main"),
		)
		if mainEntry.Reason == reasonCurrentWorktree {
			t.Fatalf("main worktree = %+v, want non-current fallback", mainEntry)
		}
	})

	t.Run("empty git common dir skips config paths", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.commonDir = ""
		options := testOptions()
		options.NoGH = true
		result := runBuildPlan(t, repository, newFakeGH(), options)
		if !result.ok || result.status != 0 {
			t.Fatalf("BuildPlan result = %+v, want success", result)
		}
	})

	t.Run("relative git common dir resolves against working directory", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.commonDir = ".git"
		options := testOptions()
		options.NoGH = true
		result := runBuildPlan(t, repository, newFakeGH(), options)
		if !result.ok || result.status != 0 {
			t.Fatalf("BuildPlan result = %+v, want success", result)
		}
	})

	t.Run("release worktree is kept", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addWorktree("release-wt", "release/2.0", shaOld)
		repository.setWorktreeTime(path, 20*24*60*60)
		repository.markMerged("release/2.0")
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		entry := findWorktreeEntry(t, plan, path)
		if entry.Remove || entry.Reason != reasonReleaseBranch {
			t.Fatalf("release worktree = %+v, want retained release branch", entry)
		}
	})

	t.Run("merged worktree younger than older-than is kept", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addWorktree("young-wt", "young-wt", shaOld)
		repository.setWorktreeTime(path, 3599)
		repository.markMerged("young-wt")
		options := testOptions()
		options.NoGH = true
		options.OlderThan = time.Hour
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		entry := findWorktreeEntry(t, plan, path)
		if entry.Remove || entry.Reason != reasonYoungerOlderThan {
			t.Fatalf("young worktree = %+v, want retained younger", entry)
		}
	})

	t.Run("fresh detached worktree merged via PR is kept", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addDetachedWorktree("detached-pr-fresh", shaUnique)
		repository.setWorktreeTime(path, 20*24*60*60)
		repository.setReflogAge(path, 60)
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{
			fmt.Sprintf("77 MERGED main feature %s", shaUnique),
		}
		options := testOptions()
		options.FreshAfter = 30 * time.Minute
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findWorktreeEntry(t, plan, path)
		if entry.Remove || entry.Reason != reasonFreshSession || !entry.Fresh {
			t.Fatalf("fresh detached PR worktree = %+v, want retained fresh", entry)
		}
	})
}

func TestBuildPlanBranchDecisions(t *testing.T) {
	t.Run("local branch reasons", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.currentBranch = "work-branch"
		for _, branch := range []string{"main", "work-branch", "release/1.0"} {
			repository.addLocalBranch(branch)
			repository.setBranchTime(branch, 20*24*60*60)
			repository.markMerged(branch)
		}
		checkedOutPath := repository.addWorktree(
			"checked-wt", "checked-out", shaOld,
		)
		repository.setWorktreeTime(checkedOutPath, 20*24*60*60)
		repository.markMerged("checked-out")
		repository.setStatus(checkedOutPath, "?? dirty.txt\n")
		repository.addLocalBranch("checked-out")
		repository.setBranchTime("checked-out", 20*24*60*60)
		repository.markMerged("checked-out")

		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		wants := map[string]string{
			"main":        reasonDefaultBranch,
			"work-branch": reasonCurrentBranch,
			"release/1.0": reasonReleaseBranch,
			"checked-out": reasonCheckedOut,
		}
		for branch, wantReason := range wants {
			entry := findLocalEntry(t, plan, branch)
			if entry.Remove || entry.Reason != wantReason {
				t.Fatalf(
					"local branch %s = %+v, want retained reason %q",
					branch,
					entry,
					wantReason,
				)
			}
		}
	})

	t.Run("remote branch reasons", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addRemoteBranch("HEAD")
		repository.addRemoteBranch("main")
		repository.setRemoteTime("main", 20*24*60*60)
		repository.markRemoteMerged("main")
		repository.addRemoteBranch("too-young-remote")
		repository.setRemoteTime("too-young-remote", 3599)
		repository.markRemoteMerged("too-young-remote")

		options := testOptions()
		options.NoGH = true
		options.OlderThan = time.Hour
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		for _, entry := range plan.Remote {
			if entry.Branch == "HEAD" {
				t.Fatalf("origin HEAD appeared in plan: %+v", entry)
			}
		}
		mainEntry := findRemoteEntry(t, plan, "main")
		if mainEntry.Remove || mainEntry.Reason != reasonDefaultBranch {
			t.Fatalf("main remote = %+v, want retained default branch", mainEntry)
		}
		young := findRemoteEntry(t, plan, "too-young-remote")
		if young.Remove || young.Reason != reasonYoungerOlderThan {
			t.Fatalf("young remote = %+v, want retained younger", young)
		}
	})
}

func TestBuildPlanPullRequestEdgeCases(t *testing.T) {
	t.Run("malformed PR record is skipped", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("pr-branch")
		repository.setBranchTime("pr-branch", 20*24*60*60)
		repository.setRev("pr-branch", shaUnique)
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{
			"short record",
			fmt.Sprintf("42 MERGED main pr-branch %s", shaUnique),
		}
		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findLocalEntry(t, plan, "pr-branch")
		if !entry.Remove {
			t.Fatalf("merged PR branch = %+v, want planned removal", entry)
		}
	})

	t.Run("PR list failure warns and continues", func(t *testing.T) {
		repository := newFakeRepository(t)
		ghRunner := newFakeGH()
		ghRunner.prErr = errors.New("pr list failed")
		result := runBuildPlan(t, repository, ghRunner, testOptions())
		if !result.ok || result.status != 0 {
			t.Fatalf("BuildPlan result = %+v, want success", result)
		}
		if result.stderr != ghUnavailableWarning+"\n" {
			t.Fatalf("stderr = %q, want gh unavailable warning", result.stderr)
		}
	})

	t.Run("detached worktree matches PR record by oid", func(t *testing.T) {
		repository := newFakeRepository(t)
		path := repository.addDetachedWorktree("detached-pr", shaUnique)
		repository.setWorktreeTime(path, 20*24*60*60)
		repository.setCherry(shaUnique, "+ aaa\n")
		ghRunner := newFakeGH()
		ghRunner.prRecords = []string{
			fmt.Sprintf("10 CLOSED main other-branch %s", shaShared),
			fmt.Sprintf("11 CLOSED main yet-another %s", shaUnique),
		}
		options := testOptions()
		plan := mustBuildPlan(t, repository, ghRunner, options)
		entry := findWorktreeEntry(t, plan, path)
		want := "detached; 1 commit not in origin/main; PR #11 closed, not merged"
		if entry.Remove || entry.Reason != want {
			t.Fatalf("detached PR worktree = %+v, want reason %q", entry, want)
		}
	})
}

func TestBuildPlanAutoMergeParsing(t *testing.T) {
	t.Run("blank merge line is skipped", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("blank-merge")
		repository.setBranchTime("blank-merge", 20*24*60*60)
		repository.setCherry("blank-merge", "- aaa\n")
		repository.merges["origin/main..blank-merge"] = []string{"", "merge-auto"}
		repository.mergeTrees["merge-auto"] = "tree-auto"
		repository.trees["merge-auto"] = "tree-auto"
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		entry := findLocalEntry(t, plan, "blank-merge")
		if !entry.Remove {
			t.Fatalf("blank merge line branch = %+v, want planned removal", entry)
		}
	})

	t.Run("merge-tree failure keeps branch unmerged", func(t *testing.T) {
		repository := newFakeRepository(t)
		repository.addLocalBranch("bad-merge")
		repository.setBranchTime("bad-merge", 20*24*60*60)
		repository.setCherry("bad-merge", "- bbb\n")
		repository.merges["origin/main..bad-merge"] = []string{"merge-error"}
		options := testOptions()
		options.NoGH = true
		plan := mustBuildPlan(t, repository, newFakeGH(), options)
		entry := findLocalEntry(t, plan, "bad-merge")
		if entry.Remove || entry.Reason != "unmerged" {
			t.Fatalf("merge-tree failure branch = %+v, want retained unmerged", entry)
		}
	})
}

func TestUnmergedNoteWithEmptyDefaultRef(t *testing.T) {
	repository := newFakeRepository(t)
	repository.setCherry("feature", "+ aaa\n")
	planner := &planner{
		ctx:        context.Background(),
		deps:       Deps{Git: repository},
		repo:       ".",
		defaultRef: "",
	}
	got := planner.unmergedNote("feature", "feature")
	const want = "1 commit not in origin/main"
	if got != want {
		t.Fatalf("unmergedNote() = %q, want %q", got, want)
	}
}

func TestWithGoneUpstream(t *testing.T) {
	cases := []struct {
		reason string
		gone   bool
		want   string
	}{
		{reason: "unmerged", gone: true, want: "unmerged, gone upstream"},
		{reason: "", gone: true, want: "gone upstream"},
		{reason: "unmerged", gone: false, want: "unmerged"},
		{reason: "", gone: false, want: ""},
	}
	for _, tc := range cases {
		if got := withGoneUpstream(tc.reason, tc.gone); got != tc.want {
			t.Errorf(
				"withGoneUpstream(%q, %v) = %q, want %q",
				tc.reason,
				tc.gone,
				got,
				tc.want,
			)
		}
	}
}

func newConfigFixture(
	t *testing.T,
	dir, branch, symlink string,
) (*fakeRepository, string) {
	t.Helper()
	repository := newFakeRepository(t)
	oldWorkPath := repository.addWorktree("oldwork", "old-work", shaOld)
	repository.setWorktreeTime(oldWorkPath, 20*24*60*60)
	repository.markMerged("old-work")

	configPath := repository.addWorktree(dir, branch, shaOld)
	repository.setWorktreeTime(configPath, 20*24*60*60)
	repository.addLocalBranch(branch)
	repository.setBranchTime(branch, 20*24*60*60)
	repository.markMerged(branch)
	repository.addRemoteBranch(branch)
	repository.setRemoteTime(branch, 20*24*60*60)
	repository.markRemoteMerged(branch)

	repository.addLocalBranch("stale-branch")
	repository.setBranchTime("stale-branch", 20*24*60*60)
	repository.markMerged("stale-branch")

	if symlink == "none" {
		return repository, configPath
	}
	agentsDir := filepath.Join(repository.root, ".agents-sandbox")
	if err := os.MkdirAll(agentsDir, 0o750); err != nil {
		t.Fatalf("create .agents-sandbox: %v", err)
	}
	targetDir := filepath.Join(configPath, ".agents-sandbox")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("create target .agents-sandbox: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(targetDir, "nested"), 0o750); err != nil {
		t.Fatalf("create nested .agents-sandbox dir: %v", err)
	}
	sourceDir := filepath.Join(configPath, "src")
	if err := os.MkdirAll(sourceDir, 0o750); err != nil {
		t.Fatalf("create source dir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(agentsDir, ".hidden"),
		[]byte("hidden"),
		0o600,
	); err != nil {
		t.Fatalf("write hidden config entry: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(agentsDir, "notes.txt"),
		[]byte("notes"),
		0o600,
	); err != nil {
		t.Fatalf("write regular config entry: %v", err)
	}
	var target string
	switch symlink {
	case "relative":
		target = filepath.Join("..", dir, ".agents-sandbox", "Dockerfile")
	case "absolute":
		target = filepath.Join(targetDir, "Dockerfile")
	default:
		t.Fatalf("unknown symlink mode %q", symlink)
	}
	symlinks := []struct {
		name   string
		target string
	}{
		{name: "Dockerfile", target: target},
		{
			name:   "Nested",
			target: filepath.Join("..", dir, ".agents-sandbox", "nested", "Dockerfile"),
		},
		{name: "Broken", target: filepath.Join("..", dir, "missing", "Dockerfile")},
		{name: "Outside", target: filepath.Join("..", dir, "src", "Dockerfile")},
	}
	for _, link := range symlinks {
		if err := os.Symlink(link.target, filepath.Join(agentsDir, link.name)); err != nil {
			t.Fatalf("symlink %s: %v", link.target, err)
		}
	}
	return repository, configPath
}

func TestShellMatch(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{pattern: "*", name: "a/b", want: true},
		{pattern: "feature/*", name: "feature/one/two", want: true},
		{pattern: "v?", name: "v1", want: true},
		{pattern: "v?", name: "v12", want: false},
		{pattern: "release-[0-9]", name: "release-5", want: true},
		{pattern: "release-[0-9]", name: "release-a", want: false},
		{pattern: "release-[a-c]", name: "release-b", want: true},
		{pattern: "release-[a-c]", name: "release-d", want: false},
		{pattern: "skip-[!0-9]", name: "skip-a", want: true},
		{pattern: "skip-[!0-9]", name: "skip-5", want: false},
		{pattern: "skip-[^0-9]", name: "skip-a", want: true},
		{pattern: "skip-[^0-9]", name: "skip-5", want: false},
		{pattern: "keep-[a-]", name: "keep--", want: true},
		{pattern: "*[0-9]", name: "abc7", want: true},
		{pattern: "*[0-9]", name: "abc", want: false},
		{pattern: "a[b", name: "a[b", want: true},
		{pattern: "[]a]", name: "]", want: true},
		{pattern: "[]a]", name: "a", want: true},
		{pattern: "[]a]", name: "b", want: false},
		{pattern: `keep-\a`, name: "keep-a", want: true},
		{pattern: `keep-\a`, name: "keep-b", want: false},
		{pattern: `keep-\*`, name: "keep-*", want: true},
		{pattern: `keep-\*`, name: "keep-a", want: false},
		{pattern: `keep-[\a]`, name: "keep-a", want: true},
		{pattern: `keep-[\]a]`, name: "keep-]", want: true},
		{pattern: "feature-[[:digit:]]", name: "feature-1", want: true},
		{pattern: "feature-[[:digit:]]", name: "feature-a", want: false},
		{pattern: "feature-[[:alpha:]_]", name: "feature-_", want: true},
		{pattern: "feature-[[:alpha:]_]", name: "feature-7", want: false},
		{pattern: "feature-[![:digit:]]", name: "feature-a", want: true},
		{pattern: "feature-[![:digit:]]", name: "feature-1", want: false},
		{pattern: "feature-[[:alnum:]-]", name: "feature--", want: true},
		{pattern: "feature-?", name: "feature-é", want: true},
		{pattern: "feature-?", name: "feature-a", want: true},
		{pattern: "feature-?", name: "feature-éx", want: false},
		{pattern: "feature-[é]", name: "feature-é", want: true},
		{pattern: "feature-[à-é]", name: "feature-ç", want: true},
		{pattern: "feature-[à-é]", name: "feature-z", want: false},
		{pattern: `feature-\é`, name: "feature-é", want: true},
		{pattern: "a[", name: "a[", want: true},
		{pattern: "a[", name: "ab", want: false},
		{pattern: `feature-[\`, name: `feature-[\`, want: true},
		{pattern: `feature-[\`, name: "feature-[", want: false},
		{pattern: `keep-\`, name: `keep-\`, want: true},
		{pattern: `keep-\`, name: "keep-a", want: false},
		{pattern: "feature-[a-[:digit:]]", name: "feature-5", want: true},
		{pattern: "feature-[a-[:digit:]]", name: "feature-b", want: false},
	}
	for _, tc := range cases {
		if got := shellMatch(tc.pattern, tc.name); got != tc.want {
			t.Errorf("shellMatch(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func TestBuildPlanRefreshRemoteUsesInteractiveGit(t *testing.T) {
	const setHead = "remote set-head origin -a"
	cases := []struct {
		name            string
		noFetch         bool
		wantInteractive []string
	}{
		{
			name:            "fetch and set-head",
			noFetch:         false,
			wantInteractive: []string{"fetch --prune --quiet origin", setHead},
		},
		{
			name:            "no-fetch still sets head interactively",
			noFetch:         true,
			wantInteractive: []string{setHead},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository := newFakeRepository(t)
			runner := &interactiveRepository{fakeRepository: repository}
			options := testOptions()
			options.DryRun = false
			options.NoFetch = tc.noFetch
			options.NoGH = true

			result := runBuildPlanWithDeps(t, repository, newFakeGH(), options, func(deps *Deps) {
				deps.Git = runner
			})
			if !result.ok || result.status != 0 {
				t.Fatalf("BuildPlan result = %+v, want success", result)
			}
			if !slices.Equal(runner.interactive, tc.wantInteractive) {
				t.Fatalf("interactive calls = %q, want %q", runner.interactive, tc.wantInteractive)
			}
			for _, command := range tc.wantInteractive {
				if slices.Contains(runner.regular, command) {
					t.Fatalf("regular calls = %q, want %q only on the interactive path", runner.regular, command)
				}
			}
		})
	}
}

func TestDefaultDeps(t *testing.T) {
	deps := DefaultDeps()
	if deps.Git == nil || deps.GH == nil || deps.Clock == nil || deps.IsTerminal == nil {
		t.Fatalf("DefaultDeps() = %+v, want all seams populated", deps)
	}
	filled := Deps{}.withDefaults()
	if filled.Git == nil || filled.GH == nil || filled.Clock == nil ||
		filled.IsTerminal == nil || filled.readBirthTime == nil {
		t.Fatalf("Deps{}.withDefaults() = %+v, want all seams populated", filled)
	}
	_ = defaultIsTerminal()
}

func TestShellPOSIXClasses(t *testing.T) {
	cases := []struct {
		name string
		yes  rune
		no   rune
	}{
		{name: "alnum", yes: 'a', no: '-'},
		{name: "alpha", yes: 'a', no: '5'},
		{name: "blank", yes: ' ', no: 'a'},
		{name: "cntrl", yes: '\n', no: 'a'},
		{name: "digit", yes: '5', no: 'a'},
		{name: "graph", yes: '!', no: ' '},
		{name: "lower", yes: 'a', no: 'A'},
		{name: "print", yes: ' ', no: '\n'},
		{name: "punct", yes: '!', no: 'a'},
		{name: "space", yes: ' ', no: 'a'},
		{name: "upper", yes: 'A', no: 'a'},
		{name: "xdigit", yes: 'a', no: 'g'},
	}
	for _, tc := range cases {
		if !isShellPOSIXClass(tc.name) {
			t.Errorf("isShellPOSIXClass(%q) = false, want true", tc.name)
		}
		if !matchShellPOSIXClass(tc.name, tc.yes) {
			t.Errorf("matchShellPOSIXClass(%q, %q) = false, want true", tc.name, tc.yes)
		}
		if matchShellPOSIXClass(tc.name, tc.no) {
			t.Errorf("matchShellPOSIXClass(%q, %q) = true, want false", tc.name, tc.no)
		}
	}
	if isShellPOSIXClass("bogus") {
		t.Error("isShellPOSIXClass(bogus) = true, want false")
	}
	if matchShellPOSIXClass("bogus", 'a') {
		t.Error("matchShellPOSIXClass(bogus, a) = true, want false")
	}
}

func TestCanonicalDir(t *testing.T) {
	dir := t.TempDir()
	if got, ok := canonicalDir(dir); !ok || got == "" {
		t.Fatalf("canonicalDir(%q) = (%q, %v), want resolved directory", dir, got, ok)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if got, ok := canonicalDir(file); ok || got != "" {
		t.Fatalf("canonicalDir(file) = (%q, %v), want rejected", got, ok)
	}
	if got, ok := canonicalDir(filepath.Join(dir, "missing")); ok || got != "" {
		t.Fatalf("canonicalDir(missing) = (%q, %v), want rejected", got, ok)
	}

	t.Run("rejects relative path without working directory", func(t *testing.T) {
		removed := t.TempDir()
		t.Chdir(removed)
		if err := os.Remove(removed); err != nil {
			t.Fatalf("remove working directory: %v", err)
		}
		if got, ok := canonicalDir("relative"); ok || got != "" {
			t.Fatalf("canonicalDir(relative) = (%q, %v), want rejected", got, ok)
		}
	})
}

func stubReadBirthTimeStat(t *testing.T, replacement func(string) birthTimeStat) {
	t.Helper()
	previous := readBirthTimeStat
	readBirthTimeStat = replacement
	t.Cleanup(func() { readBirthTimeStat = previous })
}

func TestFileBirthTime(t *testing.T) {
	t.Run("positive result", func(t *testing.T) {
		stubReadBirthTimeStat(t, func(string) birthTimeStat {
			return birthTimeStat{valid: true, seconds: nowUnix}
		})
		birth, ok := fileBirthTime("ignored")
		if !ok || birth != nowUnix {
			t.Fatalf("fileBirthTime = (%d, %v), want (%d, true)", birth, ok, nowUnix)
		}
	})

	t.Run("invalid stat", func(t *testing.T) {
		stubReadBirthTimeStat(t, func(string) birthTimeStat {
			return birthTimeStat{valid: false, seconds: nowUnix}
		})
		if _, ok := fileBirthTime("ignored"); ok {
			t.Fatal("fileBirthTime(invalid) = ok, want false")
		}
	})

	t.Run("non-positive seconds", func(t *testing.T) {
		for _, seconds := range []int64{0, -10} {
			stubReadBirthTimeStat(t, func(string) birthTimeStat {
				return birthTimeStat{valid: true, seconds: seconds}
			})
			if _, ok := fileBirthTime("ignored"); ok {
				t.Fatalf("fileBirthTime(seconds=%d) = ok, want false", seconds)
			}
		}
	})

	t.Run("real filesystem call", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "created")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		if birth, ok := fileBirthTime(path); ok && birth <= 0 {
			t.Fatalf("fileBirthTime(%q) = (%d, true), want positive seconds", path, birth)
		}
		if _, ok := fileBirthTime(filepath.Join(t.TempDir(), "missing")); ok {
			t.Fatal("fileBirthTime(missing) = ok, want false")
		}
	})
}

func TestCollectProtectedPathCandidateGuards(t *testing.T) {
	candidatePlanner := &planner{options: testOptions()}
	candidatePlanner.collectProtectedPathCandidate("")
	candidatePlanner.collectProtectedPathCandidate(filepath.Join(t.TempDir(), "missing"))
	if len(candidatePlanner.configProtectedPaths) != 0 {
		t.Fatalf(
			"configProtectedPaths = %q, want none",
			candidatePlanner.configProtectedPaths,
		)
	}

	t.Run("unreadable sandbox directory is ignored", func(t *testing.T) {
		root := t.TempDir()
		sandbox := filepath.Join(root, ".agents-sandbox")
		if err := os.Mkdir(sandbox, 0o750); err != nil {
			t.Fatalf("create .agents-sandbox: %v", err)
		}
		if err := os.Chmod(sandbox, 0); err != nil {
			t.Fatalf("make .agents-sandbox unreadable: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(sandbox, 0o750) })
		planner := &planner{options: testOptions()}
		planner.collectProtectedPathCandidate(root)
		if len(planner.configProtectedPaths) != 0 {
			t.Fatalf(
				"configProtectedPaths = %q, want none",
				planner.configProtectedPaths,
			)
		}
	})
}
