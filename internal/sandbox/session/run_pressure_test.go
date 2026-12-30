package session

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// The package-var seams captured at init, before main_test.go pins them, so a
// test can assert their production wiring.
var (
	defaultBootMaxMemoryMiB       = bootMaxMemoryMiB
	defaultHostAvailableMemoryMiB = hostAvailableMemoryMiB
)

// TestDefaultSeamsReadTheHostFigures pins that the two package-var seams default
// to the hostfigures reads, not a raw host read: overriding the seam moves the
// default's result. Without this a silent swap back to sysinfo would leave the
// suite hitting the real host with no failing test.
func TestDefaultSeamsReadTheHostFigures(t *testing.T) {
	restoreMemory := hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 })
	restoreAvailable := hostfigures.OverrideAvailableMemoryMiBForTest(func() (uint32, bool) { return 12345, true })
	t.Cleanup(func() {
		restoreMemory()
		restoreAvailable()
	})

	if got, want := defaultBootMaxMemoryMiB(), options.ParseMemoryGiB(16); got != want {
		t.Errorf("default bootMaxMemoryMiB = %d, want the seam's %d", got, want)
	}
	if got, ok := defaultHostAvailableMemoryMiB(); got != 12345 || !ok {
		t.Errorf("default hostAvailableMemoryMiB = (%d, %v), want the seam's (12345, true)", got, ok)
	}
}

// TestShouldOfferPermanentRaisePinsTheGuardTruthTable pins the guard shared by
// the attach and serve-only paths: offer only after an actual growth the
// post-session repair offer neither persisted nor answered at an explicit
// ceiling. A zero growth must not offer even when no repair ran, and a
// persisted or answered repair suppresses the offer.
func TestShouldOfferPermanentRaisePinsTheGuardTruthTable(t *testing.T) {
	tests := []struct {
		name            string
		grownMiB        uint32
		raisePersisted  bool
		ceilingAnswered bool
		want            bool
	}{
		{name: "no growth", grownMiB: 0, want: false},
		{name: "one MiB growth", grownMiB: 1, want: true},
		{name: "no growth but repair persisted", grownMiB: 0, raisePersisted: true, want: false},
		{name: "no growth but ceiling answered", grownMiB: 0, ceilingAnswered: true, want: false},
		{
			name:            "no growth and both repair flags",
			grownMiB:        0,
			raisePersisted:  true,
			ceilingAnswered: true,
			want:            false,
		},
		{name: "growth suppressed by persisted raise", grownMiB: 1, raisePersisted: true, want: false},
		{name: "growth suppressed by answered ceiling", grownMiB: 1, ceilingAnswered: true, want: false},
		{
			name:            "growth suppressed by both repair flags",
			grownMiB:        1,
			raisePersisted:  true,
			ceilingAnswered: true,
			want:            false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldOfferPermanentRaise(
				autogrow.Outcome{GrownToMiB: tc.grownMiB},
				resourceproposal.MemoryRaiseOutcome{
					RaisePersisted:  tc.raisePersisted,
					CeilingAnswered: tc.ceilingAnswered,
				},
			)
			if got != tc.want {
				t.Errorf("shouldOfferPermanentRaise = %v, want %v", got, tc.want)
			}
		})
	}
}

// seedPressureMarker writes a pressure marker as the key's HomeState.
func seedPressureMarker(t *testing.T, k state.Key, marker state.ResourcePressureState) {
	t.Helper()
	if err := state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		*cur = state.HomeState{ResourcePressure: &marker}
		return true, nil
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}
}

// TestOfferMemoryRaiseAfterAttachOffersEnable pins the post-attach wiring of
// the auto-grow offer: a memory hit with the switch off offers to enable it and
// a decline of the raise leaves the enable answer independent.
func TestOfferMemoryRaiseAfterAttachOffersEnable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := state.Key{Slug: "attachofferenable", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
		ConfirmResult:       true,
	}
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
	}

	offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{Memory: "4G"},
		ui,
	)

	enabled, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.enabled")
	if !ok || enabled != true {
		t.Errorf("memory-autogrow.enabled = %v (found %v), want true", enabled, ok)
	}
}

// TestOfferMemoryRaiseAfterAttachUsesMarker pins that the post-attach path reads
// the project's pressure marker and passes it to the detector: a recorded
// unanswered OOM with no log line is offered from the marker.
func TestOfferMemoryRaiseAfterAttachUsesMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "runpressure", Agent: "opencode2"}
	seedPressureMarker(t, k, state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "opencode",
		OOMSeenAt: time.Now().Add(-time.Hour),
	})
	sb := &msbtest.MockSandbox{
		MetricsResult: &msb.Metrics{MemoryBytes: 1 << 20, MemoryLimitBytes: 4096 << 20},
	}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{},
		ui,
	)

	if selects != 1 {
		t.Fatalf("Select called %d times, want 1 for the marker-recorded unanswered OOM", selects)
	}
}

// TestOfferMemoryRaiseAfterAttachUsesMetricsLimit pins the current/boot-max
// arguments: with neither supplied, the detector falls back to the metrics limit
// for the suggestion.
func TestOfferMemoryRaiseAfterAttachUsesMetricsLimit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "runpressurelimit", Agent: "opencode2"}
	seedPressureMarker(t, k, state.ResourcePressureState{})
	sb := &msbtest.MockSandbox{
		MetricsResult: &msb.Metrics{MemoryBytes: 7800 << 20, MemoryLimitBytes: 8192 << 20},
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

	offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{Tripped: true},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{},
		ui,
	)

	if inputDefault != "10G" {
		t.Errorf("Input default = %q, want 10G from the metrics limit", inputDefault)
	}
}

// TestOfferMemoryRaiseAfterAttachDeclinedSaysNothingAboutTheNextRun pins that
// a declined offer persists nothing, so no "next run" notice follows.
func TestOfferMemoryRaiseAfterAttachDeclinedSaysNothingAboutTheNextRun(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "declinedoffer", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
	}
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
	}

	offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{},
		ui,
	)

	if len(ui.InfoCalls) != 0 {
		t.Errorf("info messages %q after a declined offer, want none", ui.InfoCalls)
	}
}

// TestOfferMemoryRaiseAfterAttachSaysTheRaiseAppliesNextRun pins that a raise
// accepted after a session tells the user when it applies and reports the
// persisted raise: the VM keeps its limit until the next run.
func TestOfferMemoryRaiseAfterAttachSaysTheRaiseAppliesNextRun(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	k := state.Key{Slug: "nextrunoffer", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_, defaultValue string) (string, error) { return defaultValue, nil },
	}
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 1024 << 20, MemoryLimitBytes: 4096 << 20},
	}

	outcome := offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{},
		ui,
	)

	if !outcome.RaisePersisted {
		t.Error("RaisePersisted = false, want true for the accepted memory raise")
	}
	if outcome.CeilingAnswered {
		t.Error("CeilingAnswered = true, want false for a memory raise without an explicit ceiling")
	}
	if !slices.ContainsFunc(ui.InfoCalls, func(message string) bool { return strings.Contains(message, "next run") }) {
		t.Errorf("info messages %q do not say the raise applies on the next run", ui.InfoCalls)
	}
}

