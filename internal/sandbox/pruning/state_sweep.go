package pruning

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// claimsDirName is the per-project claims directory under a slug's state dir,
// mirroring the state package's claims layout.
const claimsDirName = "claims"

// sweepSeams are the filesystem and state operations the sweeps drive; tests
// substitute them to force a failure without permission bits, which an
// effective uid of 0 bypasses.
var (
	readStateEntries  = os.ReadDir
	removeSweepEntry  = os.Remove
	removeUnheldClaim = state.RemoveUnheldClaim
	removeHomeStateIf = state.RemoveHomeStateIf
	// removeHomeStateInRegion is the region-scoped removal the purge's destroy
	// phase drives under the home locks it already holds.
	removeHomeStateInRegion = func(
		region *state.DestroyRegion,
		k state.Key,
		shouldRemove func(*state.HomeState) bool,
	) error {
		return region.RemoveHomeStateIf(k, shouldRemove)
	}
	removeSlugDirIfEmpty = state.RemoveSlugDirIfEmpty
)

// PruneStateArtifacts reclaims the safe-tier internal state under the state
// root: for every project slug it removes unheld claims and stale client
// leases, removes a state file that records no volume, drops a now-empty
// claims dir, and removes the slug dir once it holds nothing. A state that
// records a volume — a settled or pending home, or a retained replacement the
// project keeps — is always kept: the safe tier cannot prove the volume is
// gone, and removing the pointer would orphan a surviving volume. The keys the
// current invocation retains are kept whole, so the sweep cannot delete the
// state directory that holds its own
// client lease. It never touches the locks tree, which lives outside the
// removable slug dirs by design.
//
// Every removal is guarded by the same locks the writers use. An error fails
// the sweep closed (a corrupt state is never discarded); Prune joins the error
// into its aggregate so the other phases still complete.
func PruneStateArtifacts(
	ctx context.Context,
	ui termio.Reporter,
	retain ...state.Key,
) (StateSweepReport, error) {
	var report StateSweepReport
	retained := keySet(retain)
	slugs, err := state.ProjectSlugs()
	if err != nil {
		return report, err
	}
	for _, slug := range slugs {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		start := report
		if err := report.sweepSlug(ctx, slug, retained); err != nil {
			return report, err
		}
		ui.Verbosef(
			"state sweep %s: %d claims, %d leases, %d state files removed, %d kept, %d dirs removed",
			slug,
			report.ClaimsRemoved-start.ClaimsRemoved,
			report.LeasesRemoved-start.LeasesRemoved,
			report.StatesRemoved-start.StatesRemoved,
			report.StaleStatesKept-start.StaleStatesKept,
			report.DirsRemoved-start.DirsRemoved,
		)
	}
	return report, nil
}

// sweepSlug reclaims everything the safe tier may remove for one slug: unheld
// claims, stale client leases, states recording no home volume, and finally the
// slug dir once it holds nothing.
func (r *StateSweepReport) sweepSlug(
	ctx context.Context,
	slug string,
	retained map[state.Key]struct{},
) error {
	if err := r.sweepClaims(slug); err != nil {
		return err
	}
	if err := r.sweepStatesAndLeases(ctx, slug, retained); err != nil {
		return err
	}
	if err := removeEmptyClaimsDir(slug); err != nil {
		return err
	}
	if err := removeSlugDirIfEmpty(slug); err != nil {
		return err
	}
	if _, err := os.Stat(state.SlugDir(slug)); os.IsNotExist(err) {
		r.DirsRemoved++
	}
	return nil
}

// sweepClaims removes every unheld claim token under a slug. A held claim is
// left in place by RemoveUnheldClaim's probe lock and counts as kept.
func (r *StateSweepReport) sweepClaims(slug string) error {
	tokens, err := state.ClaimTokens(slug)
	if err != nil {
		return err
	}
	for _, token := range tokens {
		removed, err := removeUnheldClaim(slug, token)
		if err != nil {
			return err
		}
		if removed {
			r.ClaimsRemoved++
		}
	}
	return nil
}

// sweepStatesAndLeases walks a slug's agent dirs, unlinking stale client leases
// and removing a state file that records no volume. The claims directory
// is not an agent. Both the per-agent keys and the legacy agent-less
// <slug>/state.yaml are swept; a key with no state file is a no-op.
func (r *StateSweepReport) sweepStatesAndLeases(
	ctx context.Context,
	slug string,
	retained map[state.Key]struct{},
) error {
	entries, err := readStateEntries(state.SlugDir(slug))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read state dir for %s: %w", slug, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == claimsDirName {
			continue
		}
		key := state.Key{Slug: slug, Agent: entry.Name()}
		r.LeasesRemoved += state.SweepClientLeases(key)
		if err := r.sweepKeyState(ctx, key, retained); err != nil {
			return err
		}
	}
	return r.sweepKeyState(ctx, state.Key{Slug: slug, Agent: ""}, retained)
}

// sweepKeyState removes a key's state file when the current document records no
// volume and counts the outcome. A key the current invocation retains is
// skipped before the removal, so the sweep cannot delete the state directory
// (and its client lease) the invocation is about to use. The removal decision
// runs under the home lock inside RemoveHomeStateIf, so a concurrent writer
// that re-creates a volume-recording state between our pre-read and the lock
// keeps it; the post-removal read confirms the removal before it is counted. A
// missing state counts nothing; an unreadable one fails the sweep closed.
func (r *StateSweepReport) sweepKeyState(
	ctx context.Context,
	key state.Key,
	retained map[state.Key]struct{},
) error {
	if _, keep := retained[key]; keep {
		return nil
	}
	cur, err := state.ReadState(key)
	if err != nil {
		if errors.Is(err, state.ErrStateNotFound) {
			return nil
		}
		return err
	}
	removable, err := stateHasNoLiveVolumeInRuntime(ctx, cur)
	if err != nil {
		return err
	}
	if !removable {
		r.StaleStatesKept++
		return nil
	}
	var lookupErr error
	if err := removeHomeStateIf(key, func(latest *state.HomeState) bool {
		removable, err := stateHasNoLiveVolumeInRuntime(ctx, latest)
		if err != nil {
			lookupErr = err
			return false
		}
		return removable
	}); err != nil {
		return err
	}
	if lookupErr != nil {
		return lookupErr
	}
	if _, err := state.ReadState(key); errors.Is(err, state.ErrStateNotFound) {
		r.StatesRemoved++
	}
	return nil
}

// removeEmptyClaimsDir removes a slug's claims dir when it holds no claim
// tokens, so RemoveSlugDirIfEmpty can reclaim the slug dir once everything else
// is gone. RemoveUnheldClaim recreates the claims dir on every sweep (mirroring
// AcquireClaim's MkdirAll), and RemoveSlugDirIfEmpty treats "has entries"
// literally, so without this an empty claims dir would keep the slug dir
// forever. os.Remove has rmdir semantics: a claim landing between our check and
// the unlink fails the removal with ENOTEMPTY and the dir is left in place.
func removeEmptyClaimsDir(slug string) error {
	dir := filepath.Join(state.SlugDir(slug), claimsDirName)
	if err := removeSweepEntry(
		dir,
	); err != nil && !errors.Is(err, os.ErrNotExist) &&
		!errors.Is(err, syscall.ENOTEMPTY) {
		return fmt.Errorf("remove empty claims dir %s: %w", dir, err)
	}
	return nil
}
