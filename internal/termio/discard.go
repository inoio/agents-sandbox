package termio

// discardLogger is a Logger that emits nothing. Use it where a read only probes
// state and its diagnostics must not reach the user, such as an audit that
// parses a file again to resolve one field: the authoritative read already
// reported what this one would repeat.
type discardLogger struct{}

func (discardLogger) Info(string)             {}
func (discardLogger) Infof(string, ...any)    {}
func (discardLogger) Warn(string)             {}
func (discardLogger) Warnf(string, ...any)    {}
func (discardLogger) Error(string, error)     {}
func (discardLogger) Errorf(string, ...any)   {}
func (discardLogger) Verbose(string)          {}
func (discardLogger) Verbosef(string, ...any) {}
func (discardLogger) String() string          { return "discard logger" }

// DiscardLogger returns a Logger that drops every message.
func DiscardLogger() Logger {
	return discardLogger{}
}