// TestOfferMemoryRaiseAfterAttachClampsToTheBootMaximum pins that the
// post-attach offer never suggests more than a VM can boot with: the suggestion
// is clamped to the host maximum a project VM is created with.
func TestOfferMemoryRaiseAfterAttachClampsToTheBootMaximum(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	bootMaxMiB := bootMaxMemoryMiB()
	k := state.Key{Slug: "clampedoffer", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var suggested string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_, defaultValue string) (string, error) {
			suggested = defaultValue
			return defaultValue, nil
		},
	}
	nearMax := uint64(bootMaxMiB-512) << 20
	sb := &msbtest.MockSandbox{MetricsResult: &msb.Metrics{MemoryBytes: nearMax, MemoryLimitBytes: nearMax}}

	offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{Tripped: true},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{},
		ui,
	)

	if want := fmt.Sprintf("%dG", bootMaxMiB/1024); suggested != want {
		t.Errorf("suggested %q, want the boot maximum %s", suggested, want)
	}
}

// TestOfferMemoryRaiseAfterAttachSeparatesTheOfferCapFromTheLiveMaximum pins the
// two-maxima split on a kept VM after a host RAM increase: the post-attach offer
// may suggest a raise up to the host's current 16 GiB, which a recreate would
// honour, while the auto-grow ceiling the same session's supervisor derives
// still stops at the live 8 GiB maximum, because no live resize can exceed it.
func TestOfferMemoryRaiseAfterAttachSeparatesTheOfferCapFromTheLiveMaximum(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := state.Key{Slug: "twomaxima", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}
	sb := &msbtest.MockSandbox{
		LogsResult:    []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsResult: &msb.Metrics{MemoryBytes: 7800 << 20, MemoryLimitBytes: 8192 << 20},
	}
	supervision := resourceSupervision{BootMaxMiB: 8192, OfferBootMaxMiB: 16384}

	offerMemoryRaiseAfterAttach(
		context.Background(), k, sb, pressureSummary{Tripped: true},
		supervision.offerBootMaxMiB(), supervision.BootMaxMiB,
		false, options.RunOptions{Memory: "8G"}, ui,
	)

	if inputDefault != "10G" {
		t.Errorf("Input default = %q, want 10G from the 16G offer cap", inputDefault)
	}
	ceiling := supervisorConfig(
		options.RunOptions{Memory: "8G", MemoryAutogrowEnabled: true}, supervision.BootMaxMiB, sb,
	)
	if ceiling.CeilingMiB != 8192 {
		t.Errorf("supervisor ceiling = %d MiB, want the live maximum 8192", ceiling.CeilingMiB)
	}
	logSupervisorOutcome(autogrow.Outcome{CeilingMiB: ceiling.CeilingMiB, AtCeiling: true}, ui)
	if report := strings.Join(ui.VerboseCalls, "\n"); !strings.Contains(report, "8192 MiB") {
		t.Errorf("supervisor verbose calls %q do not name the 8192 MiB live maximum", ui.VerboseCalls)
	}
	if len(ui.ConfirmCalls) != 1 || !strings.Contains(ui.ConfirmCalls[0], "boot maximum 8G") {
		t.Errorf(
			"enable prompt %q does not cap the ceiling at the live 8G maximum, not the 16G offer cap",
			ui.ConfirmCalls,
		)
	}
}

// TestOfferMemoryRaiseAfterAttachWitnessedTrip pins the wiring from the watcher
// summary into the shared core: a tripped summary offers a headroom raise even
// with no OOM line and recovered fresh metrics, while an untripped one is silent.
func TestOfferMemoryRaiseAfterAttachWitnessedTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	recovered := &msb.Metrics{MemoryBytes: 5000 << 20, MemoryLimitBytes: 8192 << 20}

	t.Run("tripped summary offers", func(t *testing.T) {
		k := state.Key{Slug: "witnessedtrip", Agent: "opencode2"}
		seedSessionHomeState(t, k)
		var selects int
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
		}
		sb := &msbtest.MockSandbox{MetricsResult: recovered}

		offerMemoryRaiseAfterAttach(
			context.Background(),
			k,
			sb,
			pressureSummary{Tripped: true},
			bootMaxMemoryMiB(),
			bootMaxMemoryMiB(),
			false,
			options.RunOptions{},
			ui,
		)

		if selects != 1 {
			t.Fatalf("Select called %d times, want 1 for a witnessed trip", selects)
		}
	})

	t.Run("untripped summary is silent", func(t *testing.T) {
		k := state.Key{Slug: "untrippedsummary", Agent: "opencode2"}
		seedSessionHomeState(t, k)
		var selects int
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
		}
		sb := &msbtest.MockSandbox{MetricsResult: recovered}

		offerMemoryRaiseAfterAttach(
			context.Background(),
			k,
			sb,
			pressureSummary{Tripped: false},
			bootMaxMemoryMiB(),
			bootMaxMemoryMiB(),
			false,
			options.RunOptions{},
			ui,
		)

		if selects != 0 {
			t.Fatalf("Select called %d times, want 0 without a trip or OOM line", selects)
		}
	})
}

// diskProbeFullTmp is the probe's output with /tmp short of space.
const diskProbeFullTmp = "4194304 1048576 3145728 /\n" +
	"16777216 1048576 15728640 /workspace\n" +
	"2097152 1996800 100352 /tmp\n"

// diskProbeKey is the MockSandbox exec key of the disk probe.
func diskProbeKey() string {
	command, args := pressure.DiskProbeCommand()
	return command + " " + strings.Join(args, " ")
}

// TestOfferMemoryRaiseAfterAttachUsesConfiguredMemoryWhenMetricsFail pins the
// post-attach fallback on a runtime that reports no live metrics: the offer is
// still made, with the run's configured memory as its basis, instead of
// deferring to the next launch.
func TestOfferMemoryRaiseAfterAttachUsesConfiguredMemoryWhenMetricsFail(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	k := state.Key{Slug: "fallbacklimit", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}
	sb := &msbtest.MockSandbox{
		LogsResult: []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsErr: errors.New("sandbox 199 has no verified live metrics slot"),
	}

	offerMemoryRaiseAfterAttach(
		context.Background(),
		k,
		sb,
		pressureSummary{},
		bootMaxMemoryMiB(),
		bootMaxMemoryMiB(),
		false,
		options.RunOptions{Memory: "4G"},
		ui,
	)

	if inputDefault != "5G" {
		t.Errorf("Input default = %q, want 5G from the run's configured memory", inputDefault)
	}
}

