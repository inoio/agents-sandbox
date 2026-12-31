package learnapply

import (
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// LauncherKeyOptions carries one launcher-config key write's dependencies:
// Paths and Slug are required, the per-slug user scope for Slug being the
// target. SetByFlag reports whether a CLI flag set the key on this invocation
// (nil says none does); Logger says why the write waits on the per-slug lock
// another launcher holds (nil says nothing).
//
//exhaustruct:ignore // a caller sets only what its write needs
type LauncherKeyOptions struct {
	Paths     configpaths.ConfigPaths
	Slug      string // repo slug (per-slug user scope)
	SetByFlag func(key string) bool
	Logger    termio.Logger
}

// WriteLauncherKey writes key to value in the per-slug user config for slug,
// under the per-slug learn-apply lock the cooperative writers of one remote
// share. It is the write of a single-key launcher-config finding: it refuses
// first what the write plan refuses — a key the project layer owns (that
// layer's channel is the trusted project write, not a shadowed per-slug
// write), a key a flag or an environment variable shadows (a written value
// would not take effect), and a target that does not hold an admitted YAML
// launcher config — and writes nothing then. Every refusal and write failure
// is the error.
func WriteLauncherKey(key string, value any, opts LauncherKeyOptions) error {
	dir := opts.Paths.UserSlugConfigDir(opts.Slug)
	//exhaustruct:ignore // the single-key write plans from the launcher-config
	// inputs alone: it asks no user and writes no secret
	plan := ApplyOptions{Paths: opts.Paths, Slug: opts.Slug, SetByFlag: opts.SetByFlag}
	release, err := acquireApplyLock(opts.Slug, secretbinding.LockName, func() {
		if opts.Logger != nil {
			opts.Logger.Info(secretbinding.LockWaitNotice(opts.Slug))
		}
	})
	if err != nil {
		return err
	}
	defer release()
	if refusal := refuseProjectOwnedKey(key, plan); refusal != nil {
		return refusalError(refusal)
	}
	if refusal := planConfigKey(&analyser.ConfigKeyWrite{
		Key:              key,
		Value:            value,
		Remove:           false,
		LoginHosts:       nil,
		AddEntries:       nil,
		InheritedEntries: nil,
	}, dir, plan); refusal != nil {
		return refusalError(refusal)
	}
	return viperconfig.WriteSettingForTarget(opts.Paths, opts.Slug, dir, key, value)
}

// refusalError turns a write plan's refusal into the error the caller reports:
// the note explains why the write did not happen, and the plan's underlying
// condition, when it carried one, stayed on it.
func refusalError(refusal *refusal) error {
	if refusal.err == "" {
		return errors.New(refusal.note)
	}
	return fmt.Errorf("%s: %s", refusal.note, refusal.err)
}
