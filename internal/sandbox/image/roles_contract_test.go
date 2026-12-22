package image

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var (
	_ LoadUI = struct {
		termio.Logger
		termio.SpinnerFactory
	}{}
	_ BuildUI = struct {
		termio.Logger
		termio.SpinnerFactory
	}{}
	_ CacheRefreshUI = struct {
		termio.Logger
		termio.SpinnerFactory
	}{}
)

// TestNarrowRoleSurfaces pins the image package's narrowed roles: widening any
// surface back to termio.UI or termio.Prompter breaks compilation.
func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, []string, bool, termio.Confirmer) error](RemoveImages)
	assertAssignable[func(
		context.Context, docker.Client, msb.ImageStore, ImageInfo, LoadUI,
	) (ImageInfo, error)](EnsureLoaded)
	assertAssignable[func(
		context.Context, docker.Client, msb.ImageStore, configpaths.ConfigPaths, agent.Agent, string, []byte, BuildOptions, BuildUI,
	) (ImageInfo, error)](Build)
	assertAssignable[func(
		context.Context, docker.Client, configpaths.ConfigPaths, agent.Agent, string, []byte, BuildOptions, BuildUI,
	) (ImageInfo, error)](EnsureImage)
	assertAssignable[func(
		context.Context, docker.Client, agent.Agent, []byte, string, BuildOptions, BuildUI,
	) (ImageInfo, error)](EnsureImageWithClient)
	assertAssignable[func(context.Context, CacheRefreshUI) (CacheRefreshReport, error)](EnsureCacheFresh)
}
