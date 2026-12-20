package main

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/cliout"
	"github.com/inoio/agents-sandbox/internal/humanize"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// Key/value row labels shared by more than one inspect renderer.
const (
	inspectKeyLabels  = "labels"
	inspectKeyCreated = "created"
)

// printInspect renders a single-object inspection result: the identifier only
// under quiet, a structured value under --format json, or the default human
// key/value block. Callers pass the identifier printed by quiet mode, the
// human renderer, and the JSON DTO.
func printInspect(ui termio.Output, mode cliout.Mode, identifier string, human func(), jsonValue any) error {
	switch mode {
	case cliout.ModeIdentifiers:
		ui.Print(identifier)
	case cliout.ModeJSON:
		return cliout.WriteJSON(ui, jsonValue)
	case cliout.ModeTable:
		human()
	}
	return nil
}

// printKeyValues renders an aligned "key:  value" block, padding keys to the
// widest key so the values line up.
func printKeyValues(ui termio.Output, rows [][2]string) {
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="every row key is non-empty, so the initial width is always replaced by a real key length"
	width := 0
	for _, row := range rows {
		width = max(width, len(row[0]))
	}
	for _, row := range rows {
		ui.Outf("%-*s  %s", width, row[0]+":", row[1])
	}
}

// derefOr formats a pointed-to value, or renders "-" when the pointer is nil.
// Unknown (nil) fields render as "-" so the human and JSON output stay
// consistent.
func derefOr[T any](value *T, format func(T) string) string {
	if value == nil {
		return "-"
	}
	return format(*value)
}

// identityString is the string formatter for derefOr when the pointed-to value
// is already a display string.
func identityString(value string) string { return value }

// mibString humanizes a MiB count as bytes.
func mibString(mib uint32) string {
	return humanize.FormatBytes(uint64(mib) * 1024 * 1024)
}

// The formatting helpers below mirror internal/view/format.go until
// specs/architecture/presentation-inspect.md moves inspect rendering into view.

const unknownImageSize = "unknown"

// formatImageSize renders image and layer sizes, or "unknown" when absent.
func formatImageSize(bytes *int64) string {
	if bytes == nil || *bytes < 0 {
		return unknownImageSize
	}
	return humanize.FormatBytes(uint64(*bytes))
}

// formatTimestamp renders image and sandbox timestamps, or "" for the zero time.
func formatTimestamp(t time.Time) string {
	return humanize.FormatTimestamp(t)
}

// formatVolumeTimestamp renders volume timestamps, or "-" for the zero time.
func formatVolumeTimestamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return humanize.FormatTimestamp(t)
}

// statusString renders a sandbox status as its plain string value.
func statusString(status sandboxmsb.SandboxStatus) string {
	return string(status)
}

// joinLabels renders a label map as a stable "k=v, k2=v2" string, or "-" when
// empty.
func joinLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+labels[key])
	}
	return strings.Join(pairs, ", ")
}

// joinOrDash joins a string slice with ", ", or renders "-" when empty.
func joinOrDash(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.Join(values, ", ")
}

// nonNilStrings returns the slice unchanged, or an empty slice when nil, so a
// JSON DTO emits [] instead of null.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// -- volume --

func printVolumeInspect(ui termio.Output, detail volume.VolumeDetail) {
	printKeyValues(ui, [][2]string{
		{"name", detail.Name},
		{"kind", detail.Kind},
		{"path", detail.Path},
		{"quota", derefOr(detail.QuotaMiB, mibString)},
		{"used", humanize.FormatBytes(detail.UsedBytes)},
		{"capacity", derefOr(detail.CapacityBytes, humanize.FormatBytes)},
		{"disk format", derefOr(detail.DiskFormat, identityString)},
		{"disk fstype", derefOr(detail.DiskFstype, identityString)},
		{inspectKeyLabels, joinLabels(detail.Labels)},
		{inspectKeyCreated, formatVolumeTimestamp(detail.CreatedAt)},
	})
}

