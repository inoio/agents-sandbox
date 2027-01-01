package firstrun

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// unnamedSource stands for the variable of a credential that only its key
// or flag names.
const unnamedSource = "a credential of your settings"

// screenedValue is a value no copied file may carry, and the variable that
// holds it.
type screenedValue struct{ variable, value string }

// secretScreen are the values the seed keeps out of the files it copies
// unchanged.
type secretScreen []screenedValue

// with adds value, trimmed. A shorter one than a secret's minimum is no
// credential and would match unrelated text.
func (screen secretScreen) with(variable, value string) secretScreen {
	value = strings.TrimSpace(value)
	if len(value) < minimumSecretLength {
		return screen
	}
	return append(screen, screenedValue{variable: variable, value: value})
}

func (screen secretScreen) withCredentials(credentials []readback.Credential) secretScreen {
	for _, credential := range credentials {
		screen = screen.with(credential.EnvVar, credential.Value)
	}
	return screen
}

// withUnnamed adds those of values that no variable holds already.
func (screen secretScreen) withUnnamed(values []string) secretScreen {
	for _, value := range values {
		if !slices.ContainsFunc(screen, func(screened screenedValue) bool {
			return screened.value == strings.TrimSpace(value)
		}) {
			screen = screen.with(unnamedSource, value)
		}
	}
	return screen
}

// variablesIn returns the variables whose value content holds, sorted.
func (screen secretScreen) variablesIn(content []byte) []string {
	var variables []string
	for _, screened := range screen {
		if bytes.Contains(content, []byte(screened.value)) {
			variables = append(variables, screened.variable)
		}
	}
	slices.Sort(variables)
	return slices.Compact(variables)
}

// rescreen sets what no copied file may carry from the config as it is now.
func (run seedRun) rescreen(hostHome string, policy transfer.TransferPolicy) {
	run.hookScripts.screen, run.hookScripts.unreadableConfigs = run.secretScreenOf(hostHome, policy)
}

// secretScreenOf screens for the host values of the variables the config unit
// names and for the credentials it holds literally, also those only a key or a
// flag names. It reads the unit's files
// at their home paths, through any link, as the copied files are reached. It
// also returns the files that exist and cannot be read, whose secrets the screen
// lacks.
func (run seedRun) secretScreenOf(hostHome string, policy transfer.TransferPolicy) (secretScreen, []string) {
	// An agent without a unit has no file to read.
	unit, _ := agent.ConfigUnitOf(run.profile)
	var screen secretScreen
	var unreadable, named []string
	for _, path := range screenPaths(run.profile, unit) {
		hostPath := filepath.Join(hostHome, path)
		content, ok := readback.ReadCappedFile(hostPath, readback.MaxHashedBytes)
		if !ok && exists(hostPath) {
			unreadable = append(unreadable, hostPath)
		}
		content = bytes.TrimPrefix(content, []byte("\ufeff"))
		for _, variable := range transfer.ReferencedVariables(path, content) {
			if value := run.hostVariable(variable); !namesDirectory(value) {
				screen = screen.with(variable, value)
			}
		}
		screen = screen.withCredentials(readback.InlineCredentialsIn(path, content))
		// Every file walks as the managed one, which the never-copied one is not.
		screen = screen.withCredentials(transfer.ClassifiedCredentials(policy, unit.ManagedPath(), content))
		named = append(named, transfer.NamedCredentials(path, content)...)
	}
	// Last, so that a value with a variable is reported by it.
	screen = screen.withUnnamed(named)
	if run.strict && run.agentName == claudeCodeName {
		screen = run.screenClaudeMCPProjection(screen, hostHome, policy)
	}
	return screen, unreadable
}

// screenClaudeMCPProjection adds the literal credentials the projected
// claude-code MCP servers hold, also those of servers the import leaves out,
// to the screen: only the projected servers are read, never the rest of the
// state file.
func (run seedRun) screenClaudeMCPProjection(
	screen secretScreen, hostHome string, policy transfer.TransferPolicy,
) secretScreen {
	if run.paths == nil || hostHome == "" {
		return screen
	}
	statePath := claudeStateHostPath(hostHome, claudeConfigDirFromHost(run.lookupEnv))
	projection := readClaudeMCPProjection(statePath, run.paths.WorkspaceRoot())
	if projection.unreadable || projection.missing || len(projection.content) == 0 {
		return screen
	}
	const screenPath = claudeMCPFile
	for _, variable := range transfer.ReferencedVariables(screenPath, projection.content) {
		if value := run.hostVariable(variable); !namesDirectory(value) {
			screen = screen.with(variable, value)
		}
	}
	screen = screen.withCredentials(transfer.ClassifiedCredentials(policy, screenPath, projection.content))
	screen = screen.withUnnamed(transfer.NamedCredentials(screenPath, projection.content))
	if settings, err := configdecode.Decode(configdecode.FormatJSON, projection.content); err == nil {
		screen = screen.withUnnamed(secretshape.SearchedValues(settings))
	}
	return screen
}

// screenPaths are the config files the screen reads: the unit's files, and
// beside them the unit's host-only config-file family members (for opencode2,
// the v1 config.json), whose host copy never reaches the VM, so the screen
// learns its values beside the unit's to keep them out of the copied
// instruction files and hook scripts.
func screenPaths(profile agent.Agent, unit agent.ConfigUnit) []string {
	paths := unit.HomePaths()
	hostOnly, ok := agent.AsHostOnlyConfigFilesProvider(profile)
	if !ok {
		return paths
	}
	for _, name := range hostOnly.HostOnlyConfigFiles() {
		paths = append(paths, path.Join(unit.Dir, name))
	}
	return paths
}

// exists reports whether there is something at path, or it cannot be ruled out.
func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// namesDirectory reports whether a variable's value is the absolute path of an
// existing directory, as a project root is and no secret.
func namesDirectory(value string) bool {
	path := strings.TrimSpace(value)
	info, err := os.Stat(path)
	return filepath.IsAbs(path) && err == nil && info.IsDir()
}
