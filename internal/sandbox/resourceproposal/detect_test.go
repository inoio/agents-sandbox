package resourceproposal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// The msb side satisfies msb.SandboxObserver, so a caller can hand its sandbox
// or sandbox handle to DetectAndOfferMemoryRaise. Machine-checked here rather
// than asserted only in prose; it lives in the test package so the production
// resourceproposal package keeps depending on the abstraction, not on msb.
var (
	_ msb.SandboxObserver = msb.Sandbox(nil)
	_ msb.SandboxObserver = msb.SandboxHandle(nil)
)

// detectKey is the project/agent key the shared-core tests detect for.
func detectKey() state.Key {
	return state.Key{Slug: "detectslug", Agent: "opencode"}
}

// oomLogLine builds a system-log entry carrying a parseable OOM kill naming the
// harness, timestamped at.
func oomLogLine(at time.Time) msb.LogEntry {
	return msb.LogEntry{
		Source:    msb.LogSourceSystem,
		Timestamp: at,
		Data:      []byte("Out of memory: Killed process 42 (opencode) total-vm:1kB"),
	}
}

// detectTrippedMetrics is a snapshot at ~95% memory usage, above the 90% trip
// level.
func detectTrippedMetrics() *msb.Metrics {
	return &msb.Metrics{MemoryBytes: 7800 << 20, MemoryLimitBytes: 8192 << 20}
}

// detectRecoveredMetrics is a snapshot at ~61% memory usage, below the 80%
// re-arm level.
func detectRecoveredMetrics() *msb.Metrics {
	return &msb.Metrics{MemoryBytes: 5000 << 20, MemoryLimitBytes: 8192 << 20}
}

// seedDetectState writes hs as the key's HomeState so the marker writers (which
// no-op without a state file) take effect.
func seedDetectState(t *testing.T, k state.Key, hs state.HomeState) {
	t.Helper()
	if err := state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		*cur = hs
		return true, nil
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}
}

// readDetectMarker re-reads the key's recorded pressure marker.
func readDetectMarker(t *testing.T, k state.Key) *state.ResourcePressureState {
	t.Helper()
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	return hs.ResourcePressure
}

// detectRun is the shared-core call under test with explicit args; it returns
// the persisted memory setting.
func detectRun(
	t *testing.T,
	r msb.SandboxObserver,
	marker *state.ResourcePressureState,
	currentMiB, bootMaxMiB uint32,
	witnessedHeadroomTrip bool,
	ui termio.UI,
) string {
	t.Helper()
	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:  context.Background(),
		Key:      detectKey(),
		Observer: r,
		Marker:   marker,
		Limits: MemoryLimits{
			CurrentMiB:         currentMiB,
			BootMaxMiB:         bootMaxMiB,
			AutogrowBootMaxMiB: bootMaxMiB,
			HostAvailableMiB:   0,
			HostAvailableKnown: false,
		},
		WitnessedHeadroomTrip: witnessedHeadroomTrip,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})
	return outcome.PersistedMemorySetting
}

// TestDetectAndOfferMemoryRaiseOffersAndPersists pins the primary path: an OOM
// kill with no marker prompts once and an accepted raise is persisted.
func TestDetectAndOfferMemoryRaiseOffersAndPersists(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	kill := time.Now()
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "raise", nil },
		InputFn:             func(string, string) (string, error) { return "8G", nil },
	}

	if raised := detectRun(t, r, nil, 4096, 8192, false, ui); raised != "8192M" {
		t.Errorf("raised = %q, want the persisted 8192M", raised)
	}

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(kill) || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the kill recorded and answered", marker)
	}
	if marker.Evidence != string(pressure.EvidenceOOMLog) || marker.Victim != "opencode" {
		t.Errorf("marker = %+v, want the OOM-log identity recorded from the log hit", marker)
	}
	if got := resolveMemory(t, k.Slug); got != "8192M" {
		t.Errorf("persisted memory = %q, want 8192M", got)
	}
}

// TestDetectAndOfferMemoryRaiseConfirmsTheWrittenConfig pins that an accepted
// raise names the value and the config directory it was written to.
func TestDetectAndOfferMemoryRaiseConfirmsTheWrittenConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(string, string) (string, error) { return "8G", nil },
	}

	detectRun(t, r, nil, 4096, 8192, false, ui)

	wantDir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if !slices.ContainsFunc(ui.InfoCalls, func(message string) bool {
		return strings.Contains(message, "8G") && strings.Contains(message, wantDir)
	}) {
		t.Errorf("info messages %q do not confirm 8G written to %s", ui.InfoCalls, wantDir)
	}
}

