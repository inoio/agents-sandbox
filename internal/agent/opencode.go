package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// opencode1Name is the canonical registry name of the opencode (v1) agent.
const opencode1Name = "opencode"

// opencodeProfile is the opencode (v1) coding agent. It embeds opencodeConfig
// for the guest config path, auth, and host drop-in it shares with opencode2.
type opencodeProfile struct {
	opencodeConfig
}

func (opencodeProfile) Name() string       { return opencode1Name }
func (opencodeProfile) Experimental() bool { return false }

// Deprecation retires the v1 profile: upstream ships opencode 2, and opencode2
// is the tested default.
func (opencodeProfile) Deprecation() Deprecation {
	return Deprecation{Replacement: opencode2Name, Removal: "0.9.0"}
}

// AcceptsVersion keeps the v1 profile on 1.x releases: 2.x shares the same
// repository and installer endpoint but its installer refuses 2.x.
func (opencodeProfile) AcceptsVersion(version string) bool {
	return isOpenCodeV1Version(version)
}

// GuestTools declares the daemon's in-VM runtime tools for the image-build check.
func (opencodeProfile) GuestTools() []string { return daemonGuestTools }

// opencodeResolveAsset sets $opencode_asset to the v1 release tarball for the
// build machine, picking the x64 baseline build for a CPU without AVX2 as the
// upstream installer did.
const opencodeResolveAsset = `case "$(uname -m)" in ` +
	`x86_64|amd64) opencode_asset=opencode-linux-x64; ` +
	`grep -qwi avx2 /proc/cpuinfo || opencode_asset=opencode-linux-x64-baseline ;; ` +
	`aarch64|arm64) opencode_asset=opencode-linux-arm64 ;; ` +
	`*) echo "opencode: unsupported architecture $(uname -m)" >&2; exit 1 ;; ` +
	`esac`

// opencodeReleaseAssetURL is the release tarball of $opencode_asset; a pin
// given as v1.19.6 names the same v1.19.6 tag as 1.19.6.
const opencodeReleaseAssetURL = `https://github.com/anomalyco/opencode/releases/download/` +
	`v${OPENCODE_VERSION#v}/${opencode_asset}.tar.gz`

// ImageSpec installs v1 from its GitHub release tarball, published from 1.0.93
// on: the opencode.ai installer resolves versions through npm packages that
// carry no 1.x release. The archive's file is owned by its builder's uid, so
// it is extracted as root's. The build runs the binary once so a broken
// download never ships.
func (opencodeProfile) ImageSpec() ImageSpec {
	return ImageSpec{
		VersionArg: versionArgFor(opencode1Name),
		AgentEnv: map[string]string{
			"OPENCODE_DISABLE_AUTOUPDATE":      opencodeAutoupdateDisabled,
			"OPENCODE_EXPERIMENTAL_WORKSPACES": "true",
		},
		InstallCommand: opencodeResolveAsset + ` && ` +
			`curl -fsSL "` + opencodeReleaseAssetURL + `" | ` +
			`tar -xz --no-same-owner -C /opt/agents-sandbox/bin opencode && ` +
			`/opt/agents-sandbox/bin/opencode --version`,
		RequiresNode:   false,
		OwnedToolPaths: nil,
		RuntimeLibs:    nil,
		RunnerCommand:  "",
	}
}

// DaemonCommand launches the v1 serve daemon as a runtime-owned detached job,
// binding loopback for a co-located client or the external interface for a
// forwarded port.
func (opencodeProfile) DaemonCommand(serveOnly bool) DaemonCommand {
	hostname := daemonLoopbackHostname
	if serveOnly {
		hostname = daemonExternalHostname
	}
	return DaemonCommand{
		Binary: opencodeCmdName,
		Args:   []string{"serve", "--hostname", hostname, "--port", "4096"},
	}
}

func (opencodeProfile) DaemonHealthCmd() string {
	// No -f: on an HTTP error the body is kept for the health probe's
	// diagnostic detail instead of being swallowed.
	return "curl -sm2 http://127.0.0.1:4096/global/health"
}

// DaemonAuthHint: v1's basic auth is opt-in (its /global/health is
// unauthenticated), so the credentials are the user's to set.
func (opencodeProfile) DaemonAuthHint() string {
	return "Optional: set OPENCODE_SERVER_PASSWORD (and OPENCODE_SERVER_USERNAME) to protect the server with basic auth."
}

func (opencodeProfile) DaemonHealthParse(stdout string) (bool, error) {
	return parseDaemonHealth(stdout)
}

// SessionStatusCmd returns the v1 server endpoint listing session states, used
// by the launcher to wait for active sessions to finish before stopping a VM.
func (opencodeProfile) SessionStatusCmd() string {
	return "curl -sf http://127.0.0.1:4096/session/status"
}

// QuestionListCmd returns the v1 server endpoint listing pending questions,
// used by the launcher to keep sessions awaiting user input from being cut off.
func (opencodeProfile) QuestionListCmd() string {
	return "curl -sf http://127.0.0.1:4096/question"
}

// WorktreeResolveCmd: v1's routes are global, so there is no resolution step.
func (opencodeProfile) WorktreeResolveCmd(string) string { return "" }

// WorktreeParseProject is never called: v1 has no resolve step to produce a
// project.
func (opencodeProfile) WorktreeParseProject(string) (WorktreeProject, bool) {
	return WorktreeProject{}, false
}

// WorktreeListCmd lists worktrees via v1's global route.
func (opencodeProfile) WorktreeListCmd(WorktreeProject) string {
	return "curl -sS " + worktreeStatusWriteOut + " http://127.0.0.1:4096/experimental/worktree"
}

