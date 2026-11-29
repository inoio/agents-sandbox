//go:build linux

package driver

import (
	"errors"
	"testing"
)

func TestHostLoadAverage1ReadsProcLoadavg(t *testing.T) {
	originalPath, originalRead := procLoadavgPath, readProcLoadavg
	t.Cleanup(func() { procLoadavgPath, readProcLoadavg = originalPath, originalRead })

	t.Run("valid", func(t *testing.T) {
		readProcLoadavg = func(string) ([]byte, error) {
			return []byte("0.52 0.58 0.59 2/1234 5678"), nil
		}
		if got, ok := hostLoadAverage1(); !ok || got != 0.52 {
			t.Errorf("hostLoadAverage1 = %v, %v; want 0.52, true", got, ok)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		readProcLoadavg = func(string) ([]byte, error) {
			return []byte("no numbers here"), nil
		}
		if got, ok := hostLoadAverage1(); ok || got != 0 {
			t.Errorf("hostLoadAverage1 = %v, %v; want 0, false", got, ok)
		}
	})
	t.Run("read returns data and an error", func(t *testing.T) {
		readProcLoadavg = func(string) ([]byte, error) {
			return []byte("0.52 0.58 0.59"), errors.New("boom")
		}
		if got, ok := hostLoadAverage1(); ok || got != 0 {
			t.Errorf("hostLoadAverage1 = %v, %v; want 0, false", got, ok)
		}
	})
}
