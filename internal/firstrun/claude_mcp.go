package firstrun

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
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

	// claudeStateServersKey is the state file's key of an MCP-server table: the
	// top level holds user scope, projects.<project root> the local scope.
	claudeStateServersKey = "mcpServers"
	// claudeStateProjectsKey is the state file's key of the per-project tables.
	claudeStateProjectsKey = "projects"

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
)

// claudeMCPNote is the not-imported part a claude-code host import shows for
// its host state file: its user-scope MCP servers, and the local-scope ones of
// projectRoot, the checkout the sandbox binds as /workspace, stay on the host,
// and the note names them. Only server names are read out of the file. A state
// file the import cannot read or parse reports only that it could not be read,
// and a missing one nothing at all.
func claudeMCPNote(hostHome, claudeConfigDir, projectRoot string) []NotImported {
	hostPath := claudeStateHostPath(hostHome, claudeConfigDir)
	rel := claudeStateRel(hostHome, claudeConfigDir)
	content, read := readback.ReadHomeFile(hostHome, rel, claudeStateReadCap)
	if !read {
		// The in-home read refuses a missing file, an escaping one, a
		// non-regular one and one over the cap alike; only a missing file is
		// silence, everything else is the could-not-be-read note.
		if _, statErr := readback.StatInHome(hostHome, rel); errors.Is(statErr, fs.ErrNotExist) {
			return nil
		}
		return []NotImported{claudeStateNote(hostPath)}
	}
	names, parsed := claudeMCPServerNames(content, projectRoot)
	if !parsed {
		return []NotImported{claudeStateNote(hostPath)}
	}
	if len(names) == 0 {
		return nil
	}
	return []NotImported{{Item: claudeMCPItem(names), Reason: claudeMCPNotCopiedReason, File: hostPath}}
}

// claudeStateNote names a state file's servers without showing any of its
// content.
func claudeStateNote(hostPath string) NotImported {
	return NotImported{Item: "MCP servers", Reason: claudeStateUnreadableReason, File: hostPath}
}

// claudeMCPServerNames decodes the state file's JSON and returns the sorted
// union of the user-scope server names and of the local-scope ones of
// projectRoot. ok is false when the content is not readable JSON, so a file
// that cannot be parsed names no server.
func claudeMCPServerNames(content []byte, projectRoot string) ([]string, bool) {
	document, err := configdecode.Decode(configdecode.FormatJSON, content)
	if err != nil {
		return nil, false
	}
	names := make(map[string]bool)
	addServerNames(secretshape.StringKeyedEntries(document[claudeStateServersKey]), names)
	if projectRoot == "" {
		return slices.Sorted(maps.Keys(names)), true
	}
	projects := secretshape.StringKeyedEntries(document[claudeStateProjectsKey])
	checkoutServers := secretshape.StringKeyedEntries(projects[projectRoot])[claudeStateServersKey]
	addServerNames(secretshape.StringKeyedEntries(checkoutServers), names)
	return slices.Sorted(maps.Keys(names)), true
}

// addServerNames records the keys of an MCP-server table, whose values are not
// read.
func addServerNames(servers map[string]any, names map[string]bool) {
	for name := range servers {
		names[name] = true
	}
}

// claudeMCPItem names the servers the note reports, each under backticks the
// way a plugin entry's name is shown.
func claudeMCPItem(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = "`" + name + "`"
	}
	if len(names) == 1 {
		return "MCP server " + quoted[0]
	}
	return "MCP servers " + strings.Join(quoted, ", ")
}

// claudeStateHostPath returns the state file's host path, the form the report
// shows: under the host's CLAUDE_CONFIG_DIR when the host sets one, a relative
// one hosted in the home.
func claudeStateHostPath(hostHome, claudeConfigDir string) string {
	switch {
	case claudeConfigDir == "":
		return filepath.Join(hostHome, claudeStateFile)
	case filepath.IsAbs(claudeConfigDir):
		return filepath.Join(claudeConfigDir, claudeStateFile)
	default:
		return filepath.Join(hostHome, claudeConfigDir, claudeStateFile)
	}
}

// claudeStateRel returns the state file's host path in hostHome-relative
// spelling for the in-home read, which refuses a path that escapes the home
// rather than following it.
func claudeStateRel(hostHome, claudeConfigDir string) string {
	hostPath := claudeStateHostPath(hostHome, claudeConfigDir)
	if filepath.IsAbs(hostPath) {
		if relative, err := filepath.Rel(hostHome, hostPath); err == nil {
			hostPath = relative
		}
	}
	return filepath.Clean(hostPath)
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
