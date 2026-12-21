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

type terminalChecker interface {
	HasTerminal() bool
}

type interactiveSelectorConfirmer interface {
	IsInteractive() bool
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
	Confirm(prompt string, defaultYes bool) (bool, error)
}

type minimalAskHomeActionUI struct{}

func (minimalAskHomeActionUI) Select(string, []termio.Choice, string) (string, error) {
	return "", nil
}
func (minimalAskHomeActionUI) Warnf(string, ...any) {}

var (
	_ confirmLoggerUI = struct {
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
		termio.Confirmer
		terminalChecker
		discarder
	}{}
	_ homeActionUI = struct {
		termio.Logger
		interactiveSelectorConfirmer
	}{}
	_ askHomeActionUI = minimalAskHomeActionUI{}
	_ editConfirmUI   = struct {
		termio.Confirmer
		discarder
	}{}
)

// TestNarrowRoleSurfaces pins the volume package's narrowed roles: widening any
// surface back to termio.UI or termio.Prompter breaks compilation.
func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, []string, bool, confirmLoggerUI) error](RemoveVolumes)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI,
	) error](CmdMigrate)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI,
	) error](CmdReset)
	assertAssignable[func(*Manager, homeActionUI, string, string, ImageChangePolicy) VolumeAction](
		(*Manager).ResolveHomeAction,
	)
	assertAssignable[func(confirmLoggerUI, VolumeAction, func(string) (string, error))](rememberHomeAction)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, EditUI,
	) error](CmdEdit)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, image.ImageInfo, bool, state.Fingerprints,
		func() (string, error), OpsUI,
	) (string, state.HomeState, error)]((*Manager).ResolveHomeVolume)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, image.ImageInfo, bool, state.Fingerprints,
		state.HomeState, OpsUI,
	) (string, state.HomeState, error)]((*Manager).EnsureNewHome)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, string, image.ImageInfo, OpsUI,
	) error]((*Manager).PrefillVolume)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, string, image.ImageInfo, VolumeAction, bool, OpsUI,
	) (string, error)]((*Manager).ApplyHomeAction)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, string, string, image.ImageInfo, OpsUI,
	) error]((*Manager).CopyVolume)
	assertAssignable[func(editConfirmUI, string, string, bool) error](confirmEditTransfer)
	assertAssignable[func(askHomeActionUI) (VolumeAction, bool)](askHomeAction)
	assertAssignable[func(
		context.Context, docker.Client, msb.Client, state.Key, image.ImageInfo, OpsUI,
	) (string, error)](checkLoginShell)
	assertAssignable[func(
		context.Context, docker.Client, msb.Client, state.Key, image.ImageInfo, throwawaySandbox, OpsUI,
		func(msb.Sandbox, termio.Spinner) error,
	) error](withThrowawaySandbox)
	assertAssignable[func(
		*Manager, context.Context, msb.Client, state.Key, image.ImageInfo, bool, state.Fingerprints,
		homeVolumePlan, OpsUI,
	) (string, state.HomeState, error)]((*Manager).commitHomeVolumePlan)
}
