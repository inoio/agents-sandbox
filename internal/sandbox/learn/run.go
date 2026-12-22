// Package learn owns the learn-mode invocation: it starts the observation
// channel before the VM is prepared, captures the baseline manifest, and runs
// the after-run analysis at teardown. See specs/onboarding/learn-mode.md and its
// observation-channel and home-read-back subspecs.
package learn

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// homeVolumePath resolves a project's home-volume host path. It is a seam so a
// test drives CaptureBaseline without a live microsandbox daemon.
var homeVolumePath = readback.HomeVolumePath

// takeManifest takes an agent's baseline manifest. A seam for the same reason.
var takeManifest = readback.TakeManifest

// startObservation starts the observation channel. It is a seam so a test can
// drive Begin's failure branch, which a real bind failure cannot produce
// deterministically.
var startObservation = channel.StartObservation

// recordLearnSession records a learning session in state. A seam so a test can
// drive the record failure branches without corrupting a real state file.
var recordLearnSession = RecordSession

type implicitLearningKey struct{}

// WithImplicitLearning distinguishes first-run and continuation choices from
// an explicit --learn, which may replace an existing review.
func WithImplicitLearning(ctx context.Context, continuing bool) context.Context {
	return context.WithValue(ctx, implicitLearningKey{}, continuing)
}

// ErrPendingReview reports that implicit learning would replace a review.
var ErrPendingReview = errors.New("a learning session is already pending")

// Run owns one session's observation: the channel (nil when passive), the
// pre-overlay base policy, the captured home-volume path, the baseline manifest,
// the recorded session (updated with the artefact path at teardown), and the
// session start.
type Run struct {
	observer        channel.Observer
	base            network.Policy
	home            string
	baseline        readback.Manifest
	key             state.Key
	record          state.LearnSession
	sessionRecorded bool
	startedAt       time.Time
	// releaseOwnership releases the key's learn owner lock; nil until
	// CaptureBaseline claims it.
	releaseOwnership func()
	// ownedElsewhere reports that another running launcher owns the key's
	// session, so this run has no baseline and must not touch its record.
	ownedElsewhere bool
	// continuedFrom is the start of the unfinished session this run took
	// over; zero when it started its own.
	continuedFrom time.Time
	// replacedSaved is the start of a session saved for review that this run's
	// record replaced; zero when it replaced none.
	replacedSaved time.Time
	// secrets are the secrets the running channel recognises, by env-var name.
	secrets map[string]analyser.ConfiguredSecret
	// homeKeys holds the values the channel's home key lookups returned.
	homeKeys homeKeyValues
}

// maxHomeKeyNames bounds the env vars a run records home key digests for: the
// guest writes the stores, so it could otherwise name keys without end.
//
// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the bound's exact size is no contract; the tests pin the cap at whatever the constant is"
const maxHomeKeyNames = 64

// homeKeyValues caches the last home key lookup by its stores' stamp (empty
// before the first read, as for absent stores) and
// records, per env var, the digests of the values the lookups returned: at
// most two, since a second already makes the name ambiguous. The proxy calls
// the lookup from its request goroutines.
type homeKeyValues struct {
	mu      sync.Mutex
	stamp   string
	cached  []channel.CredentialIdentity
	digests map[string]map[string]bool
}

// watchHomeKeys gives a running observer the lookup of the agent's home keys
// whose store names no endpoint. The stores are read again only when their
// stamp changed, so an unchanged store costs one stat per request. A passive
// Run has no observer and installs nothing.
func (r *Run) watchHomeKeys(home, agentName string) {
	if r.observer == nil {
		return
	}
	r.observer.SetHomeKeys(func() []channel.CredentialIdentity {
		stamp := readback.HomeKeyStamp(home, agentName)
		r.homeKeys.mu.Lock()
		defer r.homeKeys.mu.Unlock()
		// The initial empty stamp is that of absent stores, which hold no key.
		if r.homeKeys.stamp == stamp {
			return r.homeKeys.cached
		}
		keys := readback.LearnedHostKeys(home, agentName)
		identities := make([]channel.CredentialIdentity, 0, len(keys))
		for _, key := range keys {
			r.homeKeys.record(key.EnvVar, key.Value)
			//exhaustruct:ignore // a home key has no header scope and no placeholder
			identities = append(identities, channel.CredentialIdentity{EnvVar: key.EnvVar, Value: key.Value})
		}
		r.homeKeys.stamp, r.homeKeys.cached = stamp, identities
		return identities
	})
}

