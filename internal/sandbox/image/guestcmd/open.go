package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The host opener shim's public contract, matching xdg-open: 0 opened, 1 usage
// error, 3 no launcher answered, 4 refused or failed.
const (
	openExitOK         = 0
	openExitUsage      = 1
	openExitNoLauncher = 3
	openExitRefused    = 4
)

const (
	hostOpenerSpoolPath      = "/home/dev/.local/state/agents-sandbox/open"
	hostOpenerTimeoutTenths  = 80
	hostOpenerMaxTargetBytes = 8192
	openPollInterval         = 100 * time.Millisecond
)

// Test seams: the same seams the previous shell shim relied on (the clock, the
// request id) are injectable so the protocol paths stay testable without
// waiting out a poll interval.
var (
	newOpenIdentifier = randomOpenIdentifier
	openSleep         = time.Sleep
	openResponseFile  = openResponseWithoutBlocking
	openEvalSymlinks  = filepath.EvalSymlinks
)

func isHostOpenerShimName(name string) bool {
	switch name {
	case "xdg-open", "x-www-browser", "sensible-browser":
		return true
	default:
		return false
	}
}

// runOpen hands one target to the launcher on the host through the home-volume
// spool directory, preserving the historical xdg-open shim's arguments, exit
// codes, and diagnostics.
func runOpen(name string, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintf(stderr, "usage: %s URL\n", name)
		return openExitUsage
	}
	target := args[0]
	switch target {
	case "--version":
		_, _ = fmt.Fprintf(stdout, "%s (agents-sandbox host opener shim)\n", name)
		return openExitOK
	case "--help", "--manual":
		_, _ = fmt.Fprintf(stderr, "usage: %s URL (opens URL on the host through agents-sandbox)\n", name)
		return openExitUsage
	}
	if len(target) > hostOpenerMaxTargetBytes {
		_, _ = fmt.Fprintf(stderr, "%s: target longer than %d bytes\n", name, hostOpenerMaxTargetBytes)
		return openExitUsage
	}

	spool := openSpoolPath()
	//nolint:gosec // G301: matches mkdir -p after the default umask so the host watcher can traverse the spool
	if err := os.MkdirAll(spool, 0o755); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: cannot create %s; open this yourself: %s\n", name, spool, target)
		return openExitNoLauncher
	}
	resolvedSpool, err := openEvalSymlinks(spool)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: cannot create %s; open this yourself: %s\n", name, spool, target)
		return openExitNoLauncher
	}
	spool = resolvedSpool
	identifier := newOpenIdentifier()
	requestPath := filepath.Join(spool, identifier+".request")
	responsePath := filepath.Join(spool, identifier+".response")
	temporaryPath := filepath.Join(spool, "."+identifier+".tmp")
	if err := writeOpenRequest(temporaryPath, requestPath, target); err != nil {
		return openExitNoLauncher
	}

	timeoutTenths := openTimeoutTenths()
	for range timeoutTenths {
		if code, found := respondOpen(name, target, responsePath, stderr); found {
			return code
		}
		openSleep(openPollInterval)
	}
	if code, found := respondOpen(name, target, responsePath, stderr); found {
		return code
	}
	_ = os.Remove(requestPath)
	_, _ = fmt.Fprintf(
		stderr,
		"%s: no answer from the host (opening links needs an attached agents-sandbox launcher with open-links enabled); open this yourself: %s\n",
		name,
		target,
	)
	return openExitNoLauncher
}

func openSpoolPath() string {
	if spool := os.Getenv("AGENTS_SANDBOX_OPEN_SPOOL"); spool != "" {
		return spool
	}
	return hostOpenerSpoolPath
}

func openTimeoutTenths() int {
	raw := os.Getenv("AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS")
	if raw == "" {
		return hostOpenerTimeoutTenths
	}
	tenths, err := strconv.Atoi(strings.Trim(raw, " \t\n\v\f\r"))
	if err != nil {
		// The shell shim's numeric test failed on a non-integer, ending the
		// poll loop immediately.
		return 0
	}
	return tenths
}

func randomOpenIdentifier() string {
	randomBytes := make([]byte, 12)
	_, _ = rand.Read(randomBytes) // crypto/rand.Read does not fail
	return hex.EncodeToString(randomBytes)
}

func writeOpenRequest(temporaryPath, requestPath, target string) error {
	//nolint:gosec // G306: the host watcher reads the request through the volume path, even when written by guest root
	if err := os.WriteFile(temporaryPath, []byte(target+"\n"), 0o644); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := os.Rename(temporaryPath, requestPath); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	return nil
}

func respondOpen(name, target, responsePath string, stderr io.Writer) (int, bool) {
	verdict, found := readOpenResponse(responsePath)
	if !found {
		return 0, false
	}
	_ = os.Remove(responsePath)
	return reportOpenVerdict(name, target, verdict, stderr), true
}

func openResponseWithoutBlocking(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// readOpenResponse mirrors the shell shim's `[ -f "$response" ]` and
// `IFS= read -r verdict` pair: only a regular file is a response, and an
// unterminated read yields an empty verdict.
func readOpenResponse(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	file, err := openResponseFile(path)
	if err != nil {
		return "", true
	}
	defer func() { _ = file.Close() }()
	openInfo, err := file.Stat()
	if err != nil || !openInfo.Mode().IsRegular() {
		return "", false
	}
	line, err := bufio.NewReader(file).ReadString('\n')
	if err != nil {
		return "", true
	}
	return strings.TrimSuffix(line, "\n"), true
}

func reportOpenVerdict(name, target, verdict string, stderr io.Writer) int {
	if verdict == "ok" {
		return openExitOK
	}
	if strings.HasPrefix(verdict, "refused") {
		reason := verdict
		if len(verdict) > len("refused") {
			reason = verdict[len("refused")+1:]
		}
		_, _ = fmt.Fprintf(stderr, "%s: not opened on the host: %s; open this yourself: %s\n", name, reason, target)
		return openExitRefused
	}
	_, _ = fmt.Fprintf(stderr, "%s: unexpected answer from the host; open this yourself: %s\n", name, target)
	return openExitRefused
}
