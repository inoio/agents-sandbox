package opener

import (
	"fmt"
	"os/exec"
	"runtime"
	"time"
)

// hostOpenSettleTime is how long OpenOnHost waits for the host handler to exit.
// open and xdg-open usually hand the target to the desktop and return at once,
// but on some Linux desktops xdg-open runs a freshly started browser in the
// foreground. A handler still running after this time is treated as success and
// left running: killing it would close the user's browser.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="a settle window, not a contract; tests override it, so the default's exact value is unobservable"
var hostOpenSettleTime = 3 * time.Second

// execCommand is a test seam; production uses exec.Command. Overridden through
// SetExecCommand by the openertest package.
var execCommand = exec.Command //hostexec:allow the desktop's default handler is the only portable way to open a link

// hostOpenCommand returns the host's default-handler command for goos. The
// target is passed as a single argv element and never through a shell.
// ClassifyTarget guarantees it starts with a scheme, so neither command can
// mistake it for an option.
func hostOpenCommand(goos string) string {
	if goos == "darwin" {
		return "open"
	}
	return "xdg-open"
}

// OpenOnHost opens target with the host's default handler. The handler's output
// is discarded: capturing it would make the wait hang on a browser that
// inherits the pipe.
func OpenOnHost(target string) error {
	command := hostOpenCommand(runtime.GOOS)
	//hostexec:allow the selected host opener receives the link
	process := execCommand(command, target)
	if err := process.Start(); err != nil {
		return fmt.Errorf("start %s: %w", command, err)
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the buffer only keeps the Wait goroutine from blocking after the caller times out; its capacity is unobservable"
	exited := make(chan error, 1)
	go func() { exited <- process.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			return fmt.Errorf("%s: %w", command, err)
		}
		return nil
	case <-time.After(hostOpenSettleTime):
		return nil
	}
}
