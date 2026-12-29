package agent

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

// opencode2Name is the canonical registry name of the opencode 2 agent.
const opencode2Name = "opencode2"

// opencode2Port is the forwarded guest port the opencode2 serve daemon binds,
// matching the sandbox's fixed host/guest port mapping.
const opencode2Port = "4096"

// opencode2ServerUsername and opencode2ServerPassword are the fixed basic-auth
// credential the opencode2 daemon, the health probe, and the in-VM client share.
// v2's serve enforces HTTP basic auth on every /api/* route and, when
// OPENCODE_SERVER_PASSWORD is unset, generates a random password the launcher
// cannot know — which left the daemon permanently unhealthy. v2 hardcodes the
// basic-auth username to "opencode" (OPENCODE_SERVER_USERNAME no longer exists),
// so the values are equal; only the password is baked via
// OPENCODE_SERVER_PASSWORD, the username being implied.
const (
	opencode2ServerUsername = "opencode"
	opencode2ServerPassword = "opencode"
)

// opencode2Profile is the opencode 2 (beta) coding agent. It embeds
// opencodeConfig for the guest config path, auth, and host drop-in it shares
// with v1 (v2 reads the same ~/.config/opencode files and auth.json), overrides
// the launcher config dir to its own namespace, and overrides the daemon,
// worktree, attach, and version behavior for the v2 server API.
type opencode2Profile struct {
	opencodeConfig
}

func (opencode2Profile) Name() string       { return opencode2Name }
func (opencode2Profile) Experimental() bool { return false }

// ConfigDirName scopes opencode2's own launcher config dir; the guest config
// path and host drop-in still come from the embedded opencodeConfig.
func (opencode2Profile) ConfigDirName() string { return opencode2Name }

// ConfigDirAliases names the legacy shared config dir opencode2 used before it
// gained its own namespace.
func (opencode2Profile) ConfigDirAliases() []string { return []string{opencodeConfigDirName} }

// CredentialProbes names opencode2's SQLite credential reader: its API key sits
// inline in opencode.db, not in a file, so the read-back probes the credential
// rows rather than hashing the whole database.
func (opencode2Profile) CredentialProbes() []string { return []string{"opencode2-sqlite"} }

// LoginHosts maps each opencode2 integration that signs in with OAuth to the
// host its token renewal reaches. GitHub Copilot keeps a long-lived token, Poe
// mints an expiring API key without renewal, and GitLab renews at the instance
// its models are served from, so none of them adds a host.
func (opencode2Profile) LoginHosts() map[string][]string {
	return map[string][]string{
		"github-copilot": nil,
		"gitlab":         nil,
		"google-ai-plan": {"oauth2.googleapis.com"},
		"openai":         {openAILoginHost},
		"opencode":       {"opencode.ai"},
		"poe":            nil,
		"xai":            {xAILoginHost},
	}
}

// WorktreeCreatesDetachedHead reports that v2's daemon creates worktrees on a
// detached HEAD (v1 keeps its own branch), so the launcher can tell the user how
// to keep their commits.
func (opencode2Profile) WorktreeCreatesDetachedHead() bool { return true }

func (opencode2Profile) ImageSpec() ImageSpec {
	return ImageSpec{
		BinaryName: opencode2Name,
		VersionArg: versionArgFor(opencode2Name),
		// The sandbox pins the baked version and resolves upgrades itself; the
		// env var disables opencode's own auto-update checks at startup. The
		// fixed server password gives the launcher and the in-VM client a
		// credential v2's mandatory basic auth accepts.
		AgentEnv: map[string]string{
			"OPENCODE_DISABLE_AUTOUPDATE": opencodeAutoupdateDisabled,
			"OPENCODE_SERVER_PASSWORD":    opencode2ServerPassword,
		},
		InstallCommand: `curl -fsSL https://opencode.ai/v2/install | bash -s -- --version "$OPENCODE2_VERSION" && cp /root/.opencode/bin/opencode /opt/agents-sandbox/bin/opencode2 && ln -s opencode2 /opt/agents-sandbox/bin/opencode`,
		RequiresNode:   false,
		OwnsToolTree:   false,
		RuntimeLibs:    nil,
	}
}

