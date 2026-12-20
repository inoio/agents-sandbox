package view

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/humanize"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// formatTimestamp renders a timestamp as YYYY-MM-DD HH:MM:SS in the time's own
// location, or an empty string for the zero value.
func formatTimestamp(value time.Time) string {
	return humanize.FormatTimestamp(value)
}

// formatImageTime renders an image timestamp, leaving the zero value empty.
func formatImageTime(value time.Time) string {
	return formatTimestamp(value)
}

// formatVolumeTime renders a volume timestamp, using "-" for the zero value to
// match msb volume list output.
func formatVolumeTime(value time.Time) string {
	if value.IsZero() {
		return "-"
	}
	return formatTimestamp(value)
}

// formatImageSize renders an image size from raw bytes, or "unknown" when the
// size is missing or negative.
func formatImageSize(bytes *int64) string {
	if bytes == nil || *bytes < 0 {
		return "unknown"
	}
	return humanize.FormatBytes(uint64(*bytes))
}

// styleStatus renders a sandbox status with the color microsandbox uses in its
// list output. Unknown statuses render unchanged and unstyled.
func styleStatus(status msb.SandboxStatus) string {
	switch status {
	case msb.SandboxStatusRunning:
		return termio.GreenBold(string(status))
	case msb.SandboxStatusStopped, msb.SandboxStatusCreated:
		return termio.Dim(string(status))
	case msb.SandboxStatusStarting, msb.SandboxStatusPaused, msb.SandboxStatusDraining:
		return termio.YellowBold(string(status))
	case msb.SandboxStatusCrashed:
		return termio.RedBold(string(status))
	default:
		return string(status)
	}
}