// record adds a value's digest to its env var's set, within the bounds.
func (h *homeKeyValues) record(envVar, value string) {
	if h.digests == nil {
		h.digests = map[string]map[string]bool{}
	}
	digests, known := h.digests[envVar]
	if !known {
		if len(h.digests) >= maxHomeKeyNames {
			return
		}
		digests = map[string]bool{}
		h.digests[envVar] = digests
	}
	if len(digests) < 2 {
		digests[analyser.HomeKeyDigest(value)] = true
	}
}

// resolvedHomeKeys returns, per env var, the digest of the one value the home
// key lookups returned; a name they returned two values for is left out, since
// the attribution cannot tell which value it saw.
func (r *Run) resolvedHomeKeys() map[string]string {
	r.homeKeys.mu.Lock()
	defer r.homeKeys.mu.Unlock()
	resolved := map[string]string{}
	for envVar, digests := range r.homeKeys.digests {
		if len(digests) == 1 {
			for digest := range digests {
				resolved[envVar] = digest
			}
		}
	}
	return resolved
}

// Begin starts the observation channel over base and returns the Run that owns
// it. On failure it returns a nil Run and the error; the caller warns and uses
// Passive.
func Begin(base network.Policy) (*Run, error) {
	startedAt := time.Now().UTC()
	observer, err := startObservation("", base, startedAt)
	if err != nil {
		return nil, err
	}
	//exhaustruct:ignore // home is filled by CaptureBaseline, after the VM is prepared
	return &Run{observer: observer, base: base, startedAt: startedAt}, nil
}

// Passive returns a Run with no channel: read-back-only analysis.
func Passive(base network.Policy) *Run {
	//exhaustruct:ignore // a passive Run has no observer and no home yet
	return &Run{observer: nil, base: base, startedAt: time.Now().UTC()}
}

// Overlay is the policy the run applies to its options before the VM is
// prepared: the channel overlay when running, else base unchanged.
func (r *Run) Overlay() network.Policy {
	if r.observer == nil {
		return r.base
	}
	return r.observer.Overlay()
}

// SetCredentials gives a running observer the prepared secrets it may recognise,
// and keeps their values and hosts for the after-run. A passive Run has no observer and
// sets nothing.
func (r *Run) SetCredentials(secrets []msb.SecretEntry) {
	if r.observer == nil {
		return
	}
	identities := make([]channel.CredentialIdentity, 0, len(secrets))
	r.secrets = make(map[string]analyser.ConfiguredSecret, len(secrets))
	for _, secret := range secrets {
		r.secrets[secret.EnvVar] = analyser.ConfiguredSecret{Value: secret.Value, Hosts: secret.Allow}
		identities = append(identities, channel.CredentialIdentity{
			EnvVar:       secret.EnvVar,
			HeaderFields: secret.Substitution.HeaderFields,
			Value:        secret.Value,
			Placeholder:  cmp.Or(secret.Placeholder, envsecret.DefaultPlaceholderPrefix+secret.EnvVar),
		})
	}
	r.observer.SetCredentials(identities)
}

// Passive reports whether the channel is unavailable.
func (r *Run) Passive() bool { return r.observer == nil }

// Stop tears the channel down and returns its scrubbed artefact; it is
// idempotent. A passive Run returns the zero Observation.
func (r *Run) Stop() channel.Observation {
	if r.observer == nil {
		return channel.Observation{}
	}
	return r.observer.Stop()
}

// Close stops the channel and releases the session's ownership. It is called
// once the run is over, after the after-run cleared the record.
func (r *Run) Close() {
	r.Stop()
	if r.releaseOwnership != nil {
		r.releaseOwnership()
		r.releaseOwnership = nil
	}
}

// CaptureBaseline claims the key's learning session, resolves the home
// volume's host path, takes the baseline manifest, and records the session in
// state. It returns the host path so the after-run reuses it. It is called after
// the VM is prepared and before attach. A recorded session it finds belongs to a
// launcher that ended before its after-run: one whose observation was lost,
// against the same home volume, is continued with its start and baseline, so
// this after-run covers the home changes of both; any other is replaced, its
// saved capture deleted.
// A regular run that fails to record its session releases its lock at once.
// A setup run uses the caller's reservation, which remains held until the
// caller releases it.
func (r *Run) CaptureBaseline(ctx context.Context, k state.Key, agentName string) (string, error) {
	if _, ok := ctx.Value(setupOwnerKey{}).(SetupReservation); ok {
		if err := VerifySetupReservation(ctx, k); err != nil {
			return "", err
		}
		// Preparing the VM may have changed which home volume is current.
		if err := CheckSetupReview(k); err != nil {
			return "", err
		}
		return r.captureOwnedBaseline(ctx, k, agentName)
	}
	release, err := claimSessionPatiently(k)
	if err != nil {
		r.ownedElsewhere = errors.Is(err, ErrSessionOwned)
		return "", err
	}
	home, err := r.captureOwnedBaseline(ctx, k, agentName)
	if err != nil {
		release()
		return "", err
	}
	r.releaseOwnership = release
	return home, nil
}

