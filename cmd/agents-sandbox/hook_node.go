package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="one bit of a file mode is no behaviour the launcher relies on"
const projectDockerfileMode = 0o644

// writeFileContent is the seam for a write that fails after the file exists,
// which a test's filesystem cannot produce.
var writeFileContent = (*os.File).Write

// nodeAddition creates the project Dockerfile that adds node for imported
// hooks: offered while the seed asks, written once the seed imported them. An
// existing Dockerfile is the user's to change.
type nodeAddition struct {
	paths configpaths.ConfigPaths
	// asked reports that the user was asked about the file, and agreed that
	// they consented to the launcher creating it.
	asked, agreed bool
	// buildCA reports a configured build CA, which selects Debian's node.
	buildCA bool
}

func newNodeAddition(paths configpaths.ConfigPaths) *nodeAddition {
	return &nodeAddition{paths: paths, asked: false, agreed: false, buildCA: false}
}

const (
	nodeNeedBase      = "needs node, which the default sandbox image lacks"
	nodeNeedAskedNext = nodeNeedBase + " – you are asked next whether to add it to .agents-sandbox/Dockerfile"
	nodeNeedAgreed    = nodeNeedBase + " – agents-sandbox adds it to .agents-sandbox/Dockerfile"
	nodeNeedDeclined  = nodeNeedBase + " – left out, you declined adding it"
	nodeNeedUserAdds  = nodeNeedBase + " – make sure your .agents-sandbox/Dockerfile installs it"
)

var nodeNeedLines = map[firstrun.NodeAddState]string{
	firstrun.NodeAddUserAdds: nodeNeedUserAdds,
	firstrun.NodeAddAsksNext: nodeNeedAskedNext,
	firstrun.NodeAddAgreed:   nodeNeedAgreed,
	firstrun.NodeAddDeclined: nodeNeedDeclined,
}

// nodeNeedLine says where node comes from, following whether the launcher can
// create the project Dockerfile and the answer to its question.
func nodeNeedLine(state firstrun.NodeAddState) string {
	return nodeNeedLines[state]
}

const debianNodeNotice = "These lines install Debian's Node because the build needs an extra CA certificate; " +
	"it may be too old for current npm tools."

// block is what adds node to a Dockerfile the user has.
func (n *nodeAddition) block() string {
	if n.buildCA {
		return image.DebianNodeBlock
	}
	return image.NodeBlock
}

// dockerfile is the project Dockerfile the launcher creates.
func (n *nodeAddition) dockerfile() string {
	if n.buildCA {
		return image.DebianNodeDockerfile
	}
	return image.NodeDockerfile
}

// shown is lines as the user reads them, with the notice Debian's node needs.
func (n *nodeAddition) shown(lines string) string {
	if n.buildCA {
		return indented(lines) + "\n" + debianNodeNotice
	}
	return indented(lines)
}

// nodeAddState reports whether the launcher can create the project Dockerfile
// and where its question stands.
func (n *nodeAddition) nodeAddState() firstrun.NodeAddState {
	if _, ok := n.creatable(); !ok {
		return firstrun.NodeAddUserAdds
	}
	switch {
	case !n.asked:
		return firstrun.NodeAddAsksNext
	case n.agreed:
		return firstrun.NodeAddAgreed
	default:
		return firstrun.NodeAddDeclined
	}
}

// creatable returns the project Dockerfile the launcher may create, or ok false
// where only the user can add node: one exists, there is no project config at
// the checkout root, or its directory is a link.
func (n *nodeAddition) creatable() (string, bool) {
	path := n.paths.ProjectDockerfile()
	if !n.atCheckoutRoot() || isLink(filepath.Dir(path)) {
		return "", false
	}
	_, err := os.Lstat(path)
	return path, errors.Is(err, fs.ErrNotExist)
}

// atCheckoutRoot reports whether the project config dir is the checkout root's:
// the approval of a checkout covers one such dir.
func (n *nodeAddition) atCheckoutRoot() bool {
	// A failed lookup leaves its side empty, and two empty sides are no match.
	identity, _ := resolveIdentity(".")
	parent, _ := filepath.EvalSymlinks(filepath.Dir(n.paths.ProjectConfigDirAbs()))
	return identity.BindRoot != "" && parent == identity.BindRoot
}

func isLink(path string) bool {
	//nolint:gosec // G703: the project Dockerfile path, only inspected
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

// offer reports whether to import hooks that need node (offerFor).
func (n *nodeAddition) offer(ui loggerPrompterUI, hooks []transfer.Hook) bool {
	return n.offerFor(ui, "hooks", hookLines(hooks))
}

// offerSettings is offer for settings that run a program.
func (n *nodeAddition) offerSettings(ui loggerPrompterUI, settings []string) bool {
	return n.offerFor(ui, "settings", indentedLines(settings))
}

// offerFor reports whether to import what needs node, listed in lines. Where the
// launcher can create the Dockerfile it asks, once, showing what is written
// where; elsewhere it is imported and addNode says what it needs.
func (n *nodeAddition) offerFor(ui loggerPrompterUI, subject string, needing []string) bool {
	path, ok := n.creatable()
	if !ok {
		return true
	}
	if n.asked {
		return n.agreed
	}
	lines := []string{"These " + subject + " need node, which the sandbox image lacks:"}
	lines = append(lines, needing...)
	lines = append(lines,
		fmt.Sprintf("Write `%s` with these lines?", termio.EscapeControl(path)), n.shown(n.dockerfile()),
		"The file is part of your project: if you commit it, your team gets node in the image too.")
	accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
	n.asked, n.agreed = true, err == nil && accepted
	return n.agreed
}

func hookLines(hooks []transfer.Hook) []string {
	lines := make([]string, 0, len(hooks))
	for _, hook := range hooks {
		lines = append(lines, "  "+hookLine(hook))
	}
	return lines
}

func indentedLines(entries []string) []string {
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, "  "+entry)
	}
	return lines
}

