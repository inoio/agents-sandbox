package cleanup

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	kindWorktree = "worktree"
	kindLocal    = "local"
	kindRemote   = "remote"

	methodAncestry = "ancestry"
	methodPR       = "pr"
	methodPatch    = "patch"

	reasonPrunable         = "prunable; left for the host"
	reasonCurrentWorktree  = "current worktree"
	reasonConfigProtected  = "config mirror; protected"
	reasonDetached         = "detached"
	reasonReleaseBranch    = "release branch"
	reasonExcludedMerged   = "excluded (merged)"
	reasonDefaultOrNewer   = "default branch or newer; kept"
	reasonFreshSession     = "fresh session; kept"
	reasonYoungerOlderThan = "younger than --older-than (merged)"
	reasonDirtyMerged      = "dirty (merged); use --force"
	reasonMergedRemoteOnly = "merged (--remote-only)"
	reasonDefaultBranch    = "default branch"
	reasonCurrentBranch    = "current branch"
	reasonCheckedOut       = "checked out in a worktree"
	reasonMergedLocalOnly  = "merged (--local-only)"
	reasonProtectedOrigin  = "protected on origin"
	configMirrorBranch     = "agents-sandbox-config"
	configDirName          = "config"
	originRemote           = "origin/"
	originMain             = "origin/main"
	originHeadRef          = "refs/remotes/origin/HEAD"
	ghUnavailableWarning   = "warning: gh merged-PR detection unavailable; squash-merges may be missed"
	fetchFailedWarning     = "warning: git fetch --prune origin failed; merge detection may be stale"
	noTargetsError         = "error: no origin/main or origin/release/* refs found (missing remote?)"
	notRepositoryError     = "error: not inside a git repository"
	remainingStateMerged   = "MERGED"
	remainingStateClosed   = "CLOSED"
	commitTimeFormat       = "%ct"
)

var reflogTimestampPattern = regexp.MustCompile(`HEAD@\{([0-9]+)\}`)

type worktree struct {
	path     string
	branch   string
	bare     bool
	prunable bool
}

type prRecord struct {
	number string
	state  string
	base   string
	head   string
	oid    string
}

type prPair struct {
	head string
	oid  string
}

type planner struct {
	ctx     context.Context
	options Options
	deps    Deps
	stderr  io.Writer

	now          int64
	repo         string
	targets      []string
	defaultRef   string
	localDefault string

	ghAvailable bool
	repoSlug    string
	mergedPairs []prPair
	prRecords   []prRecord

	worktrees               []worktree
	currentWorktree         string
	currentBranch           string
	configProtectedPaths    []string
	configProtectedBranches []string
}

// BuildPlan computes the cleanup eligibility plan without prompting or
// mutating anything. A false ok means an operational error was printed to
// stderr along with its status.
func BuildPlan(
	ctx context.Context,
	options Options,
	deps Deps,
	_ io.Writer,
	stderr io.Writer,
) (Plan, int, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return Plan{}, 1, false
	}
	deps = deps.withDefaults()
	//nolint:exhaustruct_v5 // remaining plan state starts zeroed
	p := &planner{
		ctx:     ctx,
		options: options,
		deps:    deps,
		stderr:  stderr,
		now:     deps.Clock.Now().Unix(),
		repo:    ".",
	}
	if status, ok := p.prepare(); !ok {
		return Plan{}, status, false
	}
	plan, status, ok := p.build()
	if !ok {
		return Plan{}, status, false
	}
	return plan, 0, true
}

func (p *planner) prepare() (int, bool) {
	if _, err := p.deps.Git.Run(p.ctx, p.repo, "rev-parse", "--git-dir"); err != nil {
		if p.ctx.Err() != nil {
			return 1, false
		}
		fmt.Fprintln(p.stderr, notRepositoryError)
		return 1, false
	}
	p.refreshRemote()
	if p.ctx.Err() != nil {
		return 1, false
	}
	if status, ok := p.resolveTargets(); !ok {
		return status, false
	}
	p.loadPullRequests()
	if p.ctx.Err() != nil {
		return 1, false
	}
	worktrees, status, ok := p.loadWorktrees()
	if !ok {
		return status, false
	}
	p.worktrees = worktrees
	p.resolveCurrentWorktree()
	p.currentBranch = strings.TrimSpace(
		p.runIgnoringErrors(p.repo, "symbolic-ref", "--quiet", "--short", "HEAD"),
	)
	p.localDefault = strings.TrimPrefix(p.defaultRef, originRemote)
	p.collectConfigProtectedPaths()
	p.collectConfigProtectedBranches()
	if p.ctx.Err() != nil {
		return 1, false
	}
	return 0, true
}

