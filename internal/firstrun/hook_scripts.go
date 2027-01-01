package firstrun

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
	// approvedUnsure are the script paths copied although the screen is unsure
	// of them, at the hooks question.
	approvedUnsure map[string]bool
	// declinedUnsure are the script paths the hooks question declined, kept out
	// for every referrer.
	declinedUnsure map[string]bool
	// askable reports whether an unsure secret find can be asked about at the
	// hooks question: the seed runs with a terminal and that question exists.
	// Without it, or with --yes, an unsure script stays out.
	askable bool
	// answered reports that the hooks question recorded its answers, so one no
	// answer never offers again.
	answered bool
}

type hookScript struct {
	content []byte
	problem string
}

// ScriptSecretRefusal is the prefix of the reason a script keeps out that a
// secret find holds; the line follows, its text never.
const ScriptSecretRefusal = "the script looks like it holds a secret"

// scriptSecretRefusal is the reason a secret find on line keeps a script out,
// naming the line when known and never its text.
func scriptSecretRefusal(line int) string {
	if line == 0 {
		return ScriptSecretRefusal
	}
	return fmt.Sprintf("%s from line %d", ScriptSecretRefusal, line)
}

// declinedSecretRefusal is the reason a script the hooks question declined
// stays out for every referrer, naming the line and never its text.
func declinedSecretRefusal(line int) string {
	return fmt.Sprintf("line %d of the script may contain a secret; the copy was declined", line)
}

// newRunHookScripts builds the hooks a seed screens and copies, with the
// question about an unsure secret find for the runs that can ask.
func newRunHookScripts(
	agent hookcheck.Agent, hostHome, targetDir string, scopes []configpaths.ConfigScope, opts SeedOptions,
) *hookScripts {
	scripts := newAgentHookScripts(agent, hostHome, targetDir, scopes)
	scripts.askable = opts.SelectHooks != nil
	return scripts
}

func newAgentHookScripts(
	agent hookcheck.Agent, hostHome, targetDir string, scopes []configpaths.ConfigScope,
) *hookScripts {
	return &hookScripts{
		agent: agent, hostHome: hostHome, targetDir: targetDir, scopes: scopes,
		read:              map[string]hookScript{},
		credentials:       nil,
		screen:            nil,
		unreadableConfigs: nil,
		approvedUnsure:    map[string]bool{},
		declinedUnsure:    map[string]bool{},
		askable:           false,
		answered:          false,
	}
}

// check is the transfer.HookScripts of the host: why call's script cannot go
// into the sandbox, or "". The hooks question decides about an unsure secret
// find: the offers treat one as offered, and the answers give each approved
// script its copy. Nothing after the answers offers again.
func (s *hookScripts) check(call hookcheck.ScriptCall) string {
	return s.scriptScreen(call, s.askable)
}

// checkUnaskable is check for a script copied without a question, such as a
// Claude Code status line's: the screen stays the plain one, whose approval an
// answer about a hook cannot change.
func (s *hookScripts) checkUnaskable(call hookcheck.ScriptCall) string {
	return s.scriptScreen(call, false)
}

// scriptScreen runs the checks of what a seed copies of call's script. Where a
// question can be asked, an unsure secret find is no refusal until the answers
// hold; where none can, the plain screen decides as it did before.
func (s *hookScripts) scriptScreen(call hookcheck.ScriptCall, mayAsk bool) string {
	if s.hasSymlinkedTargetPath(call.Path) {
		return "the managed destination path goes through a symlink"
	}
	script := s.load(call.Path)
	if script.problem != "" {
		return script.problem
	}
	if s.holdsListed(script.content) {
		return "the script holds a credential of your settings"
	}
	if names := s.screen.variablesIn(script.content); len(names) > 0 {
		return "the script holds the value of " + strings.Join(names, ", ")
	}
	if reason := s.secretRefusal(call, script.content, mayAsk); reason != "" {
		return reason
	}
	if s.holdsOther(call.Path, script.content) {
		return "the managed config already holds a different script of that name"
	}
	if call.Direct && !executable(script.content, shebangs) && !executable(script.content, nodeShebangs) {
		return "the script has no shebang the sandbox can execute"
	}
	return s.shadowProblem(call, script.content)
}

// secretRefusal is why the script's secret find keeps it out, or "". A script
// the hooks question declined stays out for every referrer. In the plain screen
// it is a refusal when the old checks find the secret; in the asking screen,
// the question decides about an unsure find and this screen holds its answers.
func (s *hookScripts) secretRefusal(call hookcheck.ScriptCall, content []byte, mayAsk bool) string {
	shell := call.Shell(content)
	if s.declinedUnsure[call.Path] {
		return declinedSecretRefusal(transfer.ScriptSecretOf(content, shell).Line)
	}
	if !mayAsk {
		if !leaksSecret(call, content) {
			return ""
		}
		return scriptSecretRefusal(transfer.ScriptSecretOf(content, shell).Line)
	}
	secret := transfer.ScriptSecretOf(content, shell)
	switch secret.Certainty {
	case transfer.SecretCertain:
		return scriptSecretRefusal(secret.Line)
	case transfer.SecretUnsure:
		if !s.approvedUnsure[call.Path] && s.answered {
			return scriptSecretRefusal(secret.Line)
		}
	case transfer.SecretNothing:
	}
	return ""
}

// approveUnsure records that the script at path is copied although the screen
// is unsure of it.
func (s *hookScripts) approveUnsure(path string) {
	s.approvedUnsure[path] = true
}

// declineUnsure records that the hooks question declined the script at path.
func (s *hookScripts) declineUnsure(path string) {
	s.declinedUnsure[path] = true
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
	if s.hasSymlinkedTargetPath(path) {
		return false
	}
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

// needingNode are those of hooks that call a script node runs or a program of
// the node family.
func (s *hookScripts) needingNode(hooks []transfer.Hook) []transfer.Hook {
	return slices.DeleteFunc(slices.Clone(hooks), func(hook transfer.Hook) bool {
		if hookcheck.CallsNodeProgram(hook.Command) {
			return false
		}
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

// targetRelative is where the script at path goes, relative to targetDir.
func (s *hookScripts) targetRelative(path string) string {
	return filepath.Join(filepath.Base(filepath.FromSlash(s.agent.ScriptsDir)), filepath.FromSlash(path))
}

// target is where the script at path goes.
func (s *hookScripts) target(path string) string {
	return filepath.Join(s.targetDir, s.targetRelative(path))
}

func (s *hookScripts) hasSymlinkedTargetPath(path string) bool {
	return hasSymlinkedPath(s.targetDir, s.targetRelative(path))
}

// holdsOther reports whether the target cannot be replaced safely: a different
// file, a non-regular entry, or any symlink in its path.
func (s *hookScripts) holdsOther(path string, content []byte) bool {
	if s.hasSymlinkedTargetPath(path) {
		return true
	}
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
	case !isText(content):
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