// TestRunOffersFromTheAppliedMemoryLimit pins that Run hands the post-attach
// offer the memory the run applied rather than the CLI-resolved value: a raise
// accepted in prepare for this same run is the offer's basis, so the offer
// cannot persist a value below the live limit (the stale-value regression).
func TestRunOffersFromTheAppliedMemoryLimit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	k := state.Key{Slug: "appliedmemory", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}
	sb := &msbtest.MockSandbox{
		AttachCode: -1,
		Name_:      "test-vm",
		LogsResult: []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsErr: errors.New("sandbox 199 has no verified live metrics slot"),
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox:       sb,
			Target:        "/workspace",
			Key:           k,
			AppliedLimits: prepare.AppliedLimits{Memory: "12G"},
		}, nil
	}
	defer func() { prepareSandbox = orig }()

	// The attach ends abnormally (signal death), so Run returns an ExitError;
	// the offer's basis is what this test asserts.
	_ = Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Agent: "opencode2", Memory: "4G",
	}), options.ModeRun, ui)

	if inputDefault != "15G" {
		t.Errorf("Input default = %q, want 15G from the session's applied memory", inputDefault)
	}
}

// TestShellOffersFromTheAppliedMemoryLimit pins that Shell, like Run, hands the
// post-attach offer the memory the run applied rather than the CLI-resolved
// value, so a raise accepted in prepare for this same shell run is the offer's
// basis and the offer cannot persist a value below the live limit.
func TestShellOffersFromTheAppliedMemoryLimit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	k := state.Key{Slug: "shellappliedmemory", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}
	sb := &msbtest.MockSandbox{
		AttachCode: -1,
		Name_:      "test-vm",
		LogsResult: []msb.LogEntry{sessionOOMLogLine(time.Now())},
		MetricsErr: errors.New("sandbox 199 has no verified live metrics slot"),
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox:       sb,
			Target:        "/workspace",
			Key:           k,
			AppliedLimits: prepare.AppliedLimits{Memory: "12G"},
		}, nil
	}
	defer func() { prepareSandbox = orig }()

	_ = Shell(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Agent: "opencode2", Memory: "4G",
	}), options.ModeRun, ui)

	if inputDefault != "15G" {
		t.Errorf("Input default = %q, want 15G from the session's applied memory", inputDefault)
	}
}

// TestApplyAppliedLimitsReplacesEveryLimit pins that the run's configured limits
// are replaced by the applied ones, not merged, so a same-run raise reaches both
// the memory offer and the disk offer's bases, and an enable accepted while
// planning turns on this run's supervisor; the other options are kept.
func TestApplyAppliedLimitsReplacesEveryLimit(t *testing.T) {
	ses := &prepare.Session{AppliedLimits: prepare.AppliedLimits{
		Memory: "12G", DiskSize: "4G", WorkspaceQuota: "16G", TmpSize: "2G",
		AutogrowEnabled: true, AutogrowMax: "18G",
	}}
	got := applyAppliedLimits(ses, options.RunOptions{
		Agent: "opencode2", Memory: "4G", DiskSize: "2G", WorkspaceQuota: "8G", TmpSize: "1G",
	})

	if got.Memory != "12G" || got.DiskSize != "4G" || got.WorkspaceQuota != "16G" || got.TmpSize != "2G" {
		t.Errorf("applyAppliedLimits = %+v, want the applied limits", got)
	}
	if !got.MemoryAutogrowEnabled {
		t.Error("applyAppliedLimits did not carry the accepted enable into the run options")
	}
	if got.MemoryAutogrowMax != "18G" {
		t.Errorf("applyAppliedLimits auto-grow max = %q, want the applied 18G ceiling", got.MemoryAutogrowMax)
	}
	if got.Agent != "opencode2" {
		t.Errorf("applyAppliedLimits dropped the other options: %+v", got)
	}
}

// TestRunAttachTracesWhyNoMemoryOffer pins the diagnostic: a clean exit skips
// the in-session memory offer, and the reason is reported at verbose level so
// an operator can tell a skipped offer from detection that never ran.
func TestRunAttachTracesWhyNoMemoryOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "traceoffer", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{AttachCode: 0}

	_ = runAttach(context.Background(), k, sb, "/workspace", "", ui, resourceSupervision{},
		resolvedRunOptions(t, options.RunOptions{}), "-l")

	traced := false
	for _, call := range ui.VerboseCalls {
		if strings.Contains(call, "no in-session memory-raise offer") {
			traced = true
		}
	}
	if !traced {
		t.Errorf("verbose calls %v do not trace the skipped offer", ui.VerboseCalls)
	}
}

// TestOfferDiskRaiseAfterAttachOffersAFullTmp pins the post-attach disk probe:
// a /tmp short of space is offered with the run's /tmp size and saved, and the
// user learns it applies on the next run.
func TestOfferDiskRaiseAfterAttachOffersAFullTmp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_TMP_SIZE", "")
	k := state.Key{Slug: "diskoffer", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	var suggested string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_, defaultValue string) (string, error) {
			suggested = defaultValue
			return defaultValue, nil
		},
	}
	var execs []string
	sb := &msbtest.MockSandbox{
		ExecCalls: &execs,
		ExecOut: map[string]msb.ShellResult{
			diskProbeKey(): msbtest.NewTestResult(true, 0, diskProbeFullTmp, "", nil),
		},
	}

	offerDiskRaiseAfterAttach(context.Background(), k, sb, options.RunOptions{TmpSize: "2G", Memory: "4G"}, ui)

	if suggested != "3G" {
		t.Errorf("suggested %q, want 3G from the run's 2G /tmp", suggested)
	}
	if !slices.ContainsFunc(ui.InfoCalls, func(message string) bool { return strings.Contains(message, "next run") }) {
		t.Errorf("info messages %q, want the next-run notice", ui.InfoCalls)
	}
	if diff := cmp.Diff([]string{diskProbeKey()}, execs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("exec calls = %q, want only the guest helper probe %q (-want +got):\n%s", execs, diskProbeKey(), diff)
	}
}

// TestOfferDiskRaiseAfterAttachProbeFailureIsSilent pins that a failed probe
// offers nothing and is logged only at verbose.
func TestOfferDiskRaiseAfterAttachProbeFailureIsSilent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "diskprobefail", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	sb := &msbtest.MockSandbox{ExecErr: errors.New("exec refused")}

	offerDiskRaiseAfterAttach(context.Background(), k, sb, options.RunOptions{}, ui)

	if len(ui.InfoCalls) != 0 || len(ui.WarnCalls) != 0 {
		t.Errorf("info %q warn %q, want nothing on a failed probe", ui.InfoCalls, ui.WarnCalls)
	}
	if !slices.ContainsFunc(
		ui.VerboseCalls,
		func(message string) bool { return strings.Contains(message, "disk probe failed") },
	) {
		t.Errorf("verbose calls %q, want the probe failure", ui.VerboseCalls)
	}
}