// TestDetectAndOfferMemoryRaiseShadowedExplainsInsteadOfPrompting pins that a
// memory value the --memory flag or the environment supplies is reported
// before any prompt: a raise saved to config could not take effect, so the user
// is told where the value comes from, nothing is written, and the hit counts
// as answered.
func TestDetectAndOfferMemoryRaiseShadowedExplainsInsteadOfPrompting(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		flag       bool
		wantSource string
	}{
		{name: "environment", env: "16G", wantSource: "AGENTS_SANDBOX_MEMORY"},
		{name: "flag", flag: true, wantSource: "--memory"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			t.Setenv("AGENTS_SANDBOX_MEMORY", tc.env)
			k := detectKey()
			seedDetectState(t, k, state.HomeState{})
			r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
			prompted := false
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn: func(string, []termio.Choice, string) (string, error) {
					prompted = true
					return "raise", nil
				},
			}

			outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
				Context:  context.Background(),
				Key:      k,
				Observer: r,
				Marker:   nil,
				Limits: MemoryLimits{
					CurrentMiB:         4096,
					BootMaxMiB:         8192,
					AutogrowBootMaxMiB: 8192,
					HostAvailableMiB:   0,
					HostAvailableKnown: false,
				},
				WitnessedHeadroomTrip: false,
				OOMOnly:               false,
				Options:               options.RunOptions{ExplicitFlags: explicitFlags(tc.flag, memoryKey)},
				Paths:                 configpaths.Get(),
				UI:                    ui,
			})
			if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted {
				t.Errorf(
					"raised = %q (persisted %v), want none",
					outcome.PersistedMemorySetting, outcome.RaisePersisted,
				)
			}

			if prompted {
				t.Error("prompted for a raise that config cannot apply")
			}
			if !slices.ContainsFunc(ui.WarnCalls, func(message string) bool {
				return strings.Contains(message, tc.wantSource)
			}) {
				t.Errorf("warnings %q do not name %s", ui.WarnCalls, tc.wantSource)
			}
			if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
				t.Errorf("marker = %+v, want the hit counted as answered", marker)
			}
			if _, err := os.Stat(
				filepath.Join(configpaths.Get().UserSlugConfigDir(k.Slug), "config.yaml"),
			); !os.IsNotExist(
				err,
			) {
				t.Errorf("config written despite the shadow, stat err = %v", err)
			}
		})
	}
}

// TestDetectAndOfferMemoryRaiseAtTheBootMaximumExplains pins that a VM already
// at its boot maximum gets an explanation instead of a prompt no answer could
// satisfy, and the hit counts as answered.
func TestDetectAndOfferMemoryRaiseAtTheBootMaximumExplains(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	prompted := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	if raised := detectRun(t, r, nil, 8192, 8192, false, ui); raised != "" {
		t.Errorf("raised = %q, want none", raised)
	}

	if prompted {
		t.Error("prompted for a raise above the boot maximum")
	}
	if !warnContains(ui, "host maximum 8G") {
		t.Errorf("warnings %q do not explain the host maximum", ui.WarnCalls)
	}
	if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the hit counted as answered", marker)
	}
}

// TestDetectAndOfferMemoryRaiseAnsweredKillStaysAnsweredAfterStop pins the
// fingerprint across the VM's idle stop (observed on a KVM host): the
// post-attach offer reads the running VM, where the kernel line carries the
// time it was written; the next launch reads the stopped VM, where the runtime
// re-stamped it with the stop time. The answered kill must not be offered
// again.
func TestDetectAndOfferMemoryRaiseAnsweredKillStaysAnsweredAfterStop(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	bootStart := time.Now().Add(-time.Minute)
	bootLine := msb.LogEntry{
		Source:    msb.LogSourceSystem,
		Timestamp: bootStart,
		Data:      []byte("INFO microsandbox_runtime::runner::vm: sandbox starting sandbox=project-vm"),
	}
	kernelKill := func(loggedAt time.Time) msb.LogEntry {
		return msb.LogEntry{
			Source:    msb.LogSourceSystem,
			Timestamp: loggedAt,
			Data:      []byte("[    1.732160] Out of memory: Killed process 464 (opencode) total-vm:1kB"),
		}
	}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	running := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{bootLine, kernelKill(bootStart.Add(2 * time.Second))}}
	detectRun(t, running, nil, 4096, 8192, false, ui)
	stopped := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{bootLine, kernelKill(bootStart.Add(5 * time.Second))}}
	detectRun(t, stopped, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1: the stopped VM's re-stamped line is the same kill", selects)
	}
}

// TestDetectAndOfferMemoryRaiseReadsBackToTheBootStart pins the second log
// read that finds the kill's boot start even when it has left the tail: it is
// bounded by the newest OOM line and has no tail limit.
func TestDetectAndOfferMemoryRaiseReadsBackToTheBootStart(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	kill := time.Now()
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
	}

	detectRun(t, r, nil, 4096, 8192, false, ui)

	if len(r.LogsOptions) != 2 {
		t.Fatalf("Logs read %d times, want the tail read and the boot-start read", len(r.LogsOptions))
	}
	backRead := r.LogsOptions[1]
	if !backRead.Until.Equal(kill) || backRead.Tail != 0 ||
		!slices.Equal(backRead.Sources, []msb.LogSource{msb.LogSourceSystem}) {
		t.Errorf("boot-start read = %+v, want the system log until %v without a tail limit", backRead, kill)
	}
}

// TestDetectAndOfferMemoryRaiseBootStartReadErrorIsBestEffort pins that a
// failing boot-start read keeps the tail read's evidence.
func TestDetectAndOfferMemoryRaiseBootStartReadErrorIsBestEffort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &failingBackReadSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, nil, 4096, 8192, false, ui)

	if selects != 1 {
		t.Errorf("Select called %d times, want the kill offered from the tail read", selects)
	}
	if !verboseContains(ui, "reading the VM system log back to the boot start failed") {
		t.Errorf("verbose calls %v do not report the failed read", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaiseFindsTheBootStartBeyondTheTail pins the
// back-read: the kill's boot start has left the tail, so only the read back to
// it gives the stable fingerprint that keeps an answered kill answered.
func TestDetectAndOfferMemoryRaiseFindsTheBootStartBeyondTheTail(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	bootStart := time.Now().Add(-time.Hour)
	kill := bootStart.Add(1_732_160 * time.Microsecond)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "opencode",
		OOMSeenAt: kill, OfferedAt: time.Now(),
	}})
	r := &splitLogSandbox{
		tail: []msb.LogEntry{{
			Source:    msb.LogSourceSystem,
			Timestamp: bootStart.Add(time.Minute),
			Data:      []byte("[    1.732160] Out of memory: Killed process 464 (opencode) total-vm:1kB"),
		}},
		earlier: []msb.LogEntry{{
			Source:    msb.LogSourceSystem,
			Timestamp: bootStart,
			Data:      []byte("INFO microsandbox_runtime::runner::vm: sandbox starting sandbox=project-vm"),
		}},
	}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0: the kill is the answered one", selects)
	}
}

