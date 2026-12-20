package learn

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// managedBaselineFile is the sidecar beside the key's session record that holds
// the fingerprint of the managed config effect the launcher provisioned.
const managedBaselineFile = "managed-baseline.json"

// managedBaselineVersion is the sidecar's format version. A sidecar of another
// version is no baseline: the write-back refuses rather than guess its shape.
const managedBaselineVersion = 1

// ErrManagedBaselineMissing reports that the key has no usable managed
// baseline: none was recorded, the sidecar is malformed or of another
// version, or it belongs to an earlier provisioning of the home.
var ErrManagedBaselineMissing = errors.New("no managed config baseline was recorded for this session")

// managedBaselineSidecar binds a baseline to the provisioning generation it
// describes, so a sidecar a provisioning could not retire is no baseline for
// the home that provisioning wrote.
type managedBaselineSidecar struct {
	Version    int                         `json:"version"`
	Generation uint64                      `json:"generation"`
	Effect     *transfer.EffectFingerprint `json:"effect"`
	// Members are the unit members the launcher provisioned, by home-relative
	// path. A sidecar without them records none.
	Members []string `json:"members,omitempty"`
}

// managedBaselineLockName is the flock every writer and remover of the key's
// baseline holds, so a run confirming it never removes one a learning run
// recorded meanwhile.
const managedBaselineLockName = "managed-baseline.lock"

// withManagedBaselineLock runs change while holding the key's baseline lock,
// which lives in the never-deleted lock dir like the learn owner lock.
func withManagedBaselineLock(k state.Key, change func() error) error {
	release, err := hostlock.AcquireExclusive(state.ProjectVMLockDir(k), managedBaselineLockName)
	if err != nil {
		return fmt.Errorf("lock the managed config baseline: %w", err)
	}
	defer release()
	return change()
}

func writeManagedBaseline(
	k state.Key, generation uint64, fingerprint transfer.EffectFingerprint, members []string,
) error {
	// A map of plain string fields always encodes.
	data, _ := json.Marshal(managedBaselineSidecar{
		Version: managedBaselineVersion, Generation: generation, Effect: &fingerprint, Members: members,
	})
	if err := os.MkdirAll(state.KeyDir(k), 0o700); err != nil {
		return fmt.Errorf("create the state directory for the managed config baseline: %w", err)
	}
	if err := atomicwrite.WriteFileMode(managedBaselinePath(k), data, 0o600); err != nil {
		return fmt.Errorf("write the managed config baseline: %w", err)
	}
	return nil
}

// ReadManagedBaseline returns the key's recorded baseline when it belongs to
// the home's current provisioning, an error wrapping ErrManagedBaselineMissing
// when there is none to use, or the error of a sidecar or generation that
// exists but cannot be read.
func ReadManagedBaseline(k state.Key) (transfer.EffectFingerprint, error) {
	baseline, _, err := readManagedBaselineSidecar(k)
	return baseline, err
}

// ReadManagedBaselineMembers returns the unit members the launcher provisioned
// for the key's baseline, under the same conditions as ReadManagedBaseline. A
// baseline recorded without them yields none.
func ReadManagedBaselineMembers(k state.Key) ([]string, error) {
	_, members, err := readManagedBaselineSidecar(k)
	return members, err
}

func readManagedBaselineSidecar(k state.Key) (transfer.EffectFingerprint, []string, error) {
	data, err := os.ReadFile(managedBaselinePath(k))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("read the managed config baseline: %w", err)
	}
	var sidecar managedBaselineSidecar
	if json.Unmarshal(data, &sidecar) != nil || sidecar.Version != managedBaselineVersion || sidecar.Effect == nil {
		return nil, nil, ErrManagedBaselineMissing
	}
	current, err := provisioningGeneration(k)
	if err != nil {
		return nil, nil, err
	}
	if sidecar.Generation == 0 || sidecar.Generation != current {
		return nil, nil, ErrManagedBaselineMissing
	}
	return *sidecar.Effect, sidecar.Members, nil
}

// retireManagedBaseline is the best-effort removal of a baseline no session
// owns any more: it never waits for the lock, and leaves the baseline to a
// provisioning or a learning session, which drop or replace it, while another
// run holds it.
func retireManagedBaseline(k state.Key) {
	release, err := hostlock.AcquireWith(state.ProjectVMLockDir(k), managedBaselineLockName,
		hostlock.ExclusiveNonBlocking)
	if err != nil {
		return
	}
	defer release()
	_ = deleteManagedBaseline(k)
}

// baselineLockPoll is how often a cancellable wait for the baseline lock
// tries it again.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="the interval only paces the retries; any positive value takes the lock once it is free"
const baselineLockPoll = 50 * time.Millisecond