// TestOfferDiskRaiseAfterAttachNonzeroProbeExitIsTolerated pins that a helper
// that exits nonzero offers nothing, logs only at verbose, and invokes no
// legacy df fallback.
func TestOfferDiskRaiseAfterAttachNonzeroProbeExitIsTolerated(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "diskprobeexit", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var execs []string
	sb := &msbtest.MockSandbox{
		ExecCalls: &execs,
		ExecOut: map[string]msb.ShellResult{
			diskProbeKey(): msbtest.NewTestResult(false, 1, diskProbeFullTmp, "statfs /tmp: permission denied", nil),
		},
	}

	offerDiskRaiseAfterAttach(context.Background(), k, sb, options.RunOptions{}, ui)

	if len(ui.InfoCalls) != 0 || len(ui.WarnCalls) != 0 {
		t.Errorf("info %q warn %q, want nothing on a failed probe", ui.InfoCalls, ui.WarnCalls)
	}
	if !slices.ContainsFunc(
		ui.VerboseCalls,
		func(message string) bool { return strings.Contains(message, "disk probe failed") },
	) {
		t.Errorf("verbose calls %q, want the probe failure", ui.VerboseCalls)
	}
	if diff := cmp.Diff([]string{diskProbeKey()}, execs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("exec calls = %q, want only the guest helper probe %q (-want +got):\n%s", execs, diskProbeKey(), diff)
	}
}

// deadlineRecordingSandbox records the deadline of the context its Exec runs
// under, so a test can check the probe is bounded.
type deadlineRecordingSandbox struct {
	*msbtest.MockSandbox

	deadline    time.Time
	hasDeadline bool
}

func (s *deadlineRecordingSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.deadline, s.hasDeadline = ctx.Deadline()
	return s.MockSandbox.Exec(ctx, command, args, req)
}

// TestOfferDiskRaiseAfterAttachBoundsTheProbe pins that the in-guest probe runs
// under its own timeout, so a wedged guest cannot hang the end of a session.
func TestOfferDiskRaiseAfterAttachBoundsTheProbe(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "diskprobetimeout", Agent: "opencode2"}
	seedSessionHomeState(t, k)
	sb := &deadlineRecordingSandbox{MockSandbox: &msbtest.MockSandbox{ExecErr: errors.New("exec refused")}}
	started := time.Now()

	offerDiskRaiseAfterAttach(context.Background(), k, sb, options.RunOptions{}, &termiotest.Mock{})

	const wantTimeout = 10 * time.Second
	if !sb.hasDeadline || sb.deadline.Before(started.Add(wantTimeout)) ||
		sb.deadline.After(started.Add(wantTimeout+time.Second)) {
		t.Errorf("probe deadline = %v (set %v), want %v after the call", sb.deadline, sb.hasDeadline, wantTimeout)
	}
}

// TestOfferDiskRaiseAfterAttachHonoursTheRecordedState pins that the probe's
// offer reads the project's disk markers: an answered /tmp hit is not offered
// again, a declined offer says nothing about the next run, and a missing state
// file is logged at verbose.
func TestOfferDiskRaiseAfterAttachHonoursTheRecordedState(t *testing.T) {
	probe := func() *msbtest.MockSandbox {
		return &msbtest.MockSandbox{
			ExecOut: map[string]msb.ShellResult{
				diskProbeKey(): msbtest.NewTestResult(true, 0, diskProbeFullTmp, "", nil),
			},
		}
	}
	t.Run("answered hit", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "diskanswered", Agent: "opencode2"}
		seen := time.Now().Add(-time.Hour)
		if err := state.RecoverHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.HomeVolume = "vol"
			hs.DiskPressure = map[string]state.DiskPressureState{"tmp": {SeenAt: seen, OfferedAt: seen}}
			return true, nil
		}); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		prompted := false
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn: func(string, []termio.Choice, string) (string, error) {
				prompted = true
				return "keep", nil
			},
		}
		offerDiskRaiseAfterAttach(context.Background(), k, probe(), options.RunOptions{}, ui)
		if prompted {
			t.Error("an answered /tmp hit was offered again")
		}
	})
	t.Run("declined", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "diskdeclined", Agent: "opencode2"}
		seedSessionHomeState(t, k)
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn:            func(string, []termio.Choice, string) (string, error) { return "keep", nil },
		}
		offerDiskRaiseAfterAttach(context.Background(), k, probe(), options.RunOptions{}, ui)
		if len(ui.InfoCalls) != 0 {
			t.Errorf("info messages %q after a decline, want none", ui.InfoCalls)
		}
	})
	t.Run("missing state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := &termiotest.Mock{}
		offerDiskRaiseAfterAttach(
			context.Background(),
			state.Key{Slug: "disknostate", Agent: "opencode2"},
			probe(),
			options.RunOptions{},
			ui,
		)
		if !slices.ContainsFunc(
			ui.VerboseCalls,
			func(message string) bool { return strings.Contains(message, "reading home state") },
		) {
			t.Errorf("verbose calls %q, want the state read failure", ui.VerboseCalls)
		}
	})
}

// TestOfferDiskRaiseAfterAttachOffersARecordedHitInTheBand pins that an
// unanswered recorded hit is offered even when the fresh probe no longer trips
// (the mount sits between the trip and recovery levels): the recorded marker,
// not the probe, decides, so the probe's markers must reach the core.
func TestOfferDiskRaiseAfterAttachOffersARecordedHitInTheBand(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_TMP_SIZE", "")
	k := state.Key{Slug: "diskband", Agent: "opencode2"}
	seen := time.Now().Add(-time.Hour)
	if err := state.RecoverHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.HomeVolume = "vol"
		hs.DiskPressure = map[string]state.DiskPressureState{
			"tmp": {SeenAt: seen, SizeKiB: 2 << 20, AvailKiB: 98 << 10},
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	// /tmp free space is between its trip level (15 % of 2 GiB) and twice that:
	// neither tripped nor recovered, so only the recorded marker can offer.
	const diskProbeBandTmp = "4194304 1048576 3145728 /\n" +
		"16777216 1048576 15728640 /workspace\n" +
		"2097152 1697152 400000 /tmp\n"
	prompted := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "keep", nil
		},
	}
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{diskProbeKey(): msbtest.NewTestResult(true, 0, diskProbeBandTmp, "", nil)},
	}

	offerDiskRaiseAfterAttach(context.Background(), k, sb, options.RunOptions{TmpSize: "2G", Memory: "4G"}, ui)

	if !prompted {
		t.Error("a recorded unanswered /tmp hit in the band was not offered")
	}
}

// recordingResizer records each live-resize request and signals the first, so a
// test can hold the attach open until the supervisor confirms a growth step.
type recordingResizer struct {
	mu        sync.Mutex
	calls     []msb.ModifyOptions
	firstCall chan struct{}
	once      sync.Once
}

func (r *recordingResizer) ModifyWithResizeTracking(
	_ context.Context,
	opts msb.ModifyOptions,
) (*msb.SandboxModificationResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, opts)
	r.mu.Unlock()
	r.once.Do(func() { close(r.firstCall) })
	return &msb.SandboxModificationResult{Operations: []msb.ResizeOperation{{
		Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
	}}}, nil
}

func (r *recordingResizer) WaitForResizeOperations(
	_ context.Context,
	ops []msb.ResizeOperation,
	_ time.Duration,
) ([]msb.ResizeStatus, error) {
	statuses := make([]msb.ResizeStatus, 0, len(ops))
	for _, op := range ops {
		statuses = append(statuses, msb.ResizeStatus{
			Resource: op.Status.Resource,
			State:    msb.ResizeConvergenceApplied,
		})
	}
	return statuses, nil
}