// TestDetectAndOfferMemoryRaiseReadsBackOnlyForAnOOMLine pins that a tail
// without an OOM line costs no second log read.
func TestDetectAndOfferMemoryRaiseReadsBackOnlyForAnOOMLine(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{}

	detectRun(t, r, nil, 4096, 8192, false, &termiotest.Mock{})

	if len(r.LogsOptions) != 1 {
		t.Errorf("Logs read %d times, want only the tail read", len(r.LogsOptions))
	}
}

// splitLogSandbox serves the tail read and the read back to the boot start from
// separate entries.
type splitLogSandbox struct {
	msbtest.MockSandbox

	tail    []msb.LogEntry
	earlier []msb.LogEntry
}

func (s *splitLogSandbox) Logs(_ context.Context, query msb.LogQuery) ([]msb.LogEntry, error) {
	if query.Until.IsZero() {
		return s.tail, nil
	}
	return s.earlier, nil
}

// failingBackReadSandbox fails every log read bounded by Until.
type failingBackReadSandbox struct {
	msbtest.MockSandbox
}

func (s *failingBackReadSandbox) Logs(ctx context.Context, query msb.LogQuery) ([]msb.LogEntry, error) {
	if !query.Until.IsZero() {
		return nil, errors.New("log read failed")
	}
	return s.MockSandbox.Logs(ctx, query)
}

// TestDetectAndOfferMemoryRaiseWarnsWhenTheHostLacksTheMemory pins the
// host-bound warning: an accepted raise whose increase exceeds the host's
// available memory is still persisted, with a warning naming the available
// memory; an unknown available figure warns nothing, while a known zero (an
// exhausted host) warns.
func TestDetectAndOfferMemoryRaiseWarnsWhenTheHostLacksTheMemory(t *testing.T) {
	tests := []struct {
		name               string
		hostAvailableMiB   uint32
		hostAvailableKnown bool
		wantWarning        bool
	}{
		{
			name:               "increase above the available memory",
			hostAvailableMiB:   2048,
			hostAvailableKnown: true,
			wantWarning:        true,
		},
		{name: "increase equal to the available memory", hostAvailableMiB: 4096, hostAvailableKnown: true},
		{name: "host memory exhausted", hostAvailableMiB: 0, hostAvailableKnown: true, wantWarning: true},
		{name: "available memory unknown", hostAvailableMiB: 0, hostAvailableKnown: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
			k := detectKey()
			seedDetectState(t, k, state.HomeState{})
			r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
				InputFn:             func(string, string) (string, error) { return "8G", nil },
			}

			outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
				Context:  context.Background(),
				Key:      k,
				Observer: r,
				Marker:   nil,
				Limits: MemoryLimits{
					CurrentMiB:         4096,
					BootMaxMiB:         16384,
					AutogrowBootMaxMiB: 16384,
					HostAvailableMiB:   tc.hostAvailableMiB,
					HostAvailableKnown: tc.hostAvailableKnown,
				},
				WitnessedHeadroomTrip: false,
				OOMOnly:               false,
				Options:               options.RunOptions{},
				Paths:                 configpaths.Get(),
				UI:                    ui,
			})

			if outcome.PersistedMemorySetting != "8192M" {
				t.Errorf(
					"raised = %q, want the raise persisted regardless of the warning",
					outcome.PersistedMemorySetting,
				)
			}
			if warned := warnContains(ui, "the host has"); warned != tc.wantWarning {
				t.Errorf("warnings %q, want a host-memory warning = %v", ui.WarnCalls, tc.wantWarning)
			}
		})
	}
}

// TestDetectAndOfferMemoryRaiseDeclineAdvancesMarker pins the decline answer:
// it advances the marker without persisting a raise, so a second detection with
// the same kill does not re-offer.
func TestDetectAndOfferMemoryRaiseDeclineAdvancesMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	kill := time.Now()
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	if raised := detectRun(t, r, nil, 4096, 8192, false, ui); raised != "" {
		t.Errorf("raised = %q, want none", raised)
	}
	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 (a declined kill is not re-offered)", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the decline recorded", marker)
	}
	if _, err := os.Stat(
		filepath.Join(configpaths.Get().UserSlugConfigDir(k.Slug), "config.yaml"),
	); !os.IsNotExist(
		err,
	) {
		t.Errorf("a decline wrote a config value; want none (stat err = %v)", err)
	}
}