type jsonVolumeInspect struct {
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Path       string            `json:"path"`
	Quota      string            `json:"quota"`
	Used       string            `json:"used"`
	Capacity   string            `json:"capacity"`
	DiskFormat string            `json:"disk_format"`
	DiskFstype string            `json:"disk_fstype"`
	Labels     map[string]string `json:"labels"`
	Created    string            `json:"created"`
}

func newVolumeInspectJSON(detail volume.VolumeDetail) jsonVolumeInspect {
	return jsonVolumeInspect{
		Name:       detail.Name,
		Kind:       detail.Kind,
		Path:       detail.Path,
		Quota:      derefOr(detail.QuotaMiB, mibString),
		Used:       humanize.FormatBytes(detail.UsedBytes),
		Capacity:   derefOr(detail.CapacityBytes, humanize.FormatBytes),
		DiskFormat: derefOr(detail.DiskFormat, identityString),
		DiskFstype: derefOr(detail.DiskFstype, identityString),
		Labels:     detail.Labels,
		Created:    formatVolumeTimestamp(detail.CreatedAt),
	}
}

// -- image --

func printImageInspect(ui termio.Output, detail image.ImageDetail) {
	printKeyValues(ui, [][2]string{
		{"reference", detail.Reference},
		{"digest", detail.Digest},
		{"architecture", detail.Architecture},
		{"os", detail.OS},
		{"size", formatImageSize(detail.SizeBytes)},
		{inspectKeyCreated, formatTimestamp(detail.CreatedAt)},
		{"working dir", detail.WorkingDir},
		{"user", detail.User},
		{"stop signal", detail.StopSignal},
		{"env", joinOrDash(detail.Env)},
		{"cmd", joinOrDash(detail.Cmd)},
		{"entrypoint", joinOrDash(detail.Entrypoint)},
		{inspectKeyLabels, joinLabels(detail.Labels)},
	})
	if len(detail.Layers) > 0 {
		ui.Outf("layers (%d):", len(detail.Layers))
		for _, layer := range detail.Layers {
			ui.Outf("  %d  %s  %s  %s  erofs %s  %s",
				layer.Position, layer.DiffID, layer.BlobDigest,
				formatImageSize(layer.CompressedSizeBytes), formatImageSize(layer.ErofsSizeBytes), layer.MediaType)
		}
	}
}

type jsonImageLayer struct {
	Position       int32  `json:"position"`
	DiffID         string `json:"diff_id"`
	BlobDigest     string `json:"blob_digest"`
	MediaType      string `json:"media_type"`
	CompressedSize string `json:"compressed_size"`
	ErofsSize      string `json:"erofs_size"`
}

type jsonImageInspect struct {
	Reference    string            `json:"reference"`
	Digest       string            `json:"digest"`
	Architecture string            `json:"architecture"`
	OS           string            `json:"os"`
	Size         string            `json:"size"`
	Created      string            `json:"created"`
	Env          []string          `json:"env"`
	Cmd          []string          `json:"cmd"`
	Entrypoint   []string          `json:"entrypoint"`
	WorkingDir   string            `json:"working_dir"`
	User         string            `json:"user"`
	Labels       map[string]string `json:"labels"`
	StopSignal   string            `json:"stop_signal"`
	Layers       []jsonImageLayer  `json:"layers"`
}