func (r *recordingResizer) recorded() []msb.ModifyOptions {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]msb.ModifyOptions(nil), r.calls...)
}

// oneShotMetricsStream delivers one sample, then blocks until the watch context
// is cancelled. secondRecv, when set, is closed when Recv is called after the
// sample was delivered: the watcher folds the sample synchronously before that
// call, so a test can wait on it to observe the post-fold state.
type oneShotMetricsStream struct {
	sample     *msb.Metrics
	delivered  bool
	secondRecv chan struct{}
}

func (s *oneShotMetricsStream) Recv(ctx context.Context) (*msb.Metrics, error) {
	if !s.delivered {
		s.delivered = true
		return s.sample, nil
	}
	if s.secondRecv != nil {
		select {
		case <-s.secondRecv:
		default:
			close(s.secondRecv)
		}
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *oneShotMetricsStream) Close() error { return nil }

// autogrowAttachSetup varies the harness beyond the common single-step case.
type autogrowAttachSetup struct {
	// bootMaxMiB is the prepared session's boot maximum; zero means 8192.
	bootMaxMiB uint32
	// autogrowMax is the explicit memory-autogrow.max spec, empty for none.
	autogrowMax string
	// metricsLimitMiB is the live limit the post-attach detector reads; zero
	// means the 4096 MiB sample limit.
	metricsLimitMiB uint32
	// metricsAfterGrowthMiB, when set, is the live limit the detector reads once
	// the supervisor has requested a resize; it models a growth that landed.
	metricsAfterGrowthMiB uint32
	// interrupt sends SIGINT to the process once the first resize is
	// requested, modeling a user ending the attach mid-session.
	interrupt bool
	// appliedAutogrowEnabled makes the prepared session carry an enable the
	// prepare-stage offer accepted, independent of the run's starting option.
	appliedAutogrowEnabled bool
}

// runAutogrowAttach drives Run once with a tripped 4 GiB sample and returns the
// resizer the supervisor would use. When enabled, the attach stays open until
// the first resize is requested so the growth is confirmed before teardown.
func runAutogrowAttach(
	t *testing.T,
	ui *termiotest.Mock,
	slug string,
	enabled bool,
	exitCode int,
) (*recordingResizer, state.Key) {
	t.Helper()
	return runAutogrowAttachWith(t, ui, slug, enabled, exitCode, autogrowAttachSetup{})
}

// runAutogrowAttachWith is runAutogrowAttach with the harness's ceiling,
// post-attach metrics, and interruption configurable.
func runAutogrowAttachWith(
	t *testing.T,
	ui *termiotest.Mock,
	slug string,
	enabled bool,
	exitCode int,
	setup autogrowAttachSetup,
) (*recordingResizer, state.Key) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	k := state.Key{Slug: slug, Agent: "opencode2"}
	seedSessionHomeState(t, k)
	if setup.bootMaxMiB == 0 {
		setup.bootMaxMiB = 8192
	}
	if setup.metricsLimitMiB == 0 {
		setup.metricsLimitMiB = 4096
	}
	if setup.interrupt {
		// Keep the test process alive; attachUntilSignal gets its own copy.
		guard := make(chan os.Signal, 1)
		signal.Notify(guard, os.Interrupt)
		t.Cleanup(func() { signal.Stop(guard) })
	}
	resizer := &recordingResizer{firstCall: make(chan struct{})}
	attachRan := false
	attach := func(context.Context) (int, error) { attachRan = true; return exitCode, nil }
	if enabled || setup.appliedAutogrowEnabled {
		attach = func(ctx context.Context) (int, error) {
			attachRan = true
			select {
			case <-resizer.firstCall:
			case <-time.After(5 * time.Second):
			}
			if setup.interrupt {
				//testenv:allow sends SIGINT to this process to exercise the signal scope
				if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
					return 0, err
				}
				<-ctx.Done()
				return -1, nil
			}
			return exitCode, nil
		}
	}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		MetricsStreamResult: &oneShotMetricsStream{
			sample: &msb.Metrics{MemoryBytes: 3300 << 20, MemoryLimitBytes: 4096 << 20},
		},
		MetricsResult: &msb.Metrics{
			MemoryBytes:      uint64(3300) << 20,
			MemoryLimitBytes: uint64(setup.metricsLimitMiB) << 20,
		},
		LogsResult: []msb.LogEntry{sessionOOMLogLine(time.Now())},
		AttachFn:   attach,
	}
	if setup.metricsAfterGrowthMiB != 0 {
		sb.MetricsFn = func(context.Context) (*msb.Metrics, error) {
			limitMiB := setup.metricsLimitMiB
			if len(resizer.recorded()) > 0 {
				limitMiB = setup.metricsAfterGrowthMiB
			}
			return &msb.Metrics{
				MemoryBytes:      uint64(3300) << 20,
				MemoryLimitBytes: uint64(limitMiB) << 20,
			}, nil
		}
	}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox: sb,
			Target:  "/workspace",
			Key:     k,
			AppliedLimits: prepare.AppliedLimits{
				Memory:          "4G",
				AutogrowEnabled: enabled || setup.appliedAutogrowEnabled,
				AutogrowMax:     setup.autogrowMax,
			},
			Resizer:               resizer,
			BootMaxMemoryMiB:      setup.bootMaxMiB,
			OfferBootMaxMemoryMiB: setup.bootMaxMiB,
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = orig })

	runErr := Run(context.Background(), resolvedRunOptions(t, options.RunOptions{
		Agent:                 "opencode2",
		Memory:                "4G",
		MemoryAutogrowEnabled: enabled,
		MemoryAutogrowMax:     setup.autogrowMax,
	}), options.ModeRun, ui)
	if !attachRan {
		t.Fatal("Run returned before invoking the attach callback; a resize assertion would pass vacuously")
	}
	if !setup.interrupt {
		if exitCode == 0 && runErr != nil {
			t.Fatalf("Run = %v, want nil for a clean exit", runErr)
		}
		if exitCode != 0 && runErr == nil {
			t.Fatalf("Run = nil, want the exit error for code %d", exitCode)
		}
	}
	return resizer, k
}

// TestAttachStartsSupervisorWhenEnabled pins that the attach path starts the
// supervisor with the prepared session's resizer and a tripped sample grows the
// live target by one 5 % step (4096 MiB to 4301 MiB).
func TestAttachStartsSupervisorWhenEnabled(t *testing.T) {
	resizer, _ := runAutogrowAttach(t, &termiotest.Mock{}, "autogrowstart", true, 0)

	calls := resizer.recorded()
	if len(calls) != 1 {
		t.Fatalf("resize calls = %d, want 1 for the tripped sample", len(calls))
	}
	if calls[0].MemoryMiB != 4301 {
		t.Errorf("resize MemoryMiB = %d, want 4301", calls[0].MemoryMiB)
	}
}