// DaemonCommand launches the v2 serve daemon as a runtime-owned detached job,
// binding loopback for a co-located client or the external interface for a
// forwarded port.
func (opencode2Profile) DaemonCommand(serveOnly bool) DaemonCommand {
	hostname := daemonLoopbackHostname
	if serveOnly {
		hostname = daemonExternalHostname
	}
	return DaemonCommand{
		Binary: "opencode2",
		Args:   []string{"serve", "--hostname", hostname, "--port", opencode2Port},
	}
}

// opencode2BasicAuthHeader returns the basic-auth header for the fixed opencode2
// server credential, built once per request so callers never mutate a shared map.
func opencode2BasicAuthHeader() http.Header {
	encoded := base64.StdEncoding.EncodeToString([]byte(opencode2ServerUsername + ":" + opencode2ServerPassword))
	return http.Header{
		"Authorization": {"Basic " + encoded},
	}
}

func (opencode2Profile) DaemonHealthRequest() guest.HTTPRequest {
	// v2's health endpoint is /api/info. There is no /api/health route: once
	// authenticated it answers 404 with an empty body, which fails to parse as
	// JSON and so reads as not-ready. FailOnStatus stays false: on an HTTP error
	// the body (e.g. v2's UnauthorizedError) is kept for the probe's diagnostic
	// detail instead of being swallowed.
	return guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            "http://127.0.0.1:" + opencode2Port + "/api/info",
		Header:         opencode2BasicAuthHeader(),
		Body:           nil,
		Timeout:        2 * time.Second,
		FailOnStatus:   false,
		Include:        false,
		JSONArrayCount: false,
		UnixSocket:     "",
	}
}

// parseOpencode2Health decodes v2's ServerInfo response. Unlike v1's
// {"healthy": bool}, /api/info has no health flag: a response carrying a
// version means the server is ready.
func parseOpencode2Health(stdout string) (bool, error) {
	var serverInfo struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(stdout), &serverInfo); err != nil {
		return false, fmt.Errorf("parse health response: %w", err)
	}
	return serverInfo.Version != "", nil
}

func (opencode2Profile) DaemonHealthParse(stdout string) (bool, error) {
	return parseOpencode2Health(stdout)
}

// DirectoryLoadRequest asks for the plugins of target, which makes the daemon
// load it. The daemon applies the config through plugins and lists them only
// once all have been applied; before that it offers its built-in models, and a
// session created then keeps its built-in default model.
func (opencode2Profile) DirectoryLoadRequest(target string) guest.HTTPRequest {
	query := url.Values{"location[directory]": {target}}
	return guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            opencode2ServerURL + "/api/plugin?" + query.Encode(),
		Header:         opencode2BasicAuthHeader(),
		Body:           nil,
		Timeout:        5 * time.Second,
		FailOnStatus:   false,
		Include:        false,
		JSONArrayCount: false,
		UnixSocket:     "",
	}
}

func parseOpencode2DirectoryLoad(stdout string) (bool, error) {
	var plugins struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &plugins); err != nil || plugins.Data == nil {
		return false, errors.New("the response is no plugin list")
	}
	return len(plugins.Data) > 0, nil
}

func (opencode2Profile) DirectoryLoadParse(stdout string) (bool, error) {
	return parseOpencode2DirectoryLoad(stdout)
}

// DaemonAuthHint: v2's basic auth is mandatory with a baked credential, so an
// external client must use it rather than setting its own.
func (opencode2Profile) DaemonAuthHint() string {
	return "The server requires basic auth: connect as user \"" + opencode2ServerUsername +
		"\" with password \"" + opencode2ServerPassword + "\" (baked into the image)."
}