func newImageInspectJSON(detail image.ImageDetail) jsonImageInspect {
	layers := make([]jsonImageLayer, 0, len(detail.Layers))
	for _, layer := range detail.Layers {
		layers = append(layers, jsonImageLayer{
			Position:       layer.Position,
			DiffID:         layer.DiffID,
			BlobDigest:     layer.BlobDigest,
			MediaType:      layer.MediaType,
			CompressedSize: formatImageSize(layer.CompressedSizeBytes),
			ErofsSize:      formatImageSize(layer.ErofsSizeBytes),
		})
	}
	return jsonImageInspect{
		Reference:    detail.Reference,
		Digest:       detail.Digest,
		Architecture: detail.Architecture,
		OS:           detail.OS,
		Size:         formatImageSize(detail.SizeBytes),
		Created:      formatTimestamp(detail.CreatedAt),
		Env:          nonNilStrings(detail.Env),
		Cmd:          nonNilStrings(detail.Cmd),
		Entrypoint:   nonNilStrings(detail.Entrypoint),
		WorkingDir:   detail.WorkingDir,
		User:         detail.User,
		Labels:       detail.Labels,
		StopSignal:   detail.StopSignal,
		Layers:       layers,
	}
}

// -- sandbox --

func printSandboxInspect(ui termio.Output, detail sandbox.SandboxDetail) {
	printKeyValues(ui, [][2]string{
		{"name", detail.Name},
		{"id", detail.ID},
		{"status", statusString(detail.Status)},
		{"image", detail.Image},
		{"backend", detail.Backend},
		{inspectKeyCreated, formatTimestamp(detail.CreatedAt)},
		{"updated", formatTimestamp(detail.UpdatedAt)},
		{"memory", mibString(detail.MemoryMiB)},
		{"cpus", strconv.FormatUint(uint64(detail.CPUs), 10)},
		{"max memory", mibString(detail.MaxMemoryMiB)},
		{"max cpus", strconv.FormatUint(uint64(detail.MaxCPUs), 10)},
		{inspectKeyLabels, joinLabels(detail.Labels)},
	})
	if len(detail.Mounts) > 0 {
		ui.Outf("mounts (%d):", len(detail.Mounts))
		for _, mount := range detail.Mounts {
			readonly := ""
			if mount.Readonly {
				readonly = "  (read-only)"
			}
			ui.Outf("  %s  %s  %s%s", mount.GuestPath, mount.Kind, mount.Source, readonly)
		}
	}
}

type jsonSandboxMount struct {
	GuestPath string `json:"guest_path"`
	Kind      string `json:"kind"`
	Source    string `json:"source"`
	Readonly  bool   `json:"readonly"`
}

type jsonSandboxInspect struct {
	Name      string             `json:"name"`
	ID        string             `json:"id"`
	Status    string             `json:"status"`
	Image     string             `json:"image"`
	Backend   string             `json:"backend"`
	Created   string             `json:"created"`
	Updated   string             `json:"updated"`
	Labels    map[string]string  `json:"labels"`
	Mounts    []jsonSandboxMount `json:"mounts"`
	Memory    string             `json:"memory"`
	CPUs      int                `json:"cpus"`
	MaxMemory string             `json:"max_memory"`
	MaxCPUs   int                `json:"max_cpus"`
}

func newSandboxInspectJSON(detail sandbox.SandboxDetail) jsonSandboxInspect {
	mounts := make([]jsonSandboxMount, 0, len(detail.Mounts))
	for _, mount := range detail.Mounts {
		mounts = append(mounts, jsonSandboxMount{
			GuestPath: mount.GuestPath,
			Kind:      mount.Kind,
			Source:    mount.Source,
			Readonly:  mount.Readonly,
		})
	}
	return jsonSandboxInspect{
		Name:      detail.Name,
		ID:        detail.ID,
		Status:    statusString(detail.Status),
		Image:     detail.Image,
		Backend:   detail.Backend,
		Created:   formatTimestamp(detail.CreatedAt),
		Updated:   formatTimestamp(detail.UpdatedAt),
		Labels:    detail.Labels,
		Mounts:    mounts,
		Memory:    mibString(detail.MemoryMiB),
		CPUs:      int(detail.CPUs),
		MaxMemory: mibString(detail.MaxMemoryMiB),
		MaxCPUs:   int(detail.MaxCPUs),
	}
}