// WorktreeParseList decodes v1's list — path strings or {directory} objects —
// into directory paths. A non-array payload, or an entry without a non-empty
// string directory, is not ok, so a route or field rename never reads as "no
// worktrees".
func (opencodeProfile) WorktreeParseList(stdout string, _ WorktreeProject) ([]string, bool) {
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil || entries == nil {
		return nil, false
	}
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		var directory string
		if len(entry) > 0 && entry[0] == '"' {
			// The outer unmarshal already validated entry as JSON, so a value
			// starting with a quote is a string and decoding it cannot fail; a
			// rejected value still fails the empty check below.
			_ = json.Unmarshal(entry, &directory)
		} else {
			var info struct {
				Directory string `json:"directory"`
			}
			if json.Unmarshal(entry, &info) != nil {
				return nil, false
			}
			directory = info.Directory
		}
		if directory == "" {
			return nil, false
		}
		dirs = append(dirs, directory)
	}
	return dirs, true
}

func (opencodeProfile) WorktreeCreateCmd(spec WorktreeSpec, _ WorktreeProject) string {
	body := fmt.Sprintf(`{"name":%q}`, spec.Name)
	if spec.Base != "" {
		body = fmt.Sprintf(`{"name":%q,"startCommand":"git reset --hard %s"}`, spec.Name, spec.Base)
	}
	return "curl -sS " + worktreeStatusWriteOut +
		fmt.Sprintf(
			" -X POST http://127.0.0.1:4096/experimental/worktree -H 'Content-Type: application/json' -d '%s'",
			body,
		)
}

func (opencodeProfile) WorktreeParseDir(stdout string) (string, bool) {
	return parseWorktreeDirectory(stdout)
}

func (opencodeProfile) WorktreeParseError(body string) string {
	return parseWorktreeErrorMessage(body)
}

func (opencodeProfile) LatestVersion(ctx context.Context) (string, error) {
	return latestOpenCodeVersion(ctx)
}

func (opencodeProfile) NewerThan(a, b string) (bool, error) { return newerOpenCodeThan(a, b) }

func (opencodeProfile) AttachCommand(target string, args []string) string {
	parts := []string{opencodeCmdName, "attach", "http://127.0.0.1:4096", "--dir", shellQuote(target)}
	parts = append(parts, shellQuoteArgs(args)...)
	return strings.Join(parts, " ")
}

func (opencodeProfile) VersionCmd() string { return opencodeCmdName + " --version" }
func (opencodeProfile) ParseVersion(stdout string) (string, error) {
	return extractSemverFromOutput(stdout)
}

// sessionErrorEvent is the session-level error event shared by the opencode
// profiles: v1 latches on it, v2 treats it as turn-scoped like its other
// error event.
const sessionErrorEvent = "session.error"

func (opencodeProfile) EventStream() EventStreamSpec {
	return EventStreamSpec{
		StreamCommand:      "curl -N -s http://127.0.0.1:4096/global/event",
		BusyEvents:         []string{"message.part.updated", "session.updated"},
		AwaitingInput:      []string{"permission.asked", "question.asked"},
		IdleEvents:         []string{"session.idle"},
		ErrorEvents:        []string{sessionErrorEvent},
		StickyErrorEvents:  []string{sessionErrorEvent},
		SessionEvents:      []string{"session.created", "session.updated"},
		SubtreeDoneStates:  false,
		ShellStartedEvents: nil,
		ShellEndedEvents:   nil,
		InterruptedEvents:  nil,
		SessionList:        NewSessionList("curl -sf -m 30 http://127.0.0.1:4096/session", parseOpencodeV1SessionList),
		Name:               opencode1Name,
		Parse:              parseOpencodeV1Event,
	}
}

// parseOpencodeV1Event decodes v1's /global/event SSE payload: the event type
// and session id live under payload.{type,properties.sessionID}, and a
// session.created event's parent (non-empty for a subagent session) lives
// under payload.properties.info.parentID.
func parseOpencodeV1Event(payload []byte) (StreamEvent, bool) {
	var raw struct {
		Payload struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Properties struct {
				SessionID string `json:"sessionID"`
				Info      struct {
					ParentID string `json:"parentID"`
				} `json:"info"`
			} `json:"properties"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return StreamEvent{}, false
	}
	if raw.Payload.Type == "" {
		return StreamEvent{}, false
	}
	return StreamEvent{
		Type:            raw.Payload.Type,
		SessionID:       raw.Payload.Properties.SessionID,
		ParentID:        raw.Payload.Properties.Info.ParentID,
		EventID:         raw.Payload.ID,
		Title:           "",
		ShellID:         "",
		ShellBackground: false,
	}, true
}

// sessionParent is the session record both agents' session lists carry; Title
// names a session in a notification, ParentID links a subagent to its parent.
type sessionParent struct {
	ID       string `json:"id"`
	ParentID string `json:"parentID"`
	Title    string `json:"title"`
}

// sessionRefs projects the shared session record onto SessionRef, keeping every
// session (child links come from ParentID), which is the one rule both agents'
// session lists share.
func sessionRefs(sessions []sessionParent) []SessionRef {
	refs := make([]SessionRef, 0, len(sessions))
	for _, session := range sessions {
		refs = append(refs, SessionRef(session))
	}
	return refs
}

// parseOpencodeV1SessionList extracts sessions from v1's /session response, a
// JSON array of sessions each carrying an optional parentID and title.
func parseOpencodeV1SessionList(payload []byte) []SessionRef {
	var sessions []sessionParent
	if err := json.Unmarshal(payload, &sessions); err != nil {
		return nil
	}
	return sessionRefs(sessions)
}
