package main

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/storage"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestPrintStorageVerboseBlankLineLayout pins the leading blank line and the
// blank line before each category: removing either loses the paragraph break.
func TestPrintStorageVerboseBlankLineLayout(t *testing.T) {
	ui := &termiotest.Mock{}
	count := uint64(1)
	report := &storage.Report{Categories: []storage.Category{
		{Name: "images", Totals: storage.Totals{Count: &count}},
		{Name: "volumes", Totals: storage.Totals{Count: &count}},
	}}
	printStorageVerbose(ui, report)

	if len(ui.OutCalls) == 0 || ui.OutCalls[0] != "" {
		t.Errorf("expected a leading blank line, got %#v", ui.OutCalls)
	}
	blanks := 0
	for _, line := range ui.OutCalls {
		if line == "" {
			blanks++
		}
	}
	if blanks != 3 {
		t.Errorf("expected 3 blank lines (leading + one per category), got %d in %#v", blanks, ui.OutCalls)
	}
}

// TestFormatOptionalUintPinsDecimal pins the base-10 rendering used by the
// storage report.
func TestFormatOptionalUintPinsDecimal(t *testing.T) {
	ten := uint64(10)
	if got := formatOptionalUint(&ten); got != "10" {
		t.Errorf("formatOptionalUint(10) = %q, want %q", got, "10")
	}
	if got := formatOptionalUint(nil); got != "-" {
		t.Errorf("formatOptionalUint(nil) = %q, want %q", got, "-")
	}
}

// TestFormatOptionalBoolPinsUnknownSentinel pins the nil rendering used by the
// storage report.
func TestFormatOptionalBoolPinsUnknownSentinel(t *testing.T) {
	if got := formatOptionalBool(nil); got != "-" {
		t.Errorf("formatOptionalBool(nil) = %q, want %q", got, "-")
	}
}
