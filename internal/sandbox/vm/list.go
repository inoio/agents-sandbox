// Package vm holds the capabilities that act on a project VM: finding, naming,
// creating, starting, stopping and removing it, setting up a running sandbox
// (config files, startup hooks, dockerd, the agent daemon, the attach target),
// and listing and inspecting VMs. Deciding what a
// run needs from them is package prepare's job (specs/vm/lifecycle.md).
package vm

import (
	"context"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

// Info holds raw list values for a sandbox VM: status, timestamps, and labels.
type Info struct {
	Name      string
	Status    msb.SandboxStatus
	Image     string
	CreatedAt time.Time
	UpdatedAt time.Time
	Labels    map[string]string
}

// ListOption carries optional filters/format controls for ListSandboxes.
//
//exhaustruct:ignore
type ListOption struct {
	Labels      map[string]string
	Limit       *uint32
	RunningOnly bool
	StoppedOnly bool
	// IncludeTasks also lists the prefill, copy, and edit task sandboxes, which
	// the default listing hides so a project view stays readable.
	IncludeTasks bool
}

// ListSandboxes returns a list of sandbox VMs for the current host, filtered
// by opt. A task sandbox is listed only when opt asks for it, whoever created it
// and whatever labels it carries: identity falls back to the name, so an old
// unlabelled task cannot slip into a project view.
func ListSandboxes(ctx context.Context, opt ListOption) ([]Info, error) {
	handles, err := msb.Get().ListSandboxes(ctx, opt.Labels)
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}

	var result []Info
	for _, h := range handles {
		name := h.Name()
		cfg, _ := h.Config()
		var labels map[string]string
		if cfg != nil {
			labels = cfg.Labels
		}
		if naming.SandboxIdentity(name, labels).Task && !opt.IncludeTasks {
			continue
		}
		status := h.Status()
		if !statusMatchesFilter(status, opt) {
			continue
		}
		result = append(result, Info{
			Name:      name,
			Status:    status,
			Image:     h.Image(),
			CreatedAt: h.CreatedAt(),
			UpdatedAt: h.UpdatedAt(),
			Labels:    labels,
		})
	}
	if opt.Limit != nil &&
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at len(result) == limit the truncation keeps the same elements, so > and >= agree"
		uint32(len(result)) > *opt.Limit { //nolint:gosec // G115: len(result) is bounded by the sandbox count
		result = result[:*opt.Limit]
	}
	return result, nil
}

// statusMatchesFilter reports whether a sandbox status passes the running/
// stopped filter. RunningOnly takes precedence when both are set.
func statusMatchesFilter(status msb.SandboxStatus, opt ListOption) bool {
	if opt.RunningOnly {
		return status == msb.SandboxStatusRunning
	}
	if opt.StoppedOnly {
		return status == msb.SandboxStatusStopped
	}
	return true
}
