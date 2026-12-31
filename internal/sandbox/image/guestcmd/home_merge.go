package main

import (
	"encoding/json"
	"fmt"
	"io"
)

// runHomeMerge reads a MergeRequest JSON document from stdin, merges it into
// the home tree at args[0], and prints the MergeResult JSON to stdout.
func runHomeMerge(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: agents-sandbox-guest home-merge <root>")
		return exitUsage
	}
	var request mergeRequest
	if err := json.NewDecoder(stdin).Decode(&request); err != nil {
		_, _ = fmt.Fprintf(stderr, "home-merge: decode request: %v\n", err)
		return exitFailure
	}
	result, err := mergeHomeTree(args[0], request)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "home-merge: %v\n", err)
		return exitFailure
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "home-merge: encode result: %v\n", err)
		return exitFailure
	}
	if _, err := fmt.Fprintf(stdout, "%s\n", encoded); err != nil {
		_, _ = fmt.Fprintln(stderr, "home-merge: write result")
		return exitFailure
	}
	return exitOK
}