// TestDetectAndOfferMemoryRaiseNonInteractiveRecordsWithoutAnswer pins a
// non-interactive detection records the hit but leaves it unanswered so a later
// interactive run offers it.
func TestDetectAndOfferMemoryRaiseNonInteractiveRecordsWithoutAnswer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	kill := time.Now()
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	ui := &termiotest.Mock{}

	if raised := detectRun(t, r, nil, 4096, 8192, false, ui); raised != "" {
		t.Errorf("raised = %q, want none", raised)
	}

	marker := readDetectMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(kill) || !marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the kill recorded but unanswered", marker)
	}
	if !verboseContains(ui, "memory auto-grow is off; a later interactive run can offer to enable it") {
		t.Errorf("verbose calls %v do not report the deferred enable offer", ui.VerboseCalls)
	}
	if !verboseContains(ui, "later interactive run") {
		t.Errorf("verbose calls %v do not report the deferred offer", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaiseUnansweredOOMWithoutLogOffers pins that a
// recorded-but-unanswered OOM kill is still offered when its log line has left
// the read tail (or the VM was recreated): the marker alone keeps the promise to
// the non-interactive run (specs/resources/resource-limit-proposal.md).
func TestDetectAndOfferMemoryRaiseUnansweredOOMWithoutLogOffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	kill := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind:      "memory",
		Evidence:  string(pressure.EvidenceOOMLog),
		Victim:    "opencode",
		OOMSeenAt: kill,
		OfferedAt: time.Time{},
	}})
	r := &msbtest.MockSandbox{} // no log line at all
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for the recorded unanswered kill", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the offer answered", marker)
	}
	if marker.Kind != "memory" || marker.Evidence != string(pressure.EvidenceOOMLog) {
		t.Errorf("marker = %+v, want an OOM-log hit reconstructed from the marker", marker)
	}
	if !marker.OOMSeenAt.Equal(kill) {
		t.Errorf("marker.OOMSeenAt = %v, want the recorded kill %v preserved", marker.OOMSeenAt, kill)
	}
}

// TestDetectAndOfferMemoryRaiseNoKnownLimitRecordsWithoutOffering pins the
// no-basis guard: an OOM line whose metrics read failed leaves currentMiB
// unknown, so the detection records the hit unanswered rather than offering a
// raise whose suggestion (SuggestRaise(0, …)) would pre-fill a decrease.
func TestDetectAndOfferMemoryRaiseNoKnownLimitRecordsWithoutOffering(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	kill := time.Now()
	r := &msbtest.MockSandbox{
		LogsResult: []msb.LogEntry{oomLogLine(kill)},
		MetricsErr: errors.New("metrics boom"),
	}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "raise", nil },
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:               context.Background(),
		Key:                   k,
		Observer:              r,
		Marker:                nil,
		Limits:                MemoryLimits{CurrentMiB: 0, FallbackCurrentMiB: 0},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"DetectAndOfferMemoryRaise = %+v, want no offer values without a known limit",
			outcome,
		)
	}

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 without a known limit", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(kill) || !marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the kill recorded but unanswered", marker)
	}
	if !verboseContains(ui, "no known limit") {
		t.Errorf("verbose calls %v do not report the missing-limit deferral", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaiseWitnessedHeadroomTripOffersWhenMetricsRecovered
// pins the post-attach addition: a trip the caller witnessed in-session still
// offers a headroom raise even though the fresh metrics read has recovered.
func TestDetectAndOfferMemoryRaiseWitnessedHeadroomTripOffersWhenMetricsRecovered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{MetricsResult: detectRecoveredMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, nil, 4096, 8192, true, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for the witnessed trip", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.Evidence != string(pressure.EvidenceHeadroom) || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want a headroom hit recorded and answered", marker)
	}
}

// TestDetectAndOfferMemoryRaiseWitnessedTripStillTrippedUsesMetricsSignal pins
// that when the witnessed trip and the metrics read both report pressure, the
// metrics-based headroom signal (with its used/limit) is used.
func TestDetectAndOfferMemoryRaiseWitnessedTripStillTrippedUsesMetricsSignal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, nil, 4096, 8192, true, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.Evidence != string(pressure.EvidenceHeadroom) {
		t.Fatalf("marker = %+v, want a headroom hit", marker)
	}
}

// TestDetectAndOfferMemoryRaiseFreshHeadroomAloneDoesNotOffer pins that a
// tripped metrics read the session watcher did not witness is no hit: a VM
// that is merely busy (another client at launch) must not prompt.
func TestDetectAndOfferMemoryRaiseFreshHeadroomAloneDoesNotOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	if raised := detectRun(t, r, nil, 4096, 8192, false, ui); raised != "" {
		t.Errorf("raised = %q, want none", raised)
	}

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for an unwitnessed headroom read", selects)
	}
	if marker := readDetectMarker(t, k); marker != nil {
		t.Errorf("marker = %+v, want nothing recorded", marker)
	}
}

// TestDetectAndOfferMemoryRaiseHeadroomTripOffers pins the metrics-fallback
// offer: a witnessed trip still shown by the fresh snapshot, with no OOM log,
// prompts once and timestamps the headroom fingerprint.
func TestDetectAndOfferMemoryRaiseHeadroomTripOffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, nil, 4096, 8192, true, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for the headroom trip", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.OOMSeenAt.IsZero() {
		t.Fatalf("marker = %+v, want the headroom fingerprint timestamped", marker)
	}
}

// TestDetectAndOfferMemoryRaiseAnsweredHeadroomNotReOffered pins the anti-nag
// hysteresis: a headroom offer already answered is not re-offered for a new
// witnessed trip while the condition is still tripped (the snapshot never
// recovers below ReArmPercent).
func TestDetectAndOfferMemoryRaiseAnsweredHeadroomNotReOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: time.Now(), OfferedAt: time.Now(),
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, true, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 while the answered trip still fires", selects)
	}
}

// TestDetectAndOfferMemoryRaiseReArmsAnsweredHeadroomOnRecovery pins the re-arm
// rewrite: recovered metrics clear a recorded headroom condition, preserving the
// recorded OOM timestamp, without offering.
func TestDetectAndOfferMemoryRaiseReArmsAnsweredHeadroomOnRecovery(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen, OfferedAt: seen,
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectRecoveredMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 on a recovery observation", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.Evidence == string(pressure.EvidenceHeadroom) {
		t.Fatalf("marker = %+v, want the headroom condition cleared on recovery", marker)
	}
	if !marker.OOMSeenAt.Equal(seen) {
		t.Errorf("OOMSeenAt = %v, want the recorded hit %v preserved", marker.OOMSeenAt, seen)
	}
}

