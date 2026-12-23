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

	const bytesPerKiB = 1024
	for _, path := range paths {
		var filesystemStats syscall.Statfs_t
		if err := statfs(path, &filesystemStats); err != nil {
			_, _ = fmt.Fprintf(stderr, "statfs %s: %v\n", path, err)
			return exitFailure
		}
		blockSize := uint64(filesystemStats.Bsize) //nolint:gosec // G115: block size is positive
		size := filesystemStats.Blocks * blockSize / bytesPerKiB
		used := (filesystemStats.Blocks - filesystemStats.Bfree) * blockSize / bytesPerKiB
		available := filesystemStats.Bavail * blockSize / bytesPerKiB
		if _, err := fmt.Fprintf(stdout, "%d %d %d %s\n", size, used, available, path); err != nil {
			_, _ = fmt.Fprintln(stderr, "write failed")
			return exitFailure
		}
	}
	return exitOK
}
