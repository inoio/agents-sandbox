package view

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/humanize"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const unknownImageSize = "unknown"

func formatTimestamp(t time.Time) string {
	return humanize.FormatTimestamp(t)
}

func formatVolumeTimestamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return humanize.FormatTimestamp(t)
}

func formatImageSize(bytes *int64) string {
	if bytes == nil || *bytes < 0 {
		return unknownImageSize
	}
	return humanize.FormatBytes(uint64(*bytes))
}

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
