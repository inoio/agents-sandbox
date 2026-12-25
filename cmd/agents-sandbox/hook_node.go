package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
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

// nodeAddition adds node to the project Dockerfile for imported hooks: offered
// while the seed asks, written once the seed imported them.
type nodeAddition struct {
	paths configpaths.ConfigPaths
	// before is what the offer read, which the user's consent covers.
	before []byte
}

func newNodeAddition(paths configpaths.ConfigPaths) *nodeAddition {
	return &nodeAddition{paths: paths, before: nil}
}

// present reports whether the project's image has node already.
func (n *nodeAddition) present() bool {
	return image.ProvidesNode(image.ReadProjectDockerfile(n.paths))
}

// editable returns the Dockerfile the launcher may write and what to write, or
// ok false where only the user can add node: without a project config at the
// checkout root, with a link in the way, a file that cannot be read, or one
// WithNode leaves alone.
func (n *nodeAddition) editable() (string, []byte, bool) {
	path := n.paths.ProjectDockerfile()
	if !n.atCheckoutRoot() || isLink(filepath.Dir(path)) || isLink(path) {
		return "", nil, false
	}
	n.before = image.ReadProjectDockerfile(n.paths)
	if n.before == nil {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return "", nil, false
		}
	}
	updated, ok := image.WithNode(n.before)
	return path, updated, ok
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

// offer asks whether to add node for hooks, showing what is written where.
func (n *nodeAddition) offer(ui loggerPrompterUI, hooks []transfer.Hook) bool {
	lines := []string{"These hooks need node, which the sandbox image lacks:"}
	for _, hook := range hooks {
		lines = append(lines, "  "+hookLine(hook))
	}
	path, updated, ok := n.editable()
	if !ok {
		ui.Warn(strings.Join(append(lines,
			"This import leaves them out. To run them, add these lines to your project Dockerfile,",
			"delete the imported settings.json and the hooks directory beside it, which holds the copied scripts,",
			"and run again with --setup:", indented(image.NodeBlock)), "\n"))
		return false
	}
	verb, written := "Append to", image.NodeBlock
	if len(bytes.TrimSpace(n.before)) == 0 {
		verb, written = "Write", string(updated)
	}
	lines = append(lines,
		fmt.Sprintf("%s `%s` with these lines?", verb, termio.EscapeControl(path)), indented(written),
		"The file is part of your project: if you commit it, your team gets node in the image too.")
	accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
	return err == nil && accepted
}

func indented(block string) string {
	return "  " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n  ")
}

// errUnrecorded marks a write whose approval could not be recorded.
var errUnrecorded = errors.New("could not record it as approved")

// write adds node to the Dockerfile the user agreed to change and records the
// result as approved project config, so no run asks about the launcher's own
// change.
func (n *nodeAddition) write(checkoutSlug string) error {
	offered := n.before
	path, updated, ok := n.editable()
	if !ok || !bytes.Equal(offered, n.before) {
		return errors.New("the project Dockerfile changed since the question")
	}
	var mode os.FileMode = projectDockerfileMode
	if info, err := os.Lstat(path); err == nil {
		mode = info.Mode().Perm()
	}
	err := atomicwrite.WriteFileMode(path, updated, mode)
	if err != nil && !errors.Is(err, atomicwrite.ErrInstalled) {
		return err
	}
	projectguard.Adopt(path, updated)
	if err := projecttrust.ApproveWrittenFile(checkoutSlug, path, updated); err != nil {
		return fmt.Errorf("%w: %w", errUnrecorded, err)
	}
	return nil
}

// addNode writes the agreed addition after a seed that imported hooks needing it.
func addNode(ui loggerPrompterUI, addition *nodeAddition, seeded firstrun.SeedResult) {
	if !seeded.NeedsNode {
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
		ui.Warnf("first-run setup: could not add node to the project Dockerfile: %s\n"+
			"The imported hooks that need node do not work, and a PreToolUse check among them does not block, "+
			"until you add these lines and rebuild:\n%s", termio.EscapeControl(err.Error()), image.NodeBlock)
		return
	}
	ui.Infof("first-run setup: added node to %s", termio.EscapeControl(addition.paths.ProjectDockerfile()))
}
