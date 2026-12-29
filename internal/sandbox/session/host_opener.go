package session

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// errGuestCallbackReplay is the one error a failed callback replay reports: the
// URL carries the authorization code and must not end up in a log.
var errGuestCallbackReplay = errors.New("replaying the login callback in the VM failed")

// resolveHomeVolumePath returns the host directory backing a home volume. It is
// a test seam; production asks microsandbox for the volume's path.
var resolveHomeVolumePath = func(ctx context.Context, volumeName string) (string, error) {
	handle, err := msb.Get().GetVolume(ctx, volumeName)
	if err != nil {
		return "", fmt.Errorf("look up home volume %q: %w", volumeName, err)
	}
	return handle.Path(), nil
}

// watchHostOpener serves the in-VM xdg-open shim's spool until ctx is done. It
// is a test seam; production runs an opener.Watcher with the host handler,
// forwarding OAuth login callbacks into sb.
var watchHostOpener = func(ctx context.Context, homeVolumePath string, sb msb.Sandbox) (opener.Report, error) {
	watcher := &opener.Watcher{
		HomeVolumePath: homeVolumePath,
		Handle:         opener.NewHostHandler(opener.OpenOnHost, opener.NewCallbackForwarder(guestFetcher(sb))),
	}
	return watcher.Watch(ctx)
}

// parseGuestResponse decodes the guest helper's `http --include` framing into
// the opener's typed response, tolerating a truncated body (io.ErrUnexpectedEOF).
func parseGuestResponse(raw []byte) (opener.GuestResponse, error) {
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		return opener.GuestResponse{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return opener.GuestResponse{}, err
	}
	return opener.GuestResponse{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

// guestFetcher replays a login callback inside the VM through the guest helper
// over the msb exec channel, so it works without guest egress. The helper's
// `http --include` writes the canonical HTTP/1.1 response, which this adapter
// decodes once into opener.GuestResponse. Agents bind their callback on
// 127.0.0.1 or, for some, on ::1, so a refused IPv4 connection is retried on
// IPv6. Failures carry one generic error: the URL holds the authorization code
// and must not end up in a log.
func guestFetcher(sb msb.Sandbox) opener.GuestFetcher {
	fetch := func(ctx context.Context, url string) ([]byte, error) {
		request := guest.HTTPRequest{
			Method:         http.MethodGet,
			URL:            url,
			Header:         nil,
			Body:           nil,
			Timeout:        110 * time.Second,
			FailOnStatus:   false,
			Include:        true,
			JSONArrayCount: false,
			UnixSocket:     "",
		}
		return guesthelper.Do(ctx, sb, request)
	}
	return func(ctx context.Context, url string) (opener.GuestResponse, error) {
		raw, err := fetch(ctx, url)
		if errors.Is(err, guesthelper.ErrConnect) {
			raw, err = fetch(ctx, strings.Replace(url, "://127.0.0.1:", "://[::1]:", 1))
		}
		if err != nil {
			return opener.GuestResponse{}, errGuestCallbackReplay
		}
		response, err := parseGuestResponse(raw)
		if err != nil {
			return opener.GuestResponse{}, errGuestCallbackReplay
		}
		return response, nil
	}
}

// startHostOpener runs the host side of the in-VM xdg-open shim for the
// session and returns a stop function. Like the notify watcher, it runs only
// while this launcher is attached; requests made while no launcher is attached
// time out in the shim. Nothing is printed while the TUI is attached: stop
// reports refused targets afterwards, when the terminal is the user's again.
func startHostOpener(ctx context.Context, ses *prepare.Session, enabled bool, ui termio.Logger) func() {
	sb := ses.Sandbox
	if !enabled || sb == nil || ses.HomeVolume == "" {
		ui.Verbosef("not starting host opener, enabled %v, sandbox nil %v", enabled, sb == nil)
		return func() {}
	}
	homeVolumePath, err := resolveHomeVolumePath(ctx, ses.HomeVolume)
	if err != nil || homeVolumePath == "" {
		ui.Verbosef("not starting host opener: home volume path unavailable: %v", err)
		return func() {}
	}
	watchContext, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var report opener.Report
	var watchErr error
	go func() {
		defer close(done)
		report, watchErr = watchHostOpener(watchContext, homeVolumePath, sb)
	}()
	return func() {
		cancel()
		<-done
		reportHostOpener(report, watchErr, ui)
	}
}

// reportHostOpener lists what the host opener refused during the session, so
// the user can open those targets by hand.
func reportHostOpener(report opener.Report, watchErr error, ui termio.Logger) {
	if watchErr != nil {
		ui.Verbosef("host opener: %v", watchErr)
	}
	for _, refusal := range report.Refusals {
		ui.Infof("not opened on the host: %s (%s)", refusal.Target, refusal.Reason)
	}
	if report.Omitted > 0 {
		ui.Infof("not opened on the host: %d more", report.Omitted)
	}
}