// opencode2ServerURL is the loopback base URL of the opencode2 serve daemon,
// used by the daemon's typed HTTP API requests.
const opencode2ServerURL = "http://127.0.0.1:" + opencode2Port

// WorktreeResolveRequest resolves the launch directory to its project through
// v2's /api/location route, which registers the project as a side effect.
func (opencode2Profile) WorktreeResolveRequest(target string) guest.HTTPRequest {
	query := url.Values{"location[directory]": {target}}
	return guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            opencode2ServerURL + "/api/location?" + query.Encode(),
		Header:         opencode2BasicAuthHeader(),
		Body:           nil,
		Timeout:        30 * time.Second,
		FailOnStatus:   false,
		Include:        true,
		JSONArrayCount: false,
		UnixSocket:     "",
	}
}

// WorktreeParseProject decodes /api/location. Both the id and the canonical
// directory are required: an empty id would send an invalid projectID, and an
// empty canonical would filter the list against "" and keep the main checkout.
func parseOpencode2WorktreeProject(stdout string) (WorktreeProject, bool) {
	var location struct {
		Project struct {
			ID        string `json:"id"`
			Canonical string `json:"canonical"`
		} `json:"project"`
	}
	if err := json.Unmarshal([]byte(stdout), &location); err != nil {
		return WorktreeProject{}, false
	}
	if location.Project.ID == "" || location.Project.Canonical == "" {
		return WorktreeProject{}, false
	}
	return WorktreeProject{ID: location.Project.ID, Canonical: location.Project.Canonical}, true
}

func (opencode2Profile) WorktreeParseProject(stdout string) (WorktreeProject, bool) {
	return parseOpencode2WorktreeProject(stdout)
}

// WorktreeListRequest lists the project's worktrees. The canonical root is
// dropped by WorktreeParseList, not here.
func (opencode2Profile) WorktreeListRequest(project WorktreeProject) guest.HTTPRequest {
	query := url.Values{"projectID": {project.ID}}
	return guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            opencode2ServerURL + "/api/worktree?" + query.Encode(),
		Header:         opencode2BasicAuthHeader(),
		Body:           nil,
		Timeout:        30 * time.Second,
		FailOnStatus:   false,
		Include:        true,
		JSONArrayCount: false,
		UnixSocket:     "",
	}
}

// WorktreeParseList decodes /api/worktree into directories, dropping the
// canonical root. Every entry must carry a non-empty string directory: a
// renamed, blanked, or retyped field would otherwise be skipped by the
// base-name match and a second worktree created beside the existing one.
func parseOpencode2WorktreeList(stdout string, canonical string) ([]string, bool) {
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil || entries == nil {
		return nil, false
	}
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		var info struct {
			Directory string `json:"directory"`
		}
		if json.Unmarshal(entry, &info) != nil || info.Directory == "" {
			return nil, false
		}
		if info.Directory == canonical {
			continue
		}
		dirs = append(dirs, info.Directory)
	}
	return dirs, true
}

func (opencode2Profile) WorktreeParseList(stdout string, project WorktreeProject) ([]string, bool) {
	return parseOpencode2WorktreeList(stdout, project.Canonical)
}

// worktreeCreateInput is v2's Worktree.CreateInput (additionalProperties:
// false): only projectID, name, and an optional branch.
type worktreeCreateInput struct {
	ProjectID string `json:"projectID"`
	Name      string `json:"name"`
	Branch    string `json:"branch,omitempty"`
}

// WorktreeCreateRequest creates a worktree. The body is built in Go and sent on
// stdin, so arbitrary names and refs need no guest tooling.
func (opencode2Profile) WorktreeCreateRequest(spec WorktreeSpec, project WorktreeProject) guest.HTTPRequest {
	body, _ := json.Marshal(worktreeCreateInput{
		ProjectID: project.ID,
		Name:      spec.Name,
		Branch:    spec.Base,
	})
	header := opencode2BasicAuthHeader()
	header.Set("Content-Type", "application/json")
	return guest.HTTPRequest{
		Method:         http.MethodPost,
		URL:            opencode2ServerURL + "/api/worktree",
		Header:         header,
		Body:           body,
		Timeout:        30 * time.Second,
		FailOnStatus:   false,
		Include:        true,
		JSONArrayCount: false,
		UnixSocket:     "",
	}
}