func (p *planner) refreshRemote() {
	if p.options.DryRun {
		return
	}
	if !p.options.NoFetch {
		if _, err := p.deps.Git.Run(
			p.ctx, p.repo, "fetch", "--prune", "--quiet", "origin",
		); err != nil {
			if p.ctx.Err() == nil {
				fmt.Fprintln(p.stderr, fetchFailedWarning)
			}
		}
	}
	if p.ctx.Err() != nil {
		return
	}
	_, _ = p.deps.Git.Run(p.ctx, p.repo, "remote", "set-head", "origin", "-a")
}

func (p *planner) resolveTargets() (int, bool) {
	defaultRef := strings.TrimSpace(
		p.runIgnoringErrors(
			p.repo,
			"symbolic-ref", "--quiet", "--short", originHeadRef,
		),
	)
	if p.ctx.Err() != nil {
		return 1, false
	}
	if defaultRef == "" {
		defaultRef = originMain
	}
	p.defaultRef = defaultRef

	releaseRefs := p.runIgnoringErrors(
		p.repo,
		"for-each-ref", "--format=%(refname:short)", "refs/remotes/origin/release/*",
	)
	if p.ctx.Err() != nil {
		return 1, false
	}
	candidates := []string{originMain, defaultRef}
	candidates = append(candidates, nonEmptyLines(releaseRefs)...)
	for _, candidate := range candidates {
		if p.ctx.Err() != nil {
			return 1, false
		}
		if candidate == "" || slices.Contains(p.targets, candidate) {
			continue
		}
		if _, err := p.deps.Git.Run(
			p.ctx, p.repo, "rev-parse", "--verify", "--quiet", candidate,
		); err == nil {
			p.targets = append(p.targets, candidate)
		}
	}
	if p.ctx.Err() != nil {
		return 1, false
	}
	if len(p.targets) == 0 {
		fmt.Fprintln(p.stderr, noTargetsError)
		return 1, false
	}
	return 0, true
}

func (p *planner) loadPullRequests() {
	if p.options.NoGH {
		return
	}
	slug, err := p.deps.GH.Run(
		p.ctx, "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner",
	)
	if p.ctx.Err() != nil {
		return
	}
	slug = strings.TrimSpace(slug)
	if err != nil || slug == "" {
		p.warnGHUnavailable()
		return
	}
	output, err := p.deps.GH.Run(
		p.ctx,
		"pr", "list", "--state", "all", "--limit", "5000",
		"--json", "number,state,baseRefName,headRefName,headRefOid",
		"--jq", `.[] | "\(.number) \(.state) \(.baseRefName) \(.headRefName) \(.headRefOid)"`,
	)
	if p.ctx.Err() != nil {
		return
	}
	if err != nil {
		p.warnGHUnavailable()
		return
	}
	p.repoSlug = slug
	p.ghAvailable = true
	for line := range strings.SplitSeq(output, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		record := prRecord{
			number: fields[0],
			state:  fields[1],
			base:   fields[2],
			head:   fields[3],
			oid:    fields[4],
		}
		p.prRecords = append(p.prRecords, record)
		if record.state == remainingStateMerged &&
			slices.Contains(p.targets, originRemote+record.base) {
			p.mergedPairs = append(p.mergedPairs, prPair{head: record.head, oid: record.oid})
		}
	}
}

func (p *planner) warnGHUnavailable() {
	fmt.Fprintln(p.stderr, ghUnavailableWarning)
}

func (p *planner) loadWorktrees() ([]worktree, int, bool) {
	output, err := p.deps.Git.Run(p.ctx, p.repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, p.gitFailure(err), false
	}
	worktrees := parseWorktreePorcelain(output)
	for index := range worktrees {
		if !worktrees[index].bare && !worktrees[index].prunable &&
			!isDirectory(worktrees[index].path) {
			worktrees[index].prunable = true
		}
	}
	return worktrees, 0, true
}

