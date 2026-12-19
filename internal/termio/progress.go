package termio

import "fmt"

// Progress is the logging and spinner surface runner-image planning and
// materialization report through.
type Progress interface {
	Logger
	SpinnerFactory
}

// BackgroundProgress adapts a background task's Reporter into a Progress. A
// background task never writes spinner frames to the terminal an attached
// session owns, so its spinners stop immediately, Info and Infof are recorded as
// verbose output, and warnings and errors are reported as warnings.
func BackgroundProgress(r Reporter) Progress {
	return backgroundProgress{reporter: r}
}

type backgroundProgress struct {
	reporter Reporter
}

func (p backgroundProgress) Info(msg string) {
	p.reporter.Verbose(msg)
}

func (p backgroundProgress) Infof(format string, args ...any) {
	p.reporter.Verbosef(format, args...)
}

func (p backgroundProgress) Warn(msg string) {
	p.reporter.Warn(msg)
}

func (p backgroundProgress) Warnf(format string, args ...any) {
	p.reporter.Warnf(format, args...)
}

func (p backgroundProgress) Error(msg string, err error) {
	p.reporter.Warn(fmt.Sprintf("%s: %v", msg, err))
}

func (p backgroundProgress) Errorf(format string, args ...any) {
	p.reporter.Warn(fmt.Sprintf(format, args...))
}

func (p backgroundProgress) Verbose(msg string) {
	p.reporter.Verbose(msg)
}

func (p backgroundProgress) Verbosef(format string, args ...any) {
	p.reporter.Verbosef(format, args...)
}

func (backgroundProgress) Spinner(string) Spinner {
	return noOpSpinner{}
}

func (backgroundProgress) Spinnerf(string, ...any) Spinner {
	return noOpSpinner{}
}

type noOpSpinner struct{}

func (noOpSpinner) Stop()           {}
func (noOpSpinner) StopError(error) {}