// parseOpencode2WorktreeError decodes the message of a rejected worktree request:
// v2's WorktreeError nests it under data, its other errors carry it at the top.
// A body that does not decode leaves the message empty.
func parseOpencode2WorktreeError(body string) string {
	var rejection struct {
		Message string `json:"message"`
		Data    struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &rejection)
	return cmp.Or(rejection.Data.Message, rejection.Message)
}

func (opencode2Profile) WorktreeParseError(body string) string {
	return parseOpencode2WorktreeError(body)
}

func (opencode2Profile) WorktreeParseDir(stdout string) (string, bool) {
	return parseWorktreeDirectory(stdout)
}

func (opencode2Profile) LatestVersion(ctx context.Context) (string, error) {
	return latestOpenCode2Version(ctx)
}

func (opencode2Profile) NewerThan(a, b string) (bool, error) {
	return newerVersionThan(a, b)
}

// AcceptsVersion rejects a pre-GA beta so the upgrade check never compares two
// 0.0.0-beta-<build> values as semver (whose prerelease identifiers compare
// lexically, not numerically): a cached beta is re-resolved, a freshly fetched
// one is deferred (warn, no offer, window open).
func (opencode2Profile) AcceptsVersion(version string) bool {
	return !isOpenCode2PreGABeta(version)
}

// VersionCmd and ParseVersion let the launcher read the version baked into the
// runner image, so opencode2's agent_version baseline is recorded on boot like
// the other profiles'. Without them the baseline stayed empty and a build could
// silently push the image back to the recorded release.
func (opencode2Profile) VersionCmd() string { return "opencode2 --version" }

func (opencode2Profile) ParseVersion(stdout string) (string, error) {
	return extractSemverFromOutput(stdout)
}

func (opencode2Profile) AttachCommand(target string, args []string) string {
	// v2 takes the working directory as a positional argument; it has no --dir
	// flag (which the launcher passed until it learned v2's CLI shape).
	parts := []string{"opencode2", "--server", "http://127.0.0.1:4096", shellQuote(target)}
	parts = append(parts, shellQuoteArgs(args)...)
	return strings.Join(parts, " ")
}

// EventStream exposes v2's authed /api/event SSE stream, which carries a flat
// envelope (type plus data.sessionID) unlike v1's nested payload shape. A user
// turn is one session.execution.started/succeeded pair and awaiting input is a
// permission.asked or form.created event.
func (opencode2Profile) EventStream() EventStreamSpec {
	return EventStreamSpec{
		StreamRequest: guest.HTTPRequest{
			Method:         http.MethodGet,
			URL:            opencode2ServerURL + "/api/event",
			Header:         opencode2BasicAuthHeader(),
			Body:           nil,
			Timeout:        0,
			FailOnStatus:   false,
			Include:        false,
			JSONArrayCount: false,
			UnixSocket:     "",
		},
		BusyEvents:         []string{"session.execution.started", "session.step.started"},
		AwaitingInput:      []string{"permission.asked", "form.created"},
		IdleEvents:         []string{"session.execution.succeeded"},
		ErrorEvents:        []string{sessionErrorEvent, "session.execution.failed"},
		StickyErrorEvents:  nil,
		SessionEvents:      []string{"session.created", "session.renamed"},
		SubtreeDoneStates:  true,
		ShellStartedEvents: []string{"session.shell.started", "shell.created"},
		ShellEndedEvents:   []string{"session.shell.ended", "shell.exited"},
		InterruptedEvents:  []string{"session.execution.interrupted"},
		SessionList: NewSessionList(
			guest.HTTPRequest{
				Method:         http.MethodGet,
				URL:            opencode2ServerURL + "/api/session",
				Header:         opencode2BasicAuthHeader(),
				Body:           nil,
				Timeout:        30 * time.Second,
				FailOnStatus:   true,
				Include:        false,
				JSONArrayCount: false,
				UnixSocket:     "",
			},
			parseOpencodeV2SessionList,
		),
		Name:  opencode2Name,
		Parse: parseOpencodeV2Event,
	}
}