func parseWorktreePorcelain(output string) []worktree {
	var worktrees []worktree
	path, branch := "", ""
	bare, prunable, haveCurrent := false, false, false
	flush := func() {
		if !haveCurrent {
			return
		}
		worktrees = append(worktrees, worktree{
			path:     path,
			branch:   branch,
			bare:     bare,
			prunable: prunable,
		})
		haveCurrent = false
	}
	for line := range strings.SplitSeq(output, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			path = strings.TrimPrefix(line, "worktree ")
			branch = ""
			bare = false
			prunable = false
			haveCurrent = true
		case strings.HasPrefix(line, "branch "):
			if haveCurrent {
				value := strings.TrimPrefix(line, "branch ")
				branch = strings.TrimPrefix(value, "refs/heads/")
			}
		case line == "bare":
			if haveCurrent {
				bare = true
			}
		case strings.HasPrefix(line, "prunable"):
			if haveCurrent {
				prunable = true
			}
		}
	}
	flush()
	return worktrees
}

func (p *planner) resolveCurrentWorktree() {
	toplevel := strings.TrimSpace(
		p.runIgnoringErrors(p.repo, "rev-parse", "--show-toplevel"),
	)
	if toplevel == "" {
		if directory, err := os.Getwd(); err == nil {
			toplevel = directory
		}
	}
	if canonical, ok := canonicalDir(toplevel); ok {
		toplevel = canonical
	}
	p.currentWorktree = toplevel
}

func (p *planner) collectConfigProtectedPaths() {
	common := strings.TrimSpace(
		p.runIgnoringErrors(p.repo, "rev-parse", "--git-common-dir"),
	)
	if common == "" {
		return
	}
	if !filepath.IsAbs(common) {
		if directory, err := os.Getwd(); err == nil {
			common = filepath.Join(directory, common)
		}
	}
	common = filepath.Clean(common)
	candidates := []string{filepath.Dir(common), common}
	for _, candidate := range candidates {
		p.collectProtectedPathCandidate(candidate)
	}
}

func (p *planner) collectProtectedPathCandidate(candidate string) {
	if candidate == "" {
		return
	}
	canonical, ok := canonicalDir(candidate)
	if !ok {
		return
	}
	sandboxDir := filepath.Join(canonical, ".agents-sandbox")
	if !isDirectory(sandboxDir) {
		return
	}
	entries, err := os.ReadDir(sandboxDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		p.addProtectedConfigPath(filepath.Join(sandboxDir, entry.Name()))
	}
}

func (p *planner) addProtectedConfigPath(entryPath string) {
	info, err := os.Lstat(entryPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	target, err := os.Readlink(entryPath)
	if err != nil {
		return
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(entryPath), target)
	}
	targetDir, ok := canonicalDir(filepath.Dir(target))
	if !ok {
		return
	}
	for targetDir != "/" && filepath.Base(targetDir) != ".agents-sandbox" {
		targetDir = filepath.Dir(targetDir)
	}
	if filepath.Base(targetDir) != ".agents-sandbox" {
		return
	}
	parent := filepath.Dir(targetDir)
	if !slices.Contains(p.configProtectedPaths, parent) {
		p.configProtectedPaths = append(p.configProtectedPaths, parent)
	}
}

func (p *planner) collectConfigProtectedBranches() {
	for _, item := range p.worktrees {
		if item.branch == "" {
			continue
		}
		if p.isProtectedConfigWorktree(item.path) {
			p.configProtectedBranches = append(p.configProtectedBranches, item.branch)
		}
	}
}

func (p *planner) isProtectedConfigWorktree(path string) bool {
	if filepath.Base(filepath.Clean(path)) == configDirName {
		return true
	}
	canonical, ok := canonicalDir(path)
	if !ok {
		return false
	}
	return slices.Contains(p.configProtectedPaths, canonical)
}

func (p *planner) isProtectedConfigBranch(branch string) bool {
	if branch == configMirrorBranch {
		return true
	}
	return slices.Contains(p.configProtectedBranches, branch)
}

func (p *planner) build() (Plan, int, bool) {
	if p.ctx.Err() != nil {
		return Plan{}, 1, false
	}
	worktrees, plannedPaths, ok := p.planWorktrees()
	if !ok {
		return Plan{}, 1, false
	}
	if p.ctx.Err() != nil {
		return Plan{}, 1, false
	}
	local, status, ok := p.planLocalBranches(plannedPaths)
	if !ok {
		return Plan{}, status, false
	}
	if p.ctx.Err() != nil {
		return Plan{}, 1, false
	}
	remote, status, ok := p.planRemoteBranches()
	if !ok {
		return Plan{}, status, false
	}
	if p.ctx.Err() != nil {
		return Plan{}, 1, false
	}
	return Plan{
		Targets:   slices.Clone(p.targets),
		Worktrees: worktrees,
		Local:     local,
		Remote:    remote,
	}, 0, true
}