func indented(block string) string {
	return "  " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n  ")
}

// errUnrecorded marks a write whose approval could not be recorded.
var errUnrecorded = errors.New("could not record it as approved")

// write creates the Dockerfile the user agreed to and records it as approved
// project config, so no run asks about the launcher's own change.
func (n *nodeAddition) write(checkoutSlug string) error {
	path, ok := n.creatable()
	if !ok {
		return errors.New("the project Dockerfile changed since the question")
	}
	content := []byte(n.dockerfile())
	if err := createFile(path, content); err != nil {
		return err
	}
	projectguard.Adopt(path, content)
	if err := projecttrust.ApproveWrittenFile(checkoutSlug, path, content); err != nil {
		return fmt.Errorf("%w: %w", errUnrecorded, err)
	}
	return nil
}

// createFile writes a new file and leaves an existing one, or a link, alone.
func createFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	//nolint:gosec // G302: a project Dockerfile is committed and read like any source file, so 0644 is intended
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, projectDockerfileMode)
	if err != nil {
		return err
	}
	_, err = writeFileContent(file, content)
	// gomutants:disable-next-line STATEMENT_REMOVE reason="closing a file just written only fails on a failing disk"
	err = errors.Join(err, file.Close())
	if err != nil {
		// O_EXCL made this file, and a partial one would block the retry.
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

// addNode writes the agreed Dockerfile after a seed that imported hooks or
// settings needing node, or says what they need.
func addNode(ui loggerPrompterUI, addition *nodeAddition, seeded firstrun.SeedResult) {
	if len(seeded.NodeHooks) == 0 && len(seeded.NodeSettings) == 0 {
		return
	}
	if !addition.agreed {
		warnNodeNeeded(ui, addition, seeded.NodeHooks, seeded.NodeSettings...)
		return
	}
	identity, err := resolveIdentity(".")
	if err == nil {
		err = addition.write(identity.CheckoutSlug)
	}
	if errors.Is(err, errUnrecorded) {
		ui.Warnf("first-run setup: added node to %s but %s\nThe next run will ask you to approve it.",
			termio.EscapeControl(addition.paths.ProjectDockerfile()), termio.EscapeControl(err.Error()))
		return
	}
	if err != nil {
		ui.Warnf("first-run setup: could not create the project Dockerfile: %s", termio.EscapeControl(err.Error()))
		warnNodeNeeded(ui, addition, seeded.NodeHooks, seeded.NodeSettings...)
		return
	}
	ui.Infof("first-run setup: added node to %s", termio.EscapeControl(addition.paths.ProjectDockerfile()))
}

// missingDockerfile returns where this run reads the project Dockerfile, and
// whether the user has none to add to: neither there nor at the checkout root,
// which a run from a subdirectory does not read.
func (n *nodeAddition) missingDockerfile() (string, bool) {
	path := filepath.Join(configpaths.WithProjectLayer(n.paths).ProjectConfigDirAbs(), configpaths.DockerFileName)
	candidates := []string{path}
	if identity, err := resolveIdentity("."); err == nil {
		candidates = append(candidates,
			filepath.Join(identity.BindRoot, configpaths.ProjectConfigDir, configpaths.DockerFileName))
	}
	return path, !slices.ContainsFunc(candidates, func(candidate string) bool {
		//nolint:gosec // G703: the project Dockerfile paths, only inspected
		_, err := os.Lstat(candidate)
		return !errors.Is(err, fs.ErrNotExist)
	})
}

// warnNodeNeeded tells the user what imported hooks and settings need in a
// project Dockerfile the launcher did not write.
func warnNodeNeeded(ui termio.Logger, addition *nodeAddition, hooks []transfer.Hook, settings ...string) {
	subject := "hooks"
	switch {
	case len(hooks) == 0:
		subject = "settings"
	case len(settings) > 0:
		subject = "hooks and settings"
	}
	lines := []string{"first-run setup: these imported " + subject + " need node:"}
	lines = append(lines, hookLines(hooks)...)
	lines = append(lines, indentedLines(settings)...)
	path, missing := addition.missingDockerfile()
	_, statErr := os.Lstat(path)
	switch {
	case missing:
		lines = append(lines,
			fmt.Sprintf("If your image lacks it, create %s with these lines and rebuild:", termio.EscapeControl(path)),
			addition.shown(addition.dockerfile()))
	case errors.Is(statErr, fs.ErrNotExist):
		lines = append(lines,
			fmt.Sprintf("This run reads %s, which does not exist, not the checkout root's Dockerfile.",
				termio.EscapeControl(path)),
			"If your image lacks it, run agents-sandbox from the checkout root and add these lines to its",
			".agents-sandbox/Dockerfile, in its final stage and before a non-root USER instruction, and rebuild:",
			addition.shown(addition.block()))
	default:
		lines = append(lines,
			fmt.Sprintf("If your image lacks it, add these lines to %s,", termio.EscapeControl(path)),
			"in its final stage and before a non-root USER instruction, and rebuild:",
			addition.shown(addition.block()))
	}
	consequence := "Until node is there they do not work"
	if len(hooks) > 0 {
		consequence += ", and a PreToolUse check among them does not block"
	}
	if slices.ContainsFunc(hooks, func(hook transfer.Hook) bool { return hook.BlocksOnFailure }) {
		consequence += " unless it is set to block when it fails"
	}
	lines = append(lines, consequence+".")
	ui.Warn(strings.Join(lines, "\n"))
}