// parseOpencodeV2Event decodes v2's /api/event SSE payload: the event type and
// session id live at data.sessionID, with the fallbacks the flat envelope makes
// necessary — a form.created nests its session id under data.form.sessionID, a
// session event carries the parent (non-empty for a subagent session) under
// data.info.parentID, and the agent's shell tool nests a shell's session id
// under data.info.metadata.sessionID. The tool's shell.created/shell.exited
// carry the shell id at data.info.id and data.id respectively (shell.exited
// carries no session id).
func parseOpencodeV2Event(payload []byte) (StreamEvent, bool) {
	var raw struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			SessionID string `json:"sessionID"`
			ParentID  string `json:"parentID"`
			Title     string `json:"title"`
			ID        string `json:"id"`
			Form      struct {
				SessionID string `json:"sessionID"`
			} `json:"form"`
			Info struct {
				ParentID string `json:"parentID"`
				ID       string `json:"id"`
				Metadata struct {
					SessionID string `json:"sessionID"`
				} `json:"metadata"`
			} `json:"info"`
			Shell struct {
				ID       string `json:"id"`
				Metadata struct {
					Background bool `json:"background"`
				} `json:"metadata"`
			} `json:"shell"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return StreamEvent{}, false
	}
	if raw.Type == "" {
		return StreamEvent{}, false
	}
	sessionID := raw.Data.SessionID
	if sessionID == "" {
		sessionID = raw.Data.Form.SessionID
	}
	if sessionID == "" {
		sessionID = raw.Data.Info.Metadata.SessionID
	}
	parentID := raw.Data.ParentID
	if parentID == "" {
		parentID = raw.Data.Info.ParentID
	}
	shellID := raw.Data.Shell.ID
	shellBackground := raw.Data.Shell.Metadata.Background
	switch raw.Type {
	case "shell.created":
		// The shell tool's start: the shell resource is a command the session
		// left running, so it counts even though a foreground one exits before
		// the top-level execution succeeds.
		shellID = raw.Data.Info.ID
		shellBackground = true
	case "shell.exited":
		// The tool's end carries no session id, only the shell id.
		shellID = raw.Data.ID
	}
	return StreamEvent{
		Type:            raw.Type,
		SessionID:       sessionID,
		ParentID:        parentID,
		EventID:         raw.ID,
		Title:           raw.Data.Title,
		ShellID:         shellID,
		ShellBackground: shellBackground,
	}, true
}

// parseOpencodeV2SessionList extracts sessions from v2's /api/session
// response, which wraps the array under "data".
func parseOpencodeV2SessionList(payload []byte) []SessionRef {
	var body struct {
		Data []sessionParent `json:"data"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		return nil
	}
	return sessionRefs(body.Data)
}

// sessionErrorEvent is the session-level error event opencode2's stream
// reports; v2 treats it as turn-scoped like its other error event.
const sessionErrorEvent = "session.error"

// sessionParent is the session record opencode2's session list carries; Title
// names a session in a notification, ParentID links a subagent to its parent.
type sessionParent struct {
	ID       string `json:"id"`
	ParentID string `json:"parentID"`
	Title    string `json:"title"`
}

// sessionRefs projects the session record onto SessionRef, keeping every
// session (child links come from ParentID).
func sessionRefs(sessions []sessionParent) []SessionRef {
	refs := make([]SessionRef, 0, len(sessions))
	for _, session := range sessions {
		refs = append(refs, SessionRef(session))
	}
	return refs
}
