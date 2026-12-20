package main

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// minimalConfirmLogger implements only the confirmation and logging roles, not
// the full Prompter or UI.
type minimalConfirmLogger struct{}

func (minimalConfirmLogger) Confirm(string, bool) (bool, error) { return true, nil }
func (minimalConfirmLogger) Info(string)                        {}
func (minimalConfirmLogger) Infof(string, ...any)               {}
func (minimalConfirmLogger) Warn(string)                        {}
func (minimalConfirmLogger) Warnf(string, ...any)               {}
func (minimalConfirmLogger) Error(string, error)                {}
func (minimalConfirmLogger) Errorf(string, ...any)              {}
func (minimalConfirmLogger) Verbose(string)                     {}
func (minimalConfirmLogger) Verbosef(string, ...any)            {}

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

// TestCommandBuildersUseNarrowRoles pins each command builder to the narrowest
// role it actually uses: it fails to compile if a builder widens back to
// termio.UI.
func TestCommandBuildersUseNarrowRoles(_ *testing.T) {
	assertAssignable[func(*cobra.Command, termio.Logger) *cobra.Command](buildTreeCmd)
	assertAssignable[func(termio.Logger) *cobra.Command](buildUpgradeCmd)
	assertAssignable[func(termio.Confirmer) *cobra.Command](buildImageRemoveCmd)
	assertAssignable[func(volumeRemoveUI) *cobra.Command](buildVolumeRemoveCmd)
	assertAssignable[volumeRemoveUI](minimalConfirmLogger{})
	assertAssignable[func(purgeUI) *cobra.Command](buildSandboxRemoveCmd)
}
