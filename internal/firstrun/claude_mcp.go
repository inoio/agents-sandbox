package firstrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

const (
	// claudeCodeName is the canonical registry name the note reads for: only a
	// claude-code host import reports its state file.
	claudeCodeName = "claude-code"

	// claudeStateFile is claude-code's global state file, home-relative, which a
	// host CLAUDE_CONFIG_DIR moves.
	claudeStateFile = ".claude.json"
	// claudeConfigDirVar is the host environment variable that moves it.
	claudeConfigDirVar = "CLAUDE_CONFIG_DIR"

	// claudeStateReadCap is the size bound of the state-file read: project
	// history makes the file larger than the manifest cap, so it gets the
	// untrusted-config bound. Only server names are read out of it.
	claudeStateReadCap = configread.MaxBytes

	// claudeMCPNotCopiedReason is the reason of the note about servers the
	// import left on the host, naming what to do in the sandbox instead.
	claudeMCPNotCopiedReason = "not copied; to add one, run `claude mcp add --scope user` in the sandbox"
	// claudeStateUnreadableReason is the whole reason of the note about a state
	// file the import cannot read: no content of the file is shown.
	claudeStateUnreadableReason = "the file could not be read, so its servers were not copied"

	// claudeMCPFile is the launcher config-dir file the imported MCP servers
	// are written to.
	claudeMCPFile = "mcp.json"
	// claudeMCPServersKey is the state file's user-scope MCP-server table.
	claudeMCPServersKey = "mcpServers"
)

// claudeStateJSON is the state file as the two tables of it the note reads,
// decoded strictly by the standard library decoder; a server's value stays
// raw JSON, since only the names are read.
type claudeStateJSON struct {
	McpServers map[string]json.RawMessage `json:"mcpServers"`
	Projects   map[string]json.RawMessage `json:"projects"`
}

// claudeMCPNote is the not-imported part a claude-code host import shows for
// its host state file: its user-scope MCP servers, and the local-scope ones of
// projectRoot, the checkout the sandbox binds as /workspace, stay on the host,
// one note per server. Only server names are read out of the file, and a name
// that looks like a secret is withheld. A state file the import cannot read or
// parse reports only that it could not be read, and a missing one nothing at
// all — wherever claudeConfigDir points, a host-side read follows the path like
// every other host-seed read.
func claudeMCPNote(hostHome, claudeConfigDir, projectRoot string) []NotImported {
	hostPath := claudeStateHostPath(hostHome, claudeConfigDir)
	content, read := readback.ReadCappedFile(hostPath, claudeStateReadCap)
	if !read {
		// Only a missing file reads as silence; a non-regular file and one
		// over the cap are the could-not-be-read note.
		if _, statErr := os.Stat(hostPath); errors.Is(statErr, fs.ErrNotExist) {
			return nil
		}
		return []NotImported{claudeStateNote(hostPath)}
	}
	names, parsed := claudeMCPServerNames(content, projectRoot)
	if !parsed {
		return []NotImported{claudeStateNote(hostPath)}
	}
	notes := make([]NotImported, 0, len(names))
	for _, name := range names {
		notes = append(notes, claudeMCPServerNote(name, hostPath))
	}
	return notes
}

// claudeStateNote names a state file's servers without showing any of its
// content.
func claudeStateNote(hostPath string) NotImported {
	return NotImported{Item: "MCP servers", Reason: claudeStateUnreadableReason, File: hostPath}
}

// claudeMCPServerNote is the note of one server: its name, when the report may
// show it, else the server alone, so the per-file bound still counts it while
// its name reaches no report.
func claudeMCPServerNote(name, hostPath string) NotImported {
	item := "an MCP server"
	if !secretshape.LooksLikeSecretValue(name) {
		item = "MCP server `" + name + "`"
	}
	return NotImported{Item: item, Reason: claudeMCPNotCopiedReason, File: hostPath}
}

// claudeMCPServerNames decodes the state file's JSON and returns the sorted
// union of the user-scope server names and of the local-scope ones of
// projectRoot. ok is false when the content is not readable JSON, so a file
// that cannot be parsed names no server.
func claudeMCPServerNames(content []byte, projectRoot string) ([]string, bool) {
	var state claudeStateJSON
	// json.Unmarshal refuses a file that is not exact JSON, trailing data
	// included, and refuses a table of the wrong type.
	if err := json.Unmarshal(content, &state); err != nil {
		return nil, false
	}
	names := make(map[string]bool, len(state.McpServers))
	addServerNames(state.McpServers, names)
	if !addCheckoutServerNames(state, projectRoot, names) {
		return nil, false
	}
	return slices.Sorted(maps.Keys(names)), true
}

// addCheckoutServerNames adds the local-scope server names of projectRoot,
// whose table sits under the same key among the project's members by reusing
// the state file's own shape; ok is false when that entry cannot be read.
func addCheckoutServerNames(state claudeStateJSON, projectRoot string, names map[string]bool) bool {
	if projectRoot == "" {
		return true
	}
	checkout, held := state.Projects[projectRoot]
	if !held {
		return true
	}
	var checkoutState claudeStateJSON
	if err := json.Unmarshal(checkout, &checkoutState); err != nil {
		return false
	}
	addServerNames(checkoutState.McpServers, names)
	return true
}

// addServerNames records the keys of an MCP-server table, whose values are not
// read.
func addServerNames(servers map[string]json.RawMessage, names map[string]bool) {
	for name := range servers {
		names[name] = true
	}
}

