package main

import (
	"fmt"
	"io"
)

// runHomeManifest prints the canonical manifest of the home tree at args[0] to
// stdout.
func runHomeManifest(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: agents-sandbox-guest home-manifest <root>")
		return exitUsage
	}
	manifest, err := walkHomeManifest(args[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "home-manifest: %v\n", err)
		return exitFailure
	}
	encoded, err := manifest.Encode()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "home-manifest: %v\n", err)
		return exitFailure
	}
	if _, err := fmt.Fprintf(stdout, "%s\n", encoded); err != nil {
		_, _ = fmt.Fprintln(stderr, "home-manifest: write manifest")
		return exitFailure
	}
	return exitOK
}
