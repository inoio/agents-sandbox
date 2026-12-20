package main

import (
	"context"
	"testing"

	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// TestDFFormatJSONPreservesNotesAndReasons pins that non-empty notes and
// reasons survive JSON serialization instead of being replaced with [].
func TestDFFormatJSONPreservesNotesAndReasons(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, cmdDF, "--format", "json")
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		StorageUsageFn: func(context.Context) (*sandboxmsb.StorageReport, error) {
			return storageReportWithItem(), nil
		},
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("df --format json: %v", err)
	}
	got := unmarshalStorageJSON(t, ui.OutCalls)
	if len(got.Images.Notes) != 1 || got.Images.Notes[0] != "pinned" {
		t.Errorf("images notes = %v, want [pinned]", got.Images.Notes)
	}
	if len(got.Images.Items) != 1 {
		t.Fatalf("images items = %v, want one item", got.Images.Items)
	}
	if reasons := got.Images.Items[0].Reasons; len(reasons) != 1 || reasons[0] != "tagged" {
		t.Errorf("images item reasons = %v, want [tagged]", reasons)
	}
}