// TestDetectAndOfferMemoryRaiseUnansweredHeadroomRecoveredStillOffers pins
// that recovery does not discard a headroom hit whose run never answered it: the
// offer is kept from the marker even though the fresh metrics recovered.
func TestDetectAndOfferMemoryRaiseUnansweredHeadroomRecoveredStillOffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen,
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectRecoveredMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for an unanswered recovered hit", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the answered hit retained", marker)
	}
	if marker.Kind != "memory" || marker.Evidence != string(pressure.EvidenceHeadroom) {
		t.Errorf("marker = %+v, want a headroom hit reconstructed from the marker", marker)
	}
}

// TestDetectAndOfferMemoryRaiseHeadroomSeenAtPreserved pins the headroom
// fingerprint: an already-recorded unanswered headroom hit keeps its first-seen
// time rather than starting a new one, whether it is offered from the marker
// alone or for a new trip the session watcher witnessed.
func TestDetectAndOfferMemoryRaiseHeadroomSeenAtPreserved(t *testing.T) {
	for _, witnessed := range []bool{false, true} {
		t.Run(fmt.Sprintf("witnessed=%v", witnessed), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := detectKey()
			seen := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
				Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen,
			}})
			r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
			var selects int
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
			}

			detectRun(t, r, readDetectMarker(t, k), 4096, 8192, witnessed, ui)

			if selects != 1 {
				t.Fatalf("Select called %d times, want 1 for the still-unanswered headroom hit", selects)
			}
			marker := readDetectMarker(t, k)
			if marker == nil || !marker.OOMSeenAt.Equal(seen) {
				t.Fatalf("marker = %+v, want the first-seen headroom time %v preserved", marker, seen)
			}
		})
	}
}

// TestConfigSlugPrefersResolverSlug pins that a config write targets the
// resolver's slug when the run carried one, and falls back to the state key's slug
// for non-CLI callers.
func TestConfigSlugPrefersResolverSlug(t *testing.T) {
	k := state.Key{Slug: "state-slug", Agent: "opencode"}
	if got := configSlug(options.RunOptions{ConfigSlug: "resolver-slug"}, k); got != "resolver-slug" {
		t.Errorf("configSlug = %q, want resolver-slug", got)
	}
	if got := configSlug(options.RunOptions{}, k); got != "state-slug" {
		t.Errorf("configSlug = %q, want state-slug", got)
	}
}

// TestDetectAndOfferMemoryRaiseNewerOOMOffers pins the oomNeedsOffer newest-kill
// branch: a kill newer than the marker's recorded one is offered.
func TestDetectAndOfferMemoryRaiseNewerOOMOffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	oldKill := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "old",
		OOMSeenAt: oldKill, OfferedAt: oldKill.Add(time.Minute),
	}})
	newKill := oldKill.Add(time.Hour)
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(newKill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for a newer kill", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.Equal(newKill) {
		t.Fatalf("marker = %+v, want the newer kill recorded", marker)
	}
}

// TestDetectAndOfferMemoryRaiseSameTimestampUnansweredReOffers pins the
// oomNeedsOffer equality branch: a recorded kill at the same timestamp that was
// never answered is still offered.
func TestDetectAndOfferMemoryRaiseSameTimestampUnansweredReOffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	kill := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), OOMSeenAt: kill,
	}})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for an unanswered same-timestamp kill", selects)
	}
}

// TestDetectAndOfferMemoryRaiseSameTimestampAnsweredNoOffer pins the negative
// of the oomNeedsOffer equality branch: an answered kill at the same timestamp
// is not re-offered.
func TestDetectAndOfferMemoryRaiseSameTimestampAnsweredNoOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	kill := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), OOMSeenAt: kill, OfferedAt: kill.Add(time.Minute),
	}})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for an answered kill", selects)
	}
}

// TestDetectAndOfferMemoryRaiseOlderOOMThanMarkerNotOffered pins the
// oomNeedsOffer newest-kill comparison: a log line older than the recorded kill
// is not a new hit and is not offered.
func TestDetectAndOfferMemoryRaiseOlderOOMThanMarkerNotOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	markerSeen := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	olderLog := markerSeen.Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), OOMSeenAt: markerSeen,
	}})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(olderLog)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for a log line older than the marker", selects)
	}
}

// TestDetectAndOfferMemoryRaiseAnsweredOOMWithoutLogNotOffered pins that an
// answered OOM kill whose log line has left the tail is not re-offered.
func TestDetectAndOfferMemoryRaiseAnsweredOOMWithoutLogNotOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), OOMSeenAt: seen, OfferedAt: seen,
	}})
	r := &msbtest.MockSandbox{}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for an answered OOM with no log line", selects)
	}
}

// TestDetectAndOfferMemoryRaiseAnsweredHeadroomUnknownMetricsNotOffered pins
// that an answered headroom hit is not re-offered when the metrics read cannot
// establish recovery (so no re-arm happened).
func TestDetectAndOfferMemoryRaiseAnsweredHeadroomUnknownMetricsNotOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen, OfferedAt: seen,
	}})
	r := &msbtest.MockSandbox{}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for an answered headroom hit without recovery", selects)
	}
}

