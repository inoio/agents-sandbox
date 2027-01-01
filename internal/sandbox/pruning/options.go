package pruning

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// PruneOptions configures a Prune run: the stale-age threshold, whether the run
// only reports, and the keys the current invocation is about to use (their images
// are never reclaimed).
//
// Prune is the safe tier and can never remove a home volume: the volume phase
// lives in PruneVolumes, reachable only through `volume prune`.
type PruneOptions struct {
	Age    time.Duration
	DryRun bool
	Retain []state.Key
	// VerboseInUseDockerImages logs a Docker removal conflict (the image is
	// still in use) verbosely instead of warning. AutoPrune sets it for its
	// expected-skip context; an explicit prune keeps the warning.
	VerboseInUseDockerImages bool
}
