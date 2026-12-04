package channel

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"

	"github.com/elazarl/goproxy"
)

const (
	handshakeFailureWarning   = "[%03d] WARN: Cannot handshake client %v %v\n"
	upgradeCopyWarning        = "[%03d] WARN: Error copying to client: %s\n"
	upgradeWriteHeaderWarning = "[%03d] WARN: Cannot write response header from mitm'd client: %v\n"
	upgradeFlushHeaderWarning = "[%03d] WARN: Cannot flush response header from mitm'd client: %v\n"
	upgradeHijackWarning      = "[%03d] WARN: Hijack error: %v\n"
	handshakeFailureLine      = "WARN: TLS handshake failed (target and error details redacted).\n"
	maxProxyLogLineBytes      = 512
	maxProxyLogBytes          = 1 << 20
)

// writeProxyLog and closeProxyLog expose the file-failure paths to unit tests.
var (
	writeProxyLog = (*os.File).WriteString
	closeProxyLog = (*os.File).Close
)

type proxyLogResult struct {
	Path                   string
	Warnings               int
	UnattributedHandshakes int
	Truncated              bool
	WriteFailed            bool
}

// proxyLog stores an allow-listed rendering of goproxy warnings. It never
// formats library arguments: those can contain request URLs, headers, or other
// credential-bearing values. Unknown warning formats keep only a generic line.
type proxyLog struct {
	mu                 sync.Mutex
	file               *os.File
	openLog            func() (*os.File, error)
	warnings           int
	unattributed       int
	bytesWritten       int
	truncated          bool
	writeFailed        bool
	closed             bool
	stopping           bool
	result             proxyLogResult
	upgradeRelays      map[uint16]*upgradeRelayGroup
	onHandshakeFailure func(sessionID uint16, connectTarget string) bool
}

// Printf implements goproxy's Logger. It counts every warning, but writes only
// a fixed, value-free message for warning types whose format is known. A
// handshake failure is skipped here: handshakeFailed records it.
func (l *proxyLog) Printf(format string, args ...any) {
	if format == handshakeFailureWarning {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	completesUpgradeIO := completesUpgradeIOWarning(format)
	if l.stopping && shutdownWarning(argumentsError(args)) {
		if completesUpgradeIO {
			l.completePendingUpgradeWarning(args)
		}
		return
	}
	l.warnings++
	if completesUpgradeIO {
		l.completePendingUpgradeWarning(args)
	}
	l.recordWarning(safeProxyWarning(format))
}

// handshakeFailed implements goproxy's TLSHandshakeErrorHandler. It charges the
// failure to the CONNECT tunnel of its session when one matches, otherwise
// counts it unattributed, and logs a line naming neither the target nor the
// error. It runs under l.mu so close cannot snapshot the warning before its
// tunnel failure is recorded.
func (l *proxyLog) handshakeFailed(connectTarget string, err error, ctx *goproxy.ProxyCtx) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.stopping && shutdownWarning(err) {
		return
	}
	l.warnings++
	attributed := ctx != nil && l.onHandshakeFailure != nil &&
		l.onHandshakeFailure(proxySessionID(ctx.Session), connectTarget)
	if !attributed {
		l.unattributed++
	}
	l.recordWarning(handshakeFailureLine)
}

// recordWarning writes a counted warning's line, opening the log on the first.
func (l *proxyLog) recordWarning(line string) {
	l.openOnFirstWarning()
	l.writeLine(line)
}

func completesUpgradeIOWarning(format string) bool {
	switch format {
	case upgradeCopyWarning, upgradeWriteHeaderWarning, upgradeFlushHeaderWarning, upgradeHijackWarning:
		return true
	default:
		return false
	}
}

// completePendingUpgradeWarning is called under l.mu after goproxy reports a
// tracked upgraded-connection I/O failure. It also runs for shutdown errors, which are
// omitted from the log but must still release the relay's join.
func (l *proxyLog) completePendingUpgradeWarning(args []any) {
	sessionID, ok := proxyWarningSessionID(args)
	if !ok {
		return
	}
	if group := l.upgradeRelays[sessionID]; group != nil {
		group.completePendingWarning()
	}
}

func argumentsError(arguments []any) error {
	if len(arguments) == 0 {
		return nil
	}
	err, _ := arguments[len(arguments)-1].(error)
	return err
}

