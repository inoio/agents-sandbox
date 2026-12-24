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

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// hookScriptMode lets a hook execute the copied script itself.
const hookScriptMode = 0o755

// shellShebangs are the first lines of a script a hook may execute itself: the
// sandbox is known to have these shells.
var shellShebangs = []string{
	"#!/bin/sh", "#!/bin/bash", "#!/usr/bin/sh", "#!/usr/bin/bash", "#!/usr/bin/env sh", "#!/usr/bin/env bash",
}

// hookScripts reads the host scripts the imported hooks call. Each is read
// once, so what is installed is what the offer was made for.
type hookScripts struct {
	hostHome string
	// targetDir is the managed config dir the mirror copies into the VM.
	targetDir string
	read      map[string]hookScript
}

type hookScript struct {
	content []byte
	problem string
}

func newHookScripts(hostHome, targetDir string) *hookScripts {
	return &hookScripts{hostHome: hostHome, targetDir: targetDir, read: map[string]hookScript{}}
}

// check is the transfer.HookScripts of the host: why the script at path below
// the hooks directory cannot go into the sandbox, or "".
func (s *hookScripts) check(path string, direct bool) string {
	script := s.load(path)
	switch {
	case script.problem != "":
		return script.problem
	case s.holdsOther(path, script.content):
		return "the managed config already holds a different script of that name"
	case direct && !executableByShell(script.content):
		return "the script is not a shell script the sandbox can execute"
	}
	return ""
}

// executableByShell reports whether content starts with the shebang of a shell
// the sandbox has. Through env, no argument works.
func executableByShell(content []byte) bool {
	firstLine, _, _ := strings.Cut(string(content), "\n")
	return !bytes.ContainsRune(content, '\r') && slices.ContainsFunc(shellShebangs, func(shebang string) bool {
		return firstLine == shebang || !strings.Contains(shebang, "env") && strings.HasPrefix(firstLine, shebang+" ")
	})
}

// target is where the script at path goes.
func (s *hookScripts) target(path string) string {
	return filepath.Join(s.targetDir, filepath.Base(filepath.FromSlash(hookcheck.ScriptsDir)), filepath.FromSlash(path))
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
	scriptsDir, _, found := walker.resolve(filepath.Join(s.hostHome, filepath.FromSlash(hookcheck.ScriptsDir)))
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
	case transfer.ScriptLeaksSecret(content):
		return refused("the script looks like it holds a secret")
	}
	return hookScript{content: content, problem: ""}
}

// install copies the scripts at paths into the managed config dir. Where a
// different file is, it stays, and its path is returned among the failed ones.
func (s *hookScripts) install(paths []string, write func(string, []byte, os.FileMode) error) []string {
	var failed []string
	for _, path := range paths {
		script := s.load(path)
		// An identical file is written again, so it is executable.
		if s.holdsOther(path, script.content) ||
			ignoreError(write(s.target(path), script.content, hookScriptMode), atomicwrite.ErrInstalled) != nil {
			failed = append(failed, s.target(path))
		}
	}
	return failed
}
