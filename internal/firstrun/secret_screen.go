package firstrun

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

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

// secretScreenOf screens for the host values of the variables the config unit
// names and for the credentials it holds literally. It reads the unit's files
// at their home paths, through any link, as the copied files are reached.
func (run seedRun) secretScreenOf(hostHome string, policy transfer.TransferPolicy) secretScreen {
	// An agent without a unit has no file to read.
	unit, _ := agent.ConfigUnitOf(run.profile)
	var screen secretScreen
	for _, path := range unit.HomePaths() {
		// A file that is missing or cannot be read names nothing.
		content, _ := readback.ReadCappedFile(filepath.Join(hostHome, path), readback.MaxHashedBytes)
		content = bytes.TrimPrefix(content, []byte("\ufeff"))
		for _, variable := range transfer.ReferencedVariables(path, content) {
			if value := run.hostVariable(variable); !namesDirectory(value) {
				screen = screen.with(variable, value)
			}
		}
		screen = screen.withCredentials(readback.InlineCredentialsIn(path, content))
		// Every file walks as the managed one, which the never-copied one is not.
		screen = screen.withCredentials(transfer.ClassifiedCredentials(policy, unit.ManagedPath(), content))
	}
	return screen
}

// namesDirectory reports whether a variable's value is the absolute path of an
// existing directory, as a project root is and no secret.
func namesDirectory(value string) bool {
	path := strings.TrimSpace(value)
	info, err := os.Stat(path)
	return filepath.IsAbs(path) && err == nil && info.IsDir()
}
