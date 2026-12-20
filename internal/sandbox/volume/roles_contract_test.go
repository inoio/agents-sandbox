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

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type discarder interface {
	DiscardTypeAhead()
}

var (
	_ removalUI = struct {
		termio.Confirmer
		termio.Logger
	}{}
	_ OpsUI = struct {
		termio.Logger
		termio.SpinnerFactory
	}{}
	_ EditUI = struct {
		termio.Logger
		termio.SpinnerFactory
		termio.Prompter
	}{}
	_ homeActionUI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ editConfirmUI = struct {
		termio.Confirmer
		discarder
	}{}
	_ rememberHomeActionUI = struct {
		termio.Confirmer
		termio.Logger
	}{}
)

// TestNarrowRoleSurfaces pins the volume package's narrowed roles: widening any
// surface back to termio.UI or termio.Prompter breaks compilation.
func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, []string, bool, removalUI) error](RemoveVolumes)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI,
	) error](CmdMigrate)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI,
	) error](CmdReset)
	assertAssignable[func(*Manager, homeActionUI, string, string, ImageChangePolicy) VolumeAction](
		(*Manager).ResolveHomeAction,
	)
	assertAssignable[func(rememberHomeActionUI, VolumeAction, func(string) (string, error))](rememberHomeAction)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, EditUI,
	) error](CmdEdit)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, image.ImageInfo, bool, state.Fingerprints, string, OpsUI,
	) (string, state.HomeState, error)]((*Manager).ResolveHomeVolume)
}
