package firstrun

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// needsNodeReason is why a hook is left out whose user turned node down.
const needsNodeReason = "needs node, which the sandbox image lacks"

// hookScriptMode lets a hook execute the copied script itself.
const hookScriptMode = 0o755

// shebangs are the first lines of a script a hook may execute itself: the
// managed base image is known to have these interpreters.
var shebangs = []string{
	"#!/bin/sh", "#!/bin/bash", "#!/usr/bin/sh", "#!/usr/bin/bash", "#!/usr/bin/python3",
	"#!/usr/bin/env sh", "#!/usr/bin/env bash", "#!/usr/bin/env python3",
}

// nodeShebangs are those of a script that needs node.
var nodeShebangs = []string{"#!/usr/bin/node", "#!/usr/bin/env node"}

// hookScripts reads the host scripts the imported hooks call. Each is read
// once, so what is installed is what the offer was made for.
type hookScripts struct {
	agent    hookcheck.Agent
	hostHome string
	// targetDir is the managed config dir the mirror copies into the VM.
	targetDir string
	// scopes are the config scopes whose files a session provisions too.
	scopes []configpaths.ConfigScope
	read   map[string]hookScript
	// credentials are the values the settings transfer classified, which no
	// script may carry into the sandbox.
	credentials []string
	// screen are the values of the host config, which no script may carry.
	screen secretScreen
	// unreadableConfigs are the config files the screen could not read, beside
	// which nothing is copied unchanged.
	unreadableConfigs []string
}

type hookScript struct {
	content []byte
	problem string
}

func newHookScripts(hostHome, targetDir string, scopes []configpaths.ConfigScope) *hookScripts {
	return newAgentHookScripts(hookcheck.ClaudeCode, hostHome, targetDir, scopes)
}

func newAgentHookScripts(
	agent hookcheck.Agent, hostHome, targetDir string, scopes []configpaths.ConfigScope,
) *hookScripts {
	return &hookScripts{
		agent: agent, hostHome: hostHome, targetDir: targetDir, scopes: scopes,
		read: map[string]hookScript{}, credentials: nil, screen: nil, unreadableConfigs: nil,
	}
}

// check is the transfer.HookScripts of the host: why call's script cannot go
// into the sandbox, or "".
func (s *hookScripts) check(call hookcheck.ScriptCall) string {
	script := s.load(call.Path)
	switch {
	case script.problem != "":
		return script.problem
	case s.holdsListed(script.content):
		return "the script holds a credential of your settings"
	case len(s.screen.variablesIn(script.content)) > 0:
		return "the script holds the value of " + strings.Join(s.screen.variablesIn(script.content), ", ")
	case leaksSecret(call, script.content):
		return "the script looks like it holds a secret"
	case s.holdsOther(call.Path, script.content):
		return "the managed config already holds a different script of that name"
	case call.Direct && !executable(script.content, shebangs) && !executable(script.content, nodeShebangs):
		return "the script has no shebang the sandbox can execute"
	}
	return s.shadowProblem(call, script.content)
}

// shadowProblem is why a session would not run content as call expects, or "":
// a home: entry and the project's agent dir both win over the managed copy,
// with their mode.
func (s *hookScripts) shadowProblem(call hookcheck.ScriptCall, content []byte) string {
	vmPath := s.vmPath(call.Path)
	homeFiles, err := s.homeFiles()
	if err != nil {
		return "your home: entries cannot be read, so what runs there is unknown"
	}
	const shadowed = "your project config or a home: entry supplies a different or non-executable file there"
	differs := func(supplied []byte, mode os.FileMode) bool {
		return !bytes.Equal(supplied, content) || call.Direct && mode&0o100 == 0
	}
	if file, supplied := homeFiles[vmPath]; supplied && differs(file.Data, file.Mode) {
		return shadowed
	}
	for _, file := range s.projectFiles() {
		if file.VMPath == vmPath && differs(file.Data, file.Mode) {
			return shadowed
		}
	}
	return ""
}

// occupied reports whether a session has a file where the script of path would
// run: a managed copy, or one the project or a home: entry supplies.
func (s *hookScripts) occupied(path string) bool {
	if _, err := os.Lstat(s.target(path)); err == nil {
		return true
	}
	// Entries that cannot be read name no file.
	homeFiles, _ := s.homeFiles()
	if _, supplied := homeFiles[s.vmPath(path)]; supplied {
		return true
	}
	return slices.ContainsFunc(s.projectFiles(), func(file configmerge.MirrorEntry) bool {
		return file.VMPath == s.vmPath(path)
	})
}

// nodeRunsFileThere reports whether node runs the file a session already has
// where the script of path would run: one the project or a home: entry
// supplies, which wins over a managed copy, or else that copy.
func (s *hookScripts) nodeRunsFileThere(path string) bool {
	var supplied [][]byte
	// Entries that cannot be read name no file.
	homeFiles, _ := s.homeFiles()
	if file, found := homeFiles[s.vmPath(path)]; found {
		supplied = append(supplied, file.Data)
	}
	for _, file := range s.projectFiles() {
		if file.VMPath == s.vmPath(path) {
			supplied = append(supplied, file.Data)
		}
	}
	if len(supplied) == 0 {
		// A copy that cannot be read yields no content, which node does not run.
		managed, _ := os.ReadFile(s.target(path))
		supplied = append(supplied, managed)
	}
	return slices.ContainsFunc(supplied, func(content []byte) bool { return executable(content, nodeShebangs) })
}

// vmPath is where a session runs the script at path from.
func (s *hookScripts) vmPath(path string) string {
	return filepath.Join(mounts.VMHomeDir, filepath.FromSlash(s.agent.ScriptsDir), filepath.FromSlash(path))
}