func (p *planner) planWorktrees() ([]Entry, map[string]bool, bool) {
	entries := make([]Entry, 0, len(p.worktrees))
	plannedPaths := map[string]bool{}
	for _, item := range p.worktrees {
		if p.ctx.Err() != nil {
			return nil, nil, false
		}
		if item.bare {
			continue
		}
		entry := p.planWorktree(item)
		if entry.Remove {
			plannedPaths[item.path] = true
		}
		entries = append(entries, entry)
	}
	return entries, plannedPaths, true
}

func (p *planner) planWorktree(item worktree) Entry {
	age := p.worktreeAge(item)
	ref, refName := p.worktreeRef(item)
	if item.prunable {
		return p.entry(kindWorktree, item.path, ref, item.branch, reasonPrunable, age)
	}
	if canonical, ok := canonicalDir(item.path); ok && canonical == p.currentWorktree {
		return p.entry(kindWorktree, item.path, ref, item.branch, reasonCurrentWorktree, age)
	}
	if p.isProtectedConfigWorktree(item.path) ||
		(item.branch != "" && p.isProtectedConfigBranch(item.branch)) {
		return p.entry(kindWorktree, item.path, ref, item.branch, reasonConfigProtected, age)
	}
	if ref == "" {
		return p.entry(kindWorktree, item.path, ref, item.branch, reasonDetached, age)
	}
	method := p.localMergeMethod(ref, refName)
	if method == "" {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, p.unmergedNote(ref, refName), age,
		)
	}
	return p.planMergedWorktree(item, age, ref, refName, method)
}

func (p *planner) planMergedWorktree(
	item worktree,
	age time.Duration,
	ref, refName, method string,
) Entry {
	if item.branch != "" && strings.HasPrefix(item.branch, "release/") {
		return p.entry(kindWorktree, item.path, ref, item.branch, reasonReleaseBranch, age)
	}
	excludedName := item.branch
	if excludedName == "" {
		excludedName = item.path
	}
	if p.isExcluded(excludedName) {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonExcludedMerged, age,
		)
	}
	if method == methodAncestry && p.worktreeAtOrAheadOfDefault(ref) {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonDefaultOrNewer, age,
		)
	}
	if method == methodAncestry && p.worktreeCreatedRecently(item.path) {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonFreshSession, age,
		)
	}
	if refName == "" && p.worktreeCreatedRecently(item.path) {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonFreshSession, age,
		)
	}
	if !p.olderThanAllows(age) {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonYoungerOlderThan, age,
		)
	}
	dirty := p.worktreeDirty(item.path)
	if dirty && !p.options.Force {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonDirtyMerged, age,
		)
	}
	if p.options.RemoteOnly {
		return p.entry(
			kindWorktree, item.path, ref, item.branch, reasonMergedRemoteOnly, age,
		)
	}
	entry := p.removedEntry(kindWorktree, item.path, ref, item.branch, age)
	entry.Force = dirty
	return entry
}

func (p *planner) worktreeAge(item worktree) time.Duration {
	if isDirectory(item.path) {
		return p.worktreeCommitAge(item.path)
	}
	if item.branch != "" {
		return p.commitAge(item.branch)
	}
	return 0
}

func (p *planner) worktreeRef(item worktree) (string, string) {
	if item.branch != "" {
		return item.branch, item.branch
	}
	if isDirectory(item.path) {
		return p.revParseIn(item.path, "HEAD"), ""
	}
	return "", ""
}

func (p *planner) planLocalBranches(plannedPaths map[string]bool) ([]Entry, int, bool) {
	output, err := p.deps.Git.Run(
		p.ctx, p.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads",
	)
	if err != nil {
		return nil, p.gitFailure(err), false
	}
	checkedOut := p.checkedOutBranches(plannedPaths)
	entries := make([]Entry, 0)
	for branch := range strings.SplitSeq(output, "\n") {
		if p.ctx.Err() != nil {
			return nil, 1, false
		}
		if branch == "" {
			continue
		}
		entry, status, ok := p.planLocalBranch(branch, checkedOut)
		if !ok {
			return nil, status, false
		}
		entries = append(entries, entry)
	}
	return entries, 0, true
}