// TestAttachStartsSupervisorAfterAPrepareStageEnable pins that an enable the
// prepare-stage offer accepted reaches this run's options: the run starts with
// the switch off, but the prepared session reports the accepted enable, and the
// attach starts the supervisor that same run.
func TestAttachStartsSupervisorAfterAPrepareStageEnable(t *testing.T) {
	resizer, _ := runAutogrowAttachWith(
		t, &termiotest.Mock{}, "autogrowprepareenable", false, 0,
		autogrowAttachSetup{appliedAutogrowEnabled: true},
	)

	calls := resizer.recorded()
	if len(calls) != 1 {
		t.Fatalf("resize calls = %d, want 1 from the enable accepted while planning", len(calls))
	}
	if calls[0].MemoryMiB != 4301 {
		t.Errorf("resize MemoryMiB = %d, want 4301", calls[0].MemoryMiB)
	}
}

// TestAttachSkipsSupervisorWhenDisabled pins that the switch off leaves the
// attach path with a zero supervisor that never resizes.
func TestAttachSkipsSupervisorWhenDisabled(t *testing.T) {
	resizer, _ := runAutogrowAttach(t, &termiotest.Mock{}, "autogrowdisabled", false, 0)

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("resize calls = %v, want none with auto-grow disabled", calls)
	}
}

// TestAttachOffersPermanenceAfterGrowth pins the post-session permanence offer:
// a confirmed growth with no repair offer to persist is offered as a memory
// setting for the next launch.
func TestAttachOffersPermanenceAfterGrowth(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	_, k := runAutogrowAttach(t, ui, "autogrowpermanent", true, 0)

	value, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory")
	if !ok || value != "4301M" {
		t.Errorf("memory = %v (found %v), want the grown 4301M", value, ok)
	}
}

// TestAttachSkipsPermanenceWhenTheRepairOfferPersisted pins the other side of
// the permanence condition: a repair raise that already persisted the run's
// limit keeps the value, so no second make-permanent offer follows.
func TestAttachSkipsPermanenceWhenTheRepairOfferPersisted(t *testing.T) {
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_, defaultValue string) (string, error) { return defaultValue, nil },
	}
	resizer, _ := runAutogrowAttach(t, ui, "autogrowexistingraise", true, -1)

	if calls := resizer.recorded(); len(calls) != 1 {
		t.Fatalf("resize calls = %d, want the one growth the condition needs", len(calls))
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm prompts = %q, want no make-permanent offer after a persisted raise", ui.ConfirmCalls)
	}
}

// TestAttachSkipsPermanenceAfterACeilingRaise pins the explicit-ceiling repair
// path: it persists memory-autogrow.max and returns no memory setting, so the
// attach must still treat the repair as having persisted and not follow it with
// a make-permanent memory prompt and write.
func TestAttachSkipsPermanenceAfterACeilingRaise(t *testing.T) {
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_, defaultValue string) (string, error) { return defaultValue, nil },
		ConfirmResult:       true,
	}
	resizer, k := runAutogrowAttachWith(t, ui, "autogrowceilingraise", true, -1, autogrowAttachSetup{
		autogrowMax:           "4200M",
		metricsLimitMiB:       4096,
		metricsAfterGrowthMiB: 4200,
	})

	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4200 {
		t.Fatalf("resize calls = %+v, want one growth to the 4200 MiB explicit ceiling", calls)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm prompts = %q, want no make-permanent offer after a ceiling raise", ui.ConfirmCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.max"); !ok {
		t.Error("memory-autogrow.max not written, want the ceiling raise persisted")
	}
	if memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory"); ok {
		t.Errorf("memory = %v written alongside the ceiling raise", memory)
	}
}

// TestAttachSkipsPermanenceAfterADeclinedCeilingOffer pins the answered-offer
// case: declining the explicit-ceiling raise persists nothing, but it already
// answered this session's memory question, so no make-permanent prompt follows.
func TestAttachSkipsPermanenceAfterADeclinedCeilingOffer(t *testing.T) {
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "keep", nil
		},
		ConfirmResult: true,
	}
	resizer, k := runAutogrowAttachWith(t, ui, "autogrowceilingdecline", true, -1, autogrowAttachSetup{
		autogrowMax:           "4200M",
		metricsLimitMiB:       4096,
		metricsAfterGrowthMiB: 4200,
	})

	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4200 {
		t.Fatalf("resize calls = %+v, want one growth to the 4200 MiB explicit ceiling", calls)
	}
	if selects != 1 {
		t.Errorf("Select called %d times, want only the declined ceiling offer", selects)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm prompts = %q, want no make-permanent offer after a declined ceiling offer", ui.ConfirmCalls)
	}
	if memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory"); ok {
		t.Errorf("memory = %v written after a declined ceiling offer", memory)
	}
}

// TestAttachPassesTheBootMaximumToTheSupervisor pins the prepared session's boot
// maximum reaching the supervisor config: a 4200 MiB boot maximum clamps the
// first step (which would otherwise be 4301 MiB) and stops at the ceiling.
func TestAttachPassesTheBootMaximumToTheSupervisor(t *testing.T) {
	ui := &termiotest.Mock{}
	resizer, _ := runAutogrowAttachWith(t, ui, "autogrowbootmax", true, 0, autogrowAttachSetup{
		bootMaxMiB: 4200,
	})

	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4200 {
		t.Fatalf("resize calls = %+v, want one step clamped to the 4200 MiB boot maximum", calls)
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(message string) bool {
		return strings.Contains(message, "stopped at the ceiling") && strings.Contains(message, "4200")
	}) {
		t.Errorf("verbose calls %q do not report the 4200 MiB ceiling stop", ui.VerboseCalls)
	}
}

// TestAttachInterruptStopsSupervisorAndSkipsPermanence pins the enabled teardown
// path: an interrupted attach still stops the supervisor (bounded, with its
// outcome logged) and offers no permanence.
func TestAttachInterruptStopsSupervisorAndSkipsPermanence(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	started := time.Now()
	resizer, _ := runAutogrowAttachWith(t, ui, "autogrowinterrupt", true, 0, autogrowAttachSetup{
		interrupt: true,
	})
	elapsed := time.Since(started)

	if elapsed > 5*time.Second {
		t.Errorf("interrupted attach took %v, want the supervisor stop bounded", elapsed)
	}
	if calls := resizer.recorded(); len(calls) != 1 {
		t.Errorf("resize calls = %d, want the one growth before the interrupt", len(calls))
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm prompts = %q, want no permanence offer after an interrupt", ui.ConfirmCalls)
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(message string) bool {
		return strings.Contains(message, "memory auto-grow")
	}) {
		t.Errorf("verbose calls %q do not report the supervisor outcome after Stop", ui.VerboseCalls)
	}
}

// stepGatedResizer records growth requests and holds the wait for a second step
// until the serve context ends. Waiting for the second request then proves the
// first step was recorded, and the gated wait keeps the second one unconfirmed,
// so the test observes the first confirmed growth deterministically.
type stepGatedResizer struct {
	*recordingResizer
}

func (r *stepGatedResizer) WaitForResizeOperations(
	ctx context.Context,
	ops []msb.ResizeOperation,
	timeout time.Duration,
) ([]msb.ResizeStatus, error) {
	if len(r.recorded()) >= 2 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.recordingResizer.WaitForResizeOperations(ctx, ops, timeout)
}

