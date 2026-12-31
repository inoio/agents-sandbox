package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	exitOK         = 0
	exitFailure    = 1
	exitUsage      = 2
	exitConnect    = 3
	exitTimeout    = 4
	exitHTTPStatus = 5
)

func main() {
	program := filepath.Base(os.Args[0])
	os.Exit(runProgram(program, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runProgram(program string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if isHostOpenerShimName(program) {
		return runOpen(program, args, stdout, stderr)
	}
	if program == notifySendName {
		return runNotifySend(args, stdout, stderr)
	}
	if len(args) == 0 {
		printUsage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "http":
		return runHTTP(args[1:], stdin, stdout, stderr)
	case "sse":
		return runSSE(args[1:], stdin, stdout, stderr)
	case "chmod", "chown", "mkdir", "ln":
		return runFS(args, stderr)
	case "disk":
		return runDisk(args[1:], stdin, stdout, stderr)
	case "resolve":
		return runResolve(args[1:], stdin, stdout, stderr)
	case "notify-hook":
		return runNotifyHook(args[1:], stdin)
	case "home-manifest":
		return runHomeManifest(args[1:], stdout, stderr)
	case "home-merge":
		return runHomeMerge(args[1:], stdin, stdout, stderr)
	case "open":
		return runOpen(program, args[1:], stdout, stderr)
	default:
		printUsage(stderr)
		return exitUsage
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: agents-sandbox-guest <verb> [flags] [arguments...]")
}
