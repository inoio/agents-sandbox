package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"syscall"
)

// statfs is the syscall seam so tests can pin the conversion without depending
// on the host filesystem's live free space.
var statfs = syscall.Statfs

// runDisk reports one line per requested path: size, used and available, all
// in KiB, then the path.
func runDisk(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("disk", flag.ContinueOnError)
	flags.SetOutput(stderr)

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitUsage
		}
		_, _ = fmt.Fprintln(stderr, "invalid request")
		return exitUsage
	}
	paths := flags.Args()
	if len(paths) == 0 {
		_, _ = fmt.Fprintln(stderr, "invalid request")
		return exitUsage
	}

	for _, path := range paths {
		var stats syscall.Statfs_t
		if err := statfs(path, &stats); err != nil {
			_, _ = fmt.Fprintf(stderr, "statfs %s: %v\n", path, err)
			return exitFailure
		}
		blockSize := uint64(stats.Bsize) //nolint:gosec // G115: a filesystem block size is positive and fits uint64
		size := stats.Blocks * blockSize / 1024
		used := (stats.Blocks - stats.Bfree) * blockSize / 1024
		avail := stats.Bavail * blockSize / 1024
		if _, err := fmt.Fprintf(stdout, "%d %d %d %s\n", size, used, avail, path); err != nil {
			_, _ = fmt.Fprintln(stderr, "write failed")
			return exitFailure
		}
	}
	return exitOK
}
