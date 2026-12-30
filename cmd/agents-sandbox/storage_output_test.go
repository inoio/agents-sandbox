package main

import (
	"testing"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestNonNilStrings(t *testing.T) {
	t.Run("nil becomes empty non-nil slice", func(t *testing.T) {
		got := nonNilStrings(nil)
		if got == nil {
			t.Fatal("nonNilStrings(nil) = nil, want non-nil empty slice")
		}
		if len(got) != 0 {
			t.Errorf("nonNilStrings(nil) = %v, want empty slice", got)
		}
	})

	t.Run("non-nil is returned unchanged", func(t *testing.T) {
		values := []string{"first", "second"}
		got := nonNilStrings(values)
		if diff := cmp.Diff(values, got, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("nonNilStrings(%v) = %v, want %v (-want +got):\n%s", values, got, values, diff)
		}
	})
}