// TestDetectAndOfferMemoryRaiseHeadroomOverAnsweredOOMMarker pins that a new
// witnessed headroom trip is offered even when the marker is an answered OOM kill, and
// that the headroom fingerprint starts now rather than reusing the OOM
// timestamp.
func TestDetectAndOfferMemoryRaiseHeadroomOverAnsweredOOMMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	oomSeen := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), OOMSeenAt: oomSeen, OfferedAt: oomSeen,
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, true, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for a headroom trip over an answered OOM marker", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || !marker.OOMSeenAt.After(oomSeen) {
		t.Fatalf("marker = %+v, want a fresh headroom fingerprint newer than the old OOM kill %v", marker, oomSeen)
	}
}

// TestDetectAndOfferMemoryRaiseHeadroomZeroFingerprintGetsNow pins the headroom
// fingerprint fallback: a recorded headroom hit with no timestamp starts a fresh
// fingerprint at now rather than recording the zero time.
func TestDetectAndOfferMemoryRaiseHeadroomZeroFingerprintGetsNow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom),
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectTrippedMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, true, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for the headroom hit", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.OOMSeenAt.IsZero() {
		t.Fatalf("marker = %+v, want a non-zero headroom fingerprint", marker)
	}
}

// TestDetectAndOfferMemoryRaiseOOMEvidenceNotReArmed pins that the re-arm path
// only clears a headroom marker: an answered OOM kill is left untouched by a
// recovered metrics read.
func TestDetectAndOfferMemoryRaiseOOMEvidenceNotReArmed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "opencode", OOMSeenAt: seen, OfferedAt: seen,
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectRecoveredMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0", selects)
	}
	marker := readDetectMarker(t, k)
	if marker == nil || marker.Evidence != string(pressure.EvidenceOOMLog) {
		t.Fatalf("marker = %+v, want the answered OOM evidence preserved", marker)
	}
}

// TestDetectAndOfferMemoryRaiseReArmThenWitnessedTripOffers pins that re-arming
// an answered headroom hit clears the local marker too, so a trip witnessed in
// the same session still offers.
func TestDetectAndOfferMemoryRaiseReArmThenWitnessedTripOffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen, OfferedAt: seen,
	}})
	r := &msbtest.MockSandbox{MetricsResult: detectRecoveredMetrics()}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	detectRun(t, r, readDetectMarker(t, k), 4096, 8192, true, ui)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 after a re-arm plus a witnessed trip", selects)
	}
}

// TestOOMLogTailBound pins the system-log tail bound.
func TestOOMLogTailBound(t *testing.T) {
	if oomLogTail != 200 {
		t.Errorf("oomLogTail = %d, want 200", oomLogTail)
	}
}

// TestDetectAndOfferMemoryRaiseLogReadErrorIsBestEffort pins that a system-log
// read failure is logged and never offers or fails.
func TestDetectAndOfferMemoryRaiseLogReadErrorIsBestEffort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsErr: errors.New("logs boom")}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "raise", nil },
	}

	detectRun(t, r, nil, 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 after a log read error", selects)
	}
	if !verboseContains(ui, "reading VM system log failed") {
		t.Errorf("verbose calls %v do not report the log read failure", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaiseMetricsReadErrorIsBestEffort pins that a metrics
// read failure is logged and a log-free detection does not offer.
func TestDetectAndOfferMemoryRaiseMetricsReadErrorIsBestEffort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{MetricsErr: errors.New("metrics boom")}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "raise", nil },
	}

	detectRun(t, r, nil, 4096, 8192, false, ui)

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 after a metrics read error", selects)
	}
	if !verboseContains(ui, "reading VM metrics failed") {
		t.Errorf("verbose calls %v do not report the metrics read failure", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaiseCurrentMemoryFallsBackToMetricsLimit pins the
// suggestion basis: a zero currentMiB falls back to the metrics limit.
func TestDetectAndOfferMemoryRaiseCurrentMemoryFallsBackToMetricsLimit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{oomLogLine(time.Now())},
		MetricsResult: detectTrippedMetrics(),
	}
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}

	detectRun(t, r, nil, 0, 0, false, ui)

	if inputDefault != "10G" {
		t.Errorf("Input default = %q, want 10G from the metrics limit", inputDefault)
	}
}

// TestDetectAndOfferMemoryRaisePromptErrorIsBestEffort pins that a prompt
// failure records the hit unanswered and never returns an error.
func TestDetectAndOfferMemoryRaisePromptErrorIsBestEffort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "", errors.New("prompt boom") },
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:               context.Background(),
		Key:                   k,
		Observer:              r,
		Marker:                nil,
		Limits:                MemoryLimits{CurrentMiB: 4096, BootMaxMiB: 8192, AutogrowBootMaxMiB: 8192},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})
	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"DetectAndOfferMemoryRaise = %+v, want no offer values after a prompt error",
			outcome,
		)
	}
	if marker := readDetectMarker(t, k); marker == nil || !marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the hit recorded but unanswered after a prompt error", marker)
	}
	if !verboseContains(ui, "memory raise prompt failed") {
		t.Errorf("verbose calls %v do not report the prompt failure", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaisePersistErrorWarns pins that a persist refusal
// (here a JSON config the launcher does not edit) warns rather than failing,
// and still advances the marker.
func TestDetectAndOfferMemoryRaisePersistErrorWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(string, string) (string, error) { return "8G", nil },
	}
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	configDir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:               context.Background(),
		Key:                   k,
		Observer:              r,
		Marker:                nil,
		Limits:                MemoryLimits{CurrentMiB: 4096, BootMaxMiB: 8192, AutogrowBootMaxMiB: 8192},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})
	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted {
		t.Errorf(
			"DetectAndOfferMemoryRaise = %+v, want no raise after a persist refusal",
			outcome,
		)
	}

	if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Fatalf("marker = %+v, want the answer recorded despite the persist refusal", marker)
	}
	if !warnContains(ui, "could not persist") {
		t.Errorf("warnings %v do not report the persist failure", ui.WarnCalls)
	}
}

