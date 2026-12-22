package pruning

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

var _ reportUI = struct {
	termio.Output
	termio.Logger
}{}

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(reportUI, CompactReport)](RenderCompactReport)
	assertAssignable[func(reportUI, ImageReport, bool)](RenderImageReport)
	assertAssignable[func(reportUI, SandboxReport, bool)](RenderSandboxReport)
	assertAssignable[func(reportUI, VolumeReport, bool)](RenderVolumeReport)
}
