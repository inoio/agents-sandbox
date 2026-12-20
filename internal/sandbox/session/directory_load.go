package session

import (
	"context"
	"errors"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

var directoryLoadTimeout = 15 * time.Second

const directoryLoadPollInterval = 100 * time.Millisecond

// awaitDirectoryLoaded makes the agent's daemon load target and waits until it
// has, so the client attached next never sees the daemon's defaults in place of
// the user's config. It is best effort: a daemon that cannot answer ends the
// wait, and one that stays unloaded is reported and attached to anyway. It keeps
// the VM alive, since no client lease holds it yet. An agent without a
// DirectoryLoader is a no-op.
func awaitDirectoryLoaded(
	ctx context.Context,
	a agent.Resolved,
	sb msb.Sandbox,
	target string,
	idleTimeout time.Duration,
	ui termio.Logger,
) {
	loader := a.DirectoryLoader
	if loader == nil {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, directoryLoadTimeout)
	defer cancel()

	stopKeeper := keepVMAlive(waitCtx, sb, idleTimeout)
	defer func() {
		if err := stopKeeper(); err != nil {
			ui.Verbosef("vm keepalive touch failed: %v", err)
		}
	}()

	request := loader.DirectoryLoadRequest(target)
	for {
		loaded, err := directoryLoaded(waitCtx, loader, sb, request)
		if loaded {
			return
		}
		if err != nil && waitCtx.Err() == nil {
			ui.Verbosef("not waiting for %s to load %s: %v", a.Profile.Name(), target, err)
			return
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() == nil {
				ui.Warnf("%s did not finish loading %s within %s; "+
					"check the selected model before sending a prompt", a.Profile.Name(), target, directoryLoadTimeout)
			}
			return
		case <-time.After(directoryLoadPollInterval):
		}
	}
}

// directoryLoaded asks the daemon once. A request that timed out reads as not
// loaded yet, since a daemon under load may be busy loading; any other helper
// failure is an error.
func directoryLoaded(
	ctx context.Context, loader agent.DirectoryLoader, sb msb.Sandbox, request guest.HTTPRequest,
) (bool, error) {
	out, err := guesthelper.Do(ctx, sb, request)
	if err != nil {
		if errors.Is(err, guesthelper.ErrTimeout) {
			return false, nil
		}
		return false, err
	}
	return loader.DirectoryLoadParse(string(out))
}
