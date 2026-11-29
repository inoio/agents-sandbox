package docker

import (
	"errors"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
)

func TestIsNotFound(t *testing.T) {
	if IsNotFound(nil) {
		t.Error("nil must not be not-found")
	}
	if !IsNotFound(cerrdefs.ErrNotFound.WithMessage("missing")) {
		t.Error("a containerd not-found error must classify as not-found")
	}
	// A plain error is unknown, not a removal licence: the mocks spell a missing
	// image as errors.New("No such image"), which must NOT be treated as proof.
	if IsNotFound(errors.New("No such image")) {
		t.Error("a plain error must not classify as not-found")
	}
}
