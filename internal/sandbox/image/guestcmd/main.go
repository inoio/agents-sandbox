package main

import (
	"fmt"
	"io"
	"os"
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
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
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
	default:
		printUsage(stderr)
		return exitUsage
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: agents-sandbox-guest <verb> [flags] [arguments...]")
}