// ContinuedFrom reports the start of the unfinished session this run took
// over, if it continued one.
func (r *Run) ContinuedFrom() (time.Time, bool) {
	return r.continuedFrom, !r.continuedFrom.IsZero()
}

// ReplacedSavedSession reports the start of a session saved for review that
// this run's record replaced, if it replaced one. It is decided under the owner
// lock, so it holds even when another launcher saved that session after the
// run decided to learn.
func (r *Run) ReplacedSavedSession() (time.Time, bool) {
	return r.replacedSaved, !r.replacedSaved.IsZero()
}

// captureOwnedBaseline takes the baseline and records the session; the caller
// owns the key's session.
func (r *Run) captureOwnedBaseline(ctx context.Context, k state.Key, agentName string) (string, error) {
	home, err := homeVolumePath(ctx, k)
	if err != nil {
		return "", err
	}
	homeState, err := state.ReadState(k)
	if err != nil {
		return "", fmt.Errorf("read state for %s/%s: %w", k.Slug, k.Agent, err)
	}
	if continuing, implicit := ctx.Value(implicitLearningKey{}).(bool); implicit && homeState.Learn != nil {
		if !continuing || homeState.Learn.ArtefactPath != "" || !SessionIsCurrent(homeState, *homeState.Learn) {
			return "", fmt.Errorf("%w; review it with `%s`", ErrPendingReview, ReviewCommand(k.Agent))
		}
	}
	manifest, err := takeManifest(home, agentName)
	if err != nil {
		return "", err
	}
	r.home = home
	r.watchHomeKeys(home, agentName)
	r.baseline = manifest
	r.key = k
	//exhaustruct:ignore // ArtefactPath is set at teardown, when the artefact is saved
	r.record = state.LearnSession{
		StartedAt:  r.startedAt,
		HomeVolume: homeState.HomeVolume,
		Baseline:   manifestToState(manifest),
	}
	replacedCapture := r.continueUnfinished(homeState.Learn, homeState.HomeVolume)
	// An installed-but-not-durable write is committed: the record on disk is
	// this run's, so the run keeps owning it and its after-run updates it.
	if err := recordLearnSession(k, r.record); err != nil && !state.WriteInstalled(err) {
		r.continuedFrom = time.Time{}
		return "", err
	}
	r.sessionRecorded = true
	// A new session starts without a write-back baseline once its record
	// replaced the earlier one: that session's baseline must not stand in for
	// this session's provisioning. Best effort: a baseline left behind still
	// has to match the next provisioning, and this session's strict recording
	// replaces it.
	if r.continuedFrom.IsZero() {
		retireManagedBaseline(k)
	}
	if replacedCapture != "" {
		r.replacedSaved = homeState.Learn.StartedAt
		// Best effort: the record no longer names it, and the startup sweep
		// removes an unreferenced capture.
		_ = channel.Delete(replacedCapture)
	}
	return home, nil
}

// manifestToState mirrors a read-back manifest into the state package's entry
// type, which exists so a session record carries no readback import.
func manifestToState(manifest readback.Manifest) []state.LearnManifestEntry {
	if len(manifest.Entries) == 0 {
		return nil
	}
	entries := make([]state.LearnManifestEntry, 0, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		entries = append(entries, state.LearnManifestEntry{
			Key:     entry.Key,
			Size:    entry.Size,
			ModTime: entry.ModTime,
			Hash:    entry.Hash,
		})
	}
	return entries
}

// continueUnfinished takes over previous, the key's recorded session (nil
// when none), which the caller's ownership proves unfinished: one whose
// observation was lost, against homeVolume, lends its start and baseline; any
// other is replaced, and the path of its saved capture returned, to delete once
// the new record names none.
func (r *Run) continueUnfinished(previous *state.LearnSession, homeVolume string) string {
	if previous == nil {
		return ""
	}
	if previous.HomeVolume == homeVolume && previous.ArtefactPath == "" {
		r.record.StartedAt = previous.StartedAt
		r.record.Baseline = previous.Baseline
		r.baseline = ManifestFromState(previous.Baseline)
		r.continuedFrom = previous.StartedAt
		return ""
	}
	return previous.ArtefactPath
}
