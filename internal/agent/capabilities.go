package agent

import (
	"context"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/globmatch"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

// settingsFileName is the settings filename shared by the pi, claude-code, and
// qwen-code agents, whose merged snippet config is written to
// <config dir>/settings.json.
const settingsFileName = "settings.json"

// settingsSnippetPattern matches the launcher snippets that merge into a
// settings.json agent config.
const settingsSnippetPattern = "settings*.json*"

// configTOMLSnippetPattern matches the launcher snippets that merge into a
// config.toml agent config.
const configTOMLSnippetPattern = "config*.toml"

// agentsRulesPattern is the drop-in pattern for an agent's global AGENTS.md
// instructions file at the root of its data dir.
const agentsRulesPattern = "/AGENTS.md"

// claudeRulesPattern is the drop-in pattern for a CLAUDE.md rules file at the
// root of an agent's data dir.
const claudeRulesPattern = "/CLAUDE.md"

// agentsOverridePattern is the drop-in pattern for an AGENTS.override.md rules
// file at the root of an agent's data dir.
const agentsOverridePattern = "/AGENTS.override.md"

// agentsDirPattern and commandsDirPattern are the drop-in patterns for an
// agent's subagent and command trees at the root of its data dir.
const (
	agentsDirPattern   = "/agents/"
	commandsDirPattern = "/commands/"
)

// skillsDirPattern is the drop-in pattern for an agent's skills tree at the
// root of its data dir.
const skillsDirPattern = "/skills/"

// promptsDirPattern is the drop-in pattern for an agent's prompts tree at the
// root of its data dir.
const promptsDirPattern = "/prompts/"

// Daemon bind hostnames: loopback for a co-located client, the external
// interface when the host forwards a published port into the VM.
const (
	daemonLoopbackHostname = "127.0.0.1"
	daemonExternalHostname = "0.0.0.0"
)

// DaemonCommand is the executable and arguments that launch an agent's serve
// daemon as a runtime-owned detached job.
type DaemonCommand struct {
	Binary string
	Args   []string
}

// DaemonProvider runs a long-lived server that clients attach to (opencode).
type DaemonProvider interface {
	DaemonCommand(serveOnly bool) DaemonCommand
	// DaemonHealthRequest returns the typed HTTP request that probes the daemon's
	// health.
	DaemonHealthRequest() guest.HTTPRequest
	// DaemonHealthParse decodes that request's response body.
	DaemonHealthParse(stdout string) (bool, error)
	// DaemonAuthHint is the one-line basic-auth note shown in serve-only
	// guidance, telling an external client how to authenticate (or that auth is
	// optional). It is empty when the daemon needs no credentials.
	DaemonAuthHint() string
}

// DirectoryLoader is a daemon that loads a directory's config only when a client
// first asks for it, and answers with its built-in defaults until then.
type DirectoryLoader interface {
	// DirectoryLoadRequest returns the typed HTTP request that makes the daemon
	// load target and reports whether it has.
	DirectoryLoadRequest(target string) guest.HTTPRequest
	// DirectoryLoadParse decodes that request's response body. The error means
	// the daemon cannot report its load state, so asking again is pointless.
	DirectoryLoadParse(stdout string) (bool, error)
}

// WorktreeProject identifies the daemon project a worktree request is scoped to.
// Canonical is the repository root, which the worktree list must exclude so a
// worktree named like the repository never reuses the main checkout. Both fields
// are required: a request is never sent with an empty ID, and the list is never
// filtered against an empty canonical.
type WorktreeProject struct {
	ID        string
	Canonical string
}

// WorktreeProvider manages git worktrees through a running daemon. The daemon's
// JSON is decoded in Go by the owning agent, so no guest command needs jq (which
// a custom runner base need not have). The steps are explicit because v2's
// routes are project-scoped: the resolve request turns the launch directory into
// a project (an empty request URL for agents whose routes are global, which skip
// the step), the list and create requests take that project, and each response
// has its own parser. Every request asks for the complete response (Include
// without FailOnStatus), so a rejected one keeps the daemon's reason.
type WorktreeProvider interface {
	// WorktreeResolveRequest returns the request that resolves the launch
	// directory to a project, or a zero request when the agent's routes are
	// global (no step).
	WorktreeResolveRequest(target string) guest.HTTPRequest
	// WorktreeParseProject decodes the resolve response body. ok is false on
	// a bad payload or an empty id/canonical.
	WorktreeParseProject(stdout string) (WorktreeProject, bool)
	// WorktreeListRequest returns the request that lists project's worktrees.
	WorktreeListRequest(project WorktreeProject) guest.HTTPRequest
	// WorktreeParseList decodes the list response body into directory paths,
	// already filtered of the project's canonical root. ok is false on a bad
	// payload (a non-array, or an entry without a non-empty directory), so a
	// failed list never reads as "no worktrees".
	WorktreeParseList(stdout string, project WorktreeProject) ([]string, bool)
	// WorktreeCreateRequest returns the request that creates spec's worktree in
	// project.
	WorktreeCreateRequest(spec WorktreeSpec, project WorktreeProject) guest.HTTPRequest
	// WorktreeParseDir decodes the create response body into the created
	// worktree directory.
	WorktreeParseDir(stdout string) (string, bool)
	// WorktreeParseError decodes the daemon's message from the body of a
	// rejected request, or returns "" when the body carries none. The message
	// is untrusted text.
	WorktreeParseError(body string) string
}

// UpgradeChecker can resolve and compare releases.
type UpgradeChecker interface {
	LatestVersion(ctx context.Context) (string, error)
	NewerThan(a, b string) (bool, error)
}

// SessionResumer names the agent arguments that continue its most recent
// session in the current directory, so the launcher can print the host command
// that resumes it in the sandbox after the agent exits. An agent's own resume
// line names its in-VM command, which does not work on the host.
type SessionResumer interface {
	ResumeArgs() []string
}

// ConfigMerger exposes data consumed by the shared merge logic in
// internal/configmerge.BuildMergedOverriding.
type ConfigMerger interface {
	SnippetPattern() string
	VMConfigPath(home string) string
	// ConfigFileNames returns the config filenames the agent reads from its VM
	// config directory that the merged config supersedes (and which a stale
	// host copy could otherwise shadow it with).
	ConfigFileNames() []string
}

// AttachRunner starts the client TUI/session.
type AttachRunner interface {
	AttachCommand(target string, args []string) string
}

// Provisioner declares host files to copy into the VM by default (drop-in).
type Provisioner interface {
	ProvisionRules() []ProvisionRule
}

// ProvisionRetirer is a Provisioner whose earlier drop-in rules copied files
// the current rules no longer select. RetiredProvisionPaths names them,
// home-relative; the launcher removes them from the VM on every run, with
// host-config provisioning on or off, so an earlier copy cannot linger. The
// agent must never write such a file inside the VM itself. Seeding another
// machine's home (config provision --target) leaves them in place.
type ProvisionRetirer interface {
	RetiredProvisionPaths() []string
}

// HostOnlyConfigFilesProvider is the optional capability of a profile with a
// config-file family member the harness does not read, so no transfer copies,
// imports, or reports it. Its host values are still credentials, so the seed's
// secret screen reads it beside the unit's files and no copied instruction file
// or hook script may carry one.
type HostOnlyConfigFilesProvider interface {
	// HostOnlyConfigFiles are the member base names in the unit's directory.
	HostOnlyConfigFiles() []string
}

// LauncherTable names a launcher config-dir JSON file whose top-level table at
// Key holds entries the launcher merges into the same key of an agent's state
// file, owning each named entry as a whole.
type LauncherTable struct {
	// File is the file name in the agent's launcher config dirs.
	File string
	// Key is the JSON table key in the launcher file and the state file.
	Key string
}

// StateDefault names keys the launcher sets in one of the agent's own state
// files when they are missing, merged into whatever the agent keeps there.
type StateDefault struct {
	// Path is the state file's path relative to the home.
	Path string
	// Keys are set at their nested position; tables merge key by key.
	Keys map[string]any
	// LauncherTable, when set, merges its named entries from the launcher file
	// into Key of the state file: each entry is owned as a whole and recorded
	// in a base beside the state file so a dropped entry is removed.
	LauncherTable *LauncherTable
}

// IfAbsent marks a whole value the launcher sets only when its key is missing
// from the state file: the value that is there is the agent's own answer and
// stays byte-for-byte, so it is never merged key by key. claude-code's
// customApiKeyResponses is such a value — an approval or rejection it recorded
// must never be re-decided.
type IfAbsent map[string]any

// StateDefaulter is implemented by an agent whose own state file needs
// launcher-set keys, such as a pre-accepted trust decision for the workspace.
type StateDefaulter interface {
	StateDefaults() []StateDefault
}

// AsStateDefaulter returns the agent's StateDefaulter, if it implements one.
func AsStateDefaulter(a Agent) (StateDefaulter, bool) { p, ok := a.(StateDefaulter); return p, ok }

// GuestHomeLink is one VM-home symlink the launcher lays at VM setup. Target is
// the pinned in-VM binary; Link is the path relative to the sandbox home.
type GuestHomeLink struct {
	// Target is the absolute VM path the link points at.
	Target string
	// Link is the link's path relative to the sandbox home.
	Link string
}

// GuestHomeLinker is implemented by an agent whose own install checks expect
// its command at a home-relative path the launcher's pinned install does not
// occupy: the launcher lays the declared links at VM setup (a home path that
// already holds something the launcher did not put there stays), so an agent's
// own install diagnostics describe the pinned install instead of reporting it
// missing.
type GuestHomeLinker interface {
	GuestHomeLinks() []GuestHomeLink
}

// AsGuestHomeLinker returns the agent's GuestHomeLinker, if it implements one.
func AsGuestHomeLinker(a Agent) (GuestHomeLinker, bool) { p, ok := a.(GuestHomeLinker); return p, ok }

// AsDaemonProvider returns the agent's DaemonProvider, if it implements one.
func AsDaemonProvider(a Agent) (DaemonProvider, bool) {
	p, ok := a.(DaemonProvider)
	return p, ok
}

// AsDirectoryLoader returns the agent's DirectoryLoader, if it implements one.
func AsDirectoryLoader(a Agent) (DirectoryLoader, bool) {
	p, ok := a.(DirectoryLoader)
	return p, ok
}

// AsWorktreeProvider returns the agent's WorktreeProvider, if it implements one.
func AsWorktreeProvider(a Agent) (WorktreeProvider, bool) {
	p, ok := a.(WorktreeProvider)
	return p, ok
}

// AsUpgradeChecker returns the agent's UpgradeChecker, if it implements one.
func AsUpgradeChecker(a Agent) (UpgradeChecker, bool) { p, ok := a.(UpgradeChecker); return p, ok }

// LatestVersion resolves a's newest release through its UpgradeChecker. An agent
// without one has no release to look up and reports an empty version, not an
// error, so the image build and the upgrade check share this one resolution
// instead of each wrapping AsUpgradeChecker.
func LatestVersion(ctx context.Context, a Agent) (string, error) {
	checker, ok := AsUpgradeChecker(a)
	if !ok {
		return "", nil
	}
	return checker.LatestVersion(ctx)
}

// AsSessionResumer returns the agent's SessionResumer, if it implements one.
func AsSessionResumer(a Agent) (SessionResumer, bool) { p, ok := a.(SessionResumer); return p, ok }

// AsConfigMerger returns the agent's ConfigMerger, if it implements one.
func AsConfigMerger(a Agent) (ConfigMerger, bool) { p, ok := a.(ConfigMerger); return p, ok }

// MergesSnippetName reports whether agentName's config merger reads a snippet
// with base name name — its SnippetPattern matched against the file. Both the
// managed config write-back and the first-run host seed use it, so neither
// writes a config file the agent's merge would never read. An unknown agent, or
// one whose profile declares no snippet pattern, reports true: the caller is not
// second-guessed here, and a write's target is resolved and refused at apply
// time if needed.
func MergesSnippetName(agentName, name string) bool {
	profile, ok := Lookup(agentName)
	// gomutants:disable-next-line BRANCH_IF reason="removing the guard falls through to AsConfigMerger(nil), which is also false, so the function still returns true for an unknown agent"
	if !ok {
		return true
	}
	merger, ok := AsConfigMerger(profile)
	if !ok {
		return true
	}
	return globmatch.NameMatches(merger.SnippetPattern(), filepath.Base(name))
}

// AsAttachRunner returns the agent's AttachRunner, if it implements one.
func AsAttachRunner(a Agent) (AttachRunner, bool) { p, ok := a.(AttachRunner); return p, ok }

// AsProvisioner returns the agent's Provisioner, if it implements one.
func AsProvisioner(a Agent) (Provisioner, bool) { p, ok := a.(Provisioner); return p, ok }

// AsHostOnlyConfigFilesProvider returns the agent's HostOnlyConfigFilesProvider, if it implements one.
func AsHostOnlyConfigFilesProvider(a Agent) (HostOnlyConfigFilesProvider, bool) {
	p, ok := a.(HostOnlyConfigFilesProvider)
	return p, ok
}

// ConfigDirAliaser declares alternate launcher config-dir names this agent used
// before its current ConfigDirName. They are fallback candidates only: the
// primary dir always wins when present.
type ConfigDirAliaser interface {
	ConfigDirAliases() []string
}

// AsConfigDirAliaser returns the agent's ConfigDirAliaser, if it implements one.
func AsConfigDirAliaser(a Agent) (ConfigDirAliaser, bool) {
	p, ok := a.(ConfigDirAliaser)
	return p, ok
}

// DetachedWorktreeReporter declares that the agent's daemon creates worktrees on
// a detached HEAD rather than a branch, so the launcher can warn the user to
// create a branch before they commit (and lose the work when the guest home
// volume goes away). Agents that keep a branch do not implement it.
type DetachedWorktreeReporter interface {
	WorktreeCreatesDetachedHead() bool
}

// AsDetachedWorktreeReporter returns the agent's DetachedWorktreeReporter, if it
// implements one.
func AsDetachedWorktreeReporter(a Agent) (DetachedWorktreeReporter, bool) {
	p, ok := a.(DetachedWorktreeReporter)
	return p, ok
}

// VersionProvider exposes how to read the installed agent version from a
// running image: the shell command to run and a parser for its output. Agents
// print their version in different formats, so parsing is per-agent.
type VersionProvider interface {
	VersionCmd() string
	ParseVersion(stdout string) (string, error)
}

// AsVersionProvider returns the agent's VersionProvider, if it implements one.
func AsVersionProvider(a Agent) (VersionProvider, bool) { p, ok := a.(VersionProvider); return p, ok }

// StreamEvent is a decoded daemon event: its type, the session it belongs to,
// and that session's parent (non-empty for a subagent session).
type StreamEvent struct {
	Type      string
	SessionID string
	ParentID  string
	// EventID is the event's envelope id, unique per emission. It tells two
	// input requests apart when a session already awaits input: a turn can ask
	// for two approvals back to back in one step, so neither a step boundary
	// nor the session state distinguishes them, but their ids do. Empty when
	// the envelope carries no id.
	EventID string
	// Title is the session's human title, carried on a lifecycle event. The
	// tracker names the session in the notification body with it; a watcher
	// that connected after creation learns it from the seed or a later rename.
	Title string
	// ShellID identifies a shell from a shell event (a session.shell.* or the
	// shell tool's shell.created/shell.exited). A started shell adds it to the
	// session's running set, an ended shell removes it.
	ShellID string
	// ShellBackground is true when a started shell counts as a command still
	// running for the session: a background command, or a tool shell resource
	// (a foreground tool shell has exited by the time the top-level execution
	// succeeds, so a still-running one is a leave-running command).
	ShellBackground bool
}

// EventStreamSpec describes the SSE event stream notify watches for an agent:
// the typed HTTP request that streams events in the VM, the event-type names
// that drive tracker transitions, and the agent's identity (Name), used in
// tests and logging rather than in the message text.
type EventStreamSpec struct {
	StreamRequest guest.HTTPRequest
	BusyEvents    []string
	AwaitingInput []string
	IdleEvents    []string
	ErrorEvents   []string
	// StickyErrorEvents is the subset of ErrorEvents that latches the session
	// in the error state for the watcher's lifetime — reconnecting does not
	// clear it, since the watcher reuses one tracker across reconnects. An
	// error event not listed here ends only the current turn, so the session
	// notifies again on its next turn. Empty means no error event latches.
	StickyErrorEvents []string
	// SessionEvents are lifecycle event types whose payload may identify a
	// session's parent or title. A non-empty parent ID marks the session as a
	// subagent (child) session. A child never notifies for its own done/error;
	// under the subtree model (SubtreeDoneStates) its input surfaces as its
	// top-level ancestor's input, while off (v1) it stays fully suppressed.
	SessionEvents []string
	// SubtreeDoneStates opts into the subtree-aware done model: a top-level
	// idle event is classified by what is still pending in the session tree
	// (live subagents, running background shells). Off (v1) keeps the original
	// "notify on any top-level idle transition" behavior; the shell and
	// interrupt lists are then empty.
	SubtreeDoneStates bool
	// ShellStartedEvents are types carrying a background shell's start.
	ShellStartedEvents []string
	// ShellEndedEvents are types carrying a shell's end.
	ShellEndedEvents []string
	// InterruptedEvents are types that settle a session without an alert, so an
	// interrupted child drains its parent's pending set.
	InterruptedEvents []string
	// SessionList seeds the tracker with sessions created before the watcher
	// (re)connected, by running one typed HTTP request and parsing its response.
	// Nil disables seeding; a non-nil value always carries both the request and
	// its parser, so seeding can never be disabled by an omitted parser.
	SessionList *SessionListSpec
	Name        string
	// Parse decodes one SSE data payload into a StreamEvent. ok is false when
	// the payload carries no event.
	Parse func(payload []byte) (StreamEvent, bool)
}

// SessionRef is one session from an agent's seed list. The parser returns
// every session, not children only: a top-level session's title must be
// learnable from the seed, and child links come from ParentID.
type SessionRef struct {
	ID       string
	ParentID string
	Title    string
}

// SessionListSpec is an agent's one-shot session-list HTTP request together with
// the parser for its response body. The two belong together: a request without
// a parser cannot seed anything, and a nil parser once made the notify watcher
// silently skip seeding. Build one with NewSessionList.
type SessionListSpec struct {
	request guest.HTTPRequest
	parse   func(payload []byte) []SessionRef
}

// NewSessionList returns the seeding spec for request, using parse to extract
// the sessions from its response body. Both are required: an agent that
// declares a session list must also declare how to read it, so an incomplete
// pair is a programming error and fails fast. A profile that omits its parser
// would otherwise silently lose subagent filtering. The parser owns the list's
// JSON shape, so the request needs no jq (or other tooling) in the runner image,
// which a custom base need not have.
func NewSessionList(request guest.HTTPRequest, parse func(payload []byte) []SessionRef) *SessionListSpec {
	if request.URL == "" {
		panic("agent.NewSessionList: empty URL")
	}
	if parse == nil {
		panic("agent.NewSessionList: nil parser")
	}
	return &SessionListSpec{request: request, parse: parse}
}

// Request returns the typed HTTP request that fetches the daemon's raw session
// list.
func (s *SessionListSpec) Request() guest.HTTPRequest { return s.request }

// Parse extracts the sessions from Request's response body.
func (s *SessionListSpec) Parse(payload []byte) []SessionRef { return s.parse(payload) }

// EventStreamProvider exposes the SSE event stream an agent daemon serves.
type EventStreamProvider interface {
	EventStream() EventStreamSpec
}

// AsEventStreamProvider returns the agent's EventStreamProvider, if it
// implements one.
func AsEventStreamProvider(a Agent) (EventStreamProvider, bool) {
	p, ok := a.(EventStreamProvider)
	return p, ok
}