func (p *planner) planLocalBranch(
	branch string,
	checkedOut []string,
) (Entry, int, bool) {
	age := p.commitAge(branch)
	method := p.localMergeMethod(branch, branch)
	upstream, err := p.deps.Git.Run(
		p.ctx, p.repo, "for-each-ref", "--format=%(upstream:track)", "refs/heads/"+branch,
	)
	if err != nil {
		return Entry{}, p.gitFailure(err), false
	}
	gone := strings.TrimSpace(upstream) == "[gone]"
	reason, remove := p.localDecision(branch, method, age, checkedOut)
	if remove {
		entry := p.removedEntry(kindLocal, branch, branch, branch, age)
		entry.ShortSHA = strings.TrimSpace(
			p.runIgnoringErrors(p.repo, "rev-parse", "--short", branch),
		)
		return entry, 0, true
	}
	reason = withGoneUpstream(reason, gone)
	return p.entry(kindLocal, branch, branch, branch, reason, age), 0, true
}

func withGoneUpstream(reason string, gone bool) string {
	if !gone {
		return reason
	}
	if reason == "" {
		return "gone upstream"
	}
	return reason + ", gone upstream"
}

func (p *planner) localDecision(
	branch, method string,
	age time.Duration,
	checkedOut []string,
) (string, bool) {
	switch {
	case method == "":
		return p.unmergedNote(branch, branch), false
	case branch == p.localDefault:
		return reasonDefaultBranch, false
	case branch == p.currentBranch:
		return reasonCurrentBranch, false
	case strings.HasPrefix(branch, "release/"):
		return reasonReleaseBranch, false
	case p.isProtectedConfigBranch(branch):
		return reasonConfigProtected, false
	case slices.Contains(checkedOut, branch):
		return reasonCheckedOut, false
	case p.isExcluded(branch):
		return reasonExcludedMerged, false
	case !p.olderThanAllows(age):
		return reasonYoungerOlderThan, false
	case p.options.RemoteOnly:
		return reasonMergedRemoteOnly, false
	default:
		return "", true
	}
}

func (p *planner) checkedOutBranches(plannedPaths map[string]bool) []string {
	var branches []string
	for _, item := range p.worktrees {
		if item.branch == "" || plannedPaths[item.path] {
			continue
		}
		branches = append(branches, item.branch)
	}
	return branches
}

func (p *planner) planRemoteBranches() ([]Entry, int, bool) {
	output, err := p.deps.Git.Run(
		p.ctx, p.repo, "for-each-ref", "--format=%(refname)", "refs/remotes/origin",
	)
	if err != nil {
		return nil, p.gitFailure(err), false
	}
	entries := make([]Entry, 0)
	for ref := range strings.SplitSeq(output, "\n") {
		if p.ctx.Err() != nil {
			return nil, 1, false
		}
		if ref == "" {
			continue
		}
		name := strings.TrimPrefix(ref, "refs/remotes/origin/")
		if name == "HEAD" {
			continue
		}
		short := originRemote + name
		age := p.commitAge(ref)
		method := p.localMergeMethod(short, name)
		reason, remove := p.remoteDecision(name, short, method, age)
		if remove {
			entry := p.removedEntry(kindRemote, short, short, name, age)
			entry.SHA = p.revParseIn(p.repo, ref)
			entries = append(entries, entry)
			continue
		}
		entries = append(entries, p.entry(kindRemote, short, short, name, reason, age))
	}
	return entries, 0, true
}

func (p *planner) remoteDecision(
	name, short, method string,
	age time.Duration,
) (string, bool) {
	switch {
	case method == "":
		return p.unmergedNote(short, name), false
	case short == p.defaultRef || name == "main":
		return reasonDefaultBranch, false
	case strings.HasPrefix(name, "release/"):
		return reasonReleaseBranch, false
	case p.isProtectedConfigBranch(name):
		return reasonConfigProtected, false
	case p.isExcluded(name):
		return reasonExcludedMerged, false
	case !p.olderThanAllows(age):
		return reasonYoungerOlderThan, false
	case p.options.LocalOnly:
		return reasonMergedLocalOnly, false
	case p.isProtectedRemote(name):
		return reasonProtectedOrigin, false
	default:
		return "", true
	}
}

func (p *planner) isProtectedRemote(name string) bool {
	if !p.ghAvailable || p.repoSlug == "" {
		return false
	}
	path := "repos/" + p.repoSlug + "/branches/" + name + "/protection"
	_, err := p.deps.GH.Run(p.ctx, "api", "--silent", path)
	return err == nil
}