// serveOnlySupervisedRun is what a serve-only run exposes to a test: the
// resizer that received growth requests and the exec commands the session ran.
type serveOnlySupervisedRun struct {
	resizer   *stepGatedResizer
	execCalls []string
}

// runServeOnlySupervised runs the serve-only body with a tripped sample until
// the supervisor has requested the wanted number of growth steps, then ends the
// serve the way a user does (cancelling the context) and waits for it to return.
func runServeOnlySupervised(
	t *testing.T,
	slug string,
	ui *termiotest.Mock,
	opts options.RunOptions,
	sample *msb.Metrics,
	logs []msb.LogEntry,
	steps int,
) serveOnlySupervisedRun {
	t.Helper()
	return runServeOnlySupervisedWithHandoff(t, slug, ui, opts, sample, logs, steps, nil)
}

// runServeOnlySupervisedWithHandoff is runServeOnlySupervised with a serve-only
// terminal handoff registered on the serve context, so a test can observe when
// the CLI releases the terminal relative to the post-serve prompts.
func runServeOnlySupervisedWithHandoff(
	t *testing.T,
	slug string,
	ui *termiotest.Mock,
	opts options.RunOptions,
	sample *msb.Metrics,
	logs []msb.LogEntry,
	steps int,
	handoff func(),
) serveOnlySupervisedRun {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	k := state.Key{Slug: slug, Agent: "opencode2"}
	seedSessionHomeState(t, k)
	resizer := &stepGatedResizer{recordingResizer: &recordingResizer{firstCall: make(chan struct{})}}
	sampled := make(chan struct{})
	var execCalls []string
	sb := &msbtest.MockSandbox{
		Name_:               "test-vm",
		MetricsStreamResult: &oneShotMetricsStream{sample: sample, secondRecv: sampled},
		MetricsResult:       sample,
		LogsResult:          logs,
		ExecCalls:           &execCalls,
	}

	ctx, cancel := context.WithCancel(WithServeOnlyTerminalHandoff(context.Background(), handoff))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runServeOnlySession(
			ctx,
			opencodeResolved(t),
			k,
			sb,
			ui,
			4096,
			options.DefaultVMIdleTimeout,
			false,
			true,
			opts,
			resourceSupervision{Resizer: resizer, BootMaxMiB: 8192, OfferBootMaxMiB: 8192},
		)
	}()
	select {
	case <-sampled:
	case <-time.After(2 * time.Second):
		t.Fatal("serve-only did not sample metrics")
	}
	for range 5000 {
		if len(resizer.recorded()) >= steps {
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the serve-only supervisor requests its growth steps
	}
	reached := len(resizer.recorded()) >= steps
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serve-only did not return after cancel")
	}
	if !reached {
		t.Fatalf("the serve-only supervisor requested %d growth steps, want %d", len(resizer.recorded()), steps)
	}
	return serveOnlySupervisedRun{resizer: resizer, execCalls: append([]string(nil), execCalls...)}
}

// TestServeOnlyRunsSupervisorAndLogScan pins the serve-only scope: the same
// supervisor and pressure watcher the attach runs sample for the whole serve, a
// tripped sample grows the live target, and the end-of-serve scan offers from
// the logged OOM.
func TestServeOnlyRunsSupervisorAndLogScan(t *testing.T) {
	var selects int
	var clientsDuringOffer int
	const slug = "serveonlysupervise"
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			clientsDuringOffer = state.CountActiveClients(state.Key{Slug: slug, Agent: "opencode2"})
			return "keep", nil
		},
	}

	run := runServeOnlySupervised(
		t,
		slug,
		ui,
		options.RunOptions{Agent: "opencode2", Memory: "4G", MemoryAutogrowEnabled: true},
		&msb.Metrics{MemoryBytes: 3300 << 20, MemoryLimitBytes: 4096 << 20},
		[]msb.LogEntry{sessionOOMLogLine(time.Now())},
		1,
	)

	calls := run.resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("resize calls = %+v, want one 5%% step to 4301 MiB", calls)
	}
	if selects != 1 {
		t.Errorf("Select called %d times, want the logged OOM offered once", selects)
	}
	// The offer runs before withClientSession releases the lease and reaps.
	if clientsDuringOffer != 1 {
		t.Errorf("active clients during the offer = %d, want the serving client still counted", clientsDuringOffer)
	}
	if slices.Contains(run.execCalls, diskProbeKey()) {
		t.Errorf("exec calls %q, want no disk probe in serve-only", run.execCalls)
	}
}

// TestServeOnlyDoesNotOfferFromTheWitnessedHeadroom pins the zero summary: the
// pressure trip the serve watcher saw is not an end-of-serve offer, so with no
// OOM line nothing prompts or writes. The witnessed-headroom offer stays
// attach-only.
func TestServeOnlyDoesNotOfferFromTheWitnessedHeadroom(t *testing.T) {
	var selects int
	const slug = "serveonlyheadroom"
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
		ConfirmResult:       true,
	}

	// Auto-grow off leaves the supervisor a no-op while the pressure watcher
	// still records the trip, so only the scan's summary could prompt.
	runServeOnlySupervised(
		t,
		slug,
		ui,
		options.RunOptions{Agent: "opencode2", Memory: "4G"},
		&msb.Metrics{MemoryBytes: 4000 << 20, MemoryLimitBytes: 4096 << 20},
		nil,
		0,
	)

	if selects != 0 || len(ui.ConfirmCalls) != 0 {
		t.Errorf("prompts = %d select, %q confirm, want none from a witnessed headroom trip", selects, ui.ConfirmCalls)
	}
	for _, key := range []string{"memory", "memory-autogrow.enabled", "memory-autogrow.max"} {
		if value, ok := viperconfig.SettingValue(configpaths.Get(), slug, key); ok {
			t.Errorf("%s = %v written, want nothing", key, value)
		}
	}
}

// TestServeOnlySkipsPromptsWhenNonInteractive pins the serve-only non-interactive
// contract: the memory hit and the grown limit are reported at verbose level, and
// neither a raise nor a make-permanent offer prompts or writes config.
func TestServeOnlySkipsPromptsWhenNonInteractive(t *testing.T) {
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: false,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
		InputFn:             func(prompt, defaultValue string) (string, error) { selects++; return defaultValue, nil },
	}

	var released atomic.Bool
	run := runServeOnlySupervisedWithHandoff(
		t,
		"serveonlyquiet",
		ui,
		options.RunOptions{Agent: "opencode2", Memory: "4G", MemoryAutogrowEnabled: true},
		&msb.Metrics{MemoryBytes: 4000 << 20, MemoryLimitBytes: 4096 << 20},
		[]msb.LogEntry{sessionOOMLogLine(time.Now())},
		1,
		func() { released.Store(true) },
	)

	if !released.Load() {
		t.Error("serve-only did not release the terminal on a non-interactive serve")
	}
	if calls := run.resizer.recorded(); len(calls) < 1 {
		t.Fatalf("resize calls = %d, want at least the first growth the permanence path covers", len(calls))
	}
	if selects != 0 || len(ui.ConfirmCalls) != 0 {
		t.Errorf("prompts = %d select/input, %q confirm, want none non-interactively", selects, ui.ConfirmCalls)
	}
	for _, key := range []string{"memory", "memory-autogrow.enabled", "memory-autogrow.max"} {
		if value, ok := viperconfig.SettingValue(configpaths.Get(), "serveonlyquiet", key); ok {
			t.Errorf("%s = %v written non-interactively, want nothing", key, value)
		}
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(message string) bool {
		return strings.Contains(message, "without being made permanent")
	}) {
		t.Errorf("verbose calls %q do not report the grown limit stayed unpersisted", ui.VerboseCalls)
	}
}

