package msb

import (
	"errors"
	"fmt"
	"testing"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"
)

func TestIsImageNotFound(t *testing.T) {
	imageNotFound := &msbSdk.Error{Kind: msbSdk.ErrImageNotFound, Message: "no such image"}
	sandboxNotFound := &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no such sandbox"}
	plain := errors.New("some other failure")

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"image not found kind", imageNotFound, true},
		{"wrapped image not found", fmt.Errorf("outer: %w", imageNotFound), true},
		{"sandbox not found kind", sandboxNotFound, false},
		{"plain error", plain, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsImageNotFound(tt.err); got != tt.want {
				t.Errorf("IsImageNotFound(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