func (p *planner) localMergeMethod(ref, name string) string {
	for _, target := range p.targets {
		if _, err := p.deps.Git.Run(
			p.ctx, p.repo, "merge-base", "--is-ancestor", ref, target,
		); err == nil {
			return methodAncestry
		}
	}
	tip := p.revParseIn(p.repo, ref)
	if p.ghMergeMatches(name, tip) {
		return methodPR
	}
	for _, target := range p.targets {
		output := p.runIgnoringErrors(p.repo, "cherry", target, ref)
		if output != "" && !hasAddedLine(output) &&
			p.mergeCommitsAreAutoMerges(target, ref) {
			return methodPatch
		}
	}
	return ""
}

func (p *planner) ghMergeMatches(name, tip string) bool {
	if tip == "" {
		return false
	}
	for _, pair := range p.mergedPairs {
		if pair.oid != tip {
			continue
		}
		if name == "" || pair.head == name {
			return true
		}
	}
	return false
}

func (p *planner) mergeCommitsAreAutoMerges(target, ref string) bool {
	output := p.runIgnoringErrors(
		p.repo, "rev-list", "--merges", target+".."+ref,
	)
	for merge := range strings.SplitSeq(output, "\n") {
		if merge == "" {
			continue
		}
		merged, err := p.deps.Git.Run(
			p.ctx, p.repo, "merge-tree", "--write-tree", merge+"^1", merge+"^2",
		)
		if err != nil {
			return false
		}
		mergeTree, _, _ := strings.Cut(merged, "\n")
		tree := p.revParseIn(p.repo, merge+"^{tree}")
		if tree == "" || mergeTree != tree {
			return false
		}
	}
	return true
}

func (p *planner) unmergedNote(ref, name string) string {
	base := p.defaultRef
	if base == "" {
		base = originMain
	}
	cherry := p.runIgnoringErrors(p.repo, "cherry", base, ref)
	count := 0
	for line := range strings.SplitSeq(cherry, "\n") {
		if strings.HasPrefix(line, "+") {
			count++
		}
	}
	note := "unmerged"
	switch {
	case count == 1:
		note = "1 commit not in " + base
	case count > 1:
		note = fmt.Sprintf("%d commits not in %s", count, base)
	}
	tip := ""
	for _, record := range p.prRecords {
		matches := record.head == name
		if !matches && name == "" {
			if tip == "" {
				tip = p.revParseIn(p.repo, ref)
			}
			matches = record.oid == tip
		}
		if !matches {
			continue
		}
		switch record.state {
		case remainingStateMerged:
			note += fmt.Sprintf("; merged PR #%s, branch moved since", record.number)
		case remainingStateClosed:
			note += fmt.Sprintf("; PR #%s closed, not merged", record.number)
		}
		break
	}
	if name == "" {
		note = "detached; " + note
	}
	return note
}

func (p *planner) worktreeAtOrAheadOfDefault(ref string) bool {
	_, err := p.deps.Git.Run(
		p.ctx, p.repo, "merge-base", "--is-ancestor", p.localDefault, ref,
	)
	return err == nil
}

func (p *planner) worktreeCreatedRecently(path string) bool {
	if p.options.FreshAfter <= 0 {
		return false
	}
	age, ok := p.worktreeCreationAge(path)
	if !ok {
		return true
	}
	return age < p.options.FreshAfter
}

// worktreeCreationAge reads the oldest HEAD reflog entry, falling back to the
// directory birth time. When neither is available, the caller keeps the
// worktree as fresh.
func (p *planner) worktreeCreationAge(path string) (time.Duration, bool) {
	reflog, _ := p.deps.Git.Run(p.ctx, path, "reflog", "show", "--date=unix", "HEAD")
	reflog = strings.TrimRight(reflog, "\n")
	if reflog != "" {
		lines := strings.Split(reflog, "\n")
		oldest := lines[len(lines)-1]
		if match := reflogTimestampPattern.FindStringSubmatch(oldest); len(match) == 2 {
			if timestamp, err := strconv.ParseInt(match[1], 10, 64); err == nil {
				return time.Duration(p.now-timestamp) * time.Second, true
			}
		}
	}
	if birth, ok := p.deps.readBirthTime(path); ok {
		return time.Duration(p.now-birth) * time.Second, true
	}
	return 0, false
}

func (p *planner) commitAge(ref string) time.Duration {
	output, err := p.deps.Git.Run(
		p.ctx, p.repo, "log", "-1", "--format="+commitTimeFormat, ref,
	)
	return p.ageFromCommitTime(output, err)
}

func (p *planner) worktreeCommitAge(path string) time.Duration {
	output, err := p.deps.Git.Run(
		p.ctx, path, "log", "-1", "--format="+commitTimeFormat, "HEAD",
	)
	return p.ageFromCommitTime(output, err)
}