// acquireManagedBaselineLock takes the key's baseline lock, waiting for its
// holder only while ctx lasts; a cancelled ctx fails it before it is taken.
func acquireManagedBaselineLock(ctx context.Context, k state.Key) (func(), error) {
	release, err := hostlock.AcquireWith(state.ProjectVMLockDir(k), managedBaselineLockName,
		func(f *os.File) error {
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := hostlock.ExclusiveNonBlocking(f); !hostlock.IsContention(err) {
					// gomutants:disable-next-line RETURN_ERROR_NIL reason="flock of a lock file the open just returned fails only by contention, which loops"
					return err
				}
				select {
				case <-ctx.Done():
				case <-time.After(baselineLockPoll):
				}
			}
		})
	if err != nil {
		return nil, fmt.Errorf("lock the managed config baseline: %w", err)
	}
	return release, nil
}

// deleteManagedBaseline deletes the key's baseline under the baseline lock
// the caller holds; a missing one is not an error.
func deleteManagedBaseline(k state.Key) error {
	if err := os.Remove(managedBaselinePath(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the managed config baseline: %w", err)
	}
	return nil
}

func managedBaselinePath(k state.Key) string {
	return filepath.Join(state.KeyDir(k), managedBaselineFile)
}

// RecordManagedBaseline fingerprints the agent's config unit as the launcher
// provisioned it for the session and records it as the session's write-back
// baseline. launcherFiles is what the launcher wrote into the home, by VM
// absolute path, provisioned whether it wrote all of it, and generation the
// provisioning generation GuardProvisioning returned for it
// (prepare.Session.LauncherHomeFiles); only the unit's members count. It is
// the launcher's content, never the agent-editable VM files, so an edit an
// earlier session left in the home is still compared. A home the launcher did
// not provision completely, one another run started provisioning since, or a
// config the write-back could not compare against records nothing, so the
// after-run refuses the write-back. A run that continued an unfinished session
// keeps that session's baseline, which its provisioning confirmed.
func (r *Run) RecordManagedBaseline(
	k state.Key, launcherFiles map[string][]byte, provisioned bool, generation uint64,
	policy transfer.WriteBackPolicy,
) error {
	if !r.continuedFrom.IsZero() {
		return nil
	}
	if !provisioned {
		return ErrHomeNotProvisioned
	}
	fingerprint, err := fingerprintProvisioned(provisionedUnit(launcherFiles, policy), policy)
	if err != nil {
		return err
	}
	return withManagedBaselineLock(k, func() error {
		current, err := provisioningGeneration(k)
		if err != nil {
			return err
		}
		if generation == 0 || current != generation {
			return ErrManagedBaselineChanged
		}
		return writeManagedBaseline(k, generation, fingerprint, provisionedMemberPaths(launcherFiles, policy))
	})
}

// provisioningGenerationFile holds the key's provisioning generation, beside
// the baseline lock: a random value each provisioning draws before it writes
// the home, so a learning run records no baseline of a home another run
// started provisioning since, and a baseline of an earlier provisioning is
// none.
const provisioningGenerationFile = "managed-baseline.generation"

// GuardProvisioning runs provision, which provisions the key's home and
// returns what it wrote and whether it wrote all of it, under the key's
// baseline lock. Before provisioning it draws the key's next provisioning
// generation, which it returns, so a provisioning that does not finish leaves
// the recorded baseline bound to an earlier one. Still holding the lock, it
// rebinds the baseline to the new generation only while the provisioning
// matches it: a host config changed after the session started would read as
// the session's change. Every run that provisions the key's home goes through
// it, so a session never compares against provisioning it did not start from.
// When it cannot draw a generation it removes the current one and the
// baseline before it provisions.
// Its error wraps ErrManagedBaselineMissing when there is no baseline; when it
// removed one, it is ErrHomeNotProvisioned for a home the run did not
// provision completely and ErrManagedBaselineChanged otherwise. Without the
// lock it still draws a generation and removes the baseline, unlocked, before
// it provisions.
func GuardProvisioning(
	k state.Key, policy transfer.WriteBackPolicy, provision func() (map[string][]byte, bool),
) (uint64, error) {
	release, lockErr := hostlock.AcquireExclusive(state.ProjectVMLockDir(k), managedBaselineLockName)
	if lockErr != nil {
		var retireErr error
		if _, fenceErr := advanceProvisioningGeneration(k); fenceErr != nil {
			retireErr = errors.Join(fenceErr, retireProvisioningGeneration(k))
		}
		removeErr := deleteManagedBaseline(k)
		provision()
		return 0, errors.Join(fmt.Errorf("lock the managed config baseline: %w", lockErr), retireErr, removeErr)
	}
	defer release()
	kept, keptErr := ReadManagedBaseline(k)
	generation, fenceErr := advanceProvisioningGeneration(k)
	if fenceErr != nil {
		retireErr := retireProvisioningGeneration(k)
		removeErr := deleteManagedBaseline(k)
		provision()
		return 0, errors.Join(fenceErr, retireErr, removeErr)
	}
	launcherFiles, provisioned := provision()
	if keptErr != nil {
		return generation, keptErr
	}
	return generation, confirmManagedBaseline(k, kept, generation, launcherFiles, provisioned, policy)
}

// confirmManagedBaseline rebinds kept, the key's baseline, to generation only
// while launcherFiles match it, under the baseline lock the caller holds, and
// removes it otherwise.
func confirmManagedBaseline(
	k state.Key, kept transfer.EffectFingerprint, generation uint64,
	launcherFiles map[string][]byte, provisioned bool, policy transfer.WriteBackPolicy,
) error {
	reason := ErrHomeNotProvisioned
	if provisioned {
		fingerprint, err := fingerprintProvisioned(provisionedUnit(launcherFiles, policy), policy)
		if err == nil && maps.Equal(kept, fingerprint) {
			return writeManagedBaseline(k, generation, kept, provisionedMemberPaths(launcherFiles, policy))
		}
		reason = ErrManagedBaselineChanged
	}
	return errors.Join(reason, deleteManagedBaseline(k))
}

// advanceProvisioningGeneration draws and records the key's next provisioning
// generation, a random non-zero value, so no earlier generation recurs even
// when the previous one cannot be read.
func advanceProvisioningGeneration(k state.Key) (uint64, error) {
	var generation uint64
	for generation == 0 {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the generation decodes the first eight bytes, so a longer draw yields the same values"
		var drawn [8]byte
		_, _ = rand.Read(drawn[:]) // crypto/rand.Read does not fail
		generation = binary.LittleEndian.Uint64(drawn[:])
	}
	if err := atomicwrite.WriteFileMode(provisioningGenerationPath(k), []byte(strconv.FormatUint(generation, 10)),
		0o600); err != nil {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="no caller reads the generation of a failed draw"
		return 0, fmt.Errorf("record the provisioning generation: %w", err)
	}
	return generation, nil
}

// retireProvisioningGeneration removes the key's provisioning generation when
// a provisioning cannot draw a new one, so no learner holding the previous one
// records against the home it writes, and no baseline is bound to it.
func retireProvisioningGeneration(k state.Key) error {
	if err := os.Remove(provisioningGenerationPath(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("retire the provisioning generation: %w", err)
	}
	return nil
}

// provisioningGeneration reads the key's provisioning generation; an absent
// one is zero, which no baseline is bound to.
func provisioningGeneration(k state.Key) (uint64, error) {
	data, err := os.ReadFile(provisioningGenerationPath(k))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="no caller reads the generation of a failed read"
		return 0, fmt.Errorf("read the provisioning generation: %w", err)
	}
	generation, err := strconv.ParseUint(string(data), 10, 64)
	if err != nil {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="no caller reads the generation of a failed read"
		return 0, fmt.Errorf("read the provisioning generation: %w", err)
	}
	return generation, nil
}

func provisioningGenerationPath(k state.Key) string {
	return filepath.Join(state.ProjectVMLockDir(k), provisioningGenerationFile)
}

// ErrManagedBaselineChanged reports that the agent config the launcher
// provisions changed since the learning session started, so the session's
// write-back baseline was removed.
var ErrManagedBaselineChanged = errors.New(
	"the agent config the launcher provisions changed since the learning session started")

// ErrHomeNotProvisioned reports that the launcher did not provision the
// agent's config completely, so what it holds is not known.
var ErrHomeNotProvisioned = errors.New("the launcher did not provision the agent config completely")

// provisionedUnit selects the unit's members, in the policy's order, from the
// files the launcher wrote into the home.
func provisionedUnit(launcherFiles map[string][]byte, policy transfer.WriteBackPolicy) []transfer.UnitFile {
	var files []transfer.UnitFile
	for _, member := range policy.UnitFiles() {
		if content, ok := launcherFiles[path.Join(mounts.VMHomeDir, member)]; ok {
			files = append(files, transfer.UnitFile{Path: member, Content: content})
		}
	}
	return files
}

// provisionedMemberPaths names the unit's members the launcher wrote into the
// home, in the policy's order.
func provisionedMemberPaths(launcherFiles map[string][]byte, policy transfer.WriteBackPolicy) []string {
	var paths []string
	for _, file := range provisionedUnit(launcherFiles, policy) {
		paths = append(paths, file.Path)
	}
	return paths
}

// fingerprintProvisioned parses the provisioned unit as the write-back parses
// its candidate and fingerprints its effect. Its error names the file and the
// reason, never a value.
func fingerprintProvisioned(
	files []transfer.UnitFile, policy transfer.WriteBackPolicy,
) (transfer.EffectFingerprint, error) {
	effect, refusal := transfer.UnitEffect(policy, files)
	if refusal != nil {
		return nil, fmt.Errorf("%s: %s", refusal.File, refusal.Refusal.Reason)
	}
	return transfer.FingerprintEffect(policy, effect)
}