// TestDetectAndOfferMemoryRaiseRecordWriteErrorIsBestEffort pins the
// marker-write failure path: it logs at verbose level instead of failing.
func TestDetectAndOfferMemoryRaiseRecordWriteErrorIsBestEffort(t *testing.T) {
	withFailingDetectStateDir(t)
	ui := termiotest.NewTestMock(t)
	recordResourcePressureBestEffort(detectKey(), state.ResourcePressureState{}, &ui)
	if !verboseContains(&ui, "recording the VM memory-limit hit failed") {
		t.Errorf("verbose calls %v do not report the marker-write failure", ui.VerboseCalls)
	}
}

// TestMarkResourcePressureOfferedErrorIsBestEffort pins the answer-write
// failure path: it logs at verbose level instead of failing.
func TestMarkResourcePressureOfferedErrorIsBestEffort(t *testing.T) {
	withFailingDetectStateDir(t)
	ui := termiotest.NewTestMock(t)
	markResourcePressureOfferedBestEffort(detectKey(), time.Now(), &ui)
	if !verboseContains(&ui, "recording the memory raise answer failed") {
		t.Errorf("verbose calls %v do not report the answer-write failure", ui.VerboseCalls)
	}
}

// TestDetectAndOfferMemoryRaiseUsesTheConfiguredFallbackWhenMetricsAreUnavailable
// pins the runtime without metrics: an OOM line whose metrics read fails still
// offers, building its basis from the configured memory the caller passes as the
// fallback (a runtime reporting "no verified live metrics slot" never yields a
// live limit).
func TestDetectAndOfferMemoryRaiseUsesTheConfiguredFallbackWhenMetricsAreUnavailable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{
		LogsResult: []msb.LogEntry{oomLogLine(time.Now())},
		MetricsErr: errors.New("sandbox 199 has no verified live metrics slot"),
	}
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:  context.Background(),
		Key:      k,
		Observer: r,
		Marker:   nil,
		Limits: MemoryLimits{
			CurrentMiB: 0, FallbackCurrentMiB: 4096, BootMaxMiB: 16384, AutogrowBootMaxMiB: 16384,
		},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if inputDefault != "5G" {
		t.Errorf("Input default = %q, want 5G from the configured fallback", inputDefault)
	}
	if outcome.PersistedMemorySetting != "5120M" {
		t.Errorf("raised = %q, want the raise persisted from the fallback basis", outcome.PersistedMemorySetting)
	}
}

// TestDetectAndOfferMemoryRaisePrefersTheLiveMetricsLimitOverTheFallback pins
// that the live limit still wins when the metrics read works: the fallback is
// only a basis when the live read gives none, so a running VM's real limit is
// never understated by a stale configured one.
func TestDetectAndOfferMemoryRaisePrefersTheLiveMetricsLimitOverTheFallback(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{oomLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1 << 20, MemoryLimitBytes: 8192 << 20},
	}
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}

	_ = DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:  context.Background(),
		Key:      k,
		Observer: r,
		Marker:   nil,
		Limits: MemoryLimits{
			CurrentMiB: 0, FallbackCurrentMiB: 4096, BootMaxMiB: 16384, AutogrowBootMaxMiB: 16384,
		},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if inputDefault != "10G" {
		t.Errorf("Input default = %q, want 10G from the live metrics limit, not the fallback", inputDefault)
	}
}

// TestDetectAndOfferMemoryRaiseReportsWhyNoOffer pins the decision trace: a
// detected hit the marker already answered is not re-offered, and the reason is
// reported at verbose level so an operator can tell a deliberate no-offer from
// detection that never ran.
func TestDetectAndOfferMemoryRaiseReportsWhyNoOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := detectKey()
	kill := time.Now()
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "opencode",
		OOMSeenAt: kill, OfferedAt: time.Now(),
	}})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(kill)}}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:               context.Background(),
		Key:                   k,
		Observer:              r,
		Marker:                readDetectMarker(t, k),
		Limits:                MemoryLimits{CurrentMiB: 4096, BootMaxMiB: 8192, AutogrowBootMaxMiB: 8192},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"DetectAndOfferMemoryRaise = %+v, want no offer values",
			outcome,
		)
	}

	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for an answered kill", selects)
	}
	if !verboseContains(ui, "no memory-raise offer") {
		t.Errorf("verbose calls %v do not trace the no-offer decision", ui.VerboseCalls)
	}
}

// TestPresentMemoryRaiseOffersEnable pins that a detected memory hit with
// auto-grow off offers to enable it after the raise decision, and that accepting
// persists the switch rather than a memory value.
func TestPresentMemoryRaiseOffersEnable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
		ConfirmResult:       true,
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:               context.Background(),
		Key:                   k,
		Observer:              r,
		Marker:                nil,
		Limits:                MemoryLimits{CurrentMiB: 4096, BootMaxMiB: 8192, AutogrowBootMaxMiB: 8192},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{Memory: "4G"},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		!outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"DetectAndOfferMemoryRaise = %+v, want the accepted enable only",
			outcome,
		)
	}

	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("Confirm called %d times, want 1 enable offer", len(ui.ConfirmCalls))
	}
	if !strings.Contains(ui.ConfirmCalls[0], "6G") {
		t.Errorf("enable prompt %q does not explain the 6G derived ceiling", ui.ConfirmCalls[0])
	}
	enabled, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.enabled")
	if !ok || enabled != true {
		t.Errorf("memory-autogrow.enabled = %v (found %v), want true", enabled, ok)
	}
}

