package resourceproposal

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var _ UI = struct {
	termio.Logger
	termio.Prompter
}{}

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(
		context.Context, state.Key, msb.SandboxObserver, *state.ResourcePressureState, MemoryLimits,
		bool, bool, options.RunOptions, configpaths.ConfigPaths, UI,
	) (string, bool, bool, string, bool)](DetectAndOfferMemoryRaise)
	assertAssignable[func(
		state.Key, map[pressure.Kind]pressure.DiskUsage, map[string]state.DiskPressureState,
		DiskLimits, options.RunOptions, configpaths.ConfigPaths, UI,
	) map[string]string](DetectAndOfferDiskRaise)
	assertAssignable[func(
		state.Key, options.RunOptions, configpaths.ConfigPaths, uint32, uint32, UI,
	) bool](OfferEnableAutogrow)
	assertAssignable[func(
		state.Key, uint32, options.RunOptions, configpaths.ConfigPaths, UI,
	) string](OfferPermanentRaise)
}