func (p *planner) ageFromCommitTime(output string, err error) time.Duration {
	committed := p.now
	if err == nil {
		if parsed, parseErr := strconv.ParseInt(
			strings.TrimSpace(output), 10, 64,
		); parseErr == nil {
			committed = parsed
		}
	}
	return time.Duration(p.now-committed) * time.Second
}

func (p *planner) olderThanAllows(age time.Duration) bool {
	return p.options.OlderThan == 0 || age >= p.options.OlderThan
}

func (p *planner) isExcluded(name string) bool {
	for _, pattern := range p.options.Excludes {
		if shellMatch(pattern, name) {
			return true
		}
	}
	return false
}

func (p *planner) worktreeDirty(path string) bool {
	output, err := p.deps.Git.Run(p.ctx, path, "status", "--porcelain")
	return err == nil && strings.TrimSpace(output) != ""
}

func (p *planner) revParseIn(repo, ref string) string {
	output, err := p.deps.Git.Run(p.ctx, repo, "rev-parse", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(output)
}

func (p *planner) runIgnoringErrors(repo string, args ...string) string {
	output, _ := p.deps.Git.Run(p.ctx, repo, args...)
	return output
}

func (p *planner) entry(
	kind, path, ref, branch, reason string,
	age time.Duration,
) Entry {
	return Entry{
		Kind:     kind,
		Path:     path,
		Ref:      ref,
		Branch:   branch,
		Reason:   reason,
		Remove:   false,
		Stale:    age >= p.options.StaleAfter,
		Fresh:    reason == reasonFreshSession,
		Age:      age,
		Force:    false,
		ShortSHA: "",
		SHA:      "",
	}
}

func (p *planner) removedEntry(
	kind, path, ref, branch string,
	age time.Duration,
) Entry {
	entry := p.entry(kind, path, ref, branch, "", age)
	entry.Remove = true
	return entry
}

func (p *planner) gitFailure(err error) int {
	if p.ctx.Err() != nil {
		return 1
	}
	if text := proc.Stderr(err); text != "" {
		fmt.Fprint(p.stderr, text)
	}
	return proc.ExitStatus(err)
}

func hasAddedLine(output string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "+") {
			return true
		}
	}
	return false
}

func nonEmptyLines(output string) []string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func canonicalDir(path string) (string, bool) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false
	}
	if !isDirectory(resolved) {
		return "", false
	}
	return filepath.Clean(resolved), true
}

// shellMatch matches a bash case glob, where `*` also matches `/`.
func shellMatch(pattern, name string) bool {
	patternIndex, nameIndex := 0, 0
	starIndex := -1
	var starNameIndex int
	for nameIndex < len(name) {
		if patternIndex < len(pattern) && pattern[patternIndex] == '*' {
			starIndex = patternIndex
			starNameIndex = nameIndex
			patternIndex++
			continue
		}
		char, charSize := utf8.DecodeRuneInString(name[nameIndex:])
		nextPattern, matched := matchShellAtom(pattern, patternIndex, char)
		if matched {
			patternIndex = nextPattern
			nameIndex += charSize
			continue
		}
		if starIndex == -1 {
			return false
		}
		patternIndex = starIndex + 1
		_, starSize := utf8.DecodeRuneInString(name[starNameIndex:])
		starNameIndex += starSize
		nameIndex = starNameIndex
	}
	for patternIndex < len(pattern) && pattern[patternIndex] == '*' {
		patternIndex++
	}
	return patternIndex == len(pattern)
}

func matchShellAtom(pattern string, index int, char rune) (int, bool) {
	if index >= len(pattern) {
		return index, false
	}
	switch pattern[index] {
	case '?':
		return index + 1, true
	case '[':
		return matchShellClass(pattern, index, char)
	case '\\':
		if index+1 >= len(pattern) {
			return index + 1, char == '\\'
		}
		literal, size := utf8.DecodeRuneInString(pattern[index+1:])
		return index + 1 + size, char == literal
	default:
		literal, size := utf8.DecodeRuneInString(pattern[index:])
		return index + size, char == literal
	}
}

type shellBracketAtom struct {
	literal rune
	class   string
}