// TestPresentMemoryRaiseUsesTheAcceptedRaiseAsCeilingBasis pins that an
// accepted raise moves the enable offer's ceiling basis to the raised value,
// not the limit the hit was detected at.
func TestPresentMemoryRaiseUsesTheAcceptedRaiseAsCeilingBasis(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(string, string) (string, error) { return "8G", nil },
		ConfirmResult:       true,
	}

	_ = DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:               context.Background(),
		Key:                   k,
		Observer:              r,
		Marker:                nil,
		Limits:                MemoryLimits{CurrentMiB: 4096, BootMaxMiB: 16384, AutogrowBootMaxMiB: 16384},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{Memory: "4G"},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("Confirm called %d times, want 1 enable offer", len(ui.ConfirmCalls))
	}
	if want := "up to 12G (50% above the applied 8G, capped at the VM's boot maximum 16G)"; !strings.Contains(
		ui.ConfirmCalls[0],
		want,
	) {
		t.Errorf("enable prompt %q does not explain the accepted raise's %q", ui.ConfirmCalls[0], want)
	}
}

// TestPresentMemoryRaiseSkipsEnableWhenEnabled pins that an already-enabled
// auto-grow gets no second offer.
func TestPresentMemoryRaiseSkipsEnableWhenEnabled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seedDetectState(t, k, state.HomeState{})
	r := &msbtest.MockSandbox{LogsResult: []msb.LogEntry{oomLogLine(time.Now())}}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
		ConfirmResult:       true,
	}

	outcome := DetectAndOfferMemoryRaise(MemoryRaiseRequest{
		Context:  context.Background(),
		Key:      k,
		Observer: r,
		Marker:   nil,
		Limits: MemoryLimits{
			CurrentMiB: 4096, BootMaxMiB: 8192, AutogrowBootMaxMiB: 8192, AutogrowEnabled: true,
		},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               options.RunOptions{Memory: "4G"},
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"DetectAndOfferMemoryRaise = %+v, want no offer for an enabled auto-grow",
			outcome,
		)
	}

	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none when auto-grow is enabled", len(ui.ConfirmCalls))
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.enabled"); ok {
		t.Error("memory-autogrow.enabled written for an already-enabled auto-grow")
	}
}

// verboseContains reports whether any verbose call contains want.
func verboseContains(ui *termiotest.Mock, want string) bool {
	for _, call := range ui.VerboseCalls {
		if strings.Contains(call, want) {
			return true
		}
	}
	return false
}

// infoContains reports whether any info call contains want.
func infoContains(ui *termiotest.Mock, want string) bool {
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, want) {
			return true
		}
	}
	return false
}

// warnContains reports whether any warning contains want.
func warnContains(ui *termiotest.Mock, want string) bool {
	for _, call := range ui.WarnCalls {
		if strings.Contains(call, want) {
			return true
		}
	}
	return false
}

// failingDetectStateDirConfigPaths points only UserStateDir at a regular file,
// so reads and writes of the per-project state file fail.
type failingDetectStateDirConfigPaths struct {
	configpaths.ConfigPaths

	stateDir string
}

func (f failingDetectStateDirConfigPaths) UserStateDir() string { return f.stateDir }

// withFailingDetectStateDir installs a ConfigPaths whose UserStateDir is a
// regular file, so any attempt to read or write <stateDir>/... fails.
func withFailingDetectStateDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "userstate")
	if err := os.WriteFile(stateFile, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths {
		return failingDetectStateDirConfigPaths{stateDir: stateFile}
	}
	t.Cleanup(func() { configpaths.Get = orig })
}

// explicitFlags is the run's explicit-flag list with key in it when set.
func explicitFlags(set bool, key string) []string {
	if set {
		return []string{key}
	}
	return nil
}

// TestDetectAndOfferMemoryRaiseOOMOnlyIgnoresHeadroomMarkers pins the
// end-of-serve scan: a saved unanswered headroom hit from another client does
// not prompt a repair when the serve observed no headroom trip, while a logged
// OOM still does.
func TestDetectAndOfferMemoryRaiseOOMOnlyIgnoresHeadroomMarkers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := detectKey()
	seen := time.Now().Add(-time.Hour)
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceHeadroom), OOMSeenAt: seen,
	}})
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}
	oomOnly := func(r *msbtest.MockSandbox) {
		_ = DetectAndOfferMemoryRaise(MemoryRaiseRequest{
			Context:               context.Background(),
			Key:                   k,
			Observer:              r,
			Marker:                readDetectMarker(t, k),
			Limits:                MemoryLimits{CurrentMiB: 4096, BootMaxMiB: 8192, AutogrowBootMaxMiB: 8192},
			WitnessedHeadroomTrip: false,
			OOMOnly:               true,
			Options:               options.RunOptions{},
			Paths:                 configpaths.Get(),
			UI:                    ui,
		})
	}

	oomOnly(&msbtest.MockSandbox{MetricsResult: detectRecoveredMetrics()})
	if selects != 0 {
		t.Fatalf("Select called %d times, want 0 for a saved headroom hit in an OOM-only scan", selects)
	}

	oomOnly(&msbtest.MockSandbox{
		MetricsResult: detectRecoveredMetrics(),
		LogsResult:    []msb.LogEntry{oomLogLine(time.Now())},
	})
	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for a logged OOM in an OOM-only scan", selects)
	}
}
