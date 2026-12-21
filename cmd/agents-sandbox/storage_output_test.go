package main

import (
	"slices"
	"testing"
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
		if !slices.Equal(got, values) {
			t.Errorf("nonNilStrings(%v) = %v, want %v", values, got, values)
		}
	})
}