func nextShellBracketAtom(pattern string, index int) (shellBracketAtom, int, bool) {
	if index >= len(pattern) {
		return shellBracketAtom{}, index, false
	}
	if pattern[index] == '\\' {
		if index+1 < len(pattern) {
			literal, size := utf8.DecodeRuneInString(pattern[index+1:])
			return shellBracketAtom{literal: literal, class: ""}, index + 1 + size, true
		}
		return shellBracketAtom{literal: '\\', class: ""}, index + 1, true
	}
	if pattern[index] == '[' && index+1 < len(pattern) && pattern[index+1] == ':' {
		if end := strings.Index(pattern[index+2:], ":]"); end >= 0 {
			name := pattern[index+2 : index+2+end]
			if isShellPOSIXClass(name) {
				return shellBracketAtom{literal: 0, class: name}, index + 2 + end + 2, true
			}
		}
	}
	literal, size := utf8.DecodeRuneInString(pattern[index:])
	return shellBracketAtom{literal: literal, class: ""}, index + size, true
}

func matchShellClass(pattern string, start int, char rune) (int, bool) {
	index := start + 1
	if index >= len(pattern) {
		return start + 1, char == '['
	}
	negated := false
	if pattern[index] == '!' || pattern[index] == '^' {
		negated = true
		index++
	}
	end, matched, closed := matchShellClassAtoms(pattern, index, char)
	if !closed {
		return start + 1, char == '['
	}
	if negated {
		matched = !matched
	}
	return end, matched
}

func matchShellClassAtoms(pattern string, index int, char rune) (int, bool, bool) {
	matched := false
	first := true
	for index < len(pattern) {
		if pattern[index] == ']' && !first {
			return index + 1, matched, true
		}
		low, next, ok := nextShellBracketAtom(pattern, index)
		if !ok {
			return index, false, false
		}
		first = false
		rangeEnd, rangeMatched, isRange := matchShellBracketRange(pattern, next, low, char)
		if isRange {
			if rangeMatched {
				matched = true
			}
			index = rangeEnd
			continue
		}
		if matchShellBracketAtom(low, char) {
			matched = true
		}
		index = next
	}
	return index, false, false
}

func matchShellBracketRange(
	pattern string,
	next int,
	low shellBracketAtom,
	char rune,
) (int, bool, bool) {
	if low.class != "" || next+1 >= len(pattern) ||
		pattern[next] != '-' || pattern[next+1] == ']' {
		return 0, false, false
	}
	high, highNext, ok := nextShellBracketAtom(pattern, next+1)
	if !ok || high.class != "" {
		return 0, false, false
	}
	return highNext, low.literal <= char && char <= high.literal, true
}

func matchShellBracketAtom(atom shellBracketAtom, char rune) bool {
	if atom.class != "" {
		return matchShellPOSIXClass(atom.class, char)
	}
	return atom.literal == char
}

func isShellPOSIXClass(name string) bool {
	switch name {
	case "alnum", "alpha", "blank", "cntrl", "digit", "graph",
		"lower", "print", "punct", "space", "upper", "xdigit":
		return true
	default:
		return false
	}
}

func matchShellPOSIXClass(name string, char rune) bool {
	switch name {
	case "alnum":
		return isASCIIAlpha(char) || isASCIIDigit(char)
	case "alpha":
		return isASCIIAlpha(char)
	case "blank":
		return char == ' ' || char == '\t'
	case "cntrl":
		return char < 0x20 || char == 0x7f
	case "digit":
		return isASCIIDigit(char)
	case "graph":
		return isASCIIGraph(char)
	case "lower":
		return char >= 'a' && char <= 'z'
	case "print":
		return isASCIIPrint(char)
	case "punct":
		return isASCIIPunct(char)
	case "space":
		return isASCIISpace(char)
	case "upper":
		return char >= 'A' && char <= 'Z'
	case "xdigit":
		return isASCIIHexDigit(char)
	default:
		return false
	}
}

func isASCIIAlpha(char rune) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

func isASCIIDigit(char rune) bool {
	return char >= '0' && char <= '9'
}

func isASCIIGraph(char rune) bool {
	return char >= 0x21 && char <= 0x7e
}

func isASCIIPrint(char rune) bool {
	return char >= 0x20 && char <= 0x7e
}

func isASCIIPunct(char rune) bool {
	return isASCIIGraph(char) && !isASCIIAlpha(char) && !isASCIIDigit(char)
}

func isASCIISpace(char rune) bool {
	return char == ' ' || char == '\t' || char == '\n' ||
		char == '\v' || char == '\f' || char == '\r'
}

func isASCIIHexDigit(char rune) bool {
	return isASCIIDigit(char) ||
		(char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')
}
