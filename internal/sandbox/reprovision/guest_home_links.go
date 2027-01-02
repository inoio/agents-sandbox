package reprovision

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// guestHomeLink is an agent.GuestHomeLink at its VM path.
type guestHomeLink struct {
	// Path is the link's absolute VM path.
	Path string
	// Target is the absolute VM path the link points at.
	Target string
}

// guestHomeLinksFor resolves a's declared VM-home links to their VM paths.
// An agent without the capability declares none.
func guestHomeLinksFor(a agent.Agent, vmHome string) []guestHomeLink {
	linker, ok := agent.AsGuestHomeLinker(a)
	if !ok {
		return nil
	}
	declared := linker.GuestHomeLinks()
	links := make([]guestHomeLink, 0, len(declared))
	for _, link := range declared {
		links = append(links, guestHomeLink{
			Path:   filepath.Join(vmHome, link.Link),
			Target: link.Target,
		})
	}
	return links
}

// layGuestHomeLinks creates each launcher-owned VM-home link the agent
// declares. It lays its wrapper only where nothing already holds the path, so
// an install the VM already has — the agent's own installer or the user's —
// keeps running, never beneath a configured bind mount, and only while the
// target binary is in the VM, so a pinned install cannot end up a dangling
// link the agent's own checks report as broken. It returns the directories it
// created for the run's final chown.
func layGuestHomeLinks(
	ctx context.Context,
	sb msb.SandboxExecutor,
	fs msb.SandboxFS,
	cf *ConfigFiles,
	resolved map[string]pathResolution,
	ui termio.Logger,
) ([]string, error) {
	mountTargets := provisionedMountTargets(cf.BindMounts)
	var made []string
	for _, link := range cf.GuestHomeLinks {
		if resolvedUnderMounts(resolved, mountTargets, link.Path) {
			ui.Verbosef("not laying the guest home link %s: it resolves beneath a bind mount", link.Path)
			continue
		}
		if !guestHomeLinkMissing(ctx, fs, link.Path, resolved) {
			ui.Verbosef("not laying the guest home link %s: the path already holds something", link.Path)
			continue
		}
		target, err := fs.Exists(ctx, link.Target)
		if err != nil {
			return made, fmt.Errorf("lay the guest home link %s: %w", link.Path, err)
		}
		if !target {
			ui.Verbosef("not laying the guest home link %s: %s is not in the VM", link.Path, link.Target)
			continue
		}
		dirs, err := mkdirAllFS(ctx, fs, filepath.Dir(link.Path))
		made = append(made, dirs...)
		if err != nil {
			return made, fmt.Errorf("lay the guest home link %s: %w", link.Path, err)
		}
		if err := guesthelper.SymlinkReplace(ctx, sb, link.Target, link.Path); err != nil {
			return made, fmt.Errorf("lay the guest home link %s to %s: %w", link.Path, link.Target, err)
		}
	}
	return made, nil
}

// guestHomeLinkMissing reports whether nothing holds the link's path. The
// path-resolution answers a link's location as where it points: a missing
// path answers itself with no symlink, the launcher's or another installer's
// link answers its target with a symlink, and an existing file or directory
// answers itself while the filesystem holds it. Only the first shape is free
// to lay.
func guestHomeLinkMissing(
	ctx context.Context, fs msb.SandboxFS, path string, resolved map[string]pathResolution,
) bool {
	res, known := resolved[path]
	if !known || res.resolved != path || res.symlink != "" {
		return false
	}
	exists, err := fs.Exists(ctx, path)
	return err == nil && !exists
}