// TestServeOnlyOffersPermanenceAfterGrowth pins the serve-only permanence
// condition: a confirmed growth whose repair offer persisted nothing is offered
// as the memory setting for the next launch.
func TestServeOnlyOffersPermanenceAfterGrowth(t *testing.T) {
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
		ConfirmResult:       true,
	}

	runServeOnlySupervised(
		t,
		"serveonlypermanent",
		ui,
		options.RunOptions{Agent: "opencode2", Memory: "4G", MemoryAutogrowEnabled: true},
		&msb.Metrics{MemoryBytes: 4000 << 20, MemoryLimitBytes: 4096 << 20},
		[]msb.LogEntry{sessionOOMLogLine(time.Now())},
		1,
	)

	if selects != 1 {
		t.Errorf("Select called %d times, want the repair offer declined once", selects)
	}
	if len(ui.ConfirmCalls) == 0 {
		t.Fatal("no make-permanent offer after a confirmed growth the repair offer left unpersisted")
	}
	value, ok := viperconfig.SettingValue(configpaths.Get(), "serveonlypermanent", "memory")
	if !ok || value != "4301M" {
		t.Errorf("memory = %v (found %v), want the grown 4301M", value, ok)
	}
}

// TestServeOnlyReleasesTheTerminalBeforePrompts pins the serve-only handoff: the
// CLI's release runs once the serve context ends and before the end-of-serve
// prompt asks for terminal input.
func TestServeOnlyReleasesTheTerminalBeforePrompts(t *testing.T) {
	var released, prompted, promptSawRelease atomic.Bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted.Store(true)
			promptSawRelease.Store(released.Load())
			return "keep", nil
		},
		ConfirmResult: true,
	}

	runServeOnlySupervisedWithHandoff(
		t,
		"serveonlyhandoff",
		ui,
		options.RunOptions{Agent: "opencode2", Memory: "4G", MemoryAutogrowEnabled: true},
		&msb.Metrics{MemoryBytes: 4000 << 20, MemoryLimitBytes: 4096 << 20},
		[]msb.LogEntry{sessionOOMLogLine(time.Now())},
		1,
		func() { released.Store(true) },
	)

	if !released.Load() {
		t.Fatal("serve-only did not release the terminal after the serve ended")
	}
	if !prompted.Load() {
		t.Fatal("serve-only offered no prompt after the terminal handoff")
	}
	if !promptSawRelease.Load() {
		t.Error("a post-serve prompt took terminal input before the terminal was released")
	}
}

// TestLogSupervisorOutcomeReportsAlreadyAtTheCeiling pins the zero-growth
// ceiling wording: a VM that started at its ceiling must not read as "grew to 0
// MiB".
func TestLogSupervisorOutcomeReportsAlreadyAtTheCeiling(t *testing.T) {
	ui := &termiotest.Mock{}

	logSupervisorOutcome(autogrow.Outcome{CeilingMiB: 4200, AtCeiling: true}, ui)

	report := strings.Join(ui.VerboseCalls, "\n")
	if !strings.Contains(report, "already at") || !strings.Contains(report, "4200") {
		t.Errorf("verbose calls %q do not report the VM already at its 4200 MiB ceiling", ui.VerboseCalls)
	}
	if strings.Contains(report, "grew to 0") {
		t.Errorf("verbose calls %q report a zero growth", ui.VerboseCalls)
	}
}

// TestSupervisorConfigResolvesFromTheAppliedMemory pins the ceiling basis: an
// unset memory resolves the launcher's default rather than zero (which would
// silently disable growth), a zero config is returned when disabled, and an
// explicit ceiling wins.
func TestSupervisorConfigResolvesFromTheAppliedMemory(t *testing.T) {
	if got := supervisorConfig(
		options.RunOptions{},
		8192,
		&msbtest.MockSandbox{},
	); got.CeilingMiB != 0 ||
		got.HostAvailableMiB != nil {
		t.Errorf("supervisorConfig(disabled) = %+v, want zero", got)
	}

	derived := supervisorConfig(options.RunOptions{MemoryAutogrowEnabled: true}, 8192, &msbtest.MockSandbox{})
	if derived.CeilingMiB != 6144 {
		t.Errorf("supervisorConfig(unset memory) = %+v, want a 6144 MiB derived ceiling", derived)
	}
	// The supervisor reads the host through the session's seam, so the suite's
	// pinned figure applies instead of the machine running it.
	if derived.HostAvailableMiB == nil {
		t.Fatal("supervisorConfig did not pass the host-availability seam")
	}
	if got, known := derived.HostAvailableMiB(); got != 32<<10 || !known {
		t.Errorf("supervisor host availability = (%d, %v), want the pinned (32768, true)", got, known)
	}

	explicit := supervisorConfig(options.RunOptions{
		MemoryAutogrowEnabled: true,
		Memory:                "4G",
		MemoryAutogrowMax:     "5G",
	}, 8192, &msbtest.MockSandbox{})
	if explicit.CeilingMiB != 5120 {
		t.Errorf("supervisorConfig(explicit max) = %+v, want an explicit 5120 MiB ceiling", explicit)
	}
}

// TestLiveLimitMiBReader pins the grow-only guard's read: a failed or nil read
// reports no limit, a normal read converts bytes to MiB, and an oversized limit
// saturates instead of wrapping.
func TestLiveLimitMiBReader(t *testing.T) {
	if _, known := liveLimitMiBReader(&msbtest.MockSandbox{MetricsErr: errors.New("metrics down")})(
		context.Background(),
	); known {
		t.Error("failed metrics read reported a known limit")
	}
	if _, known := liveLimitMiBReader(&msbtest.MockSandbox{})(
		context.Background(),
	); known {
		t.Error("nil metrics reported a known limit")
	}
	limitMiB, known := liveLimitMiBReader(&msbtest.MockSandbox{MetricsResult: &msb.Metrics{
		MemoryLimitBytes: uint64(6000) << 20,
	}})(context.Background())
	if !known || limitMiB != 6000 {
		t.Errorf("live limit = (%d, %v), want the 6000 MiB read", limitMiB, known)
	}
	limitMiB, known = liveLimitMiBReader(&msbtest.MockSandbox{MetricsResult: &msb.Metrics{
		MemoryLimitBytes: (uint64(math.MaxUint32) + 1) << 20,
	}})(context.Background())
	if !known || limitMiB != math.MaxUint32 {
		t.Errorf("saturated live limit = (%d, %v), want (MaxUint32, true)", limitMiB, known)
	}
}
