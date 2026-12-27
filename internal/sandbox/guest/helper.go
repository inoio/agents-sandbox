package guest

import (
	"net/http"
	"time"
)

// HelperPath is the absolute guest path of the static agents-sandbox guest
// helper binary installed by the runner image.
const HelperPath = "/opt/agents-sandbox/libexec/agents-sandbox-guest"

// DockerSocketPath is the guest's default Docker API Unix socket, linked to the
// rootless engine's socket by the launcher's VM preparation.
const DockerSocketPath = "/var/run/docker.sock"

// Exit codes reported by the guest helper.
const (
	ExitOK         = 0
	ExitFailure    = 1
	ExitUsage      = 2
	ExitConnect    = 3
	ExitTimeout    = 4
	ExitHTTPStatus = 5
)

// Agent events a hook reports through the guest helper's notify-hook verb, the
// "event" value of the notification it spools.
const (
	EventDone  = "done"
	EventInput = "input"
	EventError = "error"
)

// HTTPRequest describes a typed HTTP request for the guest helper to execute
// inside the VM.
type HTTPRequest struct {
	Method       string
	URL          string
	Header       http.Header
	Body         []byte
	Timeout      time.Duration
	FailOnStatus bool
	Include      bool
	// JSONArrayCount, when set, makes the helper write only the number of
	// elements in a JSON array response instead of the response body.
	JSONArrayCount bool
	// UnixSocket, when set, dials this guest Unix socket instead of the URL's
	// TCP host.
	UnixSocket string
}