// homeFiles are the files the home: entries of the scopes supply.
func (s *hookScripts) homeFiles() (map[string]homeconfig.HomeFile, error) {
	files, _, _, err := homeconfig.BuildHomeFilesWithModes(
		configpaths.ScopeDirs(s.scopes), mounts.VMHomeDir, nil,
	)
	return files, err
}

// projectFiles are the files the project's agent dir supplies.
func (s *hookScripts) projectFiles() []configmerge.MirrorEntry {
	agentDir := filepath.Join(mounts.VMHomeDir, filepath.Dir(filepath.FromSlash(s.agent.ScriptsDir)))
	return configmerge.ScanMirror("", nil, s.projectAgentDirs(), agentDir)
}

// projectAgentDirs is the project scope's config dir of the agent, if any.
func (s *hookScripts) projectAgentDirs() []string {
	var dirs []string
	for _, scope := range s.scopes {
		if scope.Kind == configpaths.ScopeProject {
			dirs = append(dirs, scope.AgentConfigDir(filepath.Base(s.targetDir)))
		}
	}
	return dirs
}

// holdsCredential reports whether content holds a credential or a screened
// value.
func (s *hookScripts) holdsCredential(content []byte) bool {
	return s.holdsListed(content) || len(s.screen.variablesIn(content)) > 0
}

func (s *hookScripts) holdsListed(content []byte) bool {
	return slices.ContainsFunc(s.credentials, func(value string) bool {
		return bytes.Contains(content, []byte(value))
	})
}

// anyHoldsCredential reports whether one of the scripts at paths does.
func (s *hookScripts) anyHoldsCredential(paths []string) bool {
	return slices.ContainsFunc(paths, func(path string) bool { return s.holdsCredential(s.load(path).content) })
}

// needingNode are those of hooks that call a script node runs.
func (s *hookScripts) needingNode(hooks []transfer.Hook) []transfer.Hook {
	return slices.DeleteFunc(slices.Clone(hooks), func(hook transfer.Hook) bool {
		// A hook that calls no script yields an empty call, which needs nothing.
		call, _ := s.agent.Script(hook.Command)
		return call.Interpreter != hookcheck.Node &&
			(!call.Direct || !executable(s.load(hook.Script).content, nodeShebangs))
	})
}

func leaksSecret(call hookcheck.ScriptCall, content []byte) bool {
	if call.Shell(content) {
		return transfer.ScriptLeaksSecret(content)
	}
	return transfer.CodeLeaksSecret(content)
}

// executable reports whether content starts with one of the shebangs. Through
// env, no argument works.
func executable(content []byte, shebangs []string) bool {
	firstLine, _, _ := strings.Cut(string(content), "\n")
	return !bytes.ContainsRune(content, '\r') && slices.ContainsFunc(shebangs, func(shebang string) bool {
		return firstLine == shebang || !strings.Contains(shebang, "env") && strings.HasPrefix(firstLine, shebang+" ")
	})
}

// target is where the script at path goes.
func (s *hookScripts) target(path string) string {
	return filepath.Join(s.targetDir, filepath.Base(filepath.FromSlash(s.agent.ScriptsDir)), filepath.FromSlash(path))
}

// holdsOther reports whether something else than a regular file with content
// is where the script goes, which the hook would then run.
func (s *hookScripts) holdsOther(path string, content []byte) bool {
	info, err := os.Lstat(s.target(path))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	present, err := os.ReadFile(s.target(path))
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="only a file that turns unreadable differs, and then writing over it is refused by its content too"
	return err != nil || !bytes.Equal(present, content)
}

func (s *hookScripts) load(path string) hookScript {
	if script, known := s.read[path]; known {
		return script
	}
	script := s.readScript(path)
	s.read[path] = script
	return script
}

// readScript reads a script that lies, with every link resolved, below the
// hooks directory, which itself lies in the home.
func (s *hookScripts) readScript(path string) hookScript {
	refused := func(problem string) hookScript { return hookScript{content: nil, problem: problem} }
	// An unresolvable home is empty, so everything under it counts as outside.
	home, _ := filepath.EvalSymlinks(s.hostHome)
	walker := &instructionWalker{home: home, visited: nil, escapingLinks: nil}
	scriptsDir, _, found := walker.resolve(filepath.Join(s.hostHome, filepath.FromSlash(s.agent.ScriptsDir)))
	// gomutants:disable-next-line BRANCH_IF reason="without a directory the script is not found either"
	if found != pathResolved {
		return refused("the script is missing")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(scriptsDir, filepath.FromSlash(path)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refused("the script is missing")
	// A link that cannot be resolved leaves nothing, which is not inside.
	case !strictlyInside(scriptsDir, resolved):
		return refused("the script links out of the hooks directory")
	}
	content, ok := readback.ReadCappedFile(resolved, readback.MaxHashedBytes)
	switch {
	case !ok:
		return refused("the script cannot be read, or it is too large")
	case !utf8.Valid(content) || bytes.ContainsRune(content, 0):
		return refused("the script is not a text file")
	}
	return hookScript{content: content, problem: ""}
}

// errScriptOccupied marks a script whose place another file holds.
var errScriptOccupied = errors.New("a different file is there")

// install copies the script at path into the managed config dir and reports
// whether that created the file. A different file there stays.
func (s *hookScripts) install(path string) (bool, error) {
	script := s.load(path)
	if s.holdsOther(path, script.content) {
		return false, errScriptOccupied
	}
	_, statErr := os.Lstat(s.target(path))
	// An identical file is written again, so it is executable.
	return errors.Is(statErr, fs.ErrNotExist), writeManagedCopy(s.target(path), script.content, hookScriptMode)
}