// claudeStateHostPath returns the state file's host path, the form the report
// shows: under the host's CLAUDE_CONFIG_DIR when the host sets one, where a
// relative one resolves against the directory agents-sandbox was launched in
// (the read resolves it there, as Claude Code does), not against the home.
func claudeStateHostPath(hostHome, claudeConfigDir string) string {
	if claudeConfigDir == "" {
		return filepath.Join(hostHome, claudeStateFile)
	}
	return filepath.Join(claudeConfigDir, claudeStateFile)
}

// claudeConfigDirFromHost reads the host's CLAUDE_CONFIG_DIR; nil looks the
// variable up in the process environment, the way the seed reads host
// variables.
func claudeConfigDirFromHost(hostEnvironment func(string) (string, bool)) string {
	if hostEnvironment == nil {
		hostEnvironment = os.LookupEnv
	}
	value, _ := hostEnvironment(claudeConfigDirVar)
	return value
}

// claudeMCPProjection is the launched import's view of the host state file's
// user- and local-scope MCP servers: only those two tables leave the file,
// merged with local winning per server name. content is the canonical
// projection document; scopes records each server's source scope.
type claudeMCPProjection struct {
	content     []byte
	scopes      map[string]string
	serverCount int
	missing     bool
	unreadable  bool
}

// readClaudeMCPProjection reads the host state file with a plain host read and
// projects its user-scope servers and the local-scope servers of projectRoot,
// local winning per name. A missing file reads as nothing; an unreadable,
// over-bound or invalid file imports no server.
func readClaudeMCPProjection(hostPath, projectRoot string) claudeMCPProjection {
	content, read := readback.ReadCappedFile(hostPath, claudeStateReadCap)
	if !read {
		if _, statErr := os.Stat(hostPath); errors.Is(statErr, fs.ErrNotExist) {
			return claudeMCPProjection{
				content: nil, scopes: map[string]string{}, serverCount: 0, missing: true, unreadable: false,
			}
		}
		return claudeMCPProjection{
			content: nil, scopes: map[string]string{}, serverCount: 0, missing: false, unreadable: true,
		}
	}
	var state claudeStateJSON
	if err := json.Unmarshal(content, &state); err != nil {
		return claudeMCPProjection{
			content: nil, scopes: map[string]string{}, serverCount: 0, missing: false, unreadable: true,
		}
	}
	localServers := map[string]json.RawMessage{}
	if projectRoot != "" {
		if checkout, held := state.Projects[projectRoot]; held {
			var checkoutState claudeStateJSON
			if err := json.Unmarshal(checkout, &checkoutState); err != nil {
				return claudeMCPProjection{
					content: nil, scopes: map[string]string{}, serverCount: 0, missing: false, unreadable: true,
				}
			}
			localServers = checkoutState.McpServers
		}
	}
	servers := map[string]json.RawMessage{}
	scopes := map[string]string{}
	for name, server := range state.McpServers {
		servers[name] = server
		scopes[name] = "user"
	}
	for name, server := range localServers {
		servers[name] = server
		scopes[name] = "local"
	}
	encoded := canonicalClaudeMCPServers(servers)
	return claudeMCPProjection{
		content: encoded, scopes: scopes, serverCount: len(servers), missing: false, unreadable: false,
	}
}

// canonicalClaudeMCPServers encodes the projected mcpServers document
// deterministically: exact numbers and every nested value survive, and map
// member order is stable so an unrelated state rewrite keeps the same hash.
func canonicalClaudeMCPServers(servers map[string]json.RawMessage) []byte {
	projected := map[string]any{}
	for name, raw := range servers {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil
		}
		projected[name] = value
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	// Encoding a decoded JSON tree into a bytes.Buffer cannot fail.
	_ = encoder.Encode(map[string]any{claudeMCPServersKey: projected})
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
}

// isClaudeStatePath reports whether p names claude-code's host state file.
func isClaudeStatePath(p string) bool {
	return filepath.Base(p) == claudeStateFile
}

// claudeMCPStateMember returns the host state path when its current projection
// holds at least one server to import.
func claudeMCPStateMember(
	hostHome string, paths configpaths.ConfigPaths, lookupEnv func(string) (string, bool),
) (string, bool) {
	statePath := claudeStateHostPath(hostHome, claudeConfigDirFromHost(lookupEnv))
	projection := readClaudeMCPProjection(statePath, paths.WorkspaceRoot())
	if projection.serverCount == 0 || projection.unreadable || projection.missing {
		return "", false
	}
	return statePath, true
}

// withClaudeMCPMember adds the host state file to hostFiles when its current
// projection holds servers to import.
func withClaudeMCPMember(
	hostFiles []string, hostHome string, paths configpaths.ConfigPaths, lookupEnv func(string) (string, bool),
) []string {
	statePath, ok := claudeMCPStateMember(hostHome, paths, lookupEnv)
	if !ok || slices.Contains(hostFiles, statePath) {
		return hostFiles
	}
	return append(slices.Clone(hostFiles), statePath)
}

// claudeMCPProjectionForMember reads the projection a state-file member walks:
// only the two projected mcpServers tables, never the rest of the file.
func claudeMCPProjectionForMember(hostPath, projectRoot string) ([]byte, bool) {
	projection := readClaudeMCPProjection(hostPath, projectRoot)
	if projection.missing || projection.unreadable {
		return nil, false
	}
	return projection.content, true
}

// claudeManagedCopyName maps a host unit member to the managed copy's base
// name: the state file's projected MCP servers are installed as mcp.json.
func claudeManagedCopyName(hostPath string) string {
	if isClaudeStatePath(hostPath) {
		return claudeMCPFile
	}
	return filepath.Base(hostPath)
}
