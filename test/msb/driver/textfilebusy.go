package driver

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

const (
	// textFileBusyRetryWindow bounds how long a start retries an exec that hit
	// ETXTBSY. Parallel tests write executable launcher scripts while other
	// tests fork, and a child forked during the write briefly inherits the write
	// descriptor, making the exec fail until that child execs and closes it.
	textFileBusyRetryWindow = time.Second
	// textFileBusyRetryDelay spaces the ETXTBSY retries.
	textFileBusyRetryDelay = 2 * time.Millisecond
)

// RunCombinedOutput runs the command newCommand builds and returns its combined
// output, retrying a transient ETXTBSY with a freshly built command. A command
// that failed to start must not be reused, and a fresh one picks up the closed
// write descriptor once the concurrent child has exec'd.
func RunCombinedOutput(newCommand func() *exec.Cmd) ([]byte, error) {
	var output []byte
	err := retryTextFileBusy(func() error {
		var err error
		output, err = newCommand().CombinedOutput()
		return err
	})
	return output, err
}

// retryTextFileBusy calls attempt until it succeeds, returns an error other
// than ETXTBSY, or textFileBusyRetryWindow elapses.
func retryTextFileBusy(attempt func() error) error {
	deadline := time.Now().Add(textFileBusyRetryWindow)
	for {
		err := attempt()
		if err == nil || !errors.Is(err, syscall.ETXTBSY) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(textFileBusyRetryDelay) //testenv:allow waiting out a transient ETXTBSY from a concurrent fork
	}
}
