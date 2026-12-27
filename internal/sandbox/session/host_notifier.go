package session

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// watchHostNotifications delivers what the in-VM notify-send spools until ctx
// is done. It is a test seam; production runs an opener.Watcher over the
// notification spool, which also bounds the rate.
var watchHostNotifications = func(
	ctx context.Context,
	homeVolumePath string,
	ignore func(string) bool,
	deliver opener.Handler,
) (opener.Report, error) {
	watcher := &opener.Watcher{
		HomeVolumePath: homeVolumePath,
		Directory:      opener.NotificationSpoolRelativePath,
		Silent:         true,
		Ignore:         ignore,
		Handle:         deliver,
	}
	return watcher.Watch(ctx)
}

// startHostNotifier shows the notifications sent by notify-send in the VM
// through the channels the notify config turns on, and returns a stop
// function. Without a channel nothing is read: the VM then has no way to
// reach the user's desktop.
func startHostNotifier(ctx context.Context, ses *prepare.Session, cfg notify.Config, ui termio.Logger) func() {
	if !cfg.Active() || ses.Sandbox == nil || ses.HomeVolume == "" {
		ui.Verbosef("not forwarding notify-send, active %v, sandbox nil %v", cfg.Active(), ses.Sandbox == nil)
		return func() {}
	}
	homeVolumePath, err := resolveHomeVolumePath(ctx, ses.HomeVolume)
	if err != nil || homeVolumePath == "" {
		ui.Verbosef("not forwarding notify-send: home volume path unavailable: %v", err)
		return func() {}
	}
	deliver, unwanted := notify.NewRelay(cfg), notify.Unwanted(cfg)
	watchContext, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var report opener.Report
	var watchErr error
	go func() {
		defer close(done)
		report, watchErr = watchHostNotifications(
			watchContext,
			homeVolumePath,
			unwanted,
			func(_ context.Context, content string) error {
				return deliver(content)
			},
		)
	}()
	return func() {
		cancel()
		<-done
		if watchErr != nil {
			ui.Verbosef("notify-send forwarding: %v", watchErr)
		}
		if dropped := len(report.Refusals) + report.Omitted; dropped > 0 {
			ui.Verbosef("notify-send forwarding: dropped %d requests", dropped)
		}
	}
}
