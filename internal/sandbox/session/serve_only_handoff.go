package session

import "context"

// serveOnlyTerminalHandoffKey carries the CLI's serve-only terminal release into
// the serve loop.
type serveOnlyTerminalHandoffKey struct{}

// WithServeOnlyTerminalHandoff registers release with ctx. The serve-only path
// calls it once the serve context is done and before any post-serve prompt reads
// stdin, so the CLI's input watcher and signal handler no longer compete with
// the prompt. A nil release leaves ctx unchanged, so a run without the CLI (a
// test or an embedding) is unaffected.
func WithServeOnlyTerminalHandoff(ctx context.Context, release func()) context.Context {
	if release == nil {
		return ctx
	}
	return context.WithValue(ctx, serveOnlyTerminalHandoffKey{}, release)
}

func releaseServeOnlyTerminal(ctx context.Context) {
	release, _ := ctx.Value(serveOnlyTerminalHandoffKey{}).(func())
	if release != nil {
		release()
	}
}
