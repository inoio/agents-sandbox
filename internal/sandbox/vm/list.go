// Package vm holds the capabilities that act on a project VM: finding, naming,
// creating, starting, stopping and removing it, setting up a running sandbox
// (config files, startup hooks, dockerd, the agent daemon, the attach target),
// and listing and inspecting VMs. Deciding what a
// run needs from them is package prepare's job (specs/vm/lifecycle.md).
package vm

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/catalog"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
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
		if !sandboxMatches(name, labels, h.Status(), opt) {
			continue
		}
		result = append(result, Info{
			Name:      name,
			Status:    h.Status(),
			Image:     h.Image(),
			CreatedAt: h.CreatedAt(),
			UpdatedAt: h.UpdatedAt(),
			Labels:    labels,
		})
	}
	return limitSandboxes(result, opt.Limit), nil
}

// ListSandboxesReadOnly lists sandboxes recorded in the private microsandbox
// catalog without loading the SDK or creating SQLite sidecar files. A missing
// catalog is an empty list. Image is empty because the read-only view carries
// only persisted identity, lifecycle, label, and timestamp fields.
func ListSandboxesReadOnly(ctx context.Context, opt ListOption) ([]Info, error) {
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	records, err := catalog.ReadSandboxes(ctx, databasePath)
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}
	var result []Info
	for _, record := range records {
		labels := record.Labels
		if !labelsContain(labels, opt.Labels) {
			continue
		}
		status := msb.SandboxStatus(strings.ToLower(record.Status))
		if !sandboxMatches(record.Name, labels, status, opt) {
			continue
		}
		result = append(result, Info{
			Name:      record.Name,
			Status:    status,
			Image:     "",
			CreatedAt: record.CreatedAt,
			UpdatedAt: record.UpdatedAt,
			Labels:    labels,
		})
	}
	return limitSandboxes(result, opt.Limit), nil
}

func sandboxMatches(name string, labels map[string]string, status msb.SandboxStatus, opt ListOption) bool {
	if naming.SandboxIdentity(name, labels).Task && !opt.IncludeTasks {
		return false
	}
	return statusMatchesFilter(status, opt)
}

func labelsContain(labels, required map[string]string) bool {
	for key, value := range required {
		if labels[key] != value {
			return false
		}
	}
	return true
}

func limitSandboxes(result []Info, limit *uint32) []Info {
	if limit != nil &&
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at len(result) == limit the truncation keeps the same elements, so > and >= agree"
		uint32(len(result)) > *limit { //nolint:gosec // G115: len(result) is bounded by the sandbox count
		return result[:*limit]
	}
	return result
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