func shutdownWarning(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled)
}

func (l *proxyLog) beginShutdown() {
	l.mu.Lock()
	l.stopping = true
	l.mu.Unlock()
}

// openOnFirstWarning opens the file lazily, so a clean session leaves no log.
func (l *proxyLog) openOnFirstWarning() {
	if l.openLog != nil {
		openLog := l.openLog
		l.openLog = nil
		file, err := openLog()
		if err != nil || file == nil {
			l.writeFailed = true
			if file != nil {
				_ = file.Close()
			}
		} else {
			l.file = file
		}
	}
}

// writeLine keeps log storage below its per-session byte limit.
func (l *proxyLog) writeLine(line string) {
	l.writeLineWithinLimit(line, maxProxyLogBytes)
}

func (l *proxyLog) writeLineWithinLimit(line string, writeLimit int) {
	if l.file == nil {
		return
	}
	line, lineTruncated := truncateProxyLogLine(line)
	l.truncated = l.truncated || lineTruncated
	if !proxyLogHasSpace(l.bytesWritten, len(line), writeLimit) {
		l.truncated = true
		return
	}
	written, err := writeProxyLog(l.file, line)
	l.bytesWritten += written
	if err != nil || written != len(line) {
		l.writeFailed = true
	}
}

func proxyLogHasSpace(bytesWritten, lineBytes, limit int) bool {
	return lineBytes <= limit-bytesWritten
}

func (l *proxyLog) registerUpgradeRelay(sessionID uint16) *upgradeRelayGroup {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.upgradeRelays == nil {
		l.upgradeRelays = make(map[uint16]*upgradeRelayGroup)
	}
	group := l.upgradeRelays[sessionID]
	if group == nil {
		group = newUpgradeRelayGroup()
		l.upgradeRelays[sessionID] = group
	}
	group.retain()
	return group
}

func (l *proxyLog) unregisterUpgradeRelay(sessionID uint16, group *upgradeRelayGroup) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.upgradeRelays[sessionID] != group {
		return
	}
	group.release()
	if group.idle() {
		delete(l.upgradeRelays, sessionID)
	}
}

func safeProxyWarning(format string) string {
	switch format {
	case "[%03d] WARN: Cannot read request from mitm'd client %v %v\n":
		return "WARN: could not read an intercepted client request (details redacted).\n"
	case "[%03d] WARN: Cannot parse URL %s: %v\n":
		return "WARN: could not parse an intercepted request URL (details redacted).\n"
	case "[%03d] WARN: Cannot read response from mitm'd server %v\n":
		return "WARN: could not read the upstream response (details redacted).\n"
	case "[%03d] WARN: Error dialing to %s: %s\n":
		return "WARN: could not dial the upstream destination (details redacted).\n"
	case upgradeCopyWarning:
		return "WARN: could not relay upgraded connection data (details redacted).\n"
	case upgradeWriteHeaderWarning, upgradeFlushHeaderWarning:
		return "WARN: could not send a protocol upgrade response (details redacted).\n"
	case upgradeHijackWarning:
		return "WARN: could not hand off the upgraded connection (details redacted).\n"
	default:
		return "WARN: proxy warning (details omitted).\n"
	}
}

func proxyWarningSessionID(args []any) (uint16, bool) {
	var noSession uint16
	if len(args) == 0 {
		return noSession, false
	}
	rawSession, ok := args[0].(int64)
	if !ok {
		return noSession, false
	}
	return proxySessionID(rawSession), true
}

func truncateProxyLogLine(line string) (string, bool) {
	if len(line) <= maxProxyLogLineBytes {
		return line, false
	}
	const marker = "…\n"
	return line[:maxProxyLogLineBytes-len(marker)] + marker, true
}

// close closes the log file and returns its path and status. Repeated calls
// return the same result, so Stop remains idempotent.
func (l *proxyLog) close() proxyLogResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return l.result
	}
	l.closed = true
	path := ""
	if l.file != nil {
		path = l.file.Name()
		if err := closeProxyLog(l.file); err != nil {
			l.writeFailed = true
		}
		l.file = nil
	}
	l.result = proxyLogResult{
		Path:                   path,
		Warnings:               l.warnings,
		UnattributedHandshakes: l.unattributed,
		Truncated:              l.truncated,
		WriteFailed:            l.writeFailed,
	}
	return l.result
}
