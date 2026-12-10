package resourceproposal

import (
	"context"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// MemoryLimits are the figures a memory offer is bounded by; a zero CurrentMiB,
// BootMaxMiB or AutogrowBootMaxMiB means unknown.
type MemoryLimits struct {
	// CurrentMiB is the VM's configured memory; zero falls back to the live
	// metrics limit, then to FallbackCurrentMiB.
	CurrentMiB uint32
	// FallbackCurrentMiB is the memory basis used when neither CurrentMiB nor
	// the live metrics limit is known: the memory the run applied, including a
	// raise accepted while planning. The post-attach path on a runtime that
	// reports no live metrics uses it to offer a raise in-session instead of
	// deferring to the next launch.
	FallbackCurrentMiB uint32
	// BootMaxMiB is the maximum a memory raise may suggest: the host's current
	// memory maximum. On a kept VM this can exceed the live maximum, because a
	// raise above it is honoured by a recreate that boots with the host's RAM.
	BootMaxMiB uint32
	// AutogrowBootMaxMiB is the live VM's creation-time maximum, the hard cap on
	// any live resize. The auto-grow ceiling, its origin, a ceiling raise and the
	// enable prompt use it instead of BootMaxMiB: a growth can never exceed the
	// live maximum, even when a raise offer may suggest more.
	AutogrowBootMaxMiB uint32
	// HostAvailableMiB is the memory the host can still hand out without
	// swapping (sysinfo.AvailableMemoryMiB), and HostAvailableKnown whether the
	// platform reported it; a known zero is an exhausted host.
	HostAvailableMiB   uint32
	HostAvailableKnown bool
	// AutogrowEnabled is the resolved memory-autogrow.enabled opt-in; when off,
	// a detected hit also offers to turn the supervisor on.
	AutogrowEnabled bool
	// AutogrowMaxMiB is the configured memory-autogrow.max ceiling, or zero when
	// no explicit ceiling is set.
	AutogrowMaxMiB uint32
}

// DetectAndOfferMemoryRaise reads r's system log and metrics for a memory-limit
// hit, dedups it against the project's pressure marker, and — interactively —
// offers a raise, persisting an accepted value. marker is the project's current
// marker (nil for none); the re-arm path rewrites only this function's local
// copy, never the caller's struct. witnessedHeadroomTrip reports a
// trip the caller already observed in-session so a headroom offer still fires
// when the fresh metrics read has recovered. oomOnly restricts the offer to an
// OOM kill for a caller with no witnessed headroom (the end-of-serve scan).
// limits bounds the offer. It returns
// the memory setting it persisted (e.g. "8192M"), or "", whether the offer
// path persisted any raise, whether the user accepted the enable-auto-grow
// offer, the memory-autogrow.max setting a ceiling raise persisted, or "", and
// whether an explicit-ceiling offer answered the hit, so the caller can skip a
// make-permanent offer the same session already answered.
// A raise of an explicit memory-autogrow.max ceiling
// writes that key, not memory, so the setting is "" while persisted is true: the
// caller's applied memory must not change, but the session did write a raise.
// The ceiling setting is returned so the run that accepted it supervises against
// the new ceiling. A declined, unanswered, shadowed, or failed offer reports
// persisted false. It never returns an error and never fails the caller: read,
// prompt, and persist failures are logged and swallowed.
//
// The HomeState marker is the dedup key. An OOM kill is offered when no marker
// exists, when the kill is newer than the recorded one, or when the recorded
// kill was never answered (a non-interactive run). A headroom trip is offered
// when no headroom condition is recorded or the recorded one was never
// answered; an answered headroom offer stays closed until the condition
// recovers below the re-arm level and trips again. Answering advances the
// marker. The recorded OOM timestamp is preserved across a headroom re-arm, so
// clearing pressure never replays an answered kill
// (specs/resources/resource-limit-proposal.md).
func DetectAndOfferMemoryRaise(
	ctx context.Context,
	k state.Key,
	r msb.SandboxObserver,
	marker *state.ResourcePressureState,
	limits MemoryLimits,
	witnessedHeadroomTrip bool,
	oomOnly bool,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	ui termio.UI,
) (string, bool, bool, string, bool) {
	threshold := pressure.DefaultThreshold()

	logEntries, logsErr := r.Logs(ctx, msb.LogQuery{
		Tail:    oomLogTail,
		Since:   time.Time{},
		Until:   time.Time{},
		Sources: []msb.LogSource{msb.LogSourceSystem},
	})
	if logsErr != nil {
		ui.Verbosef("reading VM system log failed: %v (continuing)", logsErr)
		logEntries = nil
	}
	logEntries = withBootStart(ctx, r, logEntries, ui)
	oomSignal, oomAt, oomFound := pressure.FromSystemLogAt(logEntries)

	metrics, metricsErr := r.Metrics(ctx)
	if metricsErr != nil {
		ui.Verbosef("reading VM metrics failed: %v (continuing)", metricsErr)
		metrics = nil
	}
	headroomSignal, metricsTripped := pressure.FromMetrics(metrics, threshold)

	// Headroom attributes a hit only through the trip the in-session watcher
	// observed: a fresh read alone (a busy VM another client uses at launch) is
	// not a hit. When the fresh read does not describe the trip (recovered, or
	// the read failed), a bare headroom signal stands in; it is only consumed
	// under headroomTripped.
	headroomTripped := witnessedHeadroomTrip
	if !metricsTripped {
		headroomSignal = pressure.Signal{
			Kind:     pressure.KindMemory,
			Evidence: pressure.EvidenceHeadroom,
			Victim:   "",
			// gomutants:disable-next-line INTEGER_INCREMENT reason="the marker records only Kind/Evidence/Victim; the used/limit fields are never read from a bare headroom signal"
			UsedMiB: 0,
			// gomutants:disable-next-line INTEGER_INCREMENT reason="the marker records only Kind/Evidence/Victim; the used/limit fields are never read from a bare headroom signal"
			LimitMiB: 0,
		}
	}

	if limits.CurrentMiB == 0 {
		limits.CurrentMiB = pressure.MemoryLimitMiB(metrics)
		if limits.CurrentMiB == 0 {
			limits.CurrentMiB = limits.FallbackCurrentMiB
		}
	}

	marker = reArmAnsweredHeadroom(k, marker, metrics, threshold, ui)

	hit, hitAt, offer := selectOfferHit(marker, oomFound, oomAt, oomSignal, headroomTripped, headroomSignal, oomOnly)
	if !offer {
		ui.Verbosef(
			"no memory-raise offer: oomFound=%v metricsTripped=%v headroomTripped=%v marker=%+v",
			oomFound, metricsTripped, headroomTripped, marker,
		)
		return "", false, false, "", false
	}

	recordResourcePressureBestEffort(k, state.ResourcePressureState{
		Kind:      string(hit.Kind),
		Evidence:  string(hit.Evidence),
		Victim:    hit.Victim,
		OOMSeenAt: hitAt,
		OfferedAt: time.Time{},
	}, ui)

	// A raise needs a known basis. Without one SuggestRaise(0, …) would pre-fill
	// a decrease, so record the hit unanswered and let the next launch offer it.
	// The post-attach path supplies the applied memory as the fallback, so this
	// is reached only when neither the live limit nor the fallback is known.
	if limits.CurrentMiB == 0 {
		ui.Verbosef("recorded a VM memory-limit hit with no known limit; a later run will offer a raise")
		return "", false, false, "", false
	}

	return presentMemoryRaise(hit, hitAt, limits, k, opts, paths, ui)
}

// selectOfferHit applies the anti-nag rules to the signals and the recorded
// marker, returning the hit to offer and whether one is due. oomOnly restricts
// the offer to a logged or recorded OOM kill: the end-of-serve scan has no
// witnessed headroom trip, so a saved headroom marker another client left must
// not make the serve prompt a repair for pressure it never observed. It
// modifies nothing.
func selectOfferHit(
	marker *state.ResourcePressureState,
	oomFound bool,
	oomAt time.Time,
	oomSignal pressure.Signal,
	headroomTripped bool,
	headroomSignal pressure.Signal,
	oomOnly bool,
) (pressure.Signal, time.Time, bool) {
	if oomFound && oomNeedsOffer(marker, oomAt) {
		return oomSignal, oomAt, true
	}
	if !oomFound && unansweredOOM(marker) {
		// The recorded kill was never answered, but its log line has left the
		// tail (or the VM was recreated). Offer it from the marker so a
		// non-interactive run's promise is kept (specs/resources/resource-limit-proposal.md).
		return markerSignal(pressure.EvidenceOOMLog, marker), marker.OOMSeenAt, true
	}
	if oomOnly {
		return pressure.Signal{}, time.Time{}, false
	}
	if headroomTripped && headroomNeedsOffer(marker) {
		return headroomSignal, headroomSeenAt(marker, time.Now()), true
	}
	if unansweredHeadroom(marker) {
		// The recorded headroom condition was never answered, but the fresh
		// metrics read has recovered. Offer it from the marker so a
		// non-interactive run's promise is kept.
		return markerSignal(pressure.EvidenceHeadroom, marker), marker.OOMSeenAt, true
	}
	return pressure.Signal{}, time.Time{}, false
}

// markerSignal reconstructs a memory hit from the recorded marker: a kill whose
// log line has left the read tail, or a headroom condition that has recovered.
// The marker records only Kind/Evidence/Victim, which is all the offer reads.
func markerSignal(evidence pressure.Evidence, marker *state.ResourcePressureState) pressure.Signal {
	return pressure.Signal{
		Kind:     pressure.KindMemory,
		Evidence: evidence,
		Victim:   marker.Victim,
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the marker records only Kind/Evidence/Victim; the used/limit fields are never read from a marker-reconstructed signal"
		UsedMiB: 0,
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the marker records only Kind/Evidence/Victim; the used/limit fields are never read from a marker-reconstructed signal"
		LimitMiB: 0,
	}
}

// withBootStart extends a tail read holding an OOM line with everything logged
// before it, so the kill's boot start, which its fingerprint is anchored at, is
// present even when it has left the tail. A failed read keeps the tail.
func withBootStart(ctx context.Context, r msb.SandboxObserver, tail []msb.LogEntry, ui termio.Logger) []msb.LogEntry {
	loggedAt, found := pressure.NewestOOMLoggedAt(tail)
	if !found {
		// gomutants:disable-next-line RETURN_ZERO reason="a tail without an OOM line yields no kill whether it is returned or dropped"
		return tail
	}
	earlier, err := r.Logs(ctx, msb.LogQuery{
		Tail:    0,
		Since:   time.Time{},
		Until:   loggedAt,
		Sources: []msb.LogSource{msb.LogSourceSystem},
	})
	if err != nil {
		ui.Verbosef("reading the VM system log back to the boot start failed: %v (continuing)", err)
		return tail
	}
	return append(earlier, tail...)
}

// reArmAnsweredHeadroom clears an answered headroom marker once its condition
// has recovered, preserving the recorded OOM timestamp. An unanswered hit is kept
// so its offer still happens on a later run.
func reArmAnsweredHeadroom(
	k state.Key,
	marker *state.ResourcePressureState,
	metrics *msb.Metrics,
	threshold pressure.Threshold,
	ui termio.Logger,
) *state.ResourcePressureState {
	if marker == nil || marker.Evidence != string(pressure.EvidenceHeadroom) ||
		marker.OfferedAt.IsZero() || !pressure.Recovered(metrics, threshold) {
		return marker
	}
	reArmed := state.ResourcePressureState{
		Kind:      "",
		Evidence:  "",
		Victim:    "",
		OOMSeenAt: marker.OOMSeenAt,
		OfferedAt: time.Time{},
	}
	recordResourcePressureBestEffort(k, reArmed, ui)
	return &reArmed
}

// presentCeilingHit decides the offer when the live limit is at the auto-grow
// ceiling. It reports handled=true when no normal memory offer should follow.
// A derived ceiling falls through because raising memory lifts it. An explicit
// ceiling that cannot move the live limit (a boot-max-bound ceiling) falls
// through to the recreate-based memory offer when the known host cap can exceed
// the current limit, and that offer path marks the hit so a failed memory prompt
// does not leave it answered. When the host cap cannot exceed the limit either,
// the ceiling explanation is terminal and answers the hit. An unblocked explicit
// ceiling is also terminal: a decline, explanation, or write answers it, and a
// prompt failure still reports handled=true, because raising memory alone cannot
// lift a pinned ceiling. answered reports an explicit-ceiling answer that ended
// the flow, so the caller does not follow it with another memory question.
func presentCeilingHit(
	k state.Key,
	hitAt time.Time,
	limits MemoryLimits,
	currentMiB, ceilingMiB uint32,
	source autogrow.CeilingSource,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	ui termio.UI,
) (bool, string, bool, bool) {
	if source == autogrow.CeilingBootMax {
		if limits.BootMaxMiB > currentMiB {
			return false, "", false, false
		}
		ui.Warnf(
			"The sandbox hit its memory limit, which is both the auto-grow ceiling and the VM's boot maximum %s; no config change can raise it, so free host memory or reduce the workload.",
			formatMiB(limits.AutogrowBootMaxMiB),
		)
		markResourcePressureOfferedBestEffort(k, hitAt, ui)
		return true, "", false, false
	}
	if source == autogrow.CeilingExplicit {
		if ceilingRaiseBlocked(ceilingMiB, limits.AutogrowBootMaxMiB, currentMiB) {
			return resolveBlockedCeilingHit(k, hitAt, limits, currentMiB, ceilingMiB, ui)
		}
		setting, wrote, offerAnswered := offerCeilingRaise(
			k, ceilingMiB, limits.AutogrowBootMaxMiB, currentMiB, opts, paths, ui,
		)
		if offerAnswered {
			markResourcePressureOfferedBestEffort(k, hitAt, ui)
		}
		if setting != "" {
			return true, setting, wrote, true
		}
		return true, "", false, offerAnswered
	}
	// A derived ceiling moves with memory, so the normal memory offer below
	// lifts it.
	return false, "", false, false
}

// resolveBlockedCeilingHit handles an explicit ceiling the VM's boot maximum
// holds in place. Raising memory recreates the VM with a larger boot maximum
// only when the known host cap allows it; otherwise no config change can lift
// the limit, so the ceiling explanation is terminal and answers the hit instead
// of falling through to a memory offer that would name the value already in
// effect.
func resolveBlockedCeilingHit(
	k state.Key,
	hitAt time.Time,
	limits MemoryLimits,
	currentMiB, ceilingMiB uint32,
	ui termio.UI,
) (bool, string, bool, bool) {
	if limits.BootMaxMiB > 0 && limits.BootMaxMiB <= currentMiB {
		ui.Warnf(
			"The sandbox hit its memory limit at %s, but %s is %s and the auto-grow ceiling "+
				"cannot exceed the VM's boot maximum %s; raising memory cannot exceed the host "+
				"maximum %s either, so free host memory or reduce the workload.",
			formatMiB(currentMiB), autogrowMaxKey, formatMiB(ceilingMiB),
			formatMiB(limits.AutogrowBootMaxMiB), formatMiB(limits.BootMaxMiB),
		)
		markResourcePressureOfferedBestEffort(k, hitAt, ui)
		return true, "", false, true
	}
	warnBlockedCeiling(ceilingMiB, limits.AutogrowBootMaxMiB, currentMiB, ui)
	// The memory offer owns the answer and marks the hit, so a failed memory
	// prompt leaves it unanswered.
	return false, "", false, false
}

// presentMemoryRaise offers hit for an answer and persists an accepted raise. A
// non-interactive UI records the hit unanswered: it neither offers nor advances
// the marker, so the next interactive run offers it. It returns the persisted
// memory setting (or ""), whether the offer path persisted any raise, whether
// the user accepted the enable offer, the persisted memory-autogrow.max setting
// (or ""), and whether an explicit-ceiling offer answered the hit. A ceiling
// raise at an explicit auto-grow maximum persists memory-autogrow.max, so its
// memory setting is "" while persisted is true: it must not become the caller's
// applied memory, but the session did write a raise, and the returned ceiling
// lets it supervise against the new value. A declined, unanswered, shadowed, or
// failed offer reports persisted false. A prompt or persist failure is logged,
// never returned, so detection stays best-effort.
func presentMemoryRaise(
	hit pressure.Signal,
	hitAt time.Time,
	limits MemoryLimits,
	k state.Key,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	ui termio.UI,
) (string, bool, bool, string, bool) {
	currentMiB := limits.CurrentMiB
	if !ui.IsInteractive() {
		ui.Verbosef("recorded a VM memory-limit hit; a later interactive run will offer a raise")
		return "", false, offerEnableAfterHit(k, opts, paths, limits, currentMiB, ui), "", false
	}
	// A hit at the auto-grow ceiling needs whichever key actually moves the
	// limit: an explicit memory-autogrow.max, or the memory setting that the
	// derived ceiling tracks. A ceiling clamped by the VM's boot maximum below
	// the host's current figure does not need one: the memory raise below
	// persists memory and recreates the VM with that larger boot maximum, so the
	// explain-and-stop branch fires only when even the raise's offer cap
	// (BootMaxMiB) cannot exceed the live limit.
	appliedMiB := limits.FallbackCurrentMiB
	if appliedMiB == 0 {
		appliedMiB = currentMiB
	}
	ceilingMiB, ceilingSource := autogrow.ResolveCeiling(
		limits.AutogrowBootMaxMiB, appliedMiB, limits.AutogrowMaxMiB,
	)
	if limits.AutogrowEnabled && currentMiB >= ceilingMiB {
		if handled, setting, wrote, answered := presentCeilingHit(
			k, hitAt, limits, currentMiB, ceilingMiB, ceilingSource, opts, paths, ui,
		); handled {
			return "", wrote, false, setting, answered
		}
	}
	suggestion := Suggestion{
		CurrentMiB:  currentMiB,
		ProposedMiB: SuggestRaise(currentMiB, limits.BootMaxMiB),
		BootMaxMiB:  limits.BootMaxMiB,
	}
	// The enable offer derives its ceiling from the memory this run applied, not
	// the limit the hit was detected at: deriving from a live limit would
	// ratchet the ceiling up after every unpinned growth.
	basisMiB := appliedMiB
	var persisted string
	raisePersisted := false
	shadow, shadowed := ShadowSource(memoryKey, opts.SetByFlag(memoryKey))
	switch {
	case shadowed:
		// A raise saved to config could not take effect, so explain instead of
		// asking; the explanation answers the hit.
		ui.Warnf(
			"The sandbox hit its memory limit. Memory is set by %s, so raise it there (for example to %s).",
			shadow, formatMiB(suggestion.ProposedMiB),
		)
		markResourcePressureOfferedBestEffort(k, hitAt, ui)
	case suggestion.ProposedMiB <= currentMiB:
		// The VM already runs at its boot maximum, so no raise could apply.
		ui.Warnf(
			"The sandbox hit its memory limit, which is already the host maximum %s; free host memory or reduce the workload.",
			formatMiB(limits.BootMaxMiB),
		)
		markResourcePressureOfferedBestEffort(k, hitAt, ui)
	default:
		newMiB, accepted, err := Ask(ui, hit, suggestion)
		if err != nil {
			ui.Verbosef("memory raise prompt failed: %v", err)
			return "", false, false, "", false
		}
		// The user answered (accept or decline): advance the marker so this hit is
		// not offered again. The identity guard keeps a newer hit another session
		// recorded while the prompt was open unanswered.
		markResourcePressureOfferedBestEffort(k, hitAt, ui)
		if accepted {
			persisted, raisePersisted = persistRaise(k, opts, paths, currentMiB, newMiB, limits, ui)
			if raisedMiB, parsed := options.ParseMemoryOK(persisted); parsed {
				// Another client may have saved a higher value while the prompt
				// was open; the launch applies that effective value this run.
				basisMiB = raisedMiB
			}
		}
	}
	enabled := offerEnableAfterHit(k, opts, paths, limits, basisMiB, ui)
	return persisted, raisePersisted, enabled, "", false
}

// offerEnableAfterHit offers to enable auto-grow after a memory hit answered its
// raise decision, unless it is already on. basisMiB is the ceiling's derivation
// basis: the raised value when a raise was accepted, else the memory the run
// applied. It returns whether the user accepted the enable offer.
func offerEnableAfterHit(
	k state.Key,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	limits MemoryLimits,
	basisMiB uint32,
	ui termio.UI,
) bool {
	if limits.AutogrowEnabled {
		return false
	}
	return OfferEnableAutogrow(k, opts, paths, basisMiB, limits.AutogrowBootMaxMiB, ui)
}

// persistRaise warns about the host budget and persists an accepted raise. It
// returns the effective memory setting under the lock and whether this call
// wrote it: another client may have saved an equal or higher value while the
// prompt was open, and that value (not the one this run collected) is what the
// current launch must apply, without being reported as a new write.
func persistRaise(
	k state.Key,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	currentMiB, newMiB uint32,
	limits MemoryLimits,
	ui termio.UI,
) (string, bool) {
	warnIfTheHostLacksTheRaise(newMiB-currentMiB, limits, ui)
	dir, effectiveMiB, wrote, persistErr := persistRaiseUnlessHigher(
		paths, configSlug(opts, k), k.Slug, memoryKey, memorySetting(newMiB), newMiB,
		opts.SetByFlag(memoryKey), configuredMemoryMiB, ui,
	)
	if persistErr != nil {
		ui.Warnf("could not persist the raised memory limit: %v", persistErr)
		return "", false
	}
	if !wrote {
		return memorySetting(effectiveMiB), false
	}
	ui.Infof("Set memory to %s in the config in %s.", formatMiB(effectiveMiB), dir)
	return memorySetting(effectiveMiB), true
}

// warnIfTheHostLacksTheRaise warns when the memory a raise lets the VM take
// exceeds what the host has available. The raise stays: spare VM memory is
// only backed once the guest uses it, but then the host may swap or OOM-kill.
func warnIfTheHostLacksTheRaise(increaseMiB uint32, limits MemoryLimits, ui termio.Logger) {
	if !limits.HostAvailableKnown || increaseMiB <= limits.HostAvailableMiB {
		return
	}
	ui.Warnf(
		"The raise lets the VM use %s more memory, but the host has only %s available; once the VM uses it, the host may swap or kill processes.",
		formatMiB(increaseMiB),
		formatMiB(limits.HostAvailableMiB),
	)
}

// configSlug is the slug whose per-slug user config the raise is written to: the
// resolver's slug when the run carried one (the CLI always sets it), else the
// state key's slug for non-CLI callers.
func configSlug(opts options.RunOptions, k state.Key) string {
	if opts.ConfigSlug != "" {
		return opts.ConfigSlug
	}
	return k.Slug
}

// oomLogTail bounds the system-log read to the newest entries, so the
// next-launch OOM scan stays cheap.
const oomLogTail = 200

// oomNeedsOffer reports whether an OOM kill found in the log requires an offer:
// no marker at all, a kill newer than the recorded one, or a recorded kill its
// run never answered. A recorded kill that was answered is never re-offered,
// even if the same line is still in the log.
func oomNeedsOffer(marker *state.ResourcePressureState, oomAt time.Time) bool {
	if marker == nil {
		return true
	}
	if oomAt.After(marker.OOMSeenAt) {
		return true
	}
	return marker.OOMSeenAt.Equal(oomAt) && marker.OfferedAt.IsZero()
}

// unansweredOOM reports whether the marker records an OOM kill its run never
// answered. Such a hit stays offerable even when the log line has left the tail
// or the VM was recreated, so a non-interactive run's promise is kept.
func unansweredOOM(marker *state.ResourcePressureState) bool {
	return marker != nil &&
		marker.Evidence == string(pressure.EvidenceOOMLog) &&
		marker.OfferedAt.IsZero()
}

// unansweredHeadroom reports whether the marker records a headroom condition its
// run never answered. Such a hit stays offerable even after the condition has
// recovered, so a non-interactive run's promise is kept.
func unansweredHeadroom(marker *state.ResourcePressureState) bool {
	return marker != nil &&
		marker.Evidence == string(pressure.EvidenceHeadroom) &&
		marker.OfferedAt.IsZero()
}

// headroomNeedsOffer reports whether a headroom trip requires an offer: no
// recorded headroom condition, or one recorded but never answered. An answered
// offer stays closed until a re-arm clears the recorded headroom evidence.
func headroomNeedsOffer(marker *state.ResourcePressureState) bool {
	if marker == nil || marker.Evidence != string(pressure.EvidenceHeadroom) {
		return true
	}
	return marker.OfferedAt.IsZero()
}

// headroomSeenAt fingerprints a headroom trip: the time the condition was first
// seen, preserved from an already-recorded headroom hit, else now. A re-armed
// condition starts a fresh fingerprint so its re-trip is a new hit.
func headroomSeenAt(marker *state.ResourcePressureState, now time.Time) time.Time {
	if marker != nil && marker.Evidence == string(pressure.EvidenceHeadroom) && !marker.OOMSeenAt.IsZero() {
		return marker.OOMSeenAt
	}
	return now
}

// recordResourcePressureBestEffort writes the marker, reporting a write failure
// at verbose level rather than failing the run: the detection is best-effort
// and the hit will be re-detected on the next launch.
func recordResourcePressureBestEffort(k state.Key, rp state.ResourcePressureState, ui termio.Logger) {
	if err := recordResourcePressure(k, rp); err != nil {
		ui.Verbosef("recording the VM memory-limit hit failed: %v", err)
	}
}

// markResourcePressureOfferedBestEffort advances the answered timestamp of the
// hit identified by seenAt, reporting a write failure at verbose level rather
// than failing the run.
func markResourcePressureOfferedBestEffort(k state.Key, seenAt time.Time, ui termio.Logger) {
	if err := markResourcePressureOffered(k, seenAt, time.Now()); err != nil {
		ui.Verbosef("recording the memory raise answer failed: %v", err)
	}
}
