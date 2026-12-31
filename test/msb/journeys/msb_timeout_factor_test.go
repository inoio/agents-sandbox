//go:build msb

package journeys

// applyHostTimeoutFactor is a no-op under the msb tag: the real VM journeys
// keep the smoke suite's host-supplied timeout factor.
func applyHostTimeoutFactor() {}
