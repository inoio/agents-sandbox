package volume

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// minimalLoadUI implements only logging and spinner roles, proving
// withThrowawaySandbox takes image.LoadUI rather than the full termio.UI.
type minimalLoadUI struct{}

func (minimalLoadUI) Info(string)                            {}
func (minimalLoadUI) Infof(string, ...any)                   {}
func (minimalLoadUI) Warn(string)                            {}
func (minimalLoadUI) Warnf(string, ...any)                   {}
func (minimalLoadUI) Error(string, error)                    {}
func (minimalLoadUI) Errorf(string, ...any)                  {}
func (minimalLoadUI) Verbose(string)                         {}
func (minimalLoadUI) Verbosef(string, ...any)                {}
func (minimalLoadUI) Spinner(string) termio.Spinner          { return nil }
func (minimalLoadUI) Spinnerf(string, ...any) termio.Spinner { return nil }

// TestWithThrowawaySandboxSignatureStaysNarrow fails to compile if
// withThrowawaySandbox widens its UI back to termio.UI.
func TestWithThrowawaySandboxSignatureStaysNarrow(t *testing.T) {
	assertAssignable[image.LoadUI](minimalLoadUI{})
	assertAssignable[func(
		context.Context,
		docker.Client,
		msb.Client,
		state.Key,
		image.ImageInfo,
		throwawaySandbox,
		image.LoadUI,
		func(msb.Sandbox, termio.Spinner) error,
	) error](withThrowawaySandbox)
}
